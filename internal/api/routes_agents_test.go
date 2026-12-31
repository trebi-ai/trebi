package api_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/trebi-ai/trebi/internal/harness"
	"github.com/trebi-ai/trebi/internal/tools"
)

// TestAgentPowerAndLimits: the list and the single GET tell if a chat has a
// Power switch, and what is left on the harness that answers now.
func TestAgentPowerAndLimits(t *testing.T) {
	_, base, dir := startAPI(t)
	for name, patch := range map[string]map[string]any{
		"codex": {"enabled": true}, "claude": {"enabled": true, "backup": "codex"},
	} {
		if code, body, _ := doJSON(t, "PATCH", base+"/v1/harnesses/"+name, patch); code != 200 {
			t.Fatalf("%s: %d %v", name, code, body)
		}
	}
	wsDir := t.TempDir()
	for name, front := range map[string]string{
		"plain": "harness: claude", "strong": "harness: {name: claude, model: opus}\nchat_power: true", "none": "harness: codex",
		"off": "harness: claude\ndisabled: true",
	} {
		path := filepath.Join(wsDir, "agents", name, "AGENT.md")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("---\ndescription: Test agent.\n"+front+"\n---\n\nWork.\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	agents := base + "/v1/workspaces/" + addWorkspace(t, base, wsDir, "power-ws") + "/agents"
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	if _, err := st.DB().Exec(`INSERT INTO harness_state (name, auth_ok, updated_at) VALUES ('codex', 1, '')
		ON CONFLICT(name) DO UPDATE SET auth_ok = 1`); err != nil {
		t.Fatal(err)
	}
	reset := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	five := agentwire.LimitWindow{Key: agentwire.WindowFiveHour, Minutes: 300, UsedPercent: 12.4, ResetsAt: reset}
	week := agentwire.LimitWindow{Key: agentwire.WindowWeekly, Minutes: 10080, UsedPercent: 100.5}
	scoped := agentwire.LimitWindow{Key: agentwire.WindowWeekly, Scope: "opus", Minutes: 10080, UsedPercent: 70}
	below := agentwire.LimitWindow{Key: agentwire.WindowWeekly, Minutes: 10080, Below: 75}
	fiveLeft := map[string]any{"left_percent": 87.0, "resets_at": reset.Format(time.RFC3339)}
	for _, tc := range []struct {
		name, agent, harness string
		windows              []agentwire.LimitWindow
		paused               bool
		power                any
		limits               any
	}{
		{name: "exact limits", agent: "plain", harness: "claude", windows: []agentwire.LimitWindow{five, week, scoped}, power: true,
			limits: map[string]any{"five_hour": fiveLeft, "weekly": map[string]any{"left_percent": 0.0}}},
		{name: "one window, disabled agent", agent: "off", harness: "claude", windows: []agentwire.LimitWindow{five}, power: true,
			limits: map[string]any{"five_hour": fiveLeft}},
		{name: "an upper bound", agent: "plain", harness: "claude", windows: []agentwire.LimitWindow{five, below}, power: true},
		{name: "only a scoped window", agent: "plain", harness: "claude", windows: []agentwire.LimitWindow{scoped}, power: true},
		{name: "the agent has the power model", agent: "strong", harness: "codex", windows: []agentwire.LimitWindow{five}},
		{name: "no power model", agent: "none", harness: "claude", windows: []agentwire.LimitWindow{five}},
		{name: "the backup answers", agent: "plain", harness: "codex", windows: []agentwire.LimitWindow{five}, paused: true, power: true,
			limits: map[string]any{"five_hour": fiveLeft}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := st.DB().Exec(`DELETE FROM harness_usage`); err != nil {
				t.Fatal(err)
			}
			if err := harness.NewUsageStore(st).Record(t.Context(), tc.harness, agentwire.Limits{Windows: tc.windows}, harness.UsageSourceProbe, time.Now()); err != nil {
				t.Fatal(err)
			}
			if tc.paused {
				limitPause(t, st, "pse_limit", "claude")
			}
			_, one, _ := doJSON(t, "GET", agents+"/"+tc.agent, nil)
			_, page, _ := doJSON(t, "GET", agents, nil)
			list, _ := page["agents"].([]any)
			i := slices.IndexFunc(list, func(v any) bool { return v.(map[string]any)["name"] == tc.agent })
			if i < 0 {
				t.Fatalf("no agent in %v", page)
			}
			for from, got := range map[string]map[string]any{"get": one, "list": list[i].(map[string]any)} {
				if got["chat_power"] != (tc.agent == "strong") {
					t.Errorf("%s: chat_power %v", from, got["chat_power"])
				}
				if got["power_available"] != tc.power || !reflect.DeepEqual(got["limits"], tc.limits) {
					t.Errorf("%s: power %v limits %v, want %v %v", from, got["power_available"], got["limits"], tc.power, tc.limits)
				}
			}
		})
	}
}

// TestAgentPutLifecycle covers the H collection: PUT is the upsert, a bare
// create seeds AGENT.md plus the memory ledger, and list/show/patch carry the
// Part H payload fields.
func TestAgentPutLifecycle(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	wsID := addWorkspace(t, base, wsDir, "agent-crud")

	code, body, _ := doJSON(t, "PUT", base+"/v1/workspaces/"+wsID+"/agents/cmo", nil)
	if code != 400 || errCode(body) != "validation" || errDetails(body)["field"] != "description" {
		t.Fatalf("create with no description: %d %v want 400 details.field description", code, body)
	}
	code, body, _ = doJSON(t, "PUT", base+"/v1/workspaces/"+wsID+"/agents/cmo", map[string]any{"description": "a\nb"})
	if code != 400 || errDetails(body)["field"] != "description" {
		t.Fatalf("two-line description: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "PUT", base+"/v1/workspaces/"+wsID+"/agents/cmo", map[string]any{"description": "Growth plans and campaigns."})
	if code != 201 {
		t.Fatalf("bare create: %d %v", code, body)
	}
	if body["name"] != "cmo" {
		t.Fatalf("bare create names: %v", body)
	}
	seed, err := os.ReadFile(filepath.Join(wsDir, "agents", "cmo", "AGENT.md"))
	if err != nil || !strings.Contains(string(seed), "memory: true") {
		t.Fatalf("seeded AGENT.md wrong: %q %v", seed, err)
	}
	ledger, err := os.ReadFile(filepath.Join(wsDir, "agents", "cmo", "MEMORY.md"))
	if err != nil || !strings.Contains(string(ledger), "# Memory") {
		t.Fatalf("memory ledger not seeded: %q %v", ledger, err)
	}

	// Full replace on the existing agent; empty body must not wipe it.
	code, body, _ = doJSON(t, "PUT", base+"/v1/workspaces/"+wsID+"/agents/cmo", map[string]any{
		"content": "---\ndescription: Test agent.\nharness: fake\nmemory: true\n---\n\nRun growth.\n",
	})
	if code != 200 {
		t.Fatalf("full replace: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "PUT", base+"/v1/workspaces/"+wsID+"/agents/cmo", nil)
	if code != 400 || errCode(body) != "validation" {
		t.Fatalf("empty replace: %d %v want 400 validation", code, body)
	}
	for _, name := range []string{"Cmo", "bad_name", "-cmo"} {
		code, body, _ = doJSON(t, "PUT", base+"/v1/workspaces/"+wsID+"/agents/"+name, nil)
		if code != 400 || errCode(body) != "validation" {
			t.Errorf("name %q: %d %v want 400 validation", name, code, body)
		}
	}

	code, body, _ = doJSON(t, "GET", base+"/v1/workspaces/"+wsID+"/agents", nil)
	if code != 200 {
		t.Fatalf("list: %d %v", code, body)
	}
	items, _ := body["agents"].([]any)
	if len(items) != 1 {
		t.Fatalf("list items %d want 1: %v", len(items), body)
	}
	row, _ := items[0].(map[string]any)
	if row["name"] != "cmo" || row["memory"] != true {
		t.Fatalf("list row: %v", row)
	}
	if row["description"] != "Test agent." {
		t.Fatalf("list row description: %v", row["description"])
	}
	if team, _ := row["team"].(map[string]any); team["chains"] != true || team["can_ask"] != nil {
		t.Fatalf("list row team: %v", row["team"])
	}
	for query, want := range map[string]int{"test": 1, "TEST ledger": 1, "invoices": 0, "": 1} {
		code, body, _ = doJSON(t, "GET", base+"/v1/workspaces/"+wsID+"/agents?for="+url.QueryEscape(query), nil)
		if got, _ := body["agents"].([]any); code != 200 || len(got) != want {
			t.Fatalf("for=%q: %d %d agents want %d", query, code, len(got), want)
		}
		code, body, _ = doJSON(t, "GET", base+"/v1/agents?for="+url.QueryEscape(query), nil)
		if got, _ := body["agents"].([]any); code != 200 || len(got) != want {
			t.Fatalf("all for=%q: %d %d agents want %d", query, code, len(got), want)
		}
	}
	if _, ok := row["jobs"].([]any); ok {
		t.Fatalf("list row carries jobs before any owned job exists: %v", row)
	}

	code, body, _ = doJSON(t, "GET", base+"/v1/workspaces/"+wsID+"/agents/cmo", nil)
	if code != 200 {
		t.Fatalf("show: %d %v", code, body)
	}
	if body["markdown"] == "" || body["disabled"] != false || body["job_count"] != float64(0) {
		t.Fatalf("show payload: %v", body)
	}

	code, body, _ = doJSON(t, "PATCH", base+"/v1/workspaces/"+wsID+"/agents/cmo", map[string]any{
		"disabled": true,
	})
	if code != 200 || body["patched"] != true {
		t.Fatalf("patch: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/workspaces/"+wsID+"/agents/cmo", nil)
	if code != 200 || body["disabled"] != true {
		t.Fatalf("show after patch: %d %v", code, body)
	}

	code, body, _ = doJSON(t, "GET", base+"/v1/workspaces/"+wsID+"/agents/nope", nil)
	if code != 404 || errCode(body) != "not_found" {
		t.Fatalf("unknown agent: %d %v", code, body)
	}
}

// TestAgentDeleteCoversPurgeAndChildren: an agent with jobs needs
// move_jobs_to or purge. A move keeps the job IDs and folders; purge removes
// the whole tree. An agent with no jobs deletes behind the confirm gate.
func TestAgentDeleteCoversPurgeAndChildren(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	duty := filepath.Join(wsDir, "agents", "cmo", "duty", "JOB.md")
	if err := os.WriteFile(duty, []byte("---\nharness: fake\nfolder: SEO\n---\n\nDo the duty.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wsID := addWorkspace(t, base, wsDir, "agent-del")
	del := base + "/v1/workspaces/" + wsID + "/agents/cmo"

	code, body, _ := doJSON(t, "DELETE", del, nil)
	if code != 409 || errCode(body) != "conflict" || errDetails(body)["jobs"] != float64(1) {
		t.Fatalf("delete with jobs and no choice: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "DELETE", del+"?confirm=1&purge=1&move_jobs_to=ops", nil)
	if code != 400 || errCode(body) != "validation" {
		t.Fatalf("both choices: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "DELETE", del+"?confirm=1&move_jobs_to=cmo", nil)
	if code != 400 || errCode(body) != "validation" {
		t.Fatalf("move to self: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "DELETE", del+"?confirm=1&move_jobs_to=nope", nil)
	if code != 404 || errCode(body) != "not_found" {
		t.Fatalf("move to unknown agent: %d %v", code, body)
	}
	for _, tc := range []struct{ query, want string }{
		{"?move_jobs_to=ops", "moves the 1 jobs of agent cmo to ops, then deletes agent cmo and its folder"},
		{"?purge=1", "deletes agent cmo and its 1 jobs; run rows stay"},
	} {
		code, body, _ = doJSON(t, "DELETE", del+tc.query, nil)
		if code != 400 || errDetails(body)["confirm_required"] != true || !strings.Contains(fmt.Sprint(body), tc.want) {
			t.Fatalf("confirm %s: %d %v want %q", tc.query, code, body, tc.want)
		}
	}

	before := jobByName(t, base, wsID, "cmo/duty")
	code, body, _ = doJSON(t, "DELETE", del+"?confirm=1&move_jobs_to=ops", nil)
	if code != 200 || body["purged"] != false {
		t.Fatalf("move delete: %d %v", code, body)
	}
	moved, _ := body["moved"].([]any)
	if len(moved) != 1 || fmt.Sprint(moved[0]) != "map[from:cmo/duty to:ops/duty]" {
		t.Fatalf("moved list: %v", body)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "agents", "cmo")); !os.IsNotExist(err) {
		t.Fatalf("agent folder survived the move delete: %v", err)
	}
	after := jobByName(t, base, wsID, "ops/duty")
	if after["id"] != before["id"] || after["folder"] != "SEO" {
		t.Fatalf("moved job lost its ID or folder: before %v after %v", before, after)
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/workspaces/"+wsID+"/agents", nil)
	if items, _ := body["agents"].([]any); code != 200 || len(items) != 1 {
		t.Fatalf("agent list after delete: %d %v", code, body)
	}

	// Purge: recreate with one job, then remove the whole tree.
	code, _, _ = doJSON(t, "PUT", del, map[string]any{
		"content": "---\ndescription: Test agent.\nharness: fake\n---\n\nBack again.\n",
	})
	if code != 201 {
		t.Fatalf("recreate: %d", code)
	}
	code, body, _ = doJSON(t, "POST", base+"/v1/jobs", map[string]any{
		"workspace": wsID, "name": "again", "agent": "cmo", "harness": "fake", "prompt": "Go.",
	})
	if code != 201 {
		t.Fatalf("job create under cmo: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "DELETE", del+"?confirm=1&purge=1", nil)
	if code != 200 || body["purged"] != true {
		t.Fatalf("purge delete: %d %v", code, body)
	}
	if n, _ := body["files_removed"].(float64); n < 2 {
		t.Fatalf("purge files_removed = %v want >= 2: %v", body["files_removed"], body)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "agents", "cmo")); !os.IsNotExist(err) {
		t.Fatalf("agent folder survived purge: %v", err)
	}

	// An agent with no jobs needs only the confirm.
	code, _, _ = doJSON(t, "PUT", del, map[string]any{"description": "Empty."})
	if code != 201 {
		t.Fatalf("recreate empty: %d", code)
	}
	code, body, _ = doJSON(t, "DELETE", del, nil)
	if code != 400 || !strings.Contains(fmt.Sprint(body), "deletes agent cmo and its folder") {
		t.Fatalf("empty delete without confirm: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "DELETE", del+"?confirm=1", nil)
	if code != 200 || body["purged"] != false {
		t.Fatalf("empty delete: %d %v", code, body)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "agents", "cmo")); !os.IsNotExist(err) {
		t.Fatalf("empty agent folder survived: %v", err)
	}
}

// TestAgentWakeSugarRoute: POST /agents/{name}/wake pins the identity fields
// and lands in the agent lane with a scoped prompt.
func TestAgentWakeSugarRoute(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "agent-wake")

	code, run, _ := doJSON(t, "POST", base+"/v1/workspaces/"+wsID+"/agents/cmo/wake", map[string]any{})
	if code != 201 {
		t.Fatalf("wake: %d %v", code, run)
	}
	if run["kind"] != "agent" || run["job_name"] != "cmo" {
		t.Fatalf("wake run identity: kind=%v job_name=%v", run["kind"], run["job_name"])
	}
	preview, _ := run["prompt_preview"].(string)
	if !strings.Contains(preview, "Run growth.") || !strings.Contains(preview, "# Your jobs") {
		t.Fatalf("wake preview not agent-scoped: %q", preview)
	}
	if strings.Contains(preview, "alpha") {
		t.Fatalf("wake preview leaks workspace jobs: %q", preview)
	}

	code, body, _ := doJSON(t, "POST", base+"/v1/workspaces/"+wsID+"/agents/ghost/wake", map[string]any{})
	if code != 404 || errCode(body) != "not_found" {
		t.Fatalf("wake unknown agent: %d %v", code, body)
	}
}

// TestAgentRenameDryRunAndAskers: a dry run moves nothing and names the
// agents whose team.can_ask lists the old name.
func TestAgentRenameDryRunAndAskers(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	for name, md := range map[string]string{
		"cmo": "---\ndescription: CMO.\n---\n\nMarket.\n",
		"cfo": "---\ndescription: CFO.\nteam:\n  can_ask: [cmo]\n---\n\nCount.\n",
	} {
		dir := filepath.Join(wsDir, "agents", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "AGENT.md"), []byte(md), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wsID := addWorkspace(t, base, wsDir, "rename-agents")
	path := base + "/v1/workspaces/" + wsID + "/agents/cmo/rename"

	code, body, _ := doJSON(t, "POST", path+"?dry_run=1", map[string]any{"to": "growth"})
	if code != 200 || body["dry_run"] != true || body["renamed"] != false || fmt.Sprint(body["askers"]) != "[cfo]" {
		t.Fatalf("dry run: %d %v", code, body)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "agents", "cmo", "AGENT.md")); err != nil {
		t.Fatalf("dry run moved the folder: %v", err)
	}
	if code, body, _ := doJSON(t, "POST", path+"?dry_run=1", map[string]any{"to": "cfo"}); code != 409 {
		t.Fatalf("dry run conflict: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "POST", path, map[string]any{"to": "growth"})
	if code != 200 || body["renamed"] != true || body["to"] != "growth" {
		t.Fatalf("rename: %d %v", code, body)
	}
}

// jobByName returns the list row of one job.
func jobByName(t *testing.T, base, wsID, name string) map[string]any {
	t.Helper()
	code, body, _ := doJSON(t, "GET", base+"/v1/jobs?workspace="+wsID, nil)
	if code != 200 {
		t.Fatalf("job list: %d %v", code, body)
	}
	jobs, _ := body["jobs"].([]any)
	for _, j := range jobs {
		if row, _ := j.(map[string]any); row["name"] == name {
			return row
		}
	}
	t.Fatalf("job %s not in list: %v", name, body)
	return nil
}

// TestAgentPatchRefusedKeepsFile: a patch with one bad field gives 400 and
// saves none of its fields.
func TestAgentPatchRefusedKeepsFile(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "atomic")
	agentURL := base + "/v1/workspaces/" + wsID + "/agents/cmo"
	path := filepath.Join(wsDir, "agents", "cmo", "AGENT.md")
	before, _ := os.ReadFile(path)
	code, body, _ := doJSON(t, "PATCH", agentURL, map[string]any{"description": "new", "contacts": "[admins]"})
	if code != 400 || errCode(body) != "validation" {
		t.Fatalf("patch %d %v", code, body)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatalf("file changed:\n%s", after)
	}
	if code, body, _ := doJSON(t, "GET", agentURL, nil); code != 200 || body["description"] != "Test agent." {
		t.Fatalf("get %d %v", code, body["description"])
	}
}

// TestAgentMemberByWorkspace: an admin of one workspace gets the member mark
// only on the agents of the other one.
func TestAgentMemberByWorkspace(t *testing.T) {
	r := startViewRig(t)
	dir := t.TempDir()
	writeAgentFile(t, dir, "garden")
	code, ws := r.as(t, nil, http.MethodPost, "/v1/workspaces", map[string]any{"path": dir, "name": "emmas", "people": []map[string]any{
		{"name": "Emma", "ids": []string{"emma@y.io"}, "role": "admin"},
	}})
	if code != http.StatusCreated {
		t.Fatalf("workspace %d %v", code, ws)
	}
	marks := func(actor *tools.Actor, path string) map[string]bool {
		t.Helper()
		_, page := r.as(t, actor, http.MethodGet, path, nil)
		out := map[string]bool{}
		list, _ := page["agents"].([]any)
		for _, v := range list {
			a, _ := v.(map[string]any)
			name, _ := a["name"].(string)
			out[name], _ = a["member"].(bool)
		}
		return out
	}
	emma := phoneOf("Emma")
	if got, want := marks(emma, "/v1/agents"), (map[string]bool{"garden": false, "ops": true}); !maps.Equal(got, want) {
		t.Errorf("all agents: %v, want %v", got, want)
	}
	if got, want := marks(emma, "/v1/workspaces/"+r.ws+"/agents"), (map[string]bool{"ops": true}); !maps.Equal(got, want) {
		t.Errorf("one workspace: %v, want %v", got, want)
	}
	if got, want := marks(nil, "/v1/agents"), (map[string]bool{"finance": false, "garden": false, "ops": false}); !maps.Equal(got, want) {
		t.Errorf("no person: %v, want %v", got, want)
	}
	if _, a := r.as(t, emma, http.MethodGet, "/v1/workspaces/"+r.ws+"/agents/ops", nil); a["member"] != true {
		t.Errorf("one agent: member %v", a["member"])
	}
}

// TestAgentListOfPerson: the list of one workspace holds the agents of the
// person of the phone.
func TestAgentListOfPerson(t *testing.T) {
	r := startViewRig(t)
	for _, tc := range []struct {
		actor *tools.Actor
		want  []string
	}{
		{nil, []string{"finance", "ops"}},
		{phoneOf("Fritz"), []string{"finance", "ops"}},
		{phoneOf("Emma"), []string{"ops"}},
	} {
		_, page := r.as(t, tc.actor, http.MethodGet, "/v1/workspaces/"+r.ws+"/agents", nil)
		if got := names(page, "agents", "name"); !slices.Equal(got, tc.want) {
			t.Errorf("%+v: %v, want %v", tc.actor, got, tc.want)
		}
	}
}
