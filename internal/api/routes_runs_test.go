package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/storetest"
)

// TestRunResourcesRoute proves the read of the resources of a run: the
// three lists with the fields of an item, and 404 for an unknown run.
func TestRunResourcesRoute(t *testing.T) {
	_, get, runID, _ := resourcesServer(t)
	code, m := get("/v1/runs/" + runID + "/resources")
	if code != http.StatusOK {
		t.Fatalf("resources = %d %v", code, m)
	}
	if m["run_id"] != runID {
		t.Fatalf("run_id %v", m["run_id"])
	}
	lists := map[string][]map[string]any{}
	for _, list := range []string{"skills", "connectors", "tools"} {
		items, _ := m[list].([]any)
		if len(items) != 1 {
			t.Fatalf("%s = %v, want one item", list, m[list])
		}
		lists[list] = make([]map[string]any, len(items))
		for i, it := range items {
			lists[list][i], _ = it.(map[string]any)
		}
	}
	if skill := lists["skills"][0]; skill["kind"] != "skill" || skill["name"] != "deploy" || skill["given"] != true || skill["used"] != false ||
		skill["count"] != float64(0) || skill["ref"] != "global/deploy" || skill["source"] != "trebi" {
		t.Fatalf("skill = %v", skill)
	}
	conn := lists["connectors"][0]
	ops, _ := conn["operations"].([]any)
	if conn["given"] != true || conn["used"] != true || conn["count"] != float64(2) || conn["how"] != "trebi" || conn["slug"] != "slack" ||
		len(ops) != 1 || fmt.Sprint(ops[0]) != "map[count:2 name:send]" {
		t.Fatalf("connector = %v", conn)
	}
	if tool := lists["tools"][0]; tool["given"] != true || tool["used"] != false || tool["count"] != float64(0) || tool["coverage"] != "workspace" {
		t.Fatalf("tool = %v", tool)
	}
	if sum := fmt.Sprint(m["summary"]); sum != "map[connectors_given:1 connectors_used:1 skills_given:1 skills_used:0 tools:0 tools_basic:0 tools_local:0]" {
		t.Fatalf("summary = %s", sum)
	}
	if code, m := get("/v1/runs/01UNKNOWN/resources"); code != http.StatusNotFound || fmt.Sprint(m["error"].(map[string]any)["code"]) != "not_found" {
		t.Fatalf("unknown run = %d %v", code, m)
	}
}

// resourcesServer is a server with two runs. The first has rows of
// resources: a skill, a connector, and a tool that its launch gave, and two
// sends of the run through Trebi. The second has no row.
func resourcesServer(t *testing.T) (s *Server, get func(path string) (int, map[string]any), runID, bareID string) {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s = New(st, Options{})
	ctx := t.Context()
	newRun := func() string {
		t.Helper()
		run, err := s.runs.Create(ctx, runs.CreateOpts{WorkspaceID: "ws_1", JobID: "jb_1", JobName: "ops/digest", Kind: runs.KindJob, Harness: "fake"})
		if err != nil {
			t.Fatal(err)
		}
		return run.ID
	}
	runID, bareID = newRun(), newRun()
	if _, err := st.DB().Exec(`INSERT INTO run_resources (run_id, part, kind, name, given, calls, how, exact, coverage, first_at, detail_json) VALUES
		(?, 'launch:1', 'skill', 'deploy', 1, 0, '', 0, '', NULL, '{"ref":"global/deploy","source":"trebi"}'),
		(?, 'launch:1', 'connector', 'con_1', 1, 0, '', 0, '', NULL, '{"id":"con_1","slug":"slack","title":"Slack"}'),
		(?, 'launch:1', 'tool', 'gh', 1, 0, '', 0, 'workspace', NULL, '{}')`, runID, runID, runID); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		s.runs.NoteThroughTrebi(ctx, runID, "con_1", "send")
	}
	h := s.Handler()
	get = func(path string) (int, map[string]any) {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		var m map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &m)
		return rec.Code, m
	}
	return s, get, runID, bareID
}
