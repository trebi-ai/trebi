// Package storetest opens test stores from a migrated template. A migration
// run costs about 40 ms, and a file copy costs about 4 ms.
package storetest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/trebi-ai/trebi/internal/hometest"
	"github.com/trebi-ai/trebi/internal/store"
)

// OpenPath is store.OpenPath. When path is new and the test binary is
// isolated, it starts from a copy of a migrated store.
func OpenPath(path string) (*store.Store, error) {
	return openPath(hometest.Dir(), path)
}

func openPath(dir, path string) (*store.Store, error) {
	if dir == "" {
		return store.OpenPath(path)
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		if err := tmpl.copyTo(dir, path); err != nil {
			return nil, fmt.Errorf("storetest template: %w", err)
		}
	}
	return store.OpenPath(path)
}

// template is the migrated store that child test binaries of one run share.
type template struct {
	once sync.Once
	path string
	err  error
}

//nolint:gochecknoglobals // one migrated template per test binary
var tmpl template

// build writes the template file once. It is checkpointed and closed, so the
// main file holds every page. The rename is atomic: a child binary never
// sees a half-written file.
func (t *template) build(dir string) error {
	t.once.Do(func() { t.path, t.err = buildTemplate(dir) })
	return t.err
}

func buildTemplate(dir string) (string, error) {
	final := filepath.Join(dir, fmt.Sprintf("store-v%d.db", store.SchemaVersion))
	if _, err := os.Stat(final); err == nil {
		return final, nil
	}
	tmp, err := os.MkdirTemp(dir, "store-build-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp) // a leftover temp dir is harmless
	built := filepath.Join(tmp, "t.db")
	st, err := store.OpenPath(built)
	if err != nil {
		return "", err
	}
	if _, err := st.DB().Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		_ = st.Close()
		return "", err
	}
	if err := st.Close(); err != nil {
		return "", err
	}
	if _, err := os.Stat(built + "-wal"); err == nil {
		return "", errors.New("template has a -wal file after close")
	}
	if err := os.Rename(built, final); err != nil {
		return "", err
	}
	return final, nil
}

// copyTo writes the template to dst with mode 0o600.
func (t *template) copyTo(dir, dst string) error {
	if err := t.build(dir); err != nil {
		return err
	}
	data, err := os.ReadFile(t.path)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o600)
}
