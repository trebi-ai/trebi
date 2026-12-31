package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"time"

	"github.com/trebi-ai/trebi/internal/backup/format"
	"github.com/trebi-ai/trebi/internal/store"
)

// flagKeySaved holds the time when the user saved the recovery key.
const flagKeySaved = "backup.key_saved_at"

// MakeKey makes the recovery key of this machine when it has none.
func (s *Service) MakeKey(ctx context.Context) error {
	if s.key.HasBackupKey() {
		return nil
	}
	k, err := format.NewKey()
	if err != nil {
		return err
	}
	return s.putKey(ctx, k, false)
}

// RevealKey gives the text of the recovery key, for a person.
func (s *Service) RevealKey() (string, error) {
	k, err := s.readKey()
	if err != nil {
		return "", err
	}
	return k.Reveal(), nil
}

// KeySaved records that the user saved the recovery key.
func (s *Service) KeySaved(ctx context.Context) error {
	if !s.key.HasBackupKey() {
		return ErrKeyMissing
	}
	if err := s.st.SetFlag(flagKeySaved, s.stamp()); err != nil {
		return err
	}
	s.changed(ctx, "")
	return nil
}

// EnterKey stores a key that the user has. It must be the key of the
// backups of the account. With no backup there, it cannot replace another key.
func (s *Service) EnterKey(ctx context.Context, text string) error {
	k, err := format.ParseKey(text)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	check := ""
	if s.opts.Cloud.DeviceID() != "" {
		account, err := s.opts.Cloud.BackupSets(ctx)
		if err != nil {
			return err
		}
		s.keepAccount(account)
		check = account.KeyCheck
	}
	old, err := s.readKey()
	switch {
	case check != "" && check != k.Check():
		return ErrKeyMismatch
	case check == "" && err == nil && old != k:
		return ErrKeyMismatch
	case err != nil && !errors.Is(err, ErrKeyMissing):
		return err
	}
	return s.putKey(ctx, k, true)
}

// FetchKey gets the key from another machine of the account over the peer link.
func (s *Service) FetchKey(ctx context.Context, machineID string) error {
	rt, err := s.opts.Dial(ctx, machineID)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://peer/v1/backups/key/peer", bytes.NewReader([]byte("{}")))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := rt.RoundTrip(req)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPeer, err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: %s", ErrPeer, res.Status)
	}
	var out struct {
		Key string `json:"key"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&out); err != nil {
		return ErrPeer // the text of err can hold a part of the key
	}
	return s.EnterKey(ctx, out.Key)
}

func (s *Service) putKey(ctx context.Context, k format.Key, saved bool) error {
	return s.exclusive(func() error {
		if err := s.key.SetBackupKey(k.Reveal()); err != nil {
			return err
		}
		if !saved {
			if err := s.st.DeleteFlag(flagKeySaved); err != nil {
				return err
			}
			s.changed(ctx, "")
			return nil
		}
		return s.KeySaved(ctx)
	})
}

func (s *Service) readKey() (format.Key, error) {
	text, err := s.key.BackupKey()
	if errors.Is(err, fs.ErrNotExist) {
		return format.Key{}, ErrKeyMissing
	}
	if err != nil {
		return format.Key{}, err
	}
	return format.ParseKey(string(text))
}

// keyReady refuses a backup before the user saved the key: a lost key makes
// each backup useless.
func (s *Service) keyReady() error {
	at, err := s.keySavedAt()
	if err != nil {
		return err
	}
	if at == nil || !s.key.HasBackupKey() {
		return ErrKeyNotSaved
	}
	return nil
}

func (s *Service) keySavedAt() (*time.Time, error) {
	v, ok, err := s.st.GetFlag(flagKeySaved)
	if err != nil || !ok {
		return nil, err
	}
	at := store.ParseTS(v)
	return &at, nil
}
