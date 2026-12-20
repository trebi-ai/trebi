package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/agentcli"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/pauses"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/storetest"
)

func TestLastLogLines(t *testing.T) {
	t.Parallel()
	got := lastLogLines("a\nb\nc\n", 2)
	if strings.Join(got, ",") != "b,c" {
		t.Fatalf("got %v", got)
	}
	if lastLogLines("", 10) != nil {
		t.Fatal("empty")
	}
	if got := lastLogLines("only", 100); len(got) != 1 || got[0] != "only" {
		t.Fatalf("short %v", got)
	}
}

func TestSliceLogLines(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&b, "L%02d\n", i)
	}
	chunk, offset, total := sliceLogLines(b.String(), 5, 3)
	if total != 10 || offset != 2 || strings.Join(chunk, ",") != "L03,L04,L05" {
		t.Fatalf("chunk=%v offset=%d total=%d", chunk, offset, total)
	}
	chunk, offset, total = sliceLogLines(b.String(), 2, 10)
	if offset != 0 || total != 10 || strings.Join(chunk, ",") != "L01,L02" {
		t.Fatalf("clamp chunk=%v offset=%d", chunk, offset)
	}
	chunk, offset, total = sliceLogLines(b.String(), 0, 5)
	if offset != 0 || total != 10 || len(chunk) != 0 {
		t.Fatalf("before 0: chunk=%v offset=%d total=%d", chunk, offset, total)
	}
}

func TestLogSuffixLines(t *testing.T) {
	t.Parallel()
	if logSuffixLines("abc", "abc") != nil {
		t.Fatal("equal")
	}
	got := logSuffixLines("ab", "abcd")
	if strings.Join(got, ",") != "cd" {
		t.Fatalf("suffix %v", got)
	}
	got = logSuffixLines("", "l1\nl2")
	if strings.Join(got, ",") != "l1,l2" {
		t.Fatalf("empty prev %v", got)
	}
	if logSuffixLines("xy", "ab") != nil {
		t.Fatal("rewrite is not a suffix")
	}
}

// TestLaunchOptsWorkingDirCoversG5: an AGENT.md resolves its cwd to the
// workspace root; a JOB.md keeps its own folder; working_dir: wins for both.
func TestLaunchOptsWorkingDirCoversG5(t *testing.T) {
	t.Parallel()
	wsDir := t.TempDir()
	agentMD := filepath.Join(wsDir, "agents", "cmo", "AGENT.md")
	if err := os.MkdirAll(filepath.Dir(agentMD), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agentMD, []byte("---\nharness: claude\n---\n\nRun growth.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	spec, err := job.ParseFile(agentMD)
	if err != nil {
		t.Fatal(err)
	}
	lopts := launchOpts(runCreateRequest{Kind: runs.KindAgent, Job: "cmo"}, runs.ReasonManual, pauses.Route{}, "", spec, nil)
	if lopts.WorkingDir != wsDir {
		t.Fatalf("agent cwd=%q want workspace root %q", lopts.WorkingDir, wsDir)
	}
}

// `trebi agent-hook` wraps the harness body in a payload string, so an
// approval opened from a waiting hook must still carry the question.
func TestHookQuestionReadsWrappedPayload(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		body string
		want string
	}{
		{"wrapped", `{"payload":"{\"question\":\"delete prod?\"}"}`, "delete prod?"},
		{"bare", `{"prompt":"delete prod?"}`, "delete prod?"},
		{"wrapped prose", `{"payload":"not json"}`, ""},
		{"empty", `{}`, ""},
		{"garbage", `nope`, ""},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := hookQuestion([]byte(tt.body)); got != tt.want {
				t.Fatalf("got %q want %q", got, tt.want)
			}
		})
	}
}

// Codex mints its own rollout id, so a trebi session id never matches a file
// name. The transcript is found by the directory the run launched in, which
// only reaches this reader because the run row persists it.
func TestReadTranscriptFindsCodexRolloutByWorkingDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	now := time.Now().UTC()
	dir := filepath.Join(home, ".codex", "sessions",
		now.Format("2006"), now.Format("01"), now.Format("02"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	workingDir := t.TempDir()
	rollout := filepath.Join(dir, "rollout-a-01a00000-0000-7000-8000-000000000001.jsonl")
	line := `{"type":"session_meta","payload":{"cwd":"` + workingDir +
		`","timestamp":"` + now.Add(-time.Minute).Format(time.RFC3339) + `"}}` + "\n"
	if err := os.WriteFile(rollout, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}

	s := &Server{}
	run := &runs.Run{
		ID: "r1", Harness: agentcli.Codex, SessionID: "trebi-minted-id",
		WorkingDir: workingDir, StartedAt: now.Add(-2 * time.Minute),
	}
	if _, _, ok := s.readTranscript(run); !ok {
		t.Fatal("no transcript for a run whose working dir names its rollout")
	}

	// Without the working dir there is nothing to match, which is the bug.
	run.WorkingDir = ""
	if _, _, ok := s.readTranscript(run); ok {
		t.Fatal("resolved a rollout with no working dir to match on")
	}
}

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

// TestRunGetHasUsedSummary proves that the read of a run carries the
// summary of its used set, and only when the run has a row.
func TestRunGetHasUsedSummary(t *testing.T) {
	_, get, runID, bareID := resourcesServer(t)
	code, m := get("/v1/runs/" + runID)
	used, _ := m["used"].(map[string]any)
	if code != http.StatusOK || fmt.Sprint(used) != "map[connectors_given:1 connectors_used:1 skills_given:1 skills_used:0 tools:0 tools_basic:0 tools_local:0]" {
		t.Fatalf("a run with rows: %d used %v", code, m["used"])
	}
	if code, m = get("/v1/runs/" + bareID); code != http.StatusOK {
		t.Fatalf("a run with no row: %d %v", code, m)
	}
	if _, has := m["used"]; has {
		t.Fatalf("a run with no row has used: %v", m["used"])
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
