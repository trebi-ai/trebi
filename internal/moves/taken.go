package moves

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/runs"
)

const (
	takenLimit = 5 * time.Second
	gateLimit  = 3 * time.Second
	takenFresh = 10 * time.Minute
)

// started is the start of this process. A Move that is open since before it
// was cut, and does not go on.
var started = time.Now() //nolint:gochecknoglobals // the time of the process

var errNotTaken = errors.New("the workspace stays on this machine")

// Runs stops a run. *runs.Service satisfies it.
type Runs interface {
	Kill(ctx context.Context, runID string) error
}

// Chats ends the session of a chat. *assistant.Manager satisfies it.
type Chats interface {
	Close(ctx context.Context, convID string) error
}

// taken is what this machine knows of the workspaces that others took.
type taken struct {
	ask, stop sync.Mutex // one read of the cloud, and one archive, at a time

	mu    sync.Mutex
	held  map[string]cloudlink.TakenWorkspace // the workspaces that must stop here
	good  time.Time                           // the last answer
	tried time.Time                           // the last try of Gate
}

// CheckTaken archives each workspace that another machine of the account took
// from this one. With no answer of the cloud, the work here goes on.
func (s *Service) CheckTaken(ctx context.Context) error {
	s.taken.ask.Lock()
	list, err := s.readTaken(ctx, takenLimit)
	s.taken.ask.Unlock()
	if err != nil {
		return err
	}
	return s.giveUpAll(ctx, list)
}

// Gate refuses work in a workspace that another machine took. After a long
// time with no answer of the cloud, such as a sleep, it asks first.
func (s *Service) Gate(ctx context.Context, wsID string) error {
	list, err := s.askWhenOld(ctx)
	if err != nil {
		s.log.WarnContext(ctx, "workspace.taken", "step", "gate", "err", err)
	}
	if len(list) > 0 {
		// Not in the call: the archive stops runs, and the caller can be the start of one.
		s.wg.Add(1)
		go func() { // stops on Close (s.ctx)
			defer s.wg.Done()
			if err := s.giveUpAll(s.ctx, list); err != nil {
				s.log.Warn("workspace.taken", "err", err)
			}
		}()
	}
	s.taken.mu.Lock()
	t, ok := s.taken.held[wsID]
	s.taken.mu.Unlock()
	if !ok {
		return nil
	}
	if _, back, err := s.copyHere(ctx, s.st.DB(), t); err != nil || back {
		return err
	}
	return fmt.Errorf("%w: moved to %s", runs.ErrWorkspaceArchived, t.DeviceName)
}

func (s *Service) askWhenOld(ctx context.Context) ([]cloudlink.TakenWorkspace, error) {
	if !s.old() {
		return nil, nil
	}
	s.taken.ask.Lock()
	defer s.taken.ask.Unlock()
	if !s.old() {
		return nil, nil // the start of another run asked
	}
	s.taken.mu.Lock()
	s.taken.tried = s.now()
	s.taken.mu.Unlock()
	list, err := s.opts.Machines.List(ctx)
	if err != nil || len(list) < 2 {
		return nil, err
	}
	return s.readTaken(ctx, gateLimit)
}

func (s *Service) old() bool {
	now := s.now()
	s.taken.mu.Lock()
	defer s.taken.mu.Unlock()
	return now.Sub(s.taken.good) >= takenFresh && now.Sub(s.taken.tried) >= takenFresh
}

// now is the time of the clock on the wall: the other one stops in a sleep.
func (s *Service) now() time.Time { return s.opts.Now().Round(0) }

// readTaken asks the cloud, and holds each workspace that must stop here. The
// caller has the ask lock.
func (s *Service) readTaken(ctx context.Context, limit time.Duration) ([]cloudlink.TakenWorkspace, error) {
	askCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	list, err := s.opts.Cloud.TakenWorkspaces(askCtx)
	if err != nil && !errors.Is(err, cloudlink.ErrNotLinked) {
		return nil, fmt.Errorf("ask who has the workspaces: %w", err)
	}
	var mine []cloudlink.TakenWorkspace
	held := map[string]cloudlink.TakenWorkspace{}
	for _, t := range list {
		is, err := s.isTaken(ctx, s.st.DB(), t)
		if err != nil {
			return nil, err
		}
		if is {
			mine = append(mine, t)
			held[t.WorkspaceID] = t
		}
	}
	s.taken.mu.Lock()
	defer s.taken.mu.Unlock()
	s.taken.held, s.taken.good = held, s.now()
	return mine, nil
}

type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// isTaken tells if a workspace works here and must stop.
func (s *Service) isTaken(ctx context.Context, q rowQuerier, t cloudlink.TakenWorkspace) (bool, error) {
	live, back, err := s.copyHere(ctx, q, t)
	if err != nil || !live || back {
		return false, err
	}
	busy, err := unfinished(ctx, q, t.WorkspaceID)
	return !busy, err
}

// copyHere tells if a workspace is live here, and if it came back after the
// other machine took it. Then this copy is the newer one: a Move and a restore
// put it here first, and the cloud hears of it later.
func (s *Service) copyHere(ctx context.Context, q rowQuerier, t cloudlink.TakenWorkspace) (live, back bool, err error) {
	var arrived string
	err = q.QueryRowContext(ctx, `SELECT arrived_at FROM workspaces WHERE id = ? AND archived_at IS NULL`, t.WorkspaceID).Scan(&arrived)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	at, err := time.Parse(time.RFC3339, arrived)
	return true, err == nil && !at.Before(t.TakenAt.Truncate(time.Second)), nil
}

// unfinished reports a workspace with a restore or a Move in progress.
func unfinished(ctx context.Context, q rowQuerier, wsID string) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM backup_restores WHERE workspace_id = ?1 AND ended_at = '')
		+ (SELECT COUNT(*) FROM workspace_moves WHERE workspace_id = ?1 AND phase NOT IN (?2, ?3) AND updated_at >= ?4)`,
		wsID, PhaseDone, PhaseFailed, started.UTC().Format(time.RFC3339)).Scan(&n)
	return n > 0, err
}

func (s *Service) giveUpAll(ctx context.Context, list []cloudlink.TakenWorkspace) error {
	s.taken.stop.Lock()
	defer s.taken.stop.Unlock()
	var errs []error
	for _, t := range list {
		if err := s.giveUp(ctx, t); err != nil && !errors.Is(err, errNotTaken) {
			errs = append(errs, fmt.Errorf("archive the workspace %s: %w", t.WorkspaceID, err))
		}
	}
	return errors.Join(errs...)
}

// giveUp stops the work of a workspace and archives the copy here. The run
// gate holds it already. Only a fault of the archive is an error: the other
// machine runs the workspace now.
func (s *Service) giveUp(ctx context.Context, t cloudlink.TakenWorkspace) error {
	log := s.log.With("workspace_id", t.WorkspaceID, "device_id", t.DeviceID)
	warn := func(step string, err error) {
		if err != nil {
			log.WarnContext(ctx, "workspace.taken", "step", step, "err", err)
		}
	}
	if is, err := s.isTaken(ctx, s.st.DB(), t); err != nil || !is {
		return cmp.Or(err, errNotTaken)
	}
	warn("runs", s.stopWork(ctx, t.WorkspaceID))
	endHold, err := s.hold(ctx, t.WorkspaceID)
	if err != nil {
		warn("apps", err)
		endHold = func() {}
	}
	owner, err := s.owner(ctx, t.DeviceID)
	warn("machine", err)
	err = s.archive(ctx, t.WorkspaceID, owner, "tk_"+randHex(8), func(tx *sql.Tx) error { return s.cancelWork(ctx, tx, t) })
	if err != nil {
		endHold()
		return err
	}
	log.InfoContext(ctx, "workspace.taken", "machine", t.DeviceName)
	warn("retire", s.retire(ctx, t.WorkspaceID, endHold))
	warn("hooks", s.moveCloud(ctx, t.WorkspaceID, t.DeviceID)) // the webhooks that are newer than the backup
	if w, err := s.ws.Get(ctx, t.WorkspaceID); err != nil {
		warn("tell", err)
	} else {
		s.opts.Tell(ctx, w.ID, w.Name, t.DeviceName)
	}
	return nil
}

// stopWork ends the runs and the chats of a workspace.
func (s *Service) stopWork(ctx context.Context, wsID string) error {
	list, err := strs(ctx, s.st.DB(), `SELECT id FROM runs WHERE workspace_id = ? AND status = ?`, wsID, string(runs.StatusRunning))
	for _, id := range list {
		err = errors.Join(err, s.opts.Runs.Kill(ctx, id))
	}
	chats, chatErr := strs(ctx, s.st.DB(), `SELECT conversation_id FROM assistant_sessions WHERE workspace_id = ? AND status <> 'closed'`, wsID)
	for _, id := range chats {
		chatErr = errors.Join(chatErr, s.opts.Chats.Close(ctx, id))
	}
	return errors.Join(err, chatErr)
}

// owner gives the id of the row of a machine. A machine that is new in the
// account has no row yet.
func (s *Service) owner(ctx context.Context, deviceID string) (string, error) {
	find := func() (string, error) {
		list, err := s.opts.Machines.List(ctx)
		for _, m := range list {
			if m.DeviceID != nil && *m.DeviceID == deviceID {
				return m.ID, err
			}
		}
		return "", err
	}
	id, err := find()
	if id != "" || err != nil {
		return cmp.Or(id, deviceID), err
	}
	syncCtx, cancel := context.WithTimeout(ctx, takenLimit)
	defer cancel()
	if err := s.opts.Machines.SyncRoster(syncCtx); err != nil {
		return deviceID, err
	}
	id, err = find()
	return cmp.Or(id, deviceID), err
}

// cancelWork ends what waits in a workspace that another machine has, so this
// machine sends nothing for it.
func (s *Service) cancelWork(ctx context.Context, tx *sql.Tx, t cloudlink.TakenWorkspace) error {
	if is, err := s.isTaken(ctx, tx, t); err != nil || !is {
		return cmp.Or(err, errNotTaken)
	}
	args := []any{
		sql.Named("ws", t.WorkspaceID), sql.Named("now", time.Now().UTC().Format(time.RFC3339)), sql.Named("note", "the workspace runs on "+t.DeviceName),
	}
	for _, q := range []string{
		restoreQueue + takenOnly, restoreOutbox + takenOnly, restoreInboxPeople + takenOnly,
		`UPDATE app_reminders SET state = '` + apps.ReminderMissed + `', updated_at = @now WHERE state = '` + apps.ReminderPending + `'
			AND artifact_id IN (SELECT id FROM artifacts WHERE workspace_id = @ws)`,
		`UPDATE inbox_items SET escalates_at = NULL WHERE escalates_at IS NOT NULL` + takenOnly,
	} {
		if _, err := tx.ExecContext(ctx, q, args...); err != nil {
			return err
		}
	}
	return nil
}

const takenOnly = ` AND workspace_id = @ws`
