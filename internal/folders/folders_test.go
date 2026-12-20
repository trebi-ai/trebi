package folders_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/folders"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

type fixture struct {
	st  *store.Store
	ws  *workspaces.Service
	jr  *journal.Service
	svc *folders.Service
	ws1 *workspaces.Workspace
	ws2 *workspaces.Workspace
}

func TestAddValidates(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	archiveAgent(t, f.st, f.ws1.ID, "sling-cmo")
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	target := newFolder(t)
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(wd, target)
	if err != nil {
		t.Fatal(err)
	}
	realTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name      string
		in        folders.AddInput
		wantField string
		wantPath  string
		wantCtx   folders.Context
	}{
		{name: "relative path becomes absolute", in: folders.AddInput{Path: rel, Agent: "sling-coder"}, wantPath: realTarget},
		{name: "missing folder", in: folders.AddInput{Path: filepath.Join(target, "nope"), Agent: "sling-coder"}, wantField: "path"},
		{name: "root refused", in: folders.AddInput{Path: "/", Agent: "sling-coder"}, wantField: "path"},
		{name: "home refused", in: folders.AddInput{Path: home, Agent: "sling-coder"}, wantField: "path"},
		{name: "unknown agent", in: folders.AddInput{Path: target, Agent: "nobody"}, wantField: "agent"},
		{name: "archived agent", in: folders.AddInput{Path: target, Agent: "sling-cmo"}, wantField: "agent"},
		{name: "bad context", in: folders.AddInput{Path: target, Agent: "sling-coder", Context: "bogus"}, wantField: "context"},
		{name: "empty context stores pointer", in: folders.AddInput{Path: target, Agent: "sling-coder"}, wantCtx: folders.ContextPointer},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			link, err := f.svc.Add(ctx, f.ws1.ID, tc.in)
			if tc.wantField != "" {
				var fe *folders.FieldError
				if !errors.As(err, &fe) || fe.Field != tc.wantField || !errors.Is(err, folders.ErrInvalid) {
					t.Fatalf("err = %v, want field %s", err, tc.wantField)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantPath != "" && link.Path != tc.wantPath {
				t.Fatalf("path = %s, want %s", link.Path, tc.wantPath)
			}
			if tc.wantCtx != "" && link.Context != tc.wantCtx {
				t.Fatalf("context = %s, want %s", link.Context, tc.wantCtx)
			}
			if err := f.svc.Remove(ctx, f.ws1.ID, link.ID); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAddResolvesSymlink(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	real := newFolder(t)
	real, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	linkPath := filepath.Join(base, "shortcut")
	if err := os.Symlink(real, linkPath); err != nil {
		t.Fatal(err)
	}
	link, err := f.svc.Add(ctx, f.ws1.ID, folders.AddInput{Path: linkPath, Agent: "sling-coder"})
	if err != nil {
		t.Fatal(err)
	}
	if link.Path != real {
		t.Fatalf("path = %s, want %s", link.Path, real)
	}
}

func TestAddConflict(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	folder := newFolder(t)
	if _, err := f.svc.Add(ctx, f.ws1.ID, folders.AddInput{Path: folder, Agent: "sling-coder"}); err != nil {
		t.Fatal(err)
	}
	_, err := f.svc.Add(ctx, f.ws2.ID, folders.AddInput{Path: folder, Agent: "sling-coder"})
	if !errors.Is(err, folders.ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
	if !strings.Contains(err.Error(), "sling") {
		t.Fatalf("conflict message %q does not name the workspace", err)
	}
}

func TestSetAndRemove(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	link, err := f.svc.Add(ctx, f.ws1.ID, folders.AddInput{Path: newFolder(t), Agent: "sling-coder"})
	if err != nil {
		t.Fatal(err)
	}
	agent := "sling-cmo"
	contextLevel := folders.ContextMatches
	updated, err := f.svc.Set(ctx, f.ws1.ID, link.ID, folders.Patch{Agent: &agent, Context: &contextLevel})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Revision != link.Revision+1 || updated.Agent != "sling-cmo" || updated.Context != folders.ContextMatches {
		t.Fatalf("updated = %+v", updated)
	}
	if _, err := f.svc.Set(ctx, f.ws1.ID, link.ID, folders.Patch{}); !errors.Is(err, folders.ErrInvalid) {
		t.Fatalf("empty patch err = %v, want ErrInvalid", err)
	}
	if err := f.svc.Remove(ctx, f.ws2.ID, link.ID); !errors.Is(err, folders.ErrNotFound) {
		t.Fatalf("other workspace remove err = %v, want ErrNotFound", err)
	}
	if _, err := f.svc.Get(ctx, f.ws2.ID, link.ID); !errors.Is(err, folders.ErrNotFound) {
		t.Fatalf("other workspace get err = %v, want ErrNotFound", err)
	}
	if err := f.svc.Remove(ctx, f.ws1.ID, link.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Get(ctx, f.ws1.ID, link.ID); !errors.Is(err, folders.ErrNotFound) {
		t.Fatalf("get after remove err = %v, want ErrNotFound", err)
	}
}

func TestWorkspaceDeleteDropsLinks(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	link, err := f.svc.Add(ctx, f.ws1.ID, folders.AddInput{Path: newFolder(t), Agent: "sling-coder"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.ws.Remove(ctx, f.ws1.ID, false); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.st.DB().QueryRow(`SELECT COUNT(*) FROM folder_links WHERE id=?`, link.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("folder_links rows = %d, want 0", n)
	}
}

func TestAgentRenameKeepsLink(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	link, err := f.svc.Add(ctx, f.ws1.ID, folders.AddInput{Path: newFolder(t), Agent: "sling-coder"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.ws.RenameAgent(ctx, f.ws1.ID, "sling-coder", "sling-lead"); err != nil {
		t.Fatal(err)
	}
	got, err := f.svc.Get(ctx, f.ws1.ID, link.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AgentID != link.AgentID || got.Agent != "sling-lead" {
		t.Fatalf("after rename = %+v, want agent sling-lead with id %s", got, link.AgentID)
	}
}

func TestAgentStates(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	link, err := f.svc.Add(ctx, f.ws1.ID, folders.AddInput{Path: newFolder(t), Agent: "sling-coder"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := f.svc.Get(ctx, f.ws1.ID, link.ID); err != nil || got.AgentState != "ok" {
		t.Fatalf("ok state = %+v err=%v", got, err)
	}
	archiveAgent(t, f.st, f.ws1.ID, "sling-coder")
	if got, err := f.svc.Get(ctx, f.ws1.ID, link.ID); err != nil || got.AgentState != "archived" || got.Agent != "sling-coder" {
		t.Fatalf("archived state = %+v err=%v", got, err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := f.st.DB().Exec(`UPDATE job_index SET retired_at=? WHERE id=?`, now, link.AgentID); err != nil {
		t.Fatal(err)
	}
	if got, err := f.svc.Get(ctx, f.ws1.ID, link.ID); err != nil || got.AgentState != "missing" || got.Agent != "" {
		t.Fatalf("missing state = %+v err=%v", got, err)
	}
}

func TestSessions7d(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	folder := newFolder(t)
	link := addTestLink(t, f, folder, "sling-coder", folders.ContextPointer)
	now := time.Now().UTC()
	insert := func(at time.Time) {
		t.Helper()
		if _, err := f.st.DB().Exec(`INSERT INTO folder_sessions (folder_id, app, at) VALUES (?,?,?)`,
			link.ID, "claude", at.Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	insert(now.AddDate(0, 0, -8))
	insert(now.Add(-time.Hour))
	got, err := f.svc.Get(ctx, f.ws1.ID, link.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Sessions7d != 1 {
		t.Fatalf("Get sessions_7d = %d, want 1", got.Sessions7d)
	}
	list, _, err := f.svc.List(ctx, folders.ListOpts{WorkspaceID: f.ws1.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Sessions7d != 1 {
		t.Fatalf("List sessions_7d = %+v, want 1", list)
	}
}

func TestPruneSessions(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	folder := newFolder(t)
	link := addTestLink(t, f, folder, "sling-coder", folders.ContextPointer)
	now := time.Now().UTC()
	for _, at := range []time.Time{now.AddDate(0, 0, -31), now.AddDate(0, 0, -10)} {
		if _, err := f.st.DB().Exec(`INSERT INTO folder_sessions (folder_id, app, at) VALUES (?,?,?)`,
			link.ID, "claude", at.Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	n, err := f.svc.PruneSessions(ctx, now.AddDate(0, 0, -30))
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("pruned = %d, want 1", n)
	}
	if left := countFolderSessions(t, f, link.ID); left != 1 {
		t.Fatalf("left = %d, want 1", left)
	}
}

func TestFolderEvents(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	seq := seqOf(t, f.st)
	link, err := f.svc.Add(ctx, f.ws1.ID, folders.AddInput{Path: newFolder(t), Agent: "sling-coder"})
	if err != nil {
		t.Fatal(err)
	}
	contextLevel := folders.ContextFull
	if _, err := f.svc.Set(ctx, f.ws1.ID, link.ID, folders.Patch{Context: &contextLevel}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Remove(ctx, f.ws1.ID, link.ID); err != nil {
		t.Fatal(err)
	}
	evs, err := f.st.ListBus(ctx, seq, []string{"folder"}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 3 {
		t.Fatalf("events = %d, want 3: %+v", len(evs), evs)
	}
	want := []string{"folder.created", "folder.updated", "folder.deleted"}
	for i, ev := range evs {
		if ev.Topic != want[i] || ev.Entity != "folder" || ev.ID != link.ID {
			t.Fatalf("event %d = %+v, want %s entity folder id %s", i, ev, want[i], link.ID)
		}
		var attrs map[string]string
		if err := json.Unmarshal(ev.Attrs, &attrs); err != nil {
			t.Fatal(err)
		}
		if attrs["workspace"] != f.ws1.ID || attrs["path"] == "" {
			t.Fatalf("event %d attrs = %v", i, attrs)
		}
	}
}

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newFixture makes two workspaces, each with two agents.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	st := openStore(t)
	wsSvc := workspaces.New(st)
	addWS := func(name string) *workspaces.Workspace {
		root := t.TempDir()
		writeFile(t, filepath.Join(root, "agents", "sling-coder", "AGENT.md"), "---\ndescription: Coder.\n---\n\nCode.\n")
		writeFile(t, filepath.Join(root, "agents", "sling-cmo", "AGENT.md"), "---\ndescription: CMO.\n---\n\nGrow.\n")
		writeFile(t, filepath.Join(root, "agents", "sling-cs", "AGENT.md"), "---\ndescription: CS.\n---\n\nHelp.\n")
		writeFile(t, filepath.Join(root, "TREBI.md"), "---\nharness: fake\n---\n\nAssist.\n")
		ws, err := wsSvc.Add(ctx, root, name)
		if err != nil {
			t.Fatal(err)
		}
		return ws
	}
	ws1 := addWS("sling")
	ws2 := addWS("other")
	jr := journal.New(st)
	return &fixture{st: st, ws: wsSvc, jr: jr, svc: folders.New(st, wsSvc, jr, nil), ws1: ws1, ws2: ws2}
}

func newFolder(t *testing.T) string {
	t.Helper()
	return t.TempDir()
}

func seqOf(t *testing.T, st *store.Store) int64 {
	t.Helper()
	var v sql.NullInt64
	if err := st.DB().QueryRow(`SELECT MAX(seq) FROM event_log`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if !v.Valid {
		return 0
	}
	return v.Int64
}

func archiveAgent(t *testing.T, st *store.Store, wsID, agent string) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := st.DB().Exec(`UPDATE job_index SET archived_at=? WHERE workspace_id=? AND name=? AND kind='agent'`, now, wsID, agent)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("archive agent %s: rows=%d", agent, n)
	}
}
