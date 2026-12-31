package backup

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"hash/fnv"
	"math/rand/v2"
	"net/http"
	"time"

	"github.com/trebi-ai/trebi/internal/backup/format"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/store"
)

const (
	tick       = time.Minute
	spread     = 30 * time.Minute // the machines of all users do not start at one time
	retryAfter = time.Hour
	maxRetries = 3

	checkEvery  = 7 * 24 * time.Hour
	checkPieces = 16
	flagChecked = "backup.checked_at" // the time of the last weekly check
)

// Loop runs the nightly backups and the weekly check until ctx ends.
func (s *Service) Loop(ctx context.Context) {
	t := time.NewTicker(tick)
	defer t.Stop()
	var checked time.Time // the last try of the weekly check
	for {
		if err := s.Tick(ctx); err != nil && ctx.Err() == nil {
			s.log.WarnContext(ctx, "backup.schedule", "err", err)
		}
		if now := s.opts.Now(); now.Sub(checked) >= retryAfter {
			checked = now
			if err := s.weekly(ctx, now); err != nil && ctx.Err() == nil {
				s.log.WarnContext(ctx, "backup.check", "err", err)
			}
		}
		select {
		case <-t.C:
		case <-ctx.Done():
			return
		}
	}
}

// Tick starts the backup of the sets that are due.
func (s *Service) Tick(ctx context.Context) error {
	if err := s.dropSaved(); err != nil {
		return err
	}
	if !s.scheduled() {
		return nil
	}
	sets, err := s.sets(ctx)
	if err != nil {
		return err
	}
	now := s.opts.Now()
	tries, err := s.failedTries(ctx, now)
	if err != nil {
		return err
	}
	due := []Set{}
	for _, set := range sets {
		if at, ok := s.ready(set, now, tries); ok && !at.After(now) {
			due = append(due, set)
		}
	}
	if len(due) == 0 {
		return nil
	}
	_, err = s.backup(ctx, "", due)
	return err
}

// scheduled tells that the nightly backup can run now.
func (s *Service) scheduled() bool {
	return s.enabled() && s.opts.Cloud.DeviceID() != "" && s.opts.Entitled() && !s.st.IsDraining()
}

func (s *Service) weekly(ctx context.Context, now time.Time) error {
	last, ok, err := s.st.GetFlag(flagChecked)
	if err != nil || !s.scheduled() || ok && now.Sub(store.ParseTS(last)) < checkEvery {
		return err
	}
	return s.CheckWeekly(ctx)
}

// CheckWeekly compares the index with the packs of the cloud and opens a few
// pieces. A pack that is missing or damaged leaves the index, so the next
// backup sends its pieces again.
func (s *Service) CheckWeekly(ctx context.Context) error {
	sizes := map[string]int64{}
	if err := s.each(ctx, func(rows *sql.Rows) error {
		var id string
		var n int64
		err := rows.Scan(&id, &n)
		sizes[id] = n
		return err
	}, `SELECT pack, SUM(len) FROM backup_pieces GROUP BY pack`); err != nil {
		return err
	}
	bad, err := s.badPacks(ctx, sizes)
	if err != nil {
		return err
	}
	if err := s.exclusive(func() error { return s.dropPacks(ctx, bad) }); err != nil {
		return err
	}
	return s.st.SetFlag(flagChecked, s.stamp())
}

func (s *Service) badPacks(ctx context.Context, sizes map[string]int64) (bad []string, err error) {
	if len(sizes) == 0 {
		return nil, nil
	}
	held := map[string]int64{}
	for after := ""; ; {
		page, err := s.opts.Cloud.ListPacks(ctx, after)
		if err != nil {
			return nil, err
		}
		for _, p := range page.Packs {
			held[p.ID] = p.Bytes
		}
		if after = page.Next; after == "" {
			break
		}
	}
	var good []string
	for id, n := range sizes {
		if held[id] < n {
			bad = append(bad, id)
		} else {
			good = append(good, id)
		}
	}
	key, err := s.readKey()
	if err != nil {
		return nil, err
	}
	codec, err := format.NewCodec(key)
	if err != nil {
		return nil, err
	}
	rand.Shuffle(len(good), func(i, j int) { good[i], good[j] = good[j], good[i] })
	for _, id := range good[:min(len(good), checkPieces)] {
		err := s.openOne(ctx, codec, id)
		if damaged(err) {
			s.log.WarnContext(ctx, "backup.pack_damaged", "pack", id, "err", err)
			bad = append(bad, id)
		} else if err != nil {
			return nil, err
		}
	}
	return bad, nil
}

// openOne opens one random piece of a pack.
func (s *Service) openOne(ctx context.Context, codec *format.Codec, id string) error {
	data, err := s.opts.Cloud.GetPack(ctx, id)
	if err != nil {
		return err
	}
	refs, err := codec.Directory(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(refs) == 0 {
		return err
	}
	ref := refs[rand.IntN(len(refs))] //nolint:gosec // a sample, not a secret
	_, err = codec.Open(ref.ID, data[ref.Off:ref.Off+ref.Len])
	return err
}

// damaged tells that the cloud answered and the pack is no good.
func damaged(err error) bool {
	var api *cloudlink.APIError
	return errors.Is(err, format.ErrBadPiece) || errors.Is(err, format.ErrBadPack) || errors.Is(err, cloudlink.ErrPackChanged) ||
		errors.As(err, &api) && api.Status == http.StatusNotFound
}

// cycle gives the newest start of the nightly backup that is not after now.
func (s *Service) cycle(now time.Time) time.Time {
	at := s.dueOn(now)
	if at.After(now) {
		at = s.dueOn(now.AddDate(0, 0, -1))
	}
	return at
}

func (s *Service) dueOn(day time.Time) time.Time {
	h := fnv.New32a()
	_, _ = h.Write([]byte(s.opts.Cloud.DeviceID())) // a hash gives no error
	hour, minute := s.config().Backup.Clock()
	offset := time.Duration(h.Sum32()) * time.Second % spread
	return time.Date(day.Year(), day.Month(), day.Day(), hour, minute, 0, 0, day.Location()).Add(offset)
}

// next gives the time of the next backup of a set that is on.
func (s *Service) next(ctx context.Context, sets []Set) (time.Time, error) {
	now := s.opts.Now()
	at := s.dueOn(now)
	if !at.After(now) {
		at = s.dueOn(now.AddDate(0, 0, 1))
	}
	tries, err := s.failedTries(ctx, now)
	if err != nil {
		return at, err
	}
	for _, set := range sets {
		if t, ok := s.ready(set, now, tries); ok && t.Before(at) {
			at = t
		}
	}
	return at, nil
}

// ready gives the time from which the backup of a set in this night can
// start. It is false when the night is over for the set.
func (s *Service) ready(set Set, now time.Time, failedTries int) (time.Time, bool) {
	cycle := s.cycle(now)
	switch {
	case !set.On:
		return time.Time{}, false
	case set.lastTry.Before(cycle):
		return cycle, true
	case set.Error == nil || set.Error.Code != CodeFailed || failedTries > maxRetries:
		return time.Time{}, false
	}
	return set.lastTry.Add(retryAfter), true
}

// failedTries counts the backups of this night that failed.
func (s *Service) failedTries(ctx context.Context, now time.Time) (n int, err error) {
	err = s.st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM backup_ops WHERE kind = ? AND state = ? AND started_at >= ?`,
		KindBackup, OpFailed, stampOf(s.cycle(now))).Scan(&n)
	return n, err
}
