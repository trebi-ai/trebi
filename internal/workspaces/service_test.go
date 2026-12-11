package workspaces_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/routing"
	"github.com/trebi-ai/trebi/internal/routing/routingtest"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

const jobMD = "---\nharness: claude\n---\n\nDo the task.\n"

func TestRebuildIndexIdempotent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "alpha", "JOB.md"), jobMD)
	writeFile(t, filepath.Join(root, "beta", "JOB.md"), jobMD)
	writeFile(t, filepath.Join(root, "TREBI.md"), "---\nharness: claude\n---\n\nAssist.\n")

	ws, err := svc.Add(ctx, root, "demo")
	if err != nil {
		t.Fatal(err)
	}
	seq := mustSeq(t, st)

	// Second rebuild with no changes: no events, no row churn.
	if err := svc.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if got := mustSeq(t, st); got != seq {
		t.Fatalf("bus grew on no-op rebuild: %v", busTopics(t, st, seq))
	}
}

func TestRebuildIndexEmitsDiffEvents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "alpha", "JOB.md"), jobMD)
	writeFile(t, filepath.Join(root, "beta", "JOB.md"), jobMD)

	ws, err := svc.Add(ctx, root, "demo")
	if err != nil {
		t.Fatal(err)
	}
	alpha := indexedID(ctx, t, svc, ws.ID, "/alpha", filepath.Join(root, "alpha", "JOB.md"))
	beta := indexedID(ctx, t, svc, ws.ID, "/beta", filepath.Join(root, "beta", "JOB.md"))

	// Edit one job file and keep its ID: exactly one job.updated.
	seq := mustSeq(t, st)
	withID := "---\nid: " + alpha + "\nharness: claude\n---\n\nDo the task.\n"
	writeFile(t, filepath.Join(root, "alpha", "JOB.md"), withID+"\nMore work.\n")
	if err := svc.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	topics := busTopics(t, st, seq)
	if len(topics) != 1 || topics[0] != "job.updated:"+alpha {
		t.Fatalf("topics=%v want [job.updated:%s]", topics, alpha)
	}

	// Write the file again with no ID: the job keeps its ID, and the
	// daemon writes it back into the file.
	seq = mustSeq(t, st)
	writeFile(t, filepath.Join(root, "alpha", "JOB.md"), jobMD+"\nLess work.\n")
	if err := svc.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	topics = busTopics(t, st, seq)
	if len(topics) != 2 || topics[0] != "job.id_assigned:"+alpha || topics[1] != "job.updated:"+alpha {
		t.Fatalf("topics=%v want [job.id_assigned:%s job.updated:%s]", topics, alpha, alpha)
	}
	if got := indexedID(ctx, t, svc, ws.ID, "/alpha", filepath.Join(root, "alpha", "JOB.md")); got != alpha {
		t.Fatalf("alpha id=%s want %s", got, alpha)
	}

	// Remove one job file: exactly one job.deleted.
	seq = mustSeq(t, st)
	if err := os.RemoveAll(filepath.Join(root, "beta")); err != nil {
		t.Fatal(err)
	}
	if err := svc.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	topics = busTopics(t, st, seq)
	if len(topics) != 1 || topics[0] != "job.deleted:"+beta {
		t.Fatalf("topics=%v want [job.deleted:%s]", topics, beta)
	}

	// New job file: the ID is assigned, then exactly one job.created.
	seq = mustSeq(t, st)
	writeFile(t, filepath.Join(root, "gamma", "JOB.md"), jobMD)
	if err := svc.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	gamma := indexedID(ctx, t, svc, ws.ID, "/gamma", filepath.Join(root, "gamma", "JOB.md"))
	topics = busTopics(t, st, seq)
	if len(topics) != 2 || topics[0] != "job.id_assigned:"+gamma || topics[1] != "job.created:"+gamma {
		t.Fatalf("topics=%v want [job.id_assigned:%s job.created:%s]", topics, gamma, gamma)
	}

	// TREBI.md is no longer indexed: no new events, no assistant rows.
	seq = mustSeq(t, st)
	writeFile(t, filepath.Join(root, "TREBI.md"), "---\nharness: claude\n---\n\nAssist.\n")
	if err := svc.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	topics = busTopics(t, st, seq)
	if len(topics) != 0 {
		t.Fatalf("topics=%v want none", topics)
	}
}

// TestAgentEditUpdatesItsJobs proves that an AGENT.md change emits
// job.updated for each job of that agent, because a job takes the harness of
// its agent. The jobs of another agent get no event.
func TestAgentEditUpdatesItsJobs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)

	root := t.TempDir()
	agentA := filepath.Join(root, "agents", "a", "AGENT.md")
	writeFile(t, agentA, "---\ndescription: A.\nharness: claude\n---\n\nA.\n")
	writeFile(t, filepath.Join(root, "agents", "b", "AGENT.md"), "---\ndescription: B.\n---\n\nB.\n")
	for _, name := range []string{"a/x", "a/y", "b/z"} {
		writeFile(t, filepath.Join(root, "agents", filepath.FromSlash(name), "JOB.md"), "---\n---\n\nWork.\n")
	}
	ws, err := svc.Add(ctx, root, "demo")
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, name := range []string{"a/x", "a/y", "b/z"} {
		ids[name] = indexedID(ctx, t, svc, ws.ID, name, filepath.Join(root, "agents", filepath.FromSlash(name), "JOB.md"))
	}

	seq := mustSeq(t, st)
	data, err := os.ReadFile(agentA)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, agentA, strings.Replace(string(data), "harness: claude", "harness: codex", 1))
	if err := svc.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	topics := strings.Join(busTopics(t, st, seq), " ")
	for _, name := range []string{"a/x", "a/y"} {
		if !strings.Contains(topics, "job.updated:"+ids[name]) {
			t.Fatalf("%s: no job.updated in %s", name, topics)
		}
	}
	if strings.Contains(topics, ids["b/z"]) {
		t.Fatalf("a job of agent b got an event: %s", topics)
	}
}

func TestRebuildIndexSkipsNestedWorkspace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "alpha", "JOB.md"), jobMD)
	writeFile(t, filepath.Join(root, "sub", "nested", "JOB.md"), jobMD)

	wsA, err := svc.Add(ctx, root, "A")
	if err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "sub")
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := st.DB().Exec(`INSERT INTO workspaces (id, name, path, git_enabled, created_at, updated_at)
		VALUES (?,?,?,?,?,?)`, "ws_nested", "B", sub, 0, now, now); err != nil {
		t.Fatal(err)
	}
	wsB, err := svc.Get(ctx, "ws_nested")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RebuildIndex(ctx, wsB); err != nil {
		t.Fatal(err)
	}

	// Remove B's trebi.yaml marker if present: the registry boundary must still hold.
	if err := os.Remove(filepath.Join(root, "sub", "trebi.yaml")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := svc.RebuildIndex(ctx, wsA); err != nil {
		t.Fatal(err)
	}

	rowsA, err := svc.ListJobs(ctx, wsA.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rowsA {
		if strings.HasPrefix(r.Name, "sub/") {
			t.Fatalf("A's index contains B's job: %s", r.Name)
		}
	}
	rowsB, err := svc.ListJobs(ctx, wsB.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rowsB) != 1 || rowsB[0].Name != "/nested" {
		t.Fatalf("B rows=%v want [nested]", rowsB)
	}
}

func TestRebuildIndexAgents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "agents", "cmo", "AGENT.md"), "---\ndescription: Test agent.\nharness: codex\n---\n\nLead growth.\n")
	writeFile(t, filepath.Join(root, "agents", "cmo", "duty", "JOB.md"), jobMD)

	ws, err := svc.Add(ctx, root, "demo")
	if err != nil {
		t.Fatal(err)
	}

	rows, err := svc.ListJobs(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	var agentRow, dutyRow *workspaces.JobRow
	for i := range rows {
		switch rows[i].Name {
		case "cmo":
			agentRow = &rows[i]
		case "cmo/duty":
			dutyRow = &rows[i]
		}
	}
	if agentRow == nil || dutyRow == nil {
		t.Fatalf("rows=%v want cmo and cmo/duty", rows)
	}
	if agentRow.Kind != "agent" || agentRow.OwnerID != "" {
		t.Errorf("agent row %+v want kind=agent, no owner", agentRow)
	}
	if dutyRow.OwnerID != agentRow.ID || dutyRow.OwnerName != "cmo" {
		t.Errorf("duty owner=%q (%s) want cmo", dutyRow.OwnerName, dutyRow.OwnerID)
	}
	agentID := indexedID(ctx, t, svc, ws.ID, "cmo", filepath.Join(root, "agents", "cmo", "AGENT.md"))
	dutyID := indexedID(ctx, t, svc, ws.ID, "cmo/duty", filepath.Join(root, "agents", "cmo", "duty", "JOB.md"))
	if !job.ValidID("agent", agentID) || !job.ValidID("job", dutyID) {
		t.Fatalf("agent id=%s duty id=%s", agentID, dutyID)
	}

	// Edit the agent file and keep its ID: agent.updated, then job.updated
	// for its job, because the job takes the agent harness.
	seq := mustSeq(t, st)
	writeFile(t, filepath.Join(root, "agents", "cmo", "AGENT.md"), "---\ndescription: Test agent.\nid: "+agentID+"\nharness: codex\n---\n\nLead all growth.\n")
	if err := svc.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	topics := busTopics(t, st, seq)
	if len(topics) != 2 || topics[0] != "agent.updated:"+agentID || topics[1] != "job.updated:"+dutyID {
		t.Fatalf("topics=%v want [agent.updated:%s job.updated:%s]", topics, agentID, dutyID)
	}

	// Remove the agents folder: one agent.deleted plus one job.deleted.
	// Map order is random, so compare as a set.
	seq = mustSeq(t, st)
	if err := os.RemoveAll(filepath.Join(root, "agents")); err != nil {
		t.Fatal(err)
	}
	if err := svc.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	topics = busTopics(t, st, seq)
	want := map[string]bool{"agent.deleted:" + agentID: true, "job.deleted:" + dutyID: true}
	if len(topics) != len(want) {
		t.Fatalf("topics=%v want %v", topics, want)
	}
	for _, got := range topics {
		if !want[got] {
			t.Fatalf("topics=%v want %v", topics, want)
		}
	}
}

func TestRebuildIndexDisabledAgentInactive(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "agents", "cmo", "AGENT.md"), "---\ndescription: Test agent.\ndisabled: true\n---\n\nLead growth.\n")
	ws, err := svc.Add(ctx, root, "demo")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := svc.ListJobs(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows=%v want the agent row only", rows)
	}
	for _, r := range rows {
		if r.Kind != "agent" {
			continue
		}
		if r.Active {
			t.Fatalf("agent row active: %v", r)
		}
		return
	}
	t.Fatalf("rows=%v want one inactive agent row", rows)
}

func TestResolveIDOrName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)
	root := t.TempDir()
	ws, err := svc.Add(ctx, root, "Staging")
	if err != nil {
		t.Fatal(err)
	}
	got, err := svc.Resolve(ctx, ws.ID)
	if err != nil || got.ID != ws.ID {
		t.Fatalf("id: %v %v", got, err)
	}
	got, err = svc.Resolve(ctx, "staging")
	if err != nil || got.ID != ws.ID {
		t.Fatalf("name: %v %v", got, err)
	}
	if _, err := svc.Resolve(ctx, "missing"); err == nil {
		t.Fatal("want not found")
	}
}

func TestAddIDCollision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)

	dir1 := t.TempDir()
	dir2 := t.TempDir()
	if _, err := svc.Add(ctx, dir1, "one"); err != nil {
		t.Fatal(err)
	}

	// Re-add same path: idempotent no-op, no new events.
	seq := mustSeq(t, st)
	if _, err := svc.Add(ctx, dir1, "one"); err != nil {
		t.Fatal(err)
	}
	if got := mustSeq(t, st); got != seq {
		t.Fatalf("bus grew on idempotent re-add: %v", busTopics(t, st, seq))
	}

	// Copied trebi.yaml (same id, different path): error names existing path.
	data, err := os.ReadFile(filepath.Join(dir1, "trebi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir2, "trebi.yaml"), string(data))
	_, err = svc.Add(ctx, dir2, "two")
	if err == nil {
		t.Fatal("want id-collision error")
	}
	if !strings.Contains(err.Error(), dir1) {
		t.Fatalf("error %q does not name existing path %s", err, dir1)
	}
}

func TestRemoveEmitsWorkspaceDeleted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "alpha", "JOB.md"), jobMD)
	ws, err := svc.Add(ctx, root, "demo")
	if err != nil {
		t.Fatal(err)
	}

	seq := mustSeq(t, st)
	if err := svc.Remove(ctx, ws.ID, true); err != nil {
		t.Fatal(err)
	}
	topics := busTopics(t, st, seq)
	if len(topics) != 1 || topics[0] != "workspace.deleted:"+ws.ID {
		t.Fatalf("topics=%v want [workspace.deleted:%s]", topics, ws.ID)
	}
	if _, err := svc.Get(ctx, ws.ID); err == nil {
		t.Fatal("workspace still present after Remove")
	}
	rows, err := svc.ListJobs(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("live job_index rows remain: %v", rows)
	}
	var retired int
	if err := st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM job_index WHERE workspace_id=? AND retired_at IS NOT NULL`, ws.ID).Scan(&retired); err != nil || retired != 1 {
		t.Fatalf("retired job_index rows = %d, %v; want 1", retired, err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("workspace folder still present: %v", err)
	}
}

func TestRemoveDeletesCreatedFolder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	root := t.TempDir()
	svc := workspaces.New(st).WithRoot(root)

	ws, err := svc.AddWith(ctx, workspaces.AddOpts{Name: "test", Create: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(ws.Path, "trebi.yaml")); err != nil {
		t.Fatalf("trebi.yaml: %v", err)
	}
	if err := svc.Remove(ctx, ws.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ws.Path); !os.IsNotExist(err) {
		t.Fatalf("created folder still present: %v", err)
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("workspaces.root should remain: %v", err)
	}
}

func TestWorkspaceRemoveKeepsFolder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "alpha", "JOB.md"), jobMD)
	ws, err := svc.Add(ctx, root, "keep")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Remove(ctx, ws.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Get(ctx, ws.ID); err == nil {
		t.Fatal("workspace still present after Remove")
	}
	if _, err := os.Stat(filepath.Join(root, "alpha", "JOB.md")); err != nil {
		t.Fatalf("Remove without deleteFolder touched the folder: %v", err)
	}
}

func TestWorkspaceRemoveDeletesFolderWhenAsked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "alpha", "JOB.md"), jobMD)
	ws, err := svc.Add(ctx, root, "drop")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Remove(ctx, ws.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("workspace folder still present: %v", err)
	}
}

func TestRemoveMissingFolderStillUnregisters(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)
	root := t.TempDir()
	ws, err := svc.Add(ctx, root, "gone")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if err := svc.Remove(ctx, ws.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Get(ctx, ws.ID); err == nil {
		t.Fatal("workspace still present after Remove")
	}
}

func TestRenameBumpsRevisionAndBusFrame(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)

	root := t.TempDir()
	ws, err := svc.Add(ctx, root, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if ws.Revision != 1 {
		t.Fatalf("create revision=%d want 1", ws.Revision)
	}

	seq := mustSeq(t, st)
	got, err := svc.Rename(ctx, ws.ID, "beta")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "beta" || got.Revision != 2 {
		t.Fatalf("first rename %+v", got)
	}
	evs, err := st.ListBus(ctx, seq, []string{"workspace.updated"}, 10)
	if err != nil || len(evs) != 1 {
		t.Fatalf("bus %d %v", len(evs), err)
	}
	if evs[0].Revision != 2 || evs[0].ID != ws.ID {
		t.Fatalf("frame %+v", evs[0])
	}

	got, err = svc.Rename(ctx, ws.ID, "gamma")
	if err != nil {
		t.Fatal(err)
	}
	if got.Revision != 3 {
		t.Fatalf("second rename revision=%d want 3", got.Revision)
	}

	seq = mustSeq(t, st)
	if _, err := svc.Rename(ctx, "ws_nope", "x"); !errors.Is(err, workspaces.ErrNotFound) {
		t.Fatalf("missing id: %v", err)
	}
	n, err := st.ListBus(ctx, seq, nil, 10)
	if err != nil || len(n) != 0 {
		t.Fatalf("not-found must not emit: %d %v", len(n), err)
	}
}

func TestHandleForAndValidate(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, want string }{
		{"Ellis Labs", "ellis-labs"},
		{"", "ws"},
		{"---", "ws"},
		{"x", "ws"},
		{"Acme!!!Corp", "acme-corp"},
		{"--Lead--Trim--", "lead-trim"},
		{strings.Repeat("x", 40), strings.Repeat("x", 20)},
		{"Über Café", "ber-caf"},
	}
	for _, c := range cases {
		got := workspaces.HandleFor(c.in)
		if got != c.want {
			t.Errorf("HandleFor(%q) = %q, want %q", c.in, got, c.want)
		}
		if err := workspaces.ValidateHandle(got); err != nil {
			t.Errorf("HandleFor(%q) = %q is not valid: %v", c.in, got, err)
		}
	}
	for _, bad := range []string{"", "a", "-ab", "ab-", "Ab", "a_b", "a+b", strings.Repeat("x", 21)} {
		if err := workspaces.ValidateHandle(bad); !errors.Is(err, workspaces.ErrHandle) {
			t.Errorf("ValidateHandle(%q) = %v, want ErrHandle", bad, err)
		}
	}
}

func TestAddHandleAndSetHandle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)

	ws, err := svc.AddWith(ctx, workspaces.AddOpts{Path: t.TempDir(), Name: "Ellis Labs"})
	if err != nil || ws.Handle != "ellis-labs" {
		t.Fatalf("derived handle = %+v, %v", ws, err)
	}
	own, err := svc.AddWith(ctx, workspaces.AddOpts{Path: t.TempDir(), Name: "Reports", Handle: "acme"})
	if err != nil || own.Handle != "acme" {
		t.Fatalf("given handle = %+v, %v", own, err)
	}
	if got, _ := svc.Get(ctx, own.ID); got.Handle != "acme" {
		t.Fatalf("stored handle = %q", got.Handle)
	}
	if _, err := svc.AddWith(ctx, workspaces.AddOpts{Path: t.TempDir(), Name: "x", Handle: "Bad!"}); !errors.Is(err, workspaces.ErrHandle) {
		t.Fatalf("bad handle: %v", err)
	}

	// A rename leaves the handle alone.
	if got, err := svc.Rename(ctx, own.ID, "Other"); err != nil || got.Handle != "acme" {
		t.Fatalf("rename changed the handle: %+v, %v", got, err)
	}
	seq := mustSeq(t, st)
	got, err := svc.SetHandle(ctx, own.ID, "acme-2")
	if err != nil || got.Handle != "acme-2" || got.Revision != 3 {
		t.Fatalf("SetHandle = %+v, %v", got, err)
	}
	if evs, _ := st.ListBus(ctx, seq, []string{"workspace.updated"}, 10); len(evs) != 1 {
		t.Fatalf("SetHandle must emit one workspace.updated, got %d", len(evs))
	}
	if _, err := svc.SetHandle(ctx, own.ID, "-"); !errors.Is(err, workspaces.ErrHandle) {
		t.Fatalf("SetHandle bad: %v", err)
	}
	if _, err := svc.SetHandle(ctx, "ws_nope", "abc"); !errors.Is(err, workspaces.ErrNotFound) {
		t.Fatalf("SetHandle missing: %v", err)
	}
}

func TestAddCreateAndGuards(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	root := t.TempDir()
	svc := workspaces.New(st).WithRoot(root)

	missing := filepath.Join(root, "fresh")
	if _, err := svc.AddWith(ctx, workspaces.AddOpts{Path: missing, Name: "fresh", Create: true}); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(missing); err != nil || !st.IsDir() {
		t.Fatalf("mkdir: %v %v", st, err)
	}
	seq := mustSeq(t, st)
	if _, err := svc.AddWith(ctx, workspaces.AddOpts{Path: missing, Name: "fresh", Create: true}); err != nil {
		t.Fatal(err)
	}
	if got := mustSeq(t, st); got != seq {
		t.Fatalf("bus grew on idempotent create: %v", busTopics(t, st, seq))
	}

	inside := filepath.Join(missing, "nested")
	if _, err := svc.AddWith(ctx, workspaces.AddOpts{Path: inside, Name: "nested", Create: true}); !errors.Is(err, workspaces.ErrNested) {
		t.Fatalf("nested: %v", err)
	}

	pathless, err := svc.AddWith(ctx, workspaces.AddOpts{Name: "reports", Create: true})
	if err != nil {
		t.Fatal(err)
	}
	if pathless.Path != filepath.Join(root, "reports") {
		t.Fatalf("pathless path %s", pathless.Path)
	}

	bare := workspaces.New(st)
	if _, err := bare.AddWith(ctx, workspaces.AddOpts{Name: "x", Create: true}); !errors.Is(err, workspaces.ErrNoRoot) {
		t.Fatalf("no root: %v", err)
	}

	filePath := filepath.Join(root, "not-a-dir")
	writeFile(t, filePath, "x")
	if _, err := svc.AddWith(ctx, workspaces.AddOpts{Path: filepath.Join(filePath, "sub"), Name: "bad", Create: true}); !errors.Is(err, workspaces.ErrAncestorFile) {
		t.Fatalf("ancestor file: %v", err)
	}

	child := filepath.Join(root, "child")
	if _, err := svc.AddWith(ctx, workspaces.AddOpts{Path: child, Name: "child", Create: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AddWith(ctx, workspaces.AddOpts{Path: root, Name: "parent"}); !errors.Is(err, workspaces.ErrContains) {
		t.Fatalf("contains: %v", err)
	}
}

func TestPatchWritesTrebiYAML(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)
	root := t.TempDir()
	ws, err := svc.Add(ctx, root, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	on := true
	got, err := svc.Patch(ctx, ws.ID, workspaces.Patch{GitEnabled: &on})
	if err != nil {
		t.Fatal(err)
	}
	if !got.GitEnabled || got.Revision != 2 {
		t.Fatalf("%+v", got)
	}
	data, err := os.ReadFile(filepath.Join(root, "trebi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "git_enabled: true") || !strings.Contains(string(data), "name: alpha") {
		t.Fatalf("yaml: %s", data)
	}

	if err := os.Chmod(root, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o755) })
	name := "blocked"
	if _, err := svc.Patch(ctx, ws.ID, workspaces.Patch{Name: &name}); err == nil {
		t.Fatal("want file-write error")
	}
	cur, err := svc.Get(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Name != "alpha" {
		t.Fatalf("registry changed after file failure: %s", cur.Name)
	}
}

func TestRemoveNotFound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)

	seq := mustSeq(t, st)
	err := svc.Remove(ctx, "ws_nope", false)
	if !errors.Is(err, workspaces.ErrNotFound) {
		t.Fatalf("err=%v want ErrNotFound", err)
	}
	if got := mustSeq(t, st); got != seq {
		t.Fatalf("bus grew on not-found remove: %v", busTopics(t, st, seq))
	}
}

func openTest(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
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

func busTopics(t *testing.T, st *store.Store, after int64) []string {
	t.Helper()
	evs, err := st.ListBus(context.Background(), after, nil, 100)
	if err != nil {
		t.Fatal(err)
	}
	var topics []string
	for _, ev := range evs {
		topics = append(topics, ev.Topic+":"+ev.ID)
	}
	return topics
}

func mustSeq(t *testing.T, st *store.Store) int64 {
	t.Helper()
	var v sql.NullInt64
	err := st.DB().QueryRowContext(context.Background(), `SELECT MAX(seq) FROM event_log`).Scan(&v)
	if err != nil {
		t.Fatal(err)
	}
	if !v.Valid {
		return 0
	}
	return v.Int64
}

func TestWorkspaceSenderName(t *testing.T) {
	t.Parallel()
	nick, blank := "Ellis", "  "
	cases := []struct {
		ws   workspaces.Workspace
		want string
	}{
		{workspaces.Workspace{Name: "ocral"}, "ocral"},
		{workspaces.Workspace{Name: "ocral", Assistant: &blank}, "ocral"},
		{workspaces.Workspace{Name: "ocral", Assistant: &nick}, "Ellis"},
	}
	for _, tc := range cases {
		if got := tc.ws.SenderName(); got != tc.want {
			t.Errorf("SenderName(%+v) = %q, want %q", tc.ws, got, tc.want)
		}
	}
}

// indexedID returns the index ID of name. It fails when the file at path
// does not start its frontmatter with the same ID.
func indexedID(ctx context.Context, t *testing.T, svc *workspaces.Service, wsID, name, path string) string {
	t.Helper()
	row, err := svc.JobByName(ctx, wsID, name)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(data), "---\nid: "+row.ID+"\n") {
		t.Fatalf("%s: file does not start with id %s:\n%s", name, row.ID, data)
	}
	return row.ID
}

func TestRebuildIndexFolder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "agents", "cmo", "AGENT.md"), "---\nharness: claude\n---\n\nLead.\n")
	jobPath := filepath.Join(root, "agents", "cmo", "a", "JOB.md")
	writeFile(t, jobPath, "---\nharness: claude\nfolder: SEO\n---\n\nA.\n")
	ws, err := svc.Add(ctx, root, "demo")
	if err != nil {
		t.Fatal(err)
	}
	row, err := svc.JobByName(ctx, ws.ID, "cmo/a")
	if err != nil {
		t.Fatal(err)
	}
	if row.Folder != "SEO" {
		t.Fatalf("folder=%q want SEO", row.Folder)
	}

	seq := mustSeq(t, st)
	writeFile(t, jobPath, "---\nid: "+row.ID+"\nharness: claude\nfolder: Growth\n---\n\nA.\n")
	if err := svc.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if topics := busTopics(t, st, seq); len(topics) != 1 || topics[0] != "job.updated:"+row.ID {
		t.Fatalf("topics=%v want [job.updated:%s]", topics, row.ID)
	}
	row, err = svc.JobByName(ctx, ws.ID, "cmo/a")
	if err != nil {
		t.Fatal(err)
	}
	if row.Folder != "Growth" {
		t.Fatalf("folder=%q want Growth", row.Folder)
	}

	seq = mustSeq(t, st)
	if err := svc.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if got := mustSeq(t, st); got != seq {
		t.Fatalf("bus grew on no-op rebuild: %v", busTopics(t, st, seq))
	}
}

func TestPatchHandle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)
	ws, err := svc.AddWith(ctx, workspaces.AddOpts{Path: t.TempDir(), Name: "Reports"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := svc.AddWith(ctx, workspaces.AddOpts{Path: t.TempDir(), Name: "Other", Handle: "taken"})
	if err != nil {
		t.Fatal(err)
	}
	h := func(v string) workspaces.Patch { return workspaces.Patch{Handle: &v} }

	got, err := svc.Patch(ctx, ws.ID, h("mine"))
	if err != nil || got.Handle != "mine" {
		t.Fatalf("patch handle = %+v, %v", got, err)
	}
	if _, err := svc.Patch(ctx, ws.ID, h("Bad!")); !errors.Is(err, workspaces.ErrHandle) {
		t.Fatalf("bad handle: %v", err)
	}
	if taken, _ := svc.HandleTaken(ctx, "taken", ws.ID); !taken {
		t.Fatal("taken handle not reported")
	}
	if taken, _ := svc.HandleTaken(ctx, "taken", other.ID); taken {
		t.Fatal("own handle reported as taken")
	}

	if _, err := st.DB().ExecContext(ctx, `INSERT INTO email_addresses (workspace_id, local_part, domain, created_at)
		VALUES (?, 'mine-01', 'in.example.com', 't')`, ws.ID); err != nil {
		t.Fatal(err)
	}
	if has, _ := svc.HasAddress(ctx, ws.ID); !has {
		t.Fatal("HasAddress false")
	}
	if _, err := svc.Patch(ctx, ws.ID, h("later")); !errors.Is(err, workspaces.ErrHandleLocked) {
		t.Fatalf("locked: %v", err)
	}
}

const agentMD = "---\ndescription: Test agent.\n---\n\nLead.\n"

func TestIndexArchivedAt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, _, ws := archiveFixture(t)
	now := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	if _, err := svc.SetArchived(ctx, ws, archiveRow(t, svc, ws, "boss/a"), true, now); err != nil {
		t.Fatal(err)
	}
	a := archiveRow(t, svc, ws, "boss/a")
	if a.ArchivedAt != "2026-11-18T10:00:00Z" || !a.Archived() || a.EffectiveArchivedAt() != a.ArchivedAt {
		t.Fatalf("own archive: %+v", a)
	}
	if b := archiveRow(t, svc, ws, "boss/b"); b.Archived() {
		t.Fatalf("sibling archived: %+v", b)
	}
	res, err := svc.SetArchived(ctx, ws, archiveRow(t, svc, ws, "boss"), true, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	b := archiveRow(t, svc, ws, "boss/b")
	if b.ArchivedAt != "" || b.OwnerArchivedAt != "2026-11-18T11:00:00Z" || !b.Archived() || b.EffectiveArchivedAt() != b.OwnerArchivedAt {
		t.Fatalf("inherited archive: %+v", b)
	}
	if a = archiveRow(t, svc, ws, "boss/a"); a.EffectiveArchivedAt() != "2026-11-18T10:00:00Z" {
		t.Fatalf("own time must win: %+v", a)
	}
	// The agent and the job with no own flag change state; job a does not.
	if len(res.JobIDs) != 2 || len(res.Jobs) != 3 {
		t.Fatalf("result: %+v", res)
	}
	if peer := archiveRow(t, svc, ws, "peer"); peer.Archived() {
		t.Fatalf("peer archived: %+v", peer)
	}
}

func TestIndexArchiveBusAttrs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, st, ws := archiveFixture(t)
	now := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	// frames returns topic:name:archived for each frame after seq.
	frames := func(after int64) map[string]string {
		evs, err := st.ListBus(ctx, after, nil, 100)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, ev := range evs {
			var attrs map[string]string
			if err := json.Unmarshal(ev.Attrs, &attrs); err != nil {
				t.Fatal(err)
			}
			name := attrs["job_name"]
			if name == "" {
				name = attrs["agent_name"]
			}
			out[ev.Topic+":"+name] = attrs["archived"] + "|" + attrs["archived_at"]
		}
		return out
	}
	check := func(label string, got, want map[string]string) {
		t.Helper()
		if !maps.Equal(got, want) {
			t.Fatalf("%s: got %v want %v", label, got, want)
		}
	}

	seq := mustSeq(t, st)
	if _, err := svc.SetArchived(ctx, ws, archiveRow(t, svc, ws, "boss/a"), true, now); err != nil {
		t.Fatal(err)
	}
	check("job archive", frames(seq), map[string]string{"job.updated:boss/a": "true|2026-11-18T10:00:00Z"})

	seq = mustSeq(t, st)
	if _, err := svc.SetArchived(ctx, ws, archiveRow(t, svc, ws, "boss"), true, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Job a has its own flag, so its state does not change.
	check("agent archive", frames(seq), map[string]string{
		"agent.updated:boss": "true|2026-11-18T11:00:00Z",
		"job.updated:boss/b": "true|2026-11-18T11:00:00Z",
		"job.updated:boss/a": "|",
	})

	seq = mustSeq(t, st)
	if _, err := svc.SetArchived(ctx, ws, archiveRow(t, svc, ws, "boss"), false, now); err != nil {
		t.Fatal(err)
	}
	check("agent unarchive", frames(seq), map[string]string{
		"agent.updated:boss": "false|",
		"job.updated:boss/b": "false|",
		"job.updated:boss/a": "|",
	})

	// An edit with no change of archive state has no archived attr.
	seq = mustSeq(t, st)
	peer := archiveRow(t, svc, ws, "peer")
	writeFile(t, peer.Path, strings.Replace(mustRead(t, peer.Path), "Lead.", "Lead more.", 1))
	if err := svc.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	check("plain edit", frames(seq), map[string]string{"agent.updated:peer": "|"})

	seq = mustSeq(t, st)
	if _, err := svc.SetArchived(ctx, ws, archiveRow(t, svc, ws, "boss/a"), false, now); err != nil {
		t.Fatal(err)
	}
	check("job unarchive", frames(seq), map[string]string{"job.updated:boss/a": "false|"})
}

func TestTriggerJobsSkipsArchived(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, _, ws := archiveFixture(t)
	now := time.Now()
	// peer gets its own job; a is archived; boss/b is archived through boss.
	if _, err := svc.SetArchived(ctx, ws, archiveRow(t, svc, ws, "boss/a"), true, now); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetArchived(ctx, ws, archiveRow(t, svc, ws, "boss"), true, now); err != nil {
		t.Fatal(err)
	}
	rows, err := svc.TriggerJobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range rows {
		names = append(names, r.Name)
	}
	if !slices.Equal(names, []string{"peer"}) {
		t.Fatalf("trigger jobs = %v", names)
	}
	if all, _ := svc.ListJobs(ctx, ws.ID); len(all) != 4 {
		t.Fatalf("ListJobs must keep archived rows: %d", len(all))
	}
}

// archiveFixture holds the agents boss and peer. boss owns the jobs a and b.
func archiveFixture(t *testing.T) (*workspaces.Service, *store.Store, *workspaces.Workspace) {
	t.Helper()
	st := openTest(t)
	svc := workspaces.New(st)
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "agents/boss/AGENT.md"), agentMD)
	writeFile(t, filepath.Join(root, "agents/boss/a/JOB.md"), jobMD)
	writeFile(t, filepath.Join(root, "agents/boss/b/JOB.md"), jobMD)
	writeFile(t, filepath.Join(root, "agents/peer/AGENT.md"), agentMD)
	ws, err := svc.Add(context.Background(), root, "arch")
	if err != nil {
		t.Fatal(err)
	}
	return svc, st, ws
}

func archiveRow(t *testing.T, svc *workspaces.Service, ws *workspaces.Workspace, name string) workspaces.JobRow {
	t.Helper()
	row, err := svc.JobByName(context.Background(), ws.ID, name)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return *row
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestAssistantHasTriggers: an assistant block with a triggers key is
// reported for the doctor, and the override still reads.
func TestAssistantHasTriggers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc := workspaces.New(openTest(t))
	root := t.TempDir()
	ws, err := svc.Add(ctx, root, "demo")
	if err != nil {
		t.Fatal(err)
	}
	with := "assistant:\n  harness: fake\n  triggers:\n    - event: tick\n"
	writeFile(t, filepath.Join(root, "trebi.yaml"), with)
	if !workspaces.AssistantHasTriggers([]byte(with)) {
		t.Fatal("triggers key not found")
	}
	if ov, _, err := svc.AssistantOverride(ctx, ws.ID); err != nil || ov.Harness == nil || *ov.Harness != "fake" {
		t.Fatalf("override = %+v, %v", ov, err)
	}
	if workspaces.AssistantHasTriggers([]byte("assistant:\n  harness: fake\n")) || workspaces.AssistantHasTriggers(nil) {
		t.Fatal("false positive")
	}
}

// TestRouteRows: two workspaces give two rows, an archived workspace gives
// none, and a broken file gives a row with one invalid_route problem.
func TestRouteRows(t *testing.T) {
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)
	var ids []string
	for _, name := range []string{"one", "two", "old"} {
		root := t.TempDir()
		routingtest.Write(t, root, "gmail-2", routing.File{Routes: []routing.Route{{Agent: "a", Gets: routing.GetsEveryMessage}}})
		ws, err := svc.Add(ctx, root, name)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, ws.ID)
		if name == "two" {
			routingtest.WriteRaw(t, root, "gmail-2", "routes:\n  - gets: maybe\n    agent: a\n")
		}
	}
	if _, err := st.DB().ExecContext(ctx, `UPDATE workspaces SET archived_at=? WHERE id=?`, time.Now().UTC().Format(time.RFC3339), ids[2]); err != nil {
		t.Fatal(err)
	}
	rows, err := svc.RouteRows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	for _, r := range rows {
		bad := r.WorkspaceID == ids[1]
		if r.File.Connection != "gmail-2" || (len(r.File.Problems) == 1) != bad || (bad && r.File.Problems[0].Code != routing.CodeInvalidRoute) {
			t.Fatalf("row = %+v", r)
		}
	}
}

// TestRouteTargets: an agent, a job of the agent, and an archived job are
// targets. A job outside an agent is not.
func TestRouteTargets(t *testing.T) {
	ctx := context.Background()
	svc := workspaces.New(openTest(t))
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "agents", "ops", "AGENT.md"), "---\ndescription: Test agent.\nharness: fake\n---\n\nOps.\n")
	writeFile(t, filepath.Join(root, "agents", "ops", "digest", "JOB.md"), "---\nharness: fake\n---\n\nDo work.\n")
	writeFile(t, filepath.Join(root, "agents", "ops", "old", "JOB.md"), "---\nharness: fake\narchived_at: 2026-01-01T00:00:00Z\n---\n\nDo work.\n")
	writeFile(t, filepath.Join(root, "loose", "JOB.md"), "---\nharness: fake\n---\n\nDo work.\n")
	ws, err := svc.Add(ctx, root, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	got, err := svc.RouteTargets(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got["ops"].Kind != "agent" || got["ops/digest"].Kind != "job" || !got["ops/old"].Archived || got[routing.Assistant].Kind != routing.Assistant {
		t.Fatalf("targets = %+v", got)
	}
	for name := range got {
		if strings.Contains(name, "loose") {
			t.Fatalf("job outside an agent is a target: %s", name)
		}
	}
}

// TestEnsureRouteIDs: an index rebuild writes ids into a routes file that has
// none and emits one routing.updated. A second rebuild writes nothing.
func TestEnsureRouteIDs(t *testing.T) {
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)
	root := t.TempDir()
	path := routingtest.WriteRaw(t, root, "gmail", "routes:\n  - agent: a\n  - agent: b\n")
	ws, err := svc.Add(ctx, root, "demo")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := svc.RebuildIndex(ctx, ws); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "id: rt_"); n != 2 {
		t.Fatalf("ids = %d in %s", n, data)
	}
	n := 0
	for _, topic := range busTopics(t, st, 0) {
		if strings.HasPrefix(topic, "routing.updated:") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("routing.updated frames = %d, want 1", n)
	}
}

func TestSetHandleWakesStream(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)
	ws, err := svc.AddWith(ctx, workspaces.AddOpts{Path: t.TempDir(), Name: "Wake"})
	if err != nil {
		t.Fatal(err)
	}
	wake := st.BusWake()
	if _, err := svc.SetHandle(ctx, ws.ID, "wake-two"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-wake:
	default:
		t.Fatal("SetHandle did not wake the bus")
	}
}

func TestFindJob(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)
	ins := func(id, ws, name, kind, retired string) {
		t.Helper()
		var r any
		if retired != "" {
			r = retired
		}
		if _, err := st.DB().Exec(`INSERT INTO job_index (id, workspace_id, name, path, kind, active, updated_at, retired_at)
			VALUES (?,?,?,?,?,1,'2026-01-01T00:00:00Z',?)`, id, ws, name, "/x/"+name, kind, r); err != nil {
			t.Fatal(err)
		}
	}
	ins("j1", "wsA", "beta", "job", "")
	ins("j2", "wsB", "alpha", "job", "")
	ins("j3", "wsA", "alpha", "agent", "")
	ins("j4", "wsA", "gone", "job", "2026-01-02T00:00:00Z")

	tests := []struct {
		name         string
		ws, ref, knd string
		want         string // job id; empty = no row
	}{
		{"by id", "wsA", "j1", "", "j1"},
		{"by name", "wsA", "beta", "", "j1"},
		{"id of other workspace", "wsB", "j1", "", ""},
		{"no workspace, by id", "", "j2", "", "j2"},
		{"kind filter", "wsA", "alpha", "agent", "j3"},
		{"kind filter no match", "wsB", "alpha", "agent", ""},
		{"retired row", "wsA", "gone", "", ""},
		{"same name, no workspace: first by name", "", "alpha", "", "j2"},
	}
	for _, tt := range tests {
		row, err := svc.FindJob(ctx, tt.ws, tt.ref, tt.knd)
		if tt.want == "" {
			if !errors.Is(err, sql.ErrNoRows) {
				t.Errorf("%s: row %+v err %v, want ErrNoRows", tt.name, row, err)
			}
			continue
		}
		if err != nil || row.ID != tt.want {
			t.Errorf("%s: row %+v err %v, want %s", tt.name, row, err, tt.want)
		}
	}
}

func TestAddWithAdmins(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		existing string // trebi.yaml before the add; empty is a new folder
		admins   []string
		want     []string
		wantErr  error
	}{
		{name: "new file writes admins", admins: []string{"a@example.com"}, want: []string{"a@example.com"}},
		{name: "normalize", admins: []string{" A@Example.com ", "a@example.com", "b@example.com", ""}, want: []string{"a@example.com", "b@example.com"}},
		{name: "empty list is allowed", admins: nil, want: []string{}},
		{name: "existing file merges", existing: "id: ws_keep\nname: keep\ngit_enabled: false\nadmins: [x@example.com]\n",
			admins: []string{"Y@example.com", "x@example.com"}, want: []string{"x@example.com", "y@example.com"}},
		{name: "existing file stays with no admins", existing: "id: ws_keep\nname: keep\ngit_enabled: false\nadmins: [x@example.com]\n",
			want: []string{"x@example.com"}},
		{name: "token", admins: []string{"admins"}, wantErr: workspaces.ErrAdminInvalid},
		{name: "contact token", admins: []string{"contact"}, wantErr: workspaces.ErrAdminInvalid},
		{name: "domain", admins: []string{"@example.com"}, wantErr: workspaces.ErrAdminInvalid},
		{name: "display name", admins: []string{"Ann <a@example.com>"}, wantErr: workspaces.ErrAdminInvalid},
		{name: "two addresses", admins: []string{"a@example.com, b@example.com"}, wantErr: workspaces.ErrAdminInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc := workspaces.New(openTest(t))
			root := t.TempDir()
			if tc.existing != "" {
				writeFile(t, filepath.Join(root, "trebi.yaml"), tc.existing)
			}
			ws, err := svc.AddWith(ctx, workspaces.AddOpts{Path: root, Name: "alpha", Admins: tc.admins})
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				if _, statErr := os.Stat(filepath.Join(root, "trebi.yaml")); statErr == nil {
					t.Fatal("trebi.yaml written on error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(ws.Admins, tc.want) {
				t.Fatalf("reply admins = %v, want %v", ws.Admins, tc.want)
			}
			got, err := svc.Get(ctx, ws.ID)
			if err != nil || !slices.Equal(got.Admins, tc.want) {
				t.Fatalf("stored admins = %v (%v), want %v", got.Admins, err, tc.want)
			}
		})
	}
}

func TestWorkspaceJSONAdmins(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc := workspaces.New(openTest(t))
	ws, err := svc.Add(ctx, t.TempDir(), "alpha")
	if err != nil {
		t.Fatal(err)
	}
	got, err := svc.Get(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(got)
	if err != nil || !strings.Contains(string(b), `"admins":[]`) {
		t.Fatalf("json %s (%v)", b, err)
	}
}

func TestPatchAdmins(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)
	root := t.TempDir()
	ws, err := svc.AddWith(ctx, workspaces.AddOpts{Path: root, Name: "alpha", Admins: []string{"a@example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	alerts := notify.Alerts{To: []string{"c@example.com"}, Levels: notify.Levels{Off: []string{"updates"}}}
	allow := []string{"ext@example.com"}
	if _, err := svc.Patch(ctx, ws.ID, workspaces.Patch{Alerts: &alerts, Contacts: &allow}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		admins  []string
		wantErr error
	}{
		{"empty list", []string{}, workspaces.ErrAdminsRequired},
		{"blank values", []string{" "}, workspaces.ErrAdminsRequired},
		{"invalid", []string{"nope"}, workspaces.ErrAdminInvalid},
		{"token", []string{"admins"}, workspaces.ErrAdminInvalid},
	} {
		if _, err := svc.Patch(ctx, ws.ID, workspaces.Patch{Admins: &tc.admins}); !errors.Is(err, tc.wantErr) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.wantErr)
		}
	}
	if cur, _ := svc.Get(ctx, ws.ID); !slices.Equal(cur.Admins, []string{"a@example.com"}) {
		t.Fatalf("a refused patch changed the admins: %v", cur.Admins)
	}

	seq := mustSeq(t, st)
	next := []string{"B@example.com", "a@example.com"}
	got, err := svc.Patch(ctx, ws.ID, workspaces.Patch{Admins: &next})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Admins, []string{"b@example.com", "a@example.com"}) {
		t.Fatalf("admins = %v", got.Admins)
	}
	if got.Alerts == nil || !reflect.DeepEqual(*got.Alerts, alerts) || !slices.Equal(got.Contacts, allow) {
		t.Fatalf("other blocks lost: alerts %v contacts %v", got.Alerts, got.Contacts)
	}
	evs, err := st.ListBus(ctx, seq, []string{"workspace.updated"}, 10)
	if err != nil || len(evs) != 1 {
		t.Fatalf("bus %d %v", len(evs), err)
	}
	// A patch of another key keeps the admins.
	name := "beta"
	if got, err = svc.Patch(ctx, ws.ID, workspaces.Patch{Name: &name}); err != nil || !slices.Equal(got.Admins, []string{"b@example.com", "a@example.com"}) {
		t.Fatalf("rename lost admins: %+v %v", got, err)
	}
}

func TestPatchAlerts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)
	root := t.TempDir()
	ws, err := svc.AddWith(ctx, workspaces.AddOpts{Path: root, Name: "alpha", Admins: []string{"a@example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	if ws.Alerts != nil {
		t.Fatalf("fresh workspace has alerts: %+v", ws.Alerts)
	}
	set := notify.Alerts{To: []string{"c@example.com"}, Levels: notify.Levels{Off: []string{"usage"}}}
	got, err := svc.Patch(ctx, ws.ID, workspaces.Patch{Alerts: &set})
	if err != nil || got.Alerts == nil || !reflect.DeepEqual(*got.Alerts, set) {
		t.Fatalf("set: %+v %v", got, err)
	}
	// A route patch keeps the alerts block, and the admins patch too.
	steps := []notify.Step{{Via: "email"}}
	if _, err := svc.Patch(ctx, ws.ID, workspaces.Patch{Notify: &steps}); err != nil {
		t.Fatal(err)
	}
	admins := []string{"b@example.com"}
	if _, err := svc.Patch(ctx, ws.ID, workspaces.Patch{Admins: &admins}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "trebi.yaml"))
	if err != nil || !strings.Contains(string(raw), "alerts:") || !strings.Contains(string(raw), "c@example.com") {
		t.Fatalf("trebi.yaml lost the alerts: %s %v", raw, err)
	}
	route, rset, alerts, aset, err := svc.Route(ws)
	if err != nil || !rset || len(route) != 1 || !aset || !reflect.DeepEqual(alerts, set) {
		t.Fatalf("route: %v %v %+v %v %v", route, rset, alerts, aset, err)
	}
	got, err = svc.Patch(ctx, ws.ID, workspaces.Patch{ClearAlerts: true})
	if err != nil || got.Alerts != nil {
		t.Fatalf("clear: %+v %v", got, err)
	}
	if raw, _ = os.ReadFile(filepath.Join(root, "trebi.yaml")); strings.Contains(string(raw), "alerts:") {
		t.Fatalf("alerts key stays: %s", raw)
	}
}

func TestTrebiYAMLOldContactKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)
	root := t.TempDir()
	ws, err := svc.AddWith(ctx, workspaces.AddOpts{Path: root, Name: "alpha", Admins: []string{"a@example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "trebi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "trebi.yaml"), append(raw, []byte("contact: [x@example.com]\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, err := svc.Route(ws); err == nil || !strings.Contains(err.Error(), "contact: moved to alerts.to") {
		t.Fatalf("err = %v", err)
	}
}

func TestAdminsOf(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)
	add := func(name string, admins ...string) *workspaces.Workspace {
		t.Helper()
		ws, err := svc.AddWith(ctx, workspaces.AddOpts{Path: t.TempDir(), Name: name, Admins: admins})
		if err != nil {
			t.Fatal(err)
		}
		return ws
	}
	a := add("a", "x@example.com", "shared@example.com")
	b := add("b", "shared@example.com", "y@example.com")
	gone := add("gone", "gone@example.com")
	add("empty")
	if _, err := st.DB().ExecContext(ctx, `UPDATE workspaces SET orphaned=1 WHERE id=?`, gone.ID); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		ids  []string
		want []string
	}{
		{"nil ids give every live workspace", nil, []string{"x@example.com", "shared@example.com", "y@example.com"}},
		{"order of the ids", []string{b.ID, a.ID}, []string{"shared@example.com", "y@example.com", "x@example.com"}},
		{"one workspace", []string{b.ID}, []string{"shared@example.com", "y@example.com"}},
		{"unknown id", []string{"ws_none"}, nil},
	} {
		got, err := svc.AdminsOf(ctx, tc.ids)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v (%v), want %v", tc.name, got, err, tc.want)
		}
	}
}

func TestPeoplePatchRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := openTest(t)
	svc := workspaces.New(st)
	root := t.TempDir()
	ws, err := svc.AddWith(ctx, workspaces.AddOpts{Path: root, Name: "home", Admins: []string{"fritz@example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string][]audience.Person{
		"no name":   {{IDs: []string{"a@example.com"}}},
		"same name": {{Name: "Emma", IDs: []string{"a@example.com"}}, {Name: "emma", IDs: []string{"b@example.com"}}},
		"domain":    {{Name: "Emma", IDs: []string{"@example.com"}}},
		"keyword":   {{Name: "Emma", IDs: []string{"admins"}}},
		"bad id":    {{Name: "Emma", IDs: []string{"not an id"}}},
	} {
		if _, err := svc.Patch(ctx, ws.ID, workspaces.Patch{People: &bad}); !errors.Is(err, workspaces.ErrPeopleInvalid) {
			t.Errorf("%s: err = %v, want ErrPeopleInvalid", name, err)
		}
	}
	people := []audience.Person{
		{Name: " Fritz ", IDs: []string{"whatsapp:5511@s.whatsapp.net", "whatsapp:11@lid", "Fritz@Example.com"}},
		{Name: "Emma", IDs: []string{"whatsapp:22@lid"}},
	}
	got, err := svc.Patch(ctx, ws.ID, workspaces.Patch{People: &people})
	if err != nil {
		t.Fatal(err)
	}
	want := []audience.Person{
		{Name: "Fritz", IDs: []string{"whatsapp:5511@s.whatsapp.net", "whatsapp:11@lid", "fritz@example.com"}},
		{Name: "Emma", IDs: []string{"whatsapp:22@lid"}},
	}
	if !reflect.DeepEqual(got.People, want) {
		t.Fatalf("people = %+v", got.People)
	}
	raw, err := os.ReadFile(filepath.Join(root, "trebi.yaml"))
	if err != nil || !strings.Contains(string(raw), "people:") || !strings.Contains(string(raw), "whatsapp:22@lid") {
		t.Fatalf("trebi.yaml:\n%s (err %v)", raw, err)
	}
	persons, admins, err := svc.PeopleOf(ctx, ws.ID)
	if err != nil || !reflect.DeepEqual(persons, want) || !slices.Equal(admins, []string{"fritz@example.com"}) {
		t.Fatalf("PeopleOf: %+v %v (err %v)", persons, admins, err)
	}
	name := "Home"
	if got, err = svc.Patch(ctx, ws.ID, workspaces.Patch{Name: &name}); err != nil || len(got.People) != 2 {
		t.Fatalf("a name patch dropped the people: %+v (err %v)", got.People, err)
	}
	if got, err = svc.Patch(ctx, ws.ID, workspaces.Patch{ClearPeople: true}); err != nil || got.People != nil {
		t.Fatalf("clear: %+v (err %v)", got.People, err)
	}
}

// TestRelatedOnResolution proves the job key wins, an owned job with no key
// takes the agent key, and no key gives true.
func TestRelatedOnResolution(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc, wsID, _ := wakeFixture(t, map[string]string{
		"agents/cmo/AGENT.md":    "---\ndescription: Test agent.\nrelated: false\n---\n\nLead.\n",
		"agents/cmo/duty/JOB.md": jobMD,
		"agents/cmo/on/JOB.md":   "---\nharness: claude\nrelated: true\n---\n\nDo.\n",
		"alpha/JOB.md":           jobMD,
		"agents/ceo/AGENT.md":    "---\ndescription: Other.\n---\n\nLead.\n",
	})
	cases := map[string]bool{"cmo": false, "cmo/duty": false, "cmo/on": true, "/alpha": true, "ceo": true}
	for name, want := range cases {
		row, err := svc.JobByName(ctx, wsID, name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := svc.RelatedOn(ctx, wsID, row.ID); got != want {
			t.Fatalf("%s: RelatedOn = %v, want %v", name, got, want)
		}
	}
	if !svc.RelatedOn(ctx, wsID, "job_missing") {
		t.Fatal("missing owner must give true")
	}
}
