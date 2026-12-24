package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestRegistryUnique(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for _, e := range AllEvents() {
		if seen[e.Name] {
			t.Errorf("duplicate event name: %s", e.Name)
		}
		seen[e.Name] = true
		if !e.Log {
			t.Errorf("%s: Log must be true for registry entries", e.Name)
		}
		parts := strings.Split(e.Name, ".")
		if len(parts) < 2 || len(parts) > 4 {
			t.Errorf("%s: want 2–4 dotted segments, got %d", e.Name, len(parts))
		}
		for _, p := range parts {
			if p != strings.ToLower(p) || p == "" {
				t.Errorf("%s: segment %q invalid", e.Name, p)
			}
		}
	}
}

func TestWithBusTxWakes(t *testing.T) {
	t.Parallel()
	s, err := OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	ch := s.BusWake()
	if err := s.WithBusTx(ctx, func(*sql.Tx) error { return errors.New("boom") }); err == nil {
		t.Fatal("want error")
	}
	select {
	case <-ch:
		t.Fatal("woke after a failed tx")
	default:
	}
	if err := s.WithBusTx(ctx, func(*sql.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ch:
	default:
		t.Fatal("no wake after commit")
	}
}
