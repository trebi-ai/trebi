package backup_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/backup"
	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/pauses"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// files writes small files in the Trebi home.
func (f *fixture) files(files map[string]string) {
	f.t.Helper()
	for name, text := range files {
		path := filepath.Join(f.home, name)
		f.must(os.MkdirAll(filepath.Dir(path), 0o700))
		f.must(os.WriteFile(path, []byte(text), 0o600))
	}
}

func (f *fixture) text(name string) string {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.home, name))
	f.must(err)
	return string(b)
}

func (f *fixture) secrets(vals map[string]string) {
	f.t.Helper()
	for name, v := range vals {
		f.must(secrets.HomeDir().Set(name, v))
	}
}

// nextMachine makes a second machine of the account with the recovery key of f.
func (f *fixture) nextMachine() *fixture {
	f.t.Helper()
	key, err := f.svc.RevealKey()
	f.must(err)
	b := newMachine(f.t, f.cloud, "Studio")
	b.must(b.svc.EnterKey(context.Background(), key))
	return b
}

func (f *fixture) needs() map[string]backup.Need {
	f.t.Helper()
	n, err := f.svc.Needs(context.Background())
	f.must(err)
	out := map[string]backup.Need{}
	for _, need := range n.Needs {
		out[need.Kind+" "+need.Name] = need
	}
	return out
}

func TestRestoreMachineAddsMissing(t *testing.T) {
	a := newFixture(t)
	a.files(map[string]string{
		"connectors/con_000000000000000000000000a1/connection.yaml": connection("con_000000000000000000000000a1", "one", "A one"),
		"connectors/con_000000000000000000000000a2/connection.yaml": connection("con_000000000000000000000000a2", "two", "A two"),
		"connectors/con_000000000000000000000000a3/connection.yaml": connection("con_000000000000000000000000a3", "three", "A three"),
		"connectors/con_000000000000000000000000a3/state/x.json":    "{}",
		"skills/one/SKILL.md": "skill of A",
		"skills/two/SKILL.md": "skill of A",
		"config.yaml":         "notify:\n  usage_warn_at: 70\n  waiting_after: 9m\n",
	})
	a.secrets(map[string]string{"ONE": "a", "TWO": "a"})
	a.exec(`INSERT INTO mobile_clients (id, cloud_client_id, name, platform, public_key, scope, created_at) VALUES ('m1', 'c1', 'Phone', 'ios', x'01', 'admin', 't')`)
	a.done(a.run(machineSet))

	b := a.nextMachine()
	b.files(map[string]string{
		"connectors/con_000000000000000000000000a1/connection.yaml": connection("con_000000000000000000000000a1", "one", "B one"),
		"connectors/con_000000000000000000000000b2/connection.yaml": connection("con_000000000000000000000000b2", "two", "B two"),
		"skills/one/SKILL.md": "skill of B",
		"config.yaml":         "notify:\n  waiting_after: 2m\n",
	})
	b.secrets(map[string]string{"ONE": "b"})
	conns := connectors.New(b.st, workspaces.New(b.st), nil)
	b.must(conns.Load())
	b.opts.Connections = conns
	b.start()
	b.done(b.restore(backup.RestoreRequest{Items: []backup.RestoreItem{{Set: machineSet}}}))

	for name, want := range map[string]string{
		"skills/one/SKILL.md": "skill of B", "skills/two/SKILL.md": "skill of A",
		"connectors/con_000000000000000000000000a1/connection.yaml": connection("con_000000000000000000000000a1", "one", "B one"),
		"connectors/con_000000000000000000000000b2/connection.yaml": connection("con_000000000000000000000000b2", "two", "B two"),
		"connectors/con_000000000000000000000000a3/state/x.json":    "{}",
	} {
		if got := b.text(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if _, err := os.Stat(home.ConnectionDir("con_000000000000000000000000a2")); err == nil {
		t.Error("a second connection has the slug two")
	}
	for name, want := range map[string]string{"ONE": "b", "TWO": "a"} {
		if got, err := secrets.HomeDir().Get(name); err != nil || string(got) != want {
			t.Errorf("secret %s is not the one of %s (err %v)", name, want, err)
		}
	}
	cfg, err := config.Load()
	b.must(err)
	if cfg.Notify.WaitingAfter != "2m" || cfg.Notify.UsageWarnAt != 70 {
		t.Errorf("notify = %+v", cfg.Notify)
	}
	needs := b.needs()
	if n := needs["phone phone"]; n.Count != 1 || n.Done {
		t.Errorf("phone = %+v", n)
	}
	if needs["connection_login two"].Detail == "" || needs["connection_login three"].Title == "" {
		t.Errorf("needs = %+v", needs)
	}
	b.free()
}

// TestRestoreOnNewMachine: the machine set comes first, then each workspace,
// the smallest first. One that fails does not stop the next. The workspaces
// wait for the start of the user.
func TestRestoreOnNewMachine(t *testing.T) {
	a, dir := newRestoreFixture(t)
	want := a.state(dir)
	a.workspace("ws_2", map[string]int{"b.txt": 10})
	a.files(map[string]string{"skills/one/SKILL.md": "skill of A"})
	a.exec(`INSERT INTO cloud_hooks (id, workspace_id, label, url, created_at) VALUES ('h1', 'ws_1', 'a', 'u', '2026-12-01T10:00:00Z'), ('h2', 'ws_1', 'b', 'u', '2026-12-01T10:00:00Z')`)
	a.done(a.run(""))

	b := a.nextMachine()
	b.root = t.TempDir()
	b.opts.FailRestore = nil
	b.write(filepath.Join(b.root, "work-ws_2", "mine.txt"), 5) // a folder with this name is there
	b.start()
	op := b.restore(backup.RestoreRequest{Items: []backup.RestoreItem{{Set: "ws_1"}, {Set: "ws_2"}, {Set: machineSet}}, TakeOver: true})
	b.done(op)
	order := []string{}
	for _, it := range op.Items {
		order = append(order, it.Set)
	}
	if !slices.Equal(order, []string{machineSet, "ws_2", "ws_1"}) {
		t.Errorf("order = %v", order)
	}
	var path string
	b.must(b.st.DB().QueryRow(`SELECT path FROM workspaces WHERE id = 'ws_1'`).Scan(&path))
	b.same(b.state(path), want)
	if b.text("skills/one/SKILL.md") != "skill of A" {
		t.Error("the skill did not come")
	}
	b.free(pauses.SourceRestore, pauses.SourceRestore)
	if n := b.needs()["hooks Work ws_1"]; n.Count != 2 || n.Done {
		t.Errorf("hooks = %+v", n)
	}

	past, future := b.clock().Add(-time.Hour).UTC().Format(time.RFC3339), b.clock().Add(48*time.Hour).UTC().Format(time.RFC3339)
	b.exec(`INSERT INTO follow_ups (id, workspace_id, agent_id, text, due_at, timezone, source_kind, created_at, updated_at) VALUES
		('f1', 'ws_1', 'ag', 'x', '` + past + `', 'UTC', 'cli', 't', 't'), ('f2', 'ws_1', 'ag', 'x', '` + future + `', 'UTC', 'cli', 't', 't')`)
	b.exec(`INSERT INTO schedules (workspace_id, job_id, idx, spec, next_due_at, updated_at) VALUES ('ws_1', 'jb', 0, '0 8 * * *', '` + past + `', 't')`)
	started, err := b.svc.StartWorkspaces(context.Background())
	b.must(err)
	slices.Sort(started)
	if !slices.Equal(started, []string{"ws_1", "ws_2"}) {
		t.Errorf("started = %v", started)
	}
	var states, next string
	b.must(b.st.DB().QueryRow(`SELECT group_concat(id || ' ' || state, ', ') FROM (SELECT * FROM follow_ups ORDER BY id)`).Scan(&states))
	b.must(b.st.DB().QueryRow(`SELECT next_due_at FROM schedules`).Scan(&next))
	if states != "f1 skipped, f2 waiting" || next <= b.clock().UTC().Format(time.RFC3339) {
		t.Errorf("follow-ups %q, next run %s", states, next)
	}
	b.free()
}

func TestRestoreFromFile(t *testing.T) {
	a, dir := newRestoreFixture(t)
	want := a.state(dir)
	op, err := a.svc.SaveFile(context.Background(), "ws_1", "")
	a.must(err)
	a.done(a.wait(op))
	path := home.SavedBackupPath(op.ID)
	data, err := os.ReadFile(path)
	a.must(err)

	other := newMachine(t, a.cloud, "Studio")
	other.must(other.svc.MakeKey(context.Background()))
	if got, err := other.svc.OpenFile(context.Background(), path); err != nil || got.KeyOK || len(got.Sets) != 0 {
		t.Errorf("with another key: %+v (err %v)", got, err)
	}
	_, err = other.svc.Restore(context.Background(), backup.RestoreRequest{File: path})
	if err == nil {
		t.Error("another key restores the file")
	}

	a.use()
	b := a.nextMachine()
	got, err := b.svc.OpenFile(context.Background(), path)
	b.must(err)
	if !got.KeyOK || len(got.Sets) != 1 || got.Sets[0].Set != "ws_1" || got.Sets[0].Agents != 1 || got.Sets[0].Here != backup.HereNone {
		t.Fatalf("file = %+v", got)
	}
	cut := filepath.Join(t.TempDir(), "cut.trebi-backup")
	b.must(os.WriteFile(cut, data[:len(data)/2], 0o600))
	_ = b.refused(backup.RestoreRequest{File: cut}, backup.CodeBadBackup)
	b.done(b.restore(backup.RestoreRequest{File: path, TakeOver: true}))
	var place string
	b.must(b.st.DB().QueryRow(`SELECT path FROM workspaces WHERE id = 'ws_1'`).Scan(&place))
	b.same(b.state(place), want)
}

func connection(id, slug, title string) string {
	return fmt.Sprintf(`id: %[1]s
type: %[2]s
slug: %[2]s
title: %[3]s
from: inline
manifest:
  schema: %[4]s
  name: %[2]s
  title: T
  description: A test.
  version: 1.0.0
`, id, slug, title, manifest.SchemaID)
}
