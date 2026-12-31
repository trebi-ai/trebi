package moves

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/trebi-ai/trebi/internal/harness"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/store"
)

// machineSettings are the sections of the settings that a new machine can
// take. All other sections are of one machine, and so is the address in ui.
var machineSettings = []string{ //nolint:gochecknoglobals // read-only list
	"defaults", "notify", "assistant", "email", "connectors", "requests", "inbox", "decisions", "artifacts", "user",
}

// PackMachine writes the set of this machine: its connections, its global
// skills, its settings, and its secrets. What another machine cannot use
// stays out.
func PackMachine(ctx context.Context, st *store.Store, w io.Writer, o PackOptions) (Manifest, error) {
	p := packer{home: home.Base(), secrets: secrets.HomeDir(), live: true, spool: o.Spool, note: o.Entry}
	m := Manifest{
		Version: Version, MoveID: o.SnapshotID, Kind: KindMachine, Schema: store.SchemaVersion, Home: p.home,
		Tables: []TableCount{}, Skipped: []Skipped{}, Files: []string{}, CreatedAt: time.Now().UTC(),
	}
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM mobile_clients`).Scan(&m.Phones); err != nil {
		return m, err
	}
	endSpool, err := p.openSpool()
	if err != nil {
		return m, err
	}
	defer endSpool()
	files, err := p.connections()
	if err != nil {
		return m, err
	}
	skillFiles, err := regularFiles(home.SkillsDir(), "skills")
	if err != nil {
		return m, err
	}
	settings, err := settingsFile()
	if err != nil {
		return m, err
	}
	vals, err := p.machineSecrets()
	if err != nil {
		return m, err
	}
	m.Secrets = slices.Sorted(maps.Keys(vals))

	a := p.archive(w)
	if err := a.json("manifest.json", m); err != nil {
		return m, err
	}
	if err := a.entries(ctx, append(files, skillFiles...)); err != nil {
		return m, err
	}
	if err := a.bytes("settings.yaml", settings); err != nil {
		return m, err
	}
	if err := a.json("secrets.json", vals); err != nil {
		return m, err
	}
	return m, a.tw.Close()
}

// connections lists the record, the secrets and the state of each
// connection. The cursor stays out, so a restored connection starts from now.
func (p packer) connections() ([]entry, error) {
	dirs, err := os.ReadDir(home.ConnectionsDir())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var out []entry
	for _, d := range dirs {
		dir, prefix := home.ConnectionDir(d.Name()), "connectors/"+d.Name()
		record := filepath.Join(dir, "connection.yaml")
		info, err := os.Stat(record)
		if errors.Is(err, fs.ErrNotExist) {
			continue // a connection that was removed, or never saved
		}
		if err != nil {
			return nil, err
		}
		var conn struct {
			Type string `yaml:"type"`
		}
		if b, err := os.ReadFile(record); err != nil {
			return nil, err
		} else if err := yaml.Unmarshal(b, &conn); err != nil {
			conn.Type = "" // a broken record goes as it is
		}
		out = append(out, entry{name: prefix + "/connection.yaml", path: record, info: info})
		owned, err := regularFiles(filepath.Join(dir, "secrets"), prefix+"/secrets")
		if err != nil {
			return nil, err
		}
		out = append(out, owned...)
		if oneMachine(conn.Type) {
			continue
		}
		state, err := regularFiles(filepath.Join(dir, "state"), prefix+"/state")
		if err != nil {
			return nil, err
		}
		if state, err = stateFiles(state); err != nil {
			return nil, err
		}
		out = append(out, state...)
	}
	return out, nil
}

// machineSecrets reads the secrets of the user and the reserved logins of
// the connections. A secret that a part of Trebi owns is of this machine.
func (p packer) machineSecrets() (map[string]string, error) {
	files, err := os.ReadDir(string(p.secrets))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	out := map[string]string{}
	for _, f := range files {
		name := f.Name()
		if !f.Type().IsRegular() || !machineSecret(name) {
			continue
		}
		v, err := p.secrets.Get(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out[name] = string(v)
	}
	return out, nil
}

// machineSecret reports a secret that another machine can use.
func machineSecret(name string) bool {
	_, owned := secrets.OwnerOf(name, func(string) string { return "" })
	tool, isEnv := strings.CutSuffix(name, ".env")
	return !owned && (!isEnv || !slices.Contains(harness.Names(), tool)) && secrets.CheckName(name) == nil && !strings.EqualFold(name, secrets.BackupKeyName)
}

// oneMachine reports a connector whose login is of one machine: two
// machines with the same state end the login of each other.
func oneMachine(typ string) bool { return typ == "whatsapp" }

// stateFiles marks the databases of a connection for a copy, because its
// program runs. Lock files and the side files of the databases stay out.
func stateFiles(in []entry) ([]entry, error) {
	out := make([]entry, 0, len(in))
	db := map[string]bool{}
	for _, e := range in {
		isDB, err := sqliteFile(e.path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		e.database, db[e.name] = isDB, isDB
		out = append(out, e)
	}
	return slices.DeleteFunc(out, func(e entry) bool {
		for _, side := range []string{"-wal", "-shm", "-journal"} {
			if base, ok := strings.CutSuffix(e.name, side); ok && db[base] {
				return true
			}
		}
		return strings.HasSuffix(strings.ToLower(e.name), ".lock")
	}), nil
}

// settingsFile gives the sections of the settings that move to another machine.
func settingsFile() ([]byte, error) {
	b, err := os.ReadFile(home.ConfigPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	all := map[string]any{}
	if err := yaml.Unmarshal(b, &all); err != nil {
		return nil, err
	}
	maps.DeleteFunc(all, func(k string, _ any) bool { return !slices.Contains(machineSettings, k) })
	if as, ok := all["assistant"].(map[string]any); ok {
		delete(as, "api_key") // an old file can hold it
		delete(as, "api_key_present")
	}
	return yaml.Marshal(all)
}
