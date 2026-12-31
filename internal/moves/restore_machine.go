package moves

import (
	"archive/tar"
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/store"
)

// Connections takes the connections of another machine. *connectors.Service satisfies it.
type Connections interface {
	Adopt(ctx context.Context, dir string) (connectors.Adopted, error)
}

// MachineSet is the set of another machine, in a work folder of this one.
type MachineSet struct {
	Phones int // the phones that pair with the other machine

	u        unpacker
	secrets  map[string]string
	settings map[string]any
}

// StageMachine reads the archive of a machine. Nothing changes on this machine
// until Apply. An error removes what it wrote.
func StageMachine(ctx context.Context, r io.Reader) (m *MachineSet, err error) {
	if err := os.MkdirAll(home.TmpDir(), 0o700); err != nil {
		return nil, err
	}
	spool, err := os.MkdirTemp(home.TmpDir(), home.SpoolPrefix+"*")
	if err != nil {
		return nil, err
	}
	m = &MachineSet{u: unpacker{home: home.Base(), secrets: secrets.HomeDir(), spool: spool}}
	defer func() {
		if err != nil {
			err = errors.Join(err, m.Close())
		}
	}()
	tr := tar.NewReader(bufio.NewReaderSize(r, 1<<16))
	man, err := readManifest(tr)
	if err != nil {
		return nil, err
	}
	if man.Kind != KindMachine {
		return nil, fmt.Errorf("%w: it holds no machine", ErrVersion)
	}
	m.Phones = man.Phones
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return m, nil
		}
		if err == nil {
			err = ctx.Err()
		}
		if err != nil {
			return nil, err
		}
		if err := m.entry(tr, h); err != nil {
			return nil, err
		}
	}
}

// Close removes the work folder.
func (m *MachineSet) Close() error { return os.RemoveAll(m.u.spool) }

// Apply adds what is not on this machine: secrets and skills by name, settings
// by key, and connections by id. What is here stays as it is. A fault in one
// part does not stop the others, and a second restore adds what is missing.
func (m *MachineSet) Apply(ctx context.Context, st *store.Store, conns Connections) (connectors.Adopted, error) {
	errs := []error{m.addSecrets(), m.addSkills(), m.addSettings(ctx, st)}
	// The connections start at once, so what they need comes first.
	var out connectors.Adopted
	if _, err := os.Stat(m.connections()); err == nil {
		out, err = conns.Adopt(ctx, m.connections())
		errs = append(errs, err)
	} else if !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	return out, errors.Join(errs...)
}

func (m *MachineSet) entry(r io.Reader, h *tar.Header) error {
	if name := strings.TrimSuffix(h.Name, "/"); path.Clean(name) != name {
		return fmt.Errorf("%w: path %q", ErrVersion, h.Name)
	}
	rel, isConnection := strings.CutPrefix(h.Name, "connectors/")
	var err error
	switch {
	case h.Typeflag == tar.TypeSymlink:
		return fmt.Errorf("%w: link %q", ErrVersion, h.Name)
	case isConnection:
		if id, _, ok := strings.Cut(rel, "/"); !ok || !connectors.IsConnectionID(id) {
			return nil
		}
		return m.u.writeFile(r, h, m.connections(), rel)
	case strings.HasPrefix(h.Name, "skills/"):
		return m.u.writeSkill(r, h)
	case h.Name == "secrets.json":
		err = json.NewDecoder(r).Decode(&m.secrets)
	case h.Name == "settings.yaml":
		if err = yaml.NewDecoder(r).Decode(&m.settings); errors.Is(err, io.EOF) {
			err = nil
		}
	}
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrVersion, h.Name, err)
	}
	return nil
}

func (m *MachineSet) connections() string { return filepath.Join(m.u.spool, "connectors") }

func (m *MachineSet) addSecrets() error {
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(m.secrets)) {
		if machineSecret(name) && !m.u.secrets.Has(name) {
			errs = append(errs, m.u.secrets.Set(name, m.secrets[name]))
		}
	}
	return errors.Join(errs...)
}

func (m *MachineSet) addSkills() error {
	if len(m.u.skillsAdded) == 0 {
		return nil
	}
	if err := os.MkdirAll(home.SkillsDir(), 0o755); err != nil {
		return err
	}
	var errs []error
	for _, name := range m.u.skillsAdded {
		errs = append(errs, os.Rename(filepath.Join(m.u.spool, "home", "skills", name), filepath.Join(home.SkillsDir(), name)))
	}
	return errors.Join(errs...)
}

func (m *MachineSet) addSettings(ctx context.Context, st *store.Store) error {
	maps.DeleteFunc(m.settings, func(k string, _ any) bool { return !slices.Contains(machineSettings, k) })
	changed, err := config.AddMissing(m.settings)
	if !changed {
		return err
	}
	_, berr := st.Append(ctx, store.BusEvent{Topic: "config.updated", Action: "updated"})
	return errors.Join(err, berr)
}
