package connectors

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/trebi-ai/trebi/internal/home"
)

// Adopted tells what Adopt did. Taken are the connections that stay out,
// because another connection has their slug.
type Adopted struct {
	Added []Connection
	Taken []Connection
}

// Adopt takes the connections of a backup. dir has one folder for each of
// them. A connection that is here stays as it is. A folder that does not load
// is in the error, and the others go in.
func (s *Service) Adopt(ctx context.Context, dir string) (Adopted, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var out Adopted
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out, err
	}
	var errs []error
	for _, e := range entries {
		if !IsConnectionID(e.Name()) {
			continue
		}
		if err := s.adoptOne(Folder{dir: filepath.Join(dir, e.Name())}, &out); err != nil {
			errs = append(errs, fmt.Errorf("connection %s: %w", e.Name(), err))
		}
	}
	if len(out.Added) == 0 {
		return out, errors.Join(errs...)
	}
	s.EnsurePackages(ctx)
	for _, c := range out.Added {
		r, err := s.Resolve(c.ID, "")
		if err != nil {
			s.log.WarnContext(ctx, "connector.restored", "connector", c.ID, "error", err) // its row shows the fault
			continue
		}
		s.emitWrite(ctx, "connector.created", r)
		s.syncSkill(ctx, r)
	}
	s.reconcile(ctx)
	return out, errors.Join(errs...)
}

func (s *Service) adoptOne(from Folder, out *Adopted) error {
	place := NewFolder(filepath.Base(from.dir))
	if _, err := os.Stat(filepath.Join(place.dir, recordFile)); err == nil {
		return nil
	}
	c, err := from.Load()
	if err != nil {
		return err
	}
	if !s.slugFree(c.Slug, c.ID) {
		out.Taken = append(out.Taken, c)
		return nil
	}
	c.RestoredAt = time.Now().UTC().Truncate(time.Second)
	if err := from.Save(c); err != nil {
		return err
	}
	if err := os.MkdirAll(home.ConnectionsDir(), 0o700); err != nil {
		return err
	}
	if err := os.Rename(from.dir, place.dir); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conns[c.ID] = c
	s.slugs[c.Slug] = c.ID
	delete(s.loadErr, c.ID)
	out.Added = append(out.Added, c)
	return nil
}

// beforeRestore reports an event from before the restore of its connection.
// An event with no time that Trebi can read counts as new.
func (s *Service) beforeRestore(id, at string) bool {
	t, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return t.Before(s.conns[id].RestoredAt)
}
