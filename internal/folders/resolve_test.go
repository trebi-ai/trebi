package folders_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/folders"
	"github.com/trebi-ai/trebi/internal/journal"
)

func TestResolveLongestPrefix(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	base := newFolder(t)
	a := filepath.Join(base, "a")
	ab := filepath.Join(a, "b")
	abc := filepath.Join(ab, "c")
	abC := filepath.Join(a, "bc")
	for _, p := range []string{a, ab, abc, abC} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	la := addTestLink(t, f, a, "sling-coder", folders.ContextPointer)
	lab := addTestLink(t, f, ab, "sling-coder", folders.ContextPointer)
	for _, tc := range []struct {
		path   string
		wantID string
	}{
		{abc, lab.ID},
		{abC, la.ID},
		{filepath.Join(base, "x"), ""},
	} {
		res, err := f.svc.Resolve(ctx, folders.ResolveQuery{Path: tc.path})
		if err != nil {
			t.Fatal(err)
		}
		if tc.wantID == "" {
			if res.Folder != nil {
				t.Fatalf("%s: folder = %+v, want nil", tc.path, res.Folder)
			}
			continue
		}
		if res.Folder == nil || res.Folder.ID != tc.wantID {
			t.Fatalf("%s: folder = %+v, want %s", tc.path, res.Folder, tc.wantID)
		}
	}
}

func TestResolveSymlinkCwd(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	root := newFolder(t)
	child := filepath.Join(root, "child")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	link := addTestLink(t, f, root, "sling-coder", folders.ContextPointer)
	shortcut := filepath.Join(t.TempDir(), "shortcut")
	if err := os.Symlink(child, shortcut); err != nil {
		t.Fatal(err)
	}
	res, err := f.svc.Resolve(ctx, folders.ResolveQuery{Path: shortcut})
	if err != nil {
		t.Fatal(err)
	}
	if res.Folder == nil || res.Folder.ID != link.ID {
		t.Fatalf("folder = %+v, want %s", res.Folder, link.ID)
	}
}

func TestResolveLevels(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	folder := newFolder(t)
	link := addTestLink(t, f, folder, "sling-coder", folders.ContextNone)

	res, err := f.svc.Resolve(ctx, folders.ResolveQuery{Path: folder})
	if err != nil {
		t.Fatal(err)
	}
	if res.Context != folders.ContextNone || res.Text != "" || res.Tokens != 0 {
		t.Fatalf("none = %+v", res)
	}

	pointerLevel := folders.ContextPointer
	if _, err := f.svc.Set(ctx, f.ws1.ID, link.ID, folders.Patch{Context: &pointerLevel}); err != nil {
		t.Fatal(err)
	}
	ptrRes, err := f.svc.Resolve(ctx, folders.ResolveQuery{Path: folder})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ptrRes.Text, `Trebi: this folder is linked to the Trebi workspace "sling".`) {
		t.Fatalf("pointer text = %q", ptrRes.Text)
	}
	matchesLevel := folders.ContextMatches
	if _, err := f.svc.Set(ctx, f.ws1.ID, link.ID, folders.Patch{Context: &matchesLevel}); err != nil {
		t.Fatal(err)
	}
	matchesRes, err := f.svc.Resolve(ctx, folders.ResolveQuery{Path: folder})
	if err != nil {
		t.Fatal(err)
	}
	if matchesRes.Text != ptrRes.Text || matchesRes.Context != folders.ContextMatches {
		t.Fatalf("matches text differs from pointer")
	}

	// Full: pointer, main agent memory, and the newest 10 notes, newest first.
	writeMemory(t, f, "sling-coder", "<!-- trebi memory v3. Keep these two sections in this order. Do not add other \"## \" headings. -->\n# Memory\n\n## Context\nAcme timeout root cause.\n\n## Lessons\n- [2026-12-01 10:00] Retry with jitter.\n")
	agentID := testAgentID(t, f, "sling-coder")
	now := time.Now().UTC().Truncate(time.Minute)
	for i := 11; i >= 0; i-- {
		addNote(t, f, agentID, fmt.Sprintf("acme timeout note %02d", i), now.Add(-time.Duration(i)*time.Hour))
	}
	fullLevel := folders.ContextFull
	if _, err := f.svc.Set(ctx, f.ws1.ID, link.ID, folders.Patch{Context: &fullLevel}); err != nil {
		t.Fatal(err)
	}
	fullRes, err := f.svc.Resolve(ctx, folders.ResolveQuery{Path: folder})
	if err != nil {
		t.Fatal(err)
	}
	text := fullRes.Text
	for _, want := range []string{ptrRes.Text, "# Memory of sling-coder", "Acme timeout root cause.", "# Newest notes", "note 00", "note 09"} {
		if !strings.Contains(text, want) {
			t.Fatalf("full text lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "note 10") || strings.Contains(text, "note 11") {
		t.Fatalf("full text has more than 10 notes:\n%s", text)
	}
	if strings.Index(text, "note 00") > strings.Index(text, "note 09") {
		t.Fatalf("notes are not newest first:\n%s", text)
	}
	notesBlock := text[strings.Index(text, "# Newest notes"):]
	if len(notesBlock) > 2048+len("# Newest notes") {
		t.Fatalf("notes block too long: %d bytes", len(notesBlock))
	}

	// context= previews another level.
	preview, err := f.svc.Resolve(ctx, folders.ResolveQuery{Path: folder, Context: folders.ContextPointer})
	if err != nil {
		t.Fatal(err)
	}
	if preview.Context != folders.ContextPointer || preview.Text != ptrRes.Text {
		t.Fatalf("preview = %+v", preview)
	}
}

func TestMatchLine(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	folder := newFolder(t)
	addTestLink(t, f, folder, "sling-coder", folders.ContextMatches)
	cs := testAgentID(t, f, "sling-cs")
	coder := testAgentID(t, f, "sling-coder")
	now := time.Now()
	addNote(t, f, cs, "the acme timeout retried", now.AddDate(0, 0, -7))
	addNote(t, f, cs, "acme timeout again", now.AddDate(0, 0, -6))
	newest := now.AddDate(0, 0, -5)
	addNote(t, f, coder, "fixed the acme timeout", newest)
	res, err := f.svc.Resolve(ctx, folders.ResolveQuery{Path: folder, Message: "the acme timeout is back"})
	if err != nil {
		t.Fatal(err)
	}
	date := newest.Local().Format("Jan 2")
	want := fmt.Sprintf("Trebi: 3 notes match \"acme timeout\" (sling-cs 2, sling-coder 1), newest %s.\nSearch them: trebi recall \"acme timeout\" -w sling", date)
	if res.Match != want {
		t.Fatalf("match:\n%s\nwant:\n%s", res.Match, want)
	}
	if res.MatchSkipped != "" || res.Text == "" {
		t.Fatalf("resolution = %+v", res)
	}
}

func TestMatchOnlyForMatches(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	folder := newFolder(t)
	addTestLink(t, f, folder, "sling-coder", folders.ContextPointer)
	cs := testAgentID(t, f, "sling-cs")
	addNote(t, f, cs, "the acme timeout retried", time.Now().AddDate(0, 0, -2))
	res, err := f.svc.Resolve(ctx, folders.ResolveQuery{Path: folder, Message: "the acme timeout is back"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Match != "" || res.MatchSkipped != "" {
		t.Fatalf("pointer link got a match: %+v", res)
	}
}

func TestMatchTimeout(t *testing.T) {
	f := newFixture(t)
	folder := newFolder(t)
	addTestLink(t, f, folder, "sling-coder", folders.ContextMatches)
	cs := testAgentID(t, f, "sling-cs")
	addNote(t, f, cs, "the acme timeout retried", time.Now().AddDate(0, 0, -2))
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	res, err := f.svc.Resolve(ctx, folders.ResolveQuery{Path: folder, Message: "the acme timeout is back"})
	if err != nil {
		t.Fatal(err)
	}
	if res.MatchSkipped != "timeout" || res.Text == "" || res.Match != "" {
		t.Fatalf("timed out resolution = %+v", res)
	}
}

func TestResolveArchivedWorkspace(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	folder := newFolder(t)
	link := addTestLink(t, f, folder, "sling-coder", folders.ContextPointer)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := f.st.DB().Exec(`UPDATE workspaces SET archived_at=? WHERE id=?`, now, f.ws1.ID); err != nil {
		t.Fatal(err)
	}
	res, err := f.svc.Resolve(ctx, folders.ResolveQuery{Path: folder})
	if err != nil {
		t.Fatal(err)
	}
	if res.Folder == nil || res.Folder.ID != link.ID || res.Text != "" {
		t.Fatalf("archived resolution = %+v", res)
	}
}

func TestResolveCountsStart(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	folder := newFolder(t)
	link := addTestLink(t, f, folder, "sling-coder", folders.ContextPointer)
	noLink := filepath.Join(newFolder(t), "other")
	cases := []struct {
		name string
		q    folders.ResolveQuery
		want int
	}{
		{"startup", folders.ResolveQuery{Path: folder, App: "claude", Event: "start", Source: "startup"}, 1},
		{"start no source", folders.ResolveQuery{Path: folder, App: "codex", Event: "start"}, 1},
		{"resume", folders.ResolveQuery{Path: folder, App: "claude", Event: "start", Source: "resume"}, 0},
		{"clear", folders.ResolveQuery{Path: folder, App: "claude", Event: "start", Source: "clear"}, 0},
		{"compact", folders.ResolveQuery{Path: folder, App: "claude", Event: "start", Source: "compact"}, 0},
		{"prompt", folders.ResolveQuery{Path: folder, Message: "hi", App: "claude", Event: "prompt"}, 0},
		{"no app", folders.ResolveQuery{Path: folder, Event: "start"}, 0},
		{"no link", folders.ResolveQuery{Path: noLink, App: "claude", Event: "start"}, 0},
	}
	total := 0
	for _, tc := range cases {
		if _, err := f.svc.Resolve(ctx, tc.q); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		total += tc.want
		if got := countFolderSessions(t, f, link.ID); got != total {
			t.Fatalf("%s: sessions = %d, want %d", tc.name, got, total)
		}
	}
	var all int
	if err := f.st.DB().QueryRow(`SELECT COUNT(*) FROM folder_sessions`).Scan(&all); err != nil {
		t.Fatal(err)
	}
	if all != total {
		t.Fatalf("all sessions = %d, want %d", all, total)
	}
}

func TestResolveDetail(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t)
	folder := newFolder(t)
	addTestLink(t, f, folder, "sling-coder", folders.ContextPointer)
	res, err := f.svc.Resolve(ctx, folders.ResolveQuery{Path: folder, Detail: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Sizes == nil || res.Sizes.Pointer <= 0 || res.Sizes.Full < res.Sizes.Pointer {
		t.Fatalf("sizes = %+v", res.Sizes)
	}
	date := time.Now().AddDate(0, 0, -5).Local().Format("Jan 2")
	want := fmt.Sprintf("Trebi: 3 notes match \"acme timeout\" (sling-coder 2, sling-cmo 1), newest %s.\nSearch them: trebi recall \"acme timeout\" -w sling", date)
	if res.MatchExample != want {
		t.Fatalf("match example:\n%s\nwant:\n%s", res.MatchExample, want)
	}
}

func testAgentID(t *testing.T, f *fixture, name string) string {
	t.Helper()
	var id string
	if err := f.st.DB().QueryRow(`SELECT id FROM job_index WHERE workspace_id=? AND name=? AND kind='agent' AND retired_at IS NULL`,
		f.ws1.ID, name).Scan(&id); err != nil {
		t.Fatalf("agent %s: %v", name, err)
	}
	return id
}

func addTestLink(t *testing.T, f *fixture, path, agent string, level folders.Context) folders.Link {
	t.Helper()
	link, err := f.svc.Add(context.Background(), f.ws1.ID, folders.AddInput{Path: path, Agent: agent, Context: level})
	if err != nil {
		t.Fatal(err)
	}
	return link
}

func writeMemory(t *testing.T, f *fixture, agent, body string) {
	t.Helper()
	writeFile(t, filepath.Join(f.ws1.Path, "agents", agent, "MEMORY.md"), body)
}

func addNote(t *testing.T, f *fixture, ownerID, text string, at time.Time) {
	t.Helper()
	if _, err := f.jr.Append(context.Background(), journal.Entry{
		WorkspaceID: f.ws1.ID, OwnerID: ownerID, Kind: journal.KindDone, Text: text, At: at,
	}); err != nil {
		t.Fatal(err)
	}
}

func countFolderSessions(t *testing.T, f *fixture, folderID string) int {
	t.Helper()
	var n int
	if err := f.st.DB().QueryRow(`SELECT COUNT(*) FROM folder_sessions WHERE folder_id=?`, folderID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
