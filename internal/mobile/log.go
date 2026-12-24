package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"time"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/streamlog"
)

// Limits of the log of one phone.
const (
	logFileCap    = 512 << 10
	logMaxEntries = 200
	logMaxText    = 2000
)

// logKind is a form and not a list, so a newer app can send a new kind.
var logKind = regexp.MustCompile(`^[a-z_]{1,32}$`)

// LogEntry is one entry of the health log of the app on a phone.
type LogEntry struct {
	At   time.Time `json:"at"`
	Kind string    `json:"kind"`
	Text string    `json:"text"`
}

// AppendLog adds the entries to the log of a phone. One wrong entry writes
// nothing.
func (s *Service) AppendLog(ctx context.Context, clientID string, entries []LogEntry) error {
	if len(entries) > logMaxEntries {
		return fmt.Errorf("%w: at most %d entries", ErrValidation, logMaxEntries)
	}
	for _, e := range entries {
		if !logKind.MatchString(e.Kind) || len(e.Text) > logMaxText {
			return fmt.Errorf("%w: kind must be 1 to 32 lowercase letters or _, and text at most %d bytes", ErrValidation, logMaxText)
		}
	}
	s.logMu.Lock()
	defer s.logMu.Unlock()
	// Under the lock, so that a removed phone gets no new file.
	if _, err := s.Get(ctx, clientID); err != nil {
		return err
	}
	f := streamlog.NewCapped(home.PhoneLogPath(clientID), logFileCap)
	for _, e := range entries {
		if err := f.Append(e.At, e.Kind, e.Text); err != nil {
			return fmt.Errorf("phone log %s: %w", clientID, err)
		}
	}
	return nil
}

// Log returns the last lines of the log of a phone, oldest first.
func (s *Service) Log(ctx context.Context, clientID string, lines int) ([]LogEntry, error) {
	if _, err := s.Get(ctx, clientID); err != nil {
		return nil, err
	}
	s.logMu.Lock()
	defer s.logMu.Unlock()
	var rows []string
	path := home.PhoneLogPath(clientID)
	for _, p := range []string{path, path + ".1"} {
		r := streamlog.New(p).Open()
		older, err := r.Tail(lines - len(rows))
		r.Close()
		if err != nil {
			return nil, fmt.Errorf("phone log %s: %w", clientID, err)
		}
		rows = append(older, rows...)
	}
	out := []LogEntry{}
	for _, raw := range rows {
		var row streamlog.Row
		if json.Unmarshal([]byte(raw), &row) != nil {
			continue // a row that a crash cut
		}
		at, err := time.Parse(time.RFC3339Nano, row.T)
		if err != nil {
			continue
		}
		out = append(out, LogEntry{At: at, Kind: row.Stream, Text: row.Line})
	}
	return out, nil
}

// dropLog removes the log files of a phone that is gone.
func (s *Service) dropLog(clientID string) {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	path := home.PhoneLogPath(clientID)
	for _, p := range []string{path, path + ".1"} {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			s.log.Warn("mobile.log", "client_id", clientID, "err", err)
		}
	}
}
