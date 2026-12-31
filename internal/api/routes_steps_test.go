package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/assistant"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/entitle"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/mcptest"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// stepAPI is the API with a workspace and its agent ops.
type stepAPI struct {
	s                 *api.Server
	st                *store.Store
	base, wsID, wsDir string
	ops               string // the index id of the agent ops
}

// stepRow is one row of run_steps for a seeded run.
type stepRow struct {
	step        string
	try, idx    int
	typ, status string // command or check
	end         string
	exit        *int
	ended       bool
	match       string // the JSON of the match result of a check
	item        string // the JSON of the data of an item
}

// sseStream reads one SSE answer until it ends.
type sseStream struct {
	mu     sync.Mutex
	text   strings.Builder
	closed bool
}

const stepsJobMD = `---
runtime: steps
steps:
  - id: dump
    run: pg_dump
    outputs: {size: {type: integer}}
  - id: ticket
    run: echo ticket
    if: steps.dump.size > 0
---
`

// threeStepsJob is a step job whose second step fails.
const threeStepsJob = `---
runtime: steps
steps:
  - {id: one, run: echo one}
  - {id: two, run: "sleep 0.5; exit 1"}
  - {id: three, run: "sleep 0.5; echo three"}
---
`

// askJob is a step job that asks a person before its last step.
const askJob = `---
runtime: steps
steps:
  - {id: triage, run: echo, outputs: {title: {type: string}}}
  - {id: ask, ask: "Open an issue for {{ title }}?", inputs: {title: steps.triage.title}}
  - {id: file, run: echo filed}
---
`

func TestJobStepsCRUD(t *testing.T) {
	a := newStepAPI(t)
	code, body, _ := a.call(t, "POST", "/v1/jobs", map[string]any{"workspace": a.wsID, "name": "nightly", "agent": "ops", "steps": []any{}})
	if code != http.StatusCreated {
		t.Fatalf("create a step job: %d %v", code, body)
	}
	createTestJob(t, a.base, a.wsID, "notify")
	root := "/v1/jobs/ops%2Fnightly/steps"
	add := func(def map[string]any, pos map[string]any) map[string]any {
		t.Helper()
		for k, v := range pos {
			def[k] = v
		}
		code, body, hdr := a.call(t, "POST", root, def)
		hash, _ := body["hash"].(string)
		if code != http.StatusCreated || body["action"] != "step_add" || hash == "" || hdr.Get("ETag") != `"`+hash+`"` || body["change_id"] != "" {
			t.Fatalf("add %v: %d %v etag %q", def, code, body, hdr.Get("ETag"))
		}
		return body
	}
	dump := map[string]any{"id": "dump", "run": "pg_dump", "outputs": map[string]any{"size": map[string]any{"type": "integer"}}}
	if body := add(map[string]any{"definition": dump}, nil); body["step"] != "dump" || body["index"] != float64(1) {
		t.Fatalf("first add: %v", body)
	}
	add(map[string]any{"definition": map[string]any{"id": "ticket", "run": "echo ticket", "if": "steps.dump.size > 0"}}, map[string]any{"after": "dump"})
	add(map[string]any{"definition": map[string]any{"id": "send", "job": "notify"}}, nil)
	if body := add(map[string]any{"definition": map[string]any{"name": "Prune old copies", "run": "rclone delete"}}, nil); body["step"] != "prune_old_copies" || body["index"] != float64(4) {
		t.Fatalf("add with no id: %v", body)
	}

	code, body, hdr := a.call(t, "PATCH", root+"/ticket", map[string]any{"set": map[string]any{"timeout": "10m"}, "note": "limit"})
	if hash, _ := body["hash"].(string); code != http.StatusOK || body["action"] != "step_set" || fmt.Sprint(body["changed"]) != "[timeout]" || hdr.Get("ETag") != `"`+hash+`"` {
		t.Fatalf("set: %d %v", code, body)
	}
	code, body, _ = a.call(t, "POST", root+"/prune_old_copies/move", map[string]any{"to": "first"})
	if code != http.StatusOK || body["index"] != float64(1) {
		t.Fatalf("move: %d %v", code, body)
	}
	lastHash, _ := body["hash"].(string)

	_, list, _ := a.call(t, "GET", root+"?workspace="+a.wsID, nil)
	steps, _ := list["steps"].([]any)
	if list["job"] != "ops/nightly" || list["workspace"] != a.wsID || list["hash"] != lastHash || len(steps) != 4 || fmt.Sprint(list["open_changes"]) != "[]" ||
		steps[0].(map[string]any)["id"] != "prune_old_copies" || steps[3].(map[string]any)["id"] != "send" {
		t.Fatalf("list: %v", list)
	}
	if ticket := steps[2].(map[string]any); ticket["index"] != float64(3) || !strings.Contains(fmt.Sprint(ticket["rules"]), "Time limit 10 min") ||
		fmt.Sprint(ticket["used_by"]) != "[]" {
		t.Fatalf("the ticket step: %v", ticket)
	}
	if dump := steps[1].(map[string]any); fmt.Sprint(dump["used_by"]) != "[map[fields:[size] step:ticket]]" {
		t.Fatalf("dump shows the step that reads it: %v", dump["used_by"])
	}
	if send := steps[3].(map[string]any); send["type"] != "job" || send["job_agent"] != "ops" || send["job"] != "notify" {
		t.Fatalf("the job step: %v", send)
	}
	code, one, _ := a.call(t, "GET", root+"/ticket", nil)
	if code != http.StatusOK || one["id"] != "ticket" || one["changed_by"] != nil {
		t.Fatalf("get: %d %v", code, one)
	}

	// A step that does an action of a connection of the agent.
	addConnections(t, a.base, "crm")
	writeFile(t, filepath.Join(a.wsDir, "agents", "ops", "AGENT.md"), "---\nharness: fake\nkit:\n  connectors: [crm]\n---\n\nRun.\n")
	add(map[string]any{"definition": map[string]any{"id": "look", "connection": "crm", "action": "rows"}}, nil)
	code, one, _ = a.call(t, "GET", root+"/look", nil)
	if code != http.StatusOK || one["type"] != "action" || one["connection"] != "crm" || one["action"] != "rows" || fmt.Sprint(one["input_values"]) != "map[]" {
		t.Fatalf("the action step: %d %v", code, one)
	}
	code, body, _ = a.call(t, "PATCH", root+"/look", map[string]any{"set": map[string]any{"action": "nope"}})
	if code != http.StatusBadRequest || issuePath(body, 0) != "steps.look.action" {
		t.Fatalf("an unknown action: %d %v", code, body)
	}
	if code, body, _ = a.call(t, "DELETE", root+"/look?confirm=1", nil); code != http.StatusOK {
		t.Fatalf("remove: %d %v", code, body)
	}

	// A loop: a step goes into it, moves out of it, and has the same routes.
	add(map[string]any{"definition": map[string]any{"id": "each", "for_each": "run.events", "steps": []any{map[string]any{"id": "one", "run": "echo"}}}}, nil)
	if body := add(map[string]any{"definition": map[string]any{"id": "two", "run": "echo {{ item.text }}"}}, map[string]any{"in": "each"}); body["index"] != float64(2) {
		t.Fatalf("add in a loop: %v", body)
	}
	if code, body, _ = a.call(t, "POST", root+"/two/move", map[string]any{"in": "each", "to": "first"}); code != http.StatusOK || body["index"] != float64(1) {
		t.Fatalf("move in a loop: %d %v", code, body)
	}
	if code, body, _ = a.call(t, "PATCH", root+"/two", map[string]any{"set": map[string]any{"name": "Two"}}); code != http.StatusOK || body["step"] != "two" {
		t.Fatalf("set in a loop: %d %v", code, body)
	}
	if code, one, _ = a.call(t, "GET", root+"/two", nil); code != http.StatusOK || one["name"] != "Two" || one["index"] != float64(1) {
		t.Fatalf("get in a loop: %d %v", code, one)
	}
	if code, body, _ = a.call(t, "DELETE", root+"/two?confirm=1", nil); code != http.StatusOK {
		t.Fatalf("remove in a loop: %d %v", code, body)
	}
	if code, body, _ = a.call(t, "POST", root+"/each/move", map[string]any{"in": "each"}); code != http.StatusBadRequest {
		t.Fatalf("a loop in itself: %d %v", code, body)
	}
	if code, body, _ = a.call(t, "DELETE", root+"/each?confirm=1", nil); code != http.StatusOK {
		t.Fatalf("remove the loop: %d %v", code, body)
	}

	code, body, _ = a.call(t, "DELETE", root+"/prune_old_copies?confirm=1&note=not+needed", nil)
	if code != http.StatusOK || body["action"] != "step_remove" || body["step"] != "prune_old_copies" || body["index"] != float64(1) {
		t.Fatalf("remove: %d %v", code, body)
	}
	_, list, _ = a.call(t, "GET", root+"?workspace="+a.wsID, nil)
	if ids := stepIDs(t, a.jobFile("nightly")); fmt.Sprint(ids) != "[dump ticket send]" || list["hash"] != body["hash"] {
		t.Fatalf("after the remove: file %v list %v", ids, list["hash"])
	}
	// Each write tells the bus.
	n := 0
	for _, f := range collectBus(t, a.base, "job.updated", busWait) {
		if f["topic"] == "job.updated" && f["id"] == a.jobID(t, "nightly") {
			n++
		}
	}
	if n < 9 {
		t.Fatalf("%d job.updated frames for the 9 writes", n)
	}
}

// TestJobStepAddRecords: a records step needs no connection of the job, and
// the list shows its fixed outputs.
func TestJobStepAddRecords(t *testing.T) {
	a := newStepAPI(t)
	a.stepJob(t, "watch", "---\nruntime: steps\nsteps:\n  - {id: get, run: ls, outputs: {rows: {type: list}}}\n---\n")
	root := "/v1/jobs/ops%2Fwatch/steps"
	def := map[string]any{"id": "new", "connection": "records", "action": "keep_new",
		"inputs": map[string]any{"table": "seen", "items": "steps.get.rows", "key": []any{"id"}}}
	if code, body, _ := a.call(t, "POST", root, map[string]any{"definition": def}); code != http.StatusCreated {
		t.Fatalf("add: %d %v", code, body)
	}
	def = map[string]any{"id": "check", "match": "steps.new.count > 0"}
	if code, body, _ := a.call(t, "POST", root, map[string]any{"definition": def}); code != http.StatusCreated {
		t.Fatalf("add the check: %d %v", code, body)
	}
	_, list, _ := a.call(t, "GET", root+"?workspace="+a.wsID, nil)
	steps, _ := list["steps"].([]any)
	if len(steps) != 3 {
		t.Fatalf("list: %v", list)
	}
	var gives []string
	for _, o := range steps[1].(map[string]any)["outputs"].([]any) {
		gives = append(gives, fmt.Sprint(o.(map[string]any)["name"], ":", o.(map[string]any)["type"]))
	}
	if strings.Join(gives, " ") != "items:list count:integer total:integer" {
		t.Fatalf("the outputs of the records step: %v", steps[1])
	}
	_, ops, _ := a.call(t, "GET", "/v1/connectors/records/operations?workspace="+a.wsID, nil)
	var names []string
	for _, op := range ops["items"].([]any) {
		names = append(names, op.(map[string]any)["name"].(string))
	}
	if strings.Join(names, " ") != "keep_new find save" {
		t.Fatalf("the actions of records: %v", ops)
	}
}

// TestJobStepWriteChecksJobStep: each write to the steps checks a Job step
// against the job that it calls. A step that calls a missing job is refused
// and the file does not change. A step that calls a job of the workspace is
// written. A new job with such a step gets the same check.
func TestJobStepWriteChecksJobStep(t *testing.T) {
	a := newStepAPI(t)
	path := a.stepJob(t, "nightly", "---\nruntime: steps\nsteps: []\n---\n")
	before := mustRead(t, path)
	root := "/v1/jobs/ops%2Fnightly/steps"
	code, body, _ := a.call(t, "POST", root, map[string]any{"definition": map[string]any{"id": "pick", "job": "nope"}})
	if code != http.StatusBadRequest || errCode(body) != "validation" || issuePath(body, 0) != "steps.pick.job" ||
		errMsg(body) != "steps.pick.job: no job ops/nope in this workspace." {
		t.Fatalf("a missing job: %d %v", code, body)
	}
	if after := mustRead(t, path); string(after) != string(before) {
		t.Fatalf("the refused add wrote the file:\n%s", after)
	}
	createTestJob(t, a.base, a.wsID, "pick")
	code, body, _ = a.call(t, "POST", root, map[string]any{"definition": map[string]any{"id": "pick", "job": "pick"}})
	if code != http.StatusCreated || body["step"] != "pick" || body["index"] != float64(1) {
		t.Fatalf("a job of the workspace: %d %v", code, body)
	}
	// A new job with a Job step gets the same check before its file is written.
	create := func(ref string) (int, map[string]any) {
		code, body, _ := a.call(t, "POST", "/v1/jobs", map[string]any{
			"workspace": a.wsID, "name": "flow", "agent": "ops", "steps": []any{map[string]any{"id": "pick", "job": ref}},
		})
		return code, body
	}
	if code, body = create("nope"); code != http.StatusBadRequest || issuePath(body, 0) != "steps.pick.job" {
		t.Fatalf("a new job that calls a missing job: %d %v", code, body)
	}
	if _, err := os.Stat(a.jobFile("flow")); !os.IsNotExist(err) {
		t.Fatalf("the refused job is on disk: %v", err)
	}
	// A short ref is a job of the agent of the new job.
	if code, body = create("pick"); code != http.StatusCreated {
		t.Fatalf("a new job that calls a job of its agent: %d %v", code, body)
	}
}

// TestJobStepWriteToBrokenCaller: after a change of the called job breaks a
// caller, a step write to that caller is refused while its steps still read
// what is gone. The write that repairs the caller lands, and so does the
// edit after it.
func TestJobStepWriteToBrokenCaller(t *testing.T) {
	_, base, _ := startAPI(t)
	wsID := callerWorkspace(t, base)
	if code, body, _ := doJSON(t, "PATCH", base+"/v1/jobs/ops%2Fpick?workspace="+wsID, map[string]any{"outputs": nil}); code != http.StatusOK {
		t.Fatalf("patch the called job %d %v", code, body)
	}
	root := base + "/v1/jobs/ops%2Fflow/steps"
	limit := map[string]any{"set": map[string]any{"timeout": "5m"}}
	if code, body, _ := doJSON(t, "PATCH", root+"/pick?workspace="+wsID, limit); code != http.StatusBadRequest || issuePath(body, 0) != "steps.tell.run" {
		t.Fatalf("an edit of a broken caller: %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "PATCH", root+"/tell?workspace="+wsID, map[string]any{"set": map[string]any{"run": "echo done"}}); code != http.StatusOK || body["action"] != "step_set" {
		t.Fatalf("the repair of the caller: %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "PATCH", root+"/pick?workspace="+wsID, limit); code != http.StatusOK {
		t.Fatalf("an edit after the repair: %d %v", code, body)
	}
}

func TestJobStepWriteIfMatch(t *testing.T) {
	a := newStepAPI(t)
	path := a.stepJob(t, "nightly", stepsJobMD)
	before := mustRead(t, path)
	root := "/v1/jobs/ops%2Fnightly/steps"
	add := []byte(`{"definition":{"id":"prune","run":"rclone delete"}}`)
	code, m, _ := doRaw(t, "POST", a.base+root, map[string]string{"Content-Type": "application/json", "If-Match": "deadbeef"}, add)
	if code != http.StatusPreconditionFailed || errCode(m) != "precondition_failed" || !strings.Contains(errMsg(m), "current hash: "+job.ContentHash(before)) {
		t.Fatalf("a stale If-Match: %d %v", code, m)
	}
	if code, m, _ = a.call(t, "POST", root, map[string]any{"definition": map[string]any{"id": "prune", "run": "rclone delete"}}); code != http.StatusCreated {
		t.Fatalf("no If-Match: %d %v", code, m)
	}
	after := mustRead(t, path)
	code, m, _ = doRaw(t, "POST", a.base+root, map[string]string{"Content-Type": "application/json", "If-Match": job.ContentHash(after)}, []byte(`{"definition":{"id":"prune2","run":"x"}}`))
	if code != http.StatusCreated || len(stepIDs(t, path)) != 4 {
		t.Fatalf("the right hash: %d %v", code, m)
	}
}

func TestJobStepWriteAgentScope(t *testing.T) {
	a := newStepAPI(t)
	a.stepJob(t, "nightly", stepsJobMD)
	ensureAgent(t, a.base, a.wsID, "cmo")
	live := "live-token-000000000000000000000000"
	insertAgentCaller(t, a.st, a.wsID, "cmo", live, "running")
	root := "/v1/jobs/ops%2Fnightly/steps"
	add := map[string]any{"definition": map[string]any{"id": "prune", "run": "rclone delete"}}
	if code, m := doScoped(t, "POST", a.base+root, live, add); code != http.StatusForbidden || errCode(m) != "forbidden" {
		t.Fatalf("another agent: %d %v, want 403", code, m)
	}
	owner := "owner-token-00000000000000000000000"
	insertAgentCaller(t, a.st, a.wsID, "ops", owner, "running")
	if code, m := doScoped(t, "POST", a.base+root, owner, add); code != http.StatusCreated || m["step"] != "prune" {
		t.Fatalf("the owner agent: %d %v", code, m)
	}
	if code, m := doScoped(t, "PATCH", a.base+root+"/prune", owner, map[string]any{"set": map[string]any{"timeout": "5m"}}); code != http.StatusOK {
		t.Fatalf("the owner agent sets: %d %v", code, m)
	}
}

func TestJobStepWriteLinkedJob(t *testing.T) {
	a := newStepAPI(t)
	path := a.stepJob(t, "nightly", stepsJobMD)
	if _, err := a.st.DB().Exec(`UPDATE job_index SET template_ref=?, template_id=? WHERE id=?`, "acme/report", "tpl_1", a.jobID(t, "nightly")); err != nil {
		t.Fatal(err)
	}
	before := mustRead(t, path)
	code, m, _ := a.call(t, "POST", "/v1/jobs/ops%2Fnightly/steps", map[string]any{"definition": map[string]any{"id": "prune", "run": "rclone delete"}})
	if code != http.StatusConflict || !strings.Contains(errMsg(m), "follows template acme/report; unlink it first") {
		t.Fatalf("add on a linked job: %d %v", code, m)
	}
	code, m, _ = a.call(t, "PUT", "/v1/jobs/ops%2Fnightly", map[string]any{"markdown": "---\nruntime: steps\nsteps: []\n---\n"})
	if code != http.StatusConflict || !strings.Contains(errMsg(m), "follows template") {
		t.Fatalf("PUT on a linked job: %d %v", code, m)
	}
	if after := mustRead(t, path); string(after) != string(before) {
		t.Fatalf("the file changed:\n%s", after)
	}
}

func TestJobStepDeleteConfirm(t *testing.T) {
	a := newStepAPI(t)
	a.stepJob(t, "nightly", stepsJobMD)
	root := "/v1/jobs/ops%2Fnightly/steps/ticket"
	for name, caller := range map[string]func() (int, map[string]any){
		"a person": func() (int, map[string]any) { code, m, _ := a.call(t, "DELETE", root, nil); return code, m },
		"the assistant": func() (int, map[string]any) {
			code, m := doScoped(t, "DELETE", a.base+root, a.stepAssistant(t), nil)
			return code, m
		},
	} {
		code, m := caller()
		e, _ := m["error"].(map[string]any)
		details, _ := e["details"].(map[string]any)
		if code != http.StatusBadRequest || errCode(m) != "validation" || details["confirm_required"] != true || !strings.Contains(errMsg(m), "removes step ticket from job ops/nightly") {
			t.Fatalf("%s with no confirm: %d %v", name, code, m)
		}
	}
	// A run token passes with no confirm: its change has an Undo.
	token := "jobrun-token-00000000000000000000"
	a.stepJobRun(t, "nightly", token)
	if code, m := doScoped(t, "DELETE", a.base+root, token, nil); code != http.StatusOK || m["step"] != "ticket" {
		t.Fatalf("a run token with no confirm: %d %v, want 200", code, m)
	}
	if ids := stepIDs(t, a.jobFile("nightly")); fmt.Sprint(ids) != "[dump]" {
		t.Fatalf("file steps: %v", ids)
	}
}

func TestJobCreateStepJob(t *testing.T) {
	a := newStepAPI(t)
	code, m, _ := a.call(t, "POST", "/v1/jobs", map[string]any{"workspace": a.wsID, "name": "empty", "agent": "ops", "steps": []any{}})
	if code != http.StatusCreated {
		t.Fatalf("create with steps []: %d %v", code, m)
	}
	code, m, _ = a.call(t, "GET", "/v1/jobs/ops%2Fempty?workspace="+a.wsID, nil)
	steps, _ := m["steps"].([]any)
	if code != http.StatusOK || m["runtime"] != "steps" || m["on_fail"] != "" || steps == nil || len(steps) != 0 {
		t.Fatalf("get: %d runtime %v steps %v", code, m["runtime"], m["steps"])
	}
	_, list, _ := a.call(t, "GET", "/v1/jobs?workspace="+a.wsID, nil)
	found := false
	for _, raw := range list["jobs"].([]any) {
		if row := raw.(map[string]any); row["name"] == "ops/empty" {
			found = row["runtime"] == "steps"
		}
	}
	if !found {
		t.Fatalf("the list row has no runtime: %v", list)
	}
	// A prompt with steps is refused, and a bad step writes no file.
	code, m, _ = a.call(t, "POST", "/v1/jobs", map[string]any{"workspace": a.wsID, "name": "both", "agent": "ops", "prompt": "Do it.", "steps": []any{}})
	if code != http.StatusBadRequest || !strings.Contains(errMsg(m), "a step job has no prompt and no harness") {
		t.Fatalf("prompt with steps: %d %v", code, m)
	}
	bad := []any{map[string]any{"id": "dump", "run": "pg_dump"}, map[string]any{"id": "ticket", "run": "echo", "if": "steps.triage.cost > 0"}}
	code, m, _ = a.call(t, "POST", "/v1/jobs", map[string]any{"workspace": a.wsID, "name": "broken", "agent": "ops", "steps": bad})
	if code != http.StatusBadRequest || errCode(m) != "validation" || issuePath(m, 0) != "steps.ticket.if" {
		t.Fatalf("a bad step: %d %v", code, m)
	}
	if _, err := os.Stat(a.jobFile("broken")); !os.IsNotExist(err) {
		t.Fatalf("the broken job is on disk: %v", err)
	}
	// The check of a draft reads the steps.
	code, m, _ = a.call(t, "POST", "/v1/jobs/validate", map[string]any{"name": "draft", "agent": "ops", "steps": bad})
	if code != http.StatusOK || m["ok"] != false {
		t.Fatalf("validate a draft with a bad step: %d %v", code, m)
	}
}

// TestJobValidateAskNoPlan: a plan with no requests gives a warning, and the
// job stays valid.
func TestJobValidateAskNoPlan(t *testing.T) {
	draft := map[string]any{"name": "draft", "agent": "ops", "markdown": askJob}
	plan := func(a *stepAPI) string {
		code, m, _ := a.call(t, "POST", "/v1/jobs/validate", draft)
		if code != http.StatusOK || m["ok"] != true {
			t.Fatalf("validate: %d %v", code, m)
		}
		found := []string{}
		for _, is := range m["issues"].([]any) {
			if is := is.(map[string]any); is["code"] == "plan_required" {
				found = append(found, fmt.Sprintf("%v %v: %v", is["severity"], is["path"], is["message"]))
			}
		}
		return strings.Join(found, "\n")
	}
	if got := plan(newPlanStepAPI(t)); got != "warning steps.ask.ask: Ask a person needs Trebi Pro." {
		t.Errorf("no plan: %q", got)
	}
	if got := plan(newPlanStepAPI(t, string(entitle.Requests))); got != "" {
		t.Errorf("a plan with requests: %q", got)
	}
}

func TestJobPutPatchStepJobUsesWriteSteps(t *testing.T) {
	a := newStepAPI(t)
	path := a.stepJob(t, "nightly", stepsJobMD)
	before := mustRead(t, path)
	bad := strings.Replace(stepsJobMD, "steps.dump.size", "steps.triage.cost", 1)
	code, m, _ := a.call(t, "PUT", "/v1/jobs/ops%2Fnightly", map[string]any{"markdown": bad})
	if code != http.StatusBadRequest || issuePath(m, 0) != "steps.ticket.if" {
		t.Fatalf("a PUT with a bad reference: %d %v", code, m)
	}
	if after := mustRead(t, path); string(after) != string(before) {
		t.Fatalf("the bad PUT wrote the file:\n%s", after)
	}
	// A PATCH with steps by the assistant writes through the same path, and keeps a change record.
	one := []any{map[string]any{"id": "dump", "run": "pg_dump", "timeout": "20m"}}
	code, m = doScoped(t, "PATCH", a.base+"/v1/jobs/ops%2Fnightly", a.stepAssistant(t), map[string]any{"steps": one, "title": "Nightly"})
	if code != http.StatusOK || m["patched"] != true || m["hash"] == "" || !strings.HasPrefix(fmt.Sprint(m["change_id"]), "chg_") {
		t.Fatalf("a PATCH with steps: %d %v", code, m)
	}
	if ids := stepIDs(t, path); fmt.Sprint(ids) != "[dump]" || m["hash"] != job.ContentHash(mustRead(t, path)) {
		t.Fatalf("after the PATCH: %v hash %v", ids, m["hash"])
	}
	code, m, _ = a.call(t, "PATCH", "/v1/jobs/ops%2Fnightly", map[string]any{"steps": []any{map[string]any{"id": "x", "run": "echo", "if": "steps.nope.size > 0"}}})
	if code != http.StatusBadRequest || issuePath(m, 0) != "steps.x.if" || m["hash"] != nil {
		t.Fatalf("a bad PATCH: %d %v", code, m)
	}
	// A PUT of a prompt job keeps the plain path: no change_id, and no step check.
	createTestJob(t, a.base, a.wsID, "prompt")
	md := "---\nharness: fake\nruntime: tui\n---\n\nDo work.\n"
	code, m, _ = a.call(t, "PUT", "/v1/jobs/ops%2Fprompt", map[string]any{"markdown": md})
	if code != http.StatusOK || m["change_id"] != nil || m["hash"] == "" {
		t.Fatalf("a PUT of a prompt job: %d %v", code, m)
	}
}

func TestRunStepsView(t *testing.T) {
	a := newStepAPI(t)
	plan := planJSON(t, a.stepJob(t, "nightly", stepsJobMD))
	a.seedRun(t, "01VIEW", a.jobID(t, "nightly"), "job", "running", "", map[string]any{"runtime": "steps", "steps_json": plan})
	writeFile(t, home.RunStepOutPath("01VIEW", "dump", 1), "dump output\n")
	a.seedSteps(t, "01VIEW", stepRow{step: "dump", try: 1, idx: 0, typ: "command", status: "ok", end: "exit", ended: true})
	code, m, _ := a.call(t, "GET", "/v1/runs/01VIEW/steps", nil)
	steps, _ := m["steps"].([]any)
	if code != http.StatusOK || m["run_id"] != "01VIEW" || m["runtime"] != "steps" || m["help"] != nil || len(steps) != 2 {
		t.Fatalf("steps of a step run: %d %v", code, m)
	}
	dump := steps[0].(map[string]any)
	if dump["step"] != "dump" || dump["index"] != float64(1) || dump["status"] != "ok" || dump["tries"].([]any)[0].(map[string]any)["stdout"] != "dump output\n" ||
		fmt.Sprint(dump["inputs"]) != "[]" || fmt.Sprint(dump["secrets"]) != "[]" || dump["cost_usd"] != float64(0) {
		t.Fatalf("the dump step: %v", dump)
	}
	if v := steps[1].(map[string]any); v["step"] != "ticket" || v["status"] != "pending" || len(v["tries"].([]any)) != 0 || len(v["outputs"].(map[string]any)) != 0 {
		t.Fatalf("the pending step: %v", v)
	}
	// After the run ends, the step that did not start is not_run.
	if _, err := a.st.DB().Exec(`UPDATE runs SET status='failed', end_reason='step' WHERE id='01VIEW'`); err != nil {
		t.Fatal(err)
	}
	_, m, _ = a.call(t, "GET", "/v1/runs/01VIEW/steps", nil)
	if steps = m["steps"].([]any); steps[1].(map[string]any)["status"] != "not_run" {
		t.Fatalf("after the run: %v", m)
	}
	a.checkLoopView(t)
	// A prompt run has no steps.
	a.seedRun(t, "01PROMPT", a.jobID(t, "nightly"), "job", "failed", "sentinel", nil)
	code, m, _ = a.call(t, "GET", "/v1/runs/01PROMPT/steps", nil)
	if code != http.StatusConflict || errCode(m) != "conflict" || !strings.Contains(errMsg(m), "has no steps") {
		t.Fatalf("a prompt run: %d %v", code, m)
	}
	if code, m, _ = a.call(t, "GET", "/v1/runs/01NOPE/steps", nil); code != http.StatusNotFound {
		t.Fatalf("an unknown run: %d %v", code, m)
	}
	// A run of an agent job that a when: gate skipped shows the row of the gate.
	a.seedRun(t, "01GATED", a.ops, "agent", "skipped", "when", nil)
	a.seedSteps(t, "01GATED", stepRow{step: "when", typ: "check", status: "skipped", end: "no_match", ended: true, match: `{"matched":false}`})
	_, m, _ = a.call(t, "GET", "/v1/runs/01GATED/steps", nil)
	if steps = m["steps"].([]any); len(steps) != 1 || steps[0].(map[string]any)["step"] != "when" || steps[0].(map[string]any)["summary"] != "Not true" ||
		steps[0].(map[string]any)["match"].(map[string]any)["matched"] != false {
		t.Fatalf("the when row: %v", m)
	}
	// A failure that woke the agent shows the help run.
	code, conv, _ := a.call(t, "POST", "/v1/conversations", map[string]any{"workspace": a.wsID, "origin_channel": "cli", "harness": "fake"})
	if code != http.StatusCreated {
		t.Fatalf("conversation: %d %v", code, conv)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	a.seedRun(t, "01HELP", a.ops, "agent", "complete", "result", map[string]any{"queue_id": "q_help", "conversation_id": conv["id"], "tokens_cost_usd": 0.5})
	a.seedRun(t, "01FAILED", a.jobID(t, "nightly"), "job", "failed", "step", map[string]any{"runtime": "steps", "steps_json": plan})
	if _, err := a.st.DB().Exec(`INSERT INTO run_events (run_id, at, kind, source, detail_json, trace_id) VALUES ('01FAILED', ?, 'failure_routed', 'escalation', '{"queue_id":"q_help","agent_id":"ops"}', 'trace')`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := a.st.DB().Exec(`INSERT INTO conversation_messages (id, conversation_id, role, text, run_id, turn_index, created_at)
		VALUES ('msg_help', ?, 'assistant', ?, '01HELP', 1, ?)`, conv["id"], "The dump failed: the disk is full.\nDrop the old files.", now); err != nil {
		t.Fatal(err)
	}
	_, m, _ = a.call(t, "GET", "/v1/runs/01FAILED/steps", nil)
	help, _ := m["help"].(map[string]any)
	if help == nil || help["agent"] != "ops" || help["text"] != "The dump failed: the disk is full.\nDrop the old files." ||
		help["status"] != "complete" || help["run_id"] != "01HELP" || help["cost_usd"] != 0.5 {
		t.Fatalf("the help run: %v", m["help"])
	}
}

// loopRun is a run whose loop has three items: one is done, one failed at its
// last step, and one did not start.
func (a *stepAPI) loopRun(t *testing.T, id string) {
	t.Helper()
	plan := planJSON(t, a.stepJob(t, "loop-"+strings.ToLower(id), `---
runtime: steps
steps:
  - {id: new, run: echo, outputs: {items: {type: list}}}
  - id: each
    for_each: steps.new.items
    on_item_fail: stop
    steps:
      - {id: cause, name: Find the cause, run: echo}
      - {id: tell, run: echo}
---
`))
	a.seedRun(t, id, a.jobID(t, "loop-"+strings.ToLower(id)), "job", "failed", "step", map[string]any{"runtime": "steps", "steps_json": plan})
	step := func(step string, idx int, status string) stepRow {
		return stepRow{step: step, try: 1, idx: idx, typ: "command", status: status, end: "exit", ended: true}
	}
	a.seedSteps(t, id, step("new", 0, "ok"),
		stepRow{step: "each", try: 1, idx: 1, typ: "each", status: "failed", end: "items", ended: true, item: `{"total":3}`},
		stepRow{step: "each@1", try: 1, idx: 1, typ: "each", status: "ok", end: "exit", ended: true, item: `{"label":"Acme","value":{"org":"Acme"}}`},
		step("cause@1", 0, "ok"), step("tell@1", 1, "ok"),
		stepRow{step: "each@2", try: 1, idx: 1, typ: "each", status: "failed", end: "exit", ended: true, item: `{"label":"Blue","value":{"org":"Blue"}}`},
		step("cause@2", 0, "ok"), step("tell@2", 1, "failed"))
	writeFile(t, home.RunStepLogPath(id, "cause@2", 1), "cause of Blue\n")
	writeFile(t, home.RunStepOutPath(id, "cause@2", 1), "printed for Blue\n")
}

// checkLoopView checks the short items of a loop, and the full steps of one item.
func (a *stepAPI) checkLoopView(t *testing.T) {
	t.Helper()
	a.loopRun(t, "01LOOP")
	_, m, _ := a.call(t, "GET", "/v1/runs/01LOOP/steps", nil)
	loop := m["steps"].([]any)[1].(map[string]any)
	var items []string
	for _, v := range loop["items"].([]any) {
		it := v.(map[string]any)
		var steps []string
		for _, s := range it["steps"].([]any) {
			st := s.(map[string]any)
			steps = append(steps, fmt.Sprintf("%s=%s", st["step"], st["status"]))
		}
		items = append(items, fmt.Sprintf("%v %s %s at %q %v", it["item"], it["name"], it["status"], it["at_step"], steps))
	}
	want := []string{`1 Acme ok at "" [cause@1=ok tell@1=ok]`, `2 Blue failed at "tell" [cause@2=ok tell@2=failed]`, `3  not_run at "" []`}
	if len(m["steps"].([]any)) != 2 || loop["items_total"] != float64(3) || !slices.Equal(items, want) {
		t.Fatalf("the loop: total %v, items %q", loop["items_total"], items)
	}
	_, m, _ = a.call(t, "GET", "/v1/runs/01LOOP/steps?item=2", nil)
	steps := m["steps"].([]any)
	if cause := steps[0].(map[string]any); len(steps) != 2 || cause["step"] != "cause@2" || cause["name"] != "Find the cause" || cause["index"] != float64(1) ||
		cause["tries"].([]any)[0].(map[string]any)["stdout"] != "printed for Blue\n" {
		t.Fatalf("item 2: %v", steps)
	}
	if code, m, _ := a.call(t, "GET", "/v1/runs/01LOOP/steps?item=9", nil); code != http.StatusOK || len(m["steps"].([]any)) != 0 {
		t.Fatalf("an item that is not there: %d %v", code, m)
	}
	_, m, _ = a.call(t, "GET", "/v1/runs/01LOOP", nil)
	if sum := m["steps"].(map[string]any); sum["failed_step"] != "each" || sum["items"] != float64(3) || sum["items_failed"] != float64(1) || sum["item"] != nil {
		t.Fatalf("summary: %v", sum)
	}
}

func TestRunStepLog(t *testing.T) {
	a := newStepAPI(t)
	plan := planJSON(t, a.stepJob(t, "logs", "---\nruntime: steps\nsteps:\n  - {id: upload, run: rclone}\n---\n"))
	a.seedRun(t, "01LOGS", a.jobID(t, "logs"), "job", "complete", "result", map[string]any{"runtime": "steps", "steps_json": plan})
	one, two := 1, 0
	a.seedSteps(t, "01LOGS",
		stepRow{step: "upload", try: 1, idx: 0, typ: "command", status: "failed", end: "exit", exit: &one, ended: true},
		stepRow{step: "upload", try: 2, idx: 0, typ: "command", status: "ok", end: "exit", exit: &two, ended: true},
	)
	writeFile(t, home.RunStepLogPath("01LOGS", "upload", 1), "first log\n")
	writeFile(t, home.RunStepLogPath("01LOGS", "upload", 2), "a\nb\nc\n")
	writeFile(t, home.RunStepOutPath("01LOGS", "upload", 2), "second out\n")
	root := "/v1/runs/01LOGS/steps/upload/log"
	for _, tc := range []struct {
		query, log, stream string
		try                int
	}{
		{"", "a\nb\nc\n", "log", 2}, {"?try=1", "first log\n", "log", 1}, {"?stream=stdout", "second out\n", "stdout", 2},
	} {
		code, m, _ := a.call(t, "GET", root+tc.query, nil)
		if code != http.StatusOK || m["log"] != tc.log || m["stream"] != tc.stream || m["source"] != "file" || m["try"] != float64(tc.try) || m["tries"] != float64(2) {
			t.Errorf("%s: %d %v", tc.query, code, m)
		}
	}
	code, m, _ := a.call(t, "GET", root+"?before=2&n=1", nil)
	if code != http.StatusOK || m["log"] != "b" || m["offset"] != float64(1) || m["total"] != float64(3) {
		t.Fatalf("a page: %d %v", code, m)
	}
	for query, want := range map[string]int{"?try=9": 404, "?try=soon": 400, "?stream=side": 400} {
		if code, m, _ := a.call(t, "GET", root+query, nil); code != want {
			t.Errorf("%s: %d %v, want %d", query, code, m, want)
		}
	}
	if code, m, _ := a.call(t, "GET", "/v1/runs/01LOGS/steps/nope/log", nil); code != http.StatusNotFound || !strings.Contains(errMsg(m), "step nope not found") {
		t.Fatalf("an unknown step: %d %v", code, m)
	}
	// A copied step reads the file of the run it copies.
	a.seedRun(t, "01COPY", a.jobID(t, "logs"), "job", "running", "", map[string]any{"runtime": "steps", "steps_json": plan})
	a.seedSteps(t, "01COPY", stepRow{step: "upload", try: 0, idx: 0, typ: "command", status: "copied", end: "exit", exit: &two, ended: true})
	if _, err := a.st.DB().Exec(`UPDATE run_steps SET copied_from='01LOGS' WHERE run_id='01COPY'`); err != nil {
		t.Fatal(err)
	}
	if code, m, _ := a.call(t, "GET", "/v1/runs/01COPY/steps/upload/log", nil); code != http.StatusOK || m["log"] != "a\nb\nc\n" || m["try"] != float64(0) {
		t.Fatalf("a copied step: %d %v", code, m)
	}
	// A step of an item has its own log. With no item it has none.
	a.loopRun(t, "01LOOPLOG")
	if code, m, _ := a.call(t, "GET", "/v1/runs/01LOOPLOG/steps/cause@2/log", nil); code != http.StatusOK || m["log"] != "cause of Blue\n" || m["step"] != "cause@2" {
		t.Fatalf("the log of an item: %d %v", code, m)
	}
	if code, m, _ := a.call(t, "GET", "/v1/runs/01LOOPLOG/steps/cause/log", nil); code != http.StatusNotFound {
		t.Fatalf("a step of a loop with no item: %d %v", code, m)
	}
	// A pruned run answers 410 when its file is gone.
	if _, err := a.st.DB().Exec(`UPDATE runs SET pruned_at=? WHERE id='01LOGS'`, time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(home.RunStepLogPath("01LOGS", "upload", 2))
	code, m, _ = a.call(t, "GET", root, nil)
	if code != http.StatusGone || errCode(m) != "pruned" {
		t.Fatalf("a pruned run: %d %v", code, m)
	}
	// A run that is not pruned answers 404 when the file is gone.
	if _, err := a.st.DB().Exec(`UPDATE runs SET pruned_at=NULL WHERE id='01LOGS'`); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(home.RunStepLogPath("01LOGS", "upload", 1))
	code, m, _ = a.call(t, "GET", root+"?try=1", nil)
	if code != http.StatusNotFound || errCode(m) != "not_found" {
		t.Fatalf("a file that is gone: %d %v", code, m)
	}
}

func TestRunStepLogFollow(t *testing.T) {
	a := newStepAPI(t)
	plan := planJSON(t, a.stepJob(t, "follow", "---\nruntime: steps\nsteps:\n  - {id: upload, run: rclone}\n---\n"))
	a.seedRun(t, "01FOLLOW", a.jobID(t, "follow"), "job", "running", "", map[string]any{"runtime": "steps", "steps_json": plan})
	a.seedSteps(t, "01FOLLOW", stepRow{step: "upload", try: 1, idx: 0, typ: "command", status: "running"})
	writeFile(t, home.RunStepLogPath("01FOLLOW", "upload", 1), "line one\n")

	stream := a.follow(t, "/v1/runs/01FOLLOW/steps/upload/log?follow=1")
	waittest.Until(t, "the first line of the log", func() bool { return strings.Contains(stream.String(), "data: line one\n") })
	if text := stream.String(); !strings.HasPrefix(text, "event: ready\ndata: {\"offset\":0,\"total\":1,\"try\":1}\n\ndata: line one\n\n") {
		t.Fatalf("the stream starts with:\n%s", text)
	}

	// A second try takes over the stream.
	a.seedSteps(t, "01FOLLOW", stepRow{step: "upload", try: 2, idx: 0, typ: "command", status: "running"})
	writeFile(t, home.RunStepLogPath("01FOLLOW", "upload", 2), "second try\n")
	waittest.Until(t, "the second try", func() bool { return strings.Contains(stream.String(), "data: second try\n") })
	if text := stream.String(); !strings.Contains(text, "event: try\ndata: {\"try\":2}\n\ndata: second try\n") {
		t.Fatalf("the stream lacks the try frame:\n%s", text)
	}

	// The run ends: the stream ends two ticks later.
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := a.st.DB().Exec(`UPDATE runs SET status='failed', end_reason='step', ended_at=? WHERE id='01FOLLOW'`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := a.st.DB().Exec(`UPDATE run_steps SET status='failed', end_reason='exit', exit_code=1, ended_at=? WHERE run_id='01FOLLOW' AND try=2`, now); err != nil {
		t.Fatal(err)
	}
	waittest.Until(t, "the stream to end", stream.done)
}

func TestRunRetryFromStep(t *testing.T) {
	a := newStepAPI(t)
	path := a.stepJob(t, "again", threeStepsJob)
	plan := planJSON(t, path)
	zero, one := 0, 1
	put := func(id, status, end, secondStatus string, second int) {
		a.seedRun(t, id, a.jobID(t, "again"), "job", status, end, map[string]any{"runtime": "steps", "steps_json": plan})
		a.seedSteps(t, id,
			stepRow{step: "one", try: 1, idx: 0, typ: "command", status: "ok", end: "exit", exit: &zero, ended: true},
			stepRow{step: "two", try: 1, idx: 1, typ: "command", status: secondStatus, end: "exit", exit: &second, ended: true},
		)
	}
	put("01FAILED", "failed", "step", "failed", one)
	put("01DONE", "complete", "result", "ok", zero)
	retry := func(id, from string) (int, map[string]any) {
		t.Helper()
		var body any
		if from != "" {
			body = map[string]any{"from_step": from}
		}
		code, m, _ := a.call(t, "POST", "/v1/runs/"+id+"/retry", body)
		return code, m
	}
	code, m := retry("01FAILED", "two")
	run, _ := m["run"].(map[string]any)
	if code != http.StatusCreated || m["action"] != "retry_from_step" || m["from_step"] != "two" || fmt.Sprint(m["copied_steps"]) != "[one]" ||
		run["previous_run_id"] != "01FAILED" || run["from_step"] != "two" {
		t.Fatalf("retry from a step: %d %v", code, m)
	}
	if done := a.waitRunEnded(t, fmt.Sprint(run["id"])); done["status"] != "failed" || done["end_reason"] != "step" {
		t.Fatalf("the new run ends at the step again: %v", done["status"])
	}
	code, m = retry("01DONE", "three")
	if run, _ = m["run"].(map[string]any); code != http.StatusCreated || m["from_step"] != "three" || fmt.Sprint(m["copied_steps"]) != "[one two]" {
		t.Fatalf("retry a complete run from a step: %d %v", code, m)
	}
	if done := a.waitRunEnded(t, fmt.Sprint(run["id"])); done["status"] != "complete" {
		t.Fatalf("the new run completes: %v", done["status"])
	}
	// Without a step, a complete run keeps its 409.
	if code, m = retry("01DONE", ""); code != http.StatusConflict || errCode(m) != "conflict" {
		t.Fatalf("retry a complete run with no step: %d %v", code, m)
	}
	if code, m = retry("01FAILED", "nope"); code != http.StatusNotFound || !strings.Contains(errMsg(m), "step nope") {
		t.Fatalf("an unknown step: %d %v", code, m)
	}
	if code, m = retry("01FAILED", "three"); code != http.StatusConflict || !strings.Contains(errMsg(m), "step two") {
		t.Fatalf("a step after a step with no result: %d %v", code, m)
	}
	// A Reject holds the steps after it.
	asks := planJSON(t, a.stepJob(t, "asks", askJob))
	a.seedRun(t, "01REJECT", a.jobID(t, "asks"), "job", "skipped", "check", map[string]any{"runtime": "steps", "steps_json": asks})
	a.seedSteps(t, "01REJECT",
		stepRow{step: "triage", try: 1, idx: 0, typ: "command", status: "ok", end: "exit", exit: &zero, ended: true},
		stepRow{step: "ask", try: 1, idx: 1, typ: "ask", status: "ok", end: "rejected", ended: true},
	)
	if code, m = retry("01REJECT", "file"); code != http.StatusConflict || errCode(m) != "conflict" || !strings.Contains(errMsg(m), "Step 2 was rejected.") {
		t.Fatalf("a step after a Reject: %d %v", code, m)
	}
	// A prompt run has no step to start at.
	createTestJob(t, a.base, a.wsID, "plain")
	a.seedRun(t, "01PROMPT", a.jobID(t, "plain"), "job", "failed", "sentinel", nil)
	if code, m = retry("01PROMPT", "one"); code != http.StatusBadRequest || !strings.Contains(errMsg(m), "from_step needs a run of a step job") {
		t.Fatalf("from_step on a prompt run: %d %v", code, m)
	}
	if code, m = retry("01PROMPT", ""); code != http.StatusCreated || m["action"] != "rerun_with_note" {
		t.Fatalf("a retry with no body on a prompt run: %d %v", code, m)
	}
	if run, _ = m["run"].(map[string]any); run != nil {
		a.waitRunEnded(t, fmt.Sprint(run["id"]))
	}
}

// TestStepSendAccess: a command step sends through a connection of its agent.
// Trebi refuses it a connection that the job does not have, and the step names
// that connection.
func TestStepSendAccess(t *testing.T) {
	a := newStepAPI(t)
	a.s.WireConnections()
	addConnections(t, a.base, "chat", "other")
	post := func(path string) string {
		return `curl -s -o /dev/null -w '%{http_code}' -X POST -H "` + tools.HeaderRunToken + `: $TREBI_RUN_TOKEN" -d '{"room":"r1","text":"hi"}' ` +
			a.base + "/v1/connectors/" + path + " | tee /dev/stderr | grep -qv 403"
	}
	step := func(id, path string) string {
		return "  - id: " + id + "\n    on_fail: continue\n    run: |\n      sleep 0.3\n      " + post(path) + "\n"
	}
	a.stepJob(t, "send", "---\nruntime: steps\nconnectors: [chat]\nsteps:\n"+step("kit", "chat/send")+step("kit_op", "chat/operations/rows/call")+
		step("other", "other/send")+step("other_op", "other/operations/rows/call")+"---\n")
	code, m, _ := a.call(t, "POST", "/v1/jobs/ops%2Fsend/run?workspace="+a.wsID, nil)
	if code != http.StatusCreated {
		t.Fatalf("launch: %d %v", code, m)
	}
	id := fmt.Sprint(m["id"])
	a.waitRunEnded(t, id)
	steps := a.steps(t, id)
	if len(steps) != 4 {
		t.Fatalf("steps: %v", steps)
	}
	for i, raw := range steps {
		try := raw.(map[string]any)["tries"].([]any)[0].(map[string]any)
		refused, _ := try["refused"].(map[string]any)
		if i < 2 {
			if try["status"] != "ok" || refused != nil {
				t.Fatalf("a connection of the job: %v", try)
			}
			continue
		}
		if try["status"] != "failed" || try["end_reason"] != "access" || try["error"] != "This job has no access to OTHER." ||
			refused["slug"] != "other" || refused["title"] != "OTHER" || refused["id"] == "" {
			t.Fatalf("a connection that the job does not have: %v", try)
		}
	}
}

// TestRetryStepRunLogin: a step run that a missing login or a locked secret
// source ended before its first step starts again with a plain retry. A retry
// from a step that ended so keeps the steps that it reuses.
func TestRetryStepRunLogin(t *testing.T) {
	a := newStepAPI(t)
	path := a.stepJob(t, "login", "---\nruntime: steps\nsteps:\n  - {id: one, run: sleep 0.3}\n  - {id: two, run: sleep 0.3}\n---\n")
	a.seedRun(t, "01LOGIN", a.jobID(t, "login"), "job", "failed", "connector_login", map[string]any{"runtime": "steps"})
	code, m, _ := a.call(t, "POST", "/v1/runs/01LOGIN/retry", nil)
	if code != http.StatusCreated {
		t.Fatalf("retry: %d %v", code, m)
	}
	id := fmt.Sprint(m["id"])
	if done := a.waitRunEnded(t, id); done["status"] != "complete" {
		t.Fatalf("the new run: %v", done)
	}

	zero, one := 0, 1
	a.seedRun(t, "01BASE", a.jobID(t, "login"), "job", "failed", "step", map[string]any{"runtime": "steps", "steps_json": planJSON(t, path)})
	a.seedSteps(t, "01BASE",
		stepRow{step: "one", try: 1, idx: 0, typ: "command", status: "ok", end: "exit", exit: &zero, ended: true},
		stepRow{step: "two", try: 1, idx: 1, typ: "command", status: "failed", end: "exit", exit: &one, ended: true},
	)
	a.seedRun(t, "01LOCKED", a.jobID(t, "login"), "job", "failed", "secrets_locked", map[string]any{"runtime": "steps", "from_step": "two", "previous_run_id": "01BASE"})
	code, m, _ = a.call(t, "POST", "/v1/runs/01LOCKED/retry", nil)
	run, _ := m["run"].(map[string]any)
	if code != http.StatusCreated || m["from_step"] != "two" || fmt.Sprint(m["copied_steps"]) != "[one]" {
		t.Fatalf("retry of a retry from a step: %d %v", code, m)
	}
	if done := a.waitRunEnded(t, fmt.Sprint(run["id"])); done["status"] != "complete" {
		t.Fatalf("the new run from a step: %v", done)
	}
}

// TestJobGetConnections: a step job lists the connections of its agent and
// its own, also those that a linked job takes from its template. A prompt job
// has no list.
func TestJobGetConnections(t *testing.T) {
	_, base, _ := startAPI(t)
	addConnections(t, base, "chat", "other")
	dir := t.TempDir()
	const steps = "steps:\n  - {id: a, run: echo a}\n"
	for path, text := range map[string]string{
		"templates/flow/TEMPLATE.md":        "---\ntitle: Flow\n---\n\nWork.\n",
		"templates/flow/jobs/linked/JOB.md": "---\ntitle: Linked\nconnectors: [other]\n---\n",
		"agents/ops/AGENT.md":               "---\ndescription: Test agent.\ntemplate:\n  ref: flow\nkit:\n  connectors: [chat]\n---\n",
		"agents/ops/linked/JOB.md":          "---\ntemplate: flow/linked\nruntime: steps\n" + steps + "---\n",
		"agents/ops/own/JOB.md":             "---\nruntime: steps\nconnectors: [chat, email, gone]\n" + steps + "---\n",
		"agents/ops/plain/JOB.md":           "---\nharness: fake\nconnectors: [other]\n---\n\nWork.\n",
	} {
		writeTestFile(t, filepath.Join(dir, path), text)
	}
	wsID := addWorkspace(t, base, dir, "conn-ws")
	const chat = `{"from":"agent","slug":"chat","title":"CHAT"}`
	for name, want := range map[string]string{
		"own":    `[` + chat + `,{"from":"job","slug":"email","title":"Email"},{"from":"job","slug":"gone","title":"gone"}]`,
		"linked": `[` + chat + `,{"from":"job","slug":"other","title":"OTHER"}]`,
		"plain":  "null",
	} {
		code, m, _ := doJSON(t, "GET", base+"/v1/jobs/ops%2F"+name+"?workspace="+wsID, nil)
		if got, _ := json.Marshal(m["connections"]); code != http.StatusOK || string(got) != want {
			t.Errorf("%s: %d %s, want %s (parse error %v)", name, code, got, want, m["parse_error"])
		}
	}
}

func TestRunSkipChecks(t *testing.T) {
	a := newStepAPI(t)
	a.stepJob(t, "guard", "---\nruntime: steps\nsteps:\n  - {id: look, run: 'echo 0', match: Number(event.stdout) > 0}\n  - {id: go, run: 'sleep 0.5; echo go'}\n---\n")
	launch := func(skip bool) string {
		t.Helper()
		var body any
		if skip {
			body = map[string]any{"skip_checks": true}
		}
		code, m, _ := a.call(t, "POST", "/v1/jobs/ops%2Fguard/run?workspace="+a.wsID, body)
		if code != http.StatusCreated {
			t.Fatalf("launch: %d %v", code, m)
		}
		return fmt.Sprint(m["id"])
	}
	rows := func(id string) (string, string) {
		t.Helper()
		_, m, _ := a.call(t, "GET", "/v1/runs/"+id+"/steps", nil)
		steps := m["steps"].([]any)
		look, next := steps[0].(map[string]any), steps[1].(map[string]any)
		return fmt.Sprint(look["tries"].([]any)[0].(map[string]any)["end_reason"]), fmt.Sprint(next["status"])
	}
	id := launch(true)
	if done := a.waitRunEnded(t, id); done["status"] != "complete" {
		t.Fatalf("the run with skip_checks: %v", done["status"])
	}
	if look, next := rows(id); look != "bypass" || next != "ok" {
		t.Fatalf("with skip_checks: look %s next %s", look, next)
	}
	id = launch(false)
	if done := a.waitRunEnded(t, id); done["status"] != "skipped" || done["end_reason"] != "check" {
		t.Fatalf("the run without skip_checks: %v %v", done["status"], done["end_reason"])
	}
	if look, next := rows(id); look != "no_match" || next != "not_run" {
		t.Fatalf("without skip_checks: look %s next %s", look, next)
	}
}

// testPipeline is a step job whose second step reads the outputs of the
// first and runs only while a size is above 0. A step that a test runs
// waits a moment, so that it does not end before its session starts.
const testPipeline = `---
runtime: steps
steps:
  - id: dump
    run: 'sleep 0.3; echo "{\"path\":\"/tmp/dump.sql\",\"size\":42}"'
    outputs: {path: {type: string}, size: {type: integer}}
  - id: upload
    run: 'sleep 0.3; echo "upload {{ steps.dump.path }}"'
    inputs: {path: steps.dump.path, size: steps.dump.size}
    if: steps.dump.size > 0
  - id: notify
    run: 'sleep 0.3; echo notified'
---
`

// testGated is a step job with a required input that its second step reads.
const testGated = `---
runtime: steps
inputs: {bucket: {type: string, required: true}}
steps:
  - id: dump
    run: echo dumping
    outputs: {path: {type: string}}
  - id: upload
    run: 'echo "upload {{ steps.dump.path }} to {{ inputs.bucket }}"'
    inputs: {path: steps.dump.path, bucket: inputs.bucket}
---
`

// stepTest posts a test of a step of a job of ops.
func (a *stepAPI) stepTest(t *testing.T, job, step string, body any) (int, map[string]any) {
	t.Helper()
	code, m, _ := a.call(t, "POST", "/v1/jobs/ops%2F"+job+"/steps/"+step+"/test", body)
	return code, m
}

// TestStepTestShowTyped: show prints what the step starts with, from typed
// values by input name and by full reference. It writes no run row.
func TestStepTestShowTyped(t *testing.T) {
	a := newStepAPI(t)
	a.stepJob(t, "pipeline", testPipeline)
	for _, tc := range []struct {
		inputs   map[string]any
		stdin    string
		ifResult any
		written  string // in the command
	}{
		{map[string]any{"path": "/tmp/dump.sql", "size": 42}, `map[path:/tmp/dump.sql size:42]`, true, "/tmp/dump.sql"},
		{map[string]any{"steps.dump.path": "/tmp/other.sql", "steps.dump.size": 7}, `map[path:/tmp/other.sql size:7]`, true, "/tmp/other.sql"},
		{map[string]any{"steps.dump.path": "/tmp/dump.sql", "size": 0}, `map[path:/tmp/dump.sql size:0]`, false, "/tmp/dump.sql"},
	} {
		code, m := a.stepTest(t, "pipeline", "upload", map[string]any{"inputs": tc.inputs, "show": true})
		if code != http.StatusOK || m["show"] != true || m["step"] != "upload" || m["type"] != "command" || m["job"] != "" || m["prompt"] != "" {
			t.Fatalf("show: %d %v", code, m)
		}
		if fmt.Sprint(m["stdin"]) != tc.stdin || fmt.Sprint(m["inputs"]) != tc.stdin || !strings.Contains(fmt.Sprint(m["command"]), tc.written) ||
			m["if_result"] != tc.ifResult || m["if"] != "steps.dump.size > 0" || fmt.Sprint(m["missing"]) != "[]" || m["working_dir"] == "" {
			t.Fatalf("show with %v: %v", tc.inputs, m)
		}
	}
	var runs int
	if err := a.st.DB().QueryRow(`SELECT COUNT(*) FROM runs`).Scan(&runs); err != nil || runs != 0 {
		t.Fatalf("show wrote %d run rows (err %v)", runs, err)
	}
	// An unknown step is not in the saved job: apply a change first (D12).
	if code, m := a.stepTest(t, "pipeline", "nope", map[string]any{"show": true}); code != http.StatusNotFound || errCode(m) != "not_found" {
		t.Fatalf("an unknown step: %d %v", code, m)
	}
}

// TestStepTestShowAction: show gives the action, what it does and its state.
// It calls nothing.
func TestStepTestShowAction(t *testing.T) {
	f := newSendFixture(t)
	f.stepJob(t, "tell", `---
runtime: steps
steps:
  - {id: a, run: echo, outputs: {who: {type: string}}}
  - {id: mail, connection: shop, action: notify, inputs: {to: steps.a.who}}
  - {id: tell, connection: chat, action: send, inputs: {to: friend, text: "Hi {{ steps.a.who }}"}}
---
`)
	for _, tc := range []struct{ step, connection, action, label, inputs string }{
		{"mail", "shop", "notify", "notify", "map[to:sam@x.io]"},
		{"tell", "chat", "send", "Send a message", "map[text:Hi sam@x.io to:friend]"},
	} {
		code, m := f.e.do(t, http.MethodPost, "/v1/jobs/asker%2Ftell/steps/"+tc.step+"/test?workspace="+f.ws,
			map[string]any{"show": true, "inputs": map[string]any{"steps.a.who": "sam@x.io"}})
		if code != http.StatusOK || m["type"] != "action" || m["connection"] != tc.connection || m["action"] != tc.action || m["action_label"] != tc.label ||
			m["readonly"] != nil || m["state"] != "on" || fmt.Sprint(m["inputs"]) != tc.inputs {
			t.Fatalf("show %s: %d %v", tc.step, code, m)
		}
	}
	if n, sent := f.calls(t), f.sentMessages(t); n != 0 || sent != 0 {
		t.Fatalf("show ran %d programs and sent %d messages", n, sent)
	}
}

// stepJob makes a job of the agent asker.
func (f sendFixture) stepJob(t *testing.T, name, md string) {
	t.Helper()
	code, body := f.e.do(t, http.MethodPost, "/v1/jobs", map[string]any{"workspace": f.ws, "name": name, "agent": "asker", "markdown": md})
	if code != http.StatusCreated {
		t.Fatalf("create job %s: %d %v", name, code, body)
	}
}

// TestStepRunSendsMessage: a step sends one message to a contact. A message
// to another room waits for a person, and the run goes on.
func TestStepRunSendsMessage(t *testing.T) {
	f := newSendFixture(t)
	conns := connectors.New(f.e.st, f.e.api.Workspaces(), nil)
	if err := conns.Load(); err != nil {
		t.Fatal(err)
	}
	f.e.api.Runs().WithActions(conns) // as the daemon does
	for _, tc := range []struct {
		to   string
		held bool
		sent int
	}{{"friend", false, 1}, {"stranger", true, 1}} {
		name := "tell-" + tc.to
		f.stepJob(t, name, "---\nruntime: steps\nsteps:\n  - {id: tell, connection: chat, action: send, inputs: {to: "+tc.to+", text: Hi}, outputs: {sent: {type: boolean}}}\n---\n")
		code, run := f.e.do(t, http.MethodPost, "/v1/runs?wait_ms=30000", map[string]any{"workspace": f.ws, "job": "asker/" + name})
		if code != http.StatusCreated || run["status"] != "complete" {
			t.Fatalf("%s: %d %v", name, code, run)
		}
		_, m := f.e.do(t, http.MethodGet, "/v1/runs/"+run["id"].(string)+"/steps", nil)
		step := m["steps"].([]any)[0].(map[string]any)
		try := step["tries"].([]any)[0].(map[string]any)
		if step["status"] != "ok" || step["connection"] != "chat" || step["action"] != "send" || (try["held_id"] != "") != tc.held ||
			(step["summary"] == "Held for a person") != tc.held {
			t.Fatalf("%s: %v", name, step)
		}
		if items := f.heldItems(t); len(items) != 0 != tc.held || tc.held && items[0].ID != try["held_id"] {
			t.Fatalf("%s: held items %+v, step %v", name, items, try)
		}
		if n := f.sentMessages(t); n != tc.sent {
			t.Fatalf("%s: %d messages, want %d", name, n, tc.sent)
		}
	}
	// Each item of a loop sends its own message.
	f.stepJob(t, "tell-each", `---
runtime: steps
steps:
  - {id: new, run: "echo '{\"items\":[1,2]}'", outputs: {items: {type: list}}}
  - id: each
    for_each: steps.new.items
    steps:
      - {id: tell, connection: chat, action: send, inputs: {to: friend, text: "Item {{ item }}"}}
---
`)
	if code, run := f.e.do(t, http.MethodPost, "/v1/runs?wait_ms=30000", map[string]any{"workspace": f.ws, "job": "asker/tell-each"}); code != http.StatusCreated || run["status"] != "complete" {
		t.Fatalf("tell-each: %d %v", code, run)
	}
	if n := f.sentMessages(t); n != 3 {
		t.Fatalf("tell-each: %d messages, want 3", n)
	}
}

// TestOperationsListSend: a channel, the Trebi email and the notifications
// have the built-in send next to their operations. inspect=1 asks the MCP
// server of a connection for its tools.
func TestOperationsListSend(t *testing.T) {
	f := newSendFixture(t)
	srv := mcptest.Start(t)
	for slug, url := range map[string]string{"warehouse": srv.URL, "gone": "http://127.0.0.1:1"} {
		if code, m := f.e.do(t, http.MethodPost, "/v1/connectors", map[string]any{"type": slug, "slug": slug, "from": "inline", "manifest": map[string]any{
			"schema": "trebi-connector/1", "name": slug, "title": slug, "description": "Test connector", "version": "1.0.0",
			"actions": map[string]any{"mcp": map[string]any{"url": url}},
		}}); code != http.StatusCreated {
			t.Fatalf("connector %s: %d %v", slug, code, m)
		}
	}
	list := func(ref, query string) (int, map[string]any) {
		return f.e.do(t, http.MethodGet, "/v1/connectors/"+ref+"/operations?workspace="+f.ws+query, nil)
	}
	for _, tc := range []struct {
		ref, label string
		items      int
	}{{"chat", "Send a message", 0}, {"email", "Send an email", 0}, {"notify", "Notify me", 0}, {"shop", "", 3}, {"warehouse", "", 0}} {
		code, m := list(tc.ref, "")
		items, _ := m["items"].([]any)
		send, _ := m["send"].(map[string]any)
		if code != http.StatusOK || items == nil || len(items) != tc.items || (send != nil) != (tc.label != "") {
			t.Fatalf("%s: %d %v", tc.ref, code, m)
		}
		if send != nil && (send["label"] != tc.label || send["state"] != "on" || send["input"] == nil) {
			t.Fatalf("%s: %v", tc.ref, send)
		}
	}
	if n := srv.Requests.Load(); n != 0 {
		t.Fatalf("a list with no inspect sent %d requests", n)
	}
	code, m := list("warehouse", "&inspect=1")
	if got := fmt.Sprint(m["items"]); code != http.StatusOK || !strings.Contains(got, "name:database") || !strings.Contains(got, "tool:true") {
		t.Fatalf("inspect: %d %v", code, m)
	}
	if code, m = list("gone", "&inspect=1"); code != http.StatusBadGateway || !strings.Contains(errMsg(m), "gone does not answer") {
		t.Fatalf("a server that does not answer: %d %v", code, m)
	}
}

// TestStepTestMissing: a value that the step reads and that no source gives
// stops the test with the list of the missing values. show answers the
// same list and nothing runs.
func TestStepTestMissing(t *testing.T) {
	a := newStepAPI(t)
	a.stepJob(t, "gated", testGated)
	const missing = "[steps.dump.path inputs.bucket]"
	code, m := a.stepTest(t, "gated", "upload", nil)
	if code != http.StatusBadRequest || errCode(m) != "validation" || fmt.Sprint(errDetails(m)["missing"]) != missing ||
		!strings.Contains(errMsg(m), "step upload needs steps.dump.path, inputs.bucket; type them, pick a run, or run the earlier steps first") {
		t.Fatalf("no inputs: %d %v", code, m)
	}
	code, m = a.stepTest(t, "gated", "upload", map[string]any{"show": true})
	if code != http.StatusOK || fmt.Sprint(m["missing"]) != missing || fmt.Sprint(m["inputs"]) != "map[bucket:<nil>]" ||
		!strings.Contains(fmt.Sprint(m["command"]), `{{ steps.dump.path }}`) || m["if_result"] != nil {
		t.Fatalf("show with no inputs: %d %v", code, m)
	}
	// The required input alone leaves the outputs of the earlier step missing.
	if code, m = a.stepTest(t, "gated", "upload", map[string]any{"inputs": map[string]any{"bucket": "reports"}}); code != http.StatusBadRequest ||
		fmt.Sprint(errDetails(m)["missing"]) != "[steps.dump.path]" {
		t.Fatalf("the job input alone: %d %v", code, m)
	}
	var runs int
	if err := a.st.DB().QueryRow(`SELECT COUNT(*) FROM runs`).Scan(&runs); err != nil || runs != 0 {
		t.Fatalf("a refused test wrote %d run rows (err %v)", runs, err)
	}
}

// TestStepTestFromRun: the rows of the steps before the tested step come
// from a past run. The test runs that step only, with its outputs, and the
// run list shows it with role=test only.
func TestStepTestFromRun(t *testing.T) {
	a := newStepAPI(t)
	path := a.stepJob(t, "pipeline", testPipeline)
	jobID := a.jobID(t, "pipeline")
	zero := 0
	a.seedRun(t, "01PAST", jobID, "job", "complete", "result", map[string]any{"runtime": "steps", "steps_json": planJSON(t, path)})
	a.seedSteps(t, "01PAST",
		stepRow{step: "dump", try: 1, idx: 0, typ: "command", status: "ok", end: "exit", exit: &zero, ended: true},
		stepRow{step: "upload", try: 1, idx: 1, typ: "command", status: "ok", end: "exit", exit: &zero, ended: true},
		stepRow{step: "notify", try: 1, idx: 2, typ: "command", status: "ok", end: "exit", exit: &zero, ended: true},
	)
	if _, err := a.st.DB().Exec(`UPDATE run_steps SET outputs_json='{"path":"/tmp/dump.sql","size":42}' WHERE run_id='01PAST' AND step_id='dump'`); err != nil {
		t.Fatal(err)
	}
	code, m := a.stepTest(t, "pipeline", "upload", map[string]any{"from_run": "01PAST"})
	run, _ := m["run"].(map[string]any)
	if code != http.StatusCreated || m["step"] != "upload" || m["show"] != false || run["role"] != "test" || run["from_step"] != "upload" || run["id"] == "" {
		t.Fatalf("a test from a run: %d %v", code, m)
	}
	id := fmt.Sprint(run["id"])
	if done := a.waitRunEnded(t, id); done["status"] != "complete" {
		t.Fatalf("the test ends %v", done["status"])
	}
	_, views, _ := a.call(t, "GET", "/v1/runs/"+id+"/steps", nil)
	if got := stepStatuses(views); fmt.Sprint(got) != "map[dump:copied notify:not_run upload:ok]" {
		t.Fatalf("the steps of the test: %v", views)
	}
	// The input object of the step holds the outputs of the past run.
	if b, err := os.ReadFile(filepath.Join(home.RunStepDir(id), "upload.1.in.json")); err != nil || string(b) != `{"path":"/tmp/dump.sql","size":42}` {
		t.Fatalf("the input of upload: %q (err %v)", b, err)
	}
	// The run list leaves the test out. The role filter lists it.
	_, list, _ := a.call(t, "GET", "/v1/runs?workspace="+a.wsID, nil)
	if fmt.Sprint(runsOf(list)) != "[01PAST]" {
		t.Fatalf("the run list has the test: %v", runsOf(list))
	}
	_, list, _ = a.call(t, "GET", "/v1/runs?workspace="+a.wsID+"&role=test&job="+jobID, nil)
	if fmt.Sprint(runsOf(list)) != "["+id+"]" {
		t.Fatalf("the test runs of the job: %v", runsOf(list))
	}
	// A retry starts a real run from the rows of a run. A test is no run
	// of the job.
	if code, m, _ := a.call(t, "POST", "/v1/runs/"+id+"/retry", map[string]any{"from_step": "upload"}); code != http.StatusConflict ||
		errCode(m) != "test_run" || !strings.Contains(errMsg(m), "This run is a test of step upload") {
		t.Fatalf("a retry of a test: %d %v", code, m)
	}
	if _, list, _ := a.call(t, "GET", "/v1/runs?workspace="+a.wsID, nil); len(runsOf(list)) != 1 {
		t.Fatalf("%d runs after the retry, want the past run only", len(runsOf(list)))
	}
}

// TestStepTestFromRunOtherJob: a past run of another job, a run that is not
// there, and a run that stopped before the steps of the tested step give
// 400.
func TestStepTestFromRunOtherJob(t *testing.T) {
	a := newStepAPI(t)
	path := a.stepJob(t, "pipeline", testPipeline)
	createTestJob(t, a.base, a.wsID, "other")
	a.seedRun(t, "01OTHER", a.jobID(t, "other"), "job", "failed", "sentinel", nil)
	a.seedRun(t, "01STOPPED", a.jobID(t, "pipeline"), "job", "failed", "step", map[string]any{"runtime": "steps", "steps_json": planJSON(t, path)})
	for _, tc := range []struct{ from, text string }{
		{"01OTHER", "run 01OTHER is not a run of job ops/pipeline"},
		{"01NOPE", "run 01NOPE is not found"},
		{"01STOPPED", "run 01STOPPED did not finish the steps before upload"},
	} {
		if code, m := a.stepTest(t, "pipeline", "upload", map[string]any{"from_run": tc.from}); code != http.StatusBadRequest || !strings.Contains(errMsg(m), tc.text) {
			t.Errorf("from %s: %d %v, want 400 with %q", tc.from, code, m, tc.text)
		}
	}
}

// TestStepTestRunEarlier: the steps before the tested step run first, then
// the run stops. The step after has no row.
func TestStepTestRunEarlier(t *testing.T) {
	a := newStepAPI(t)
	a.stepJob(t, "pipeline", testPipeline)
	code, m := a.stepTest(t, "pipeline", "upload", map[string]any{"run_earlier": true})
	run, _ := m["run"].(map[string]any)
	if code != http.StatusCreated || run["role"] != "test" || run["from_step"] != "upload" {
		t.Fatalf("a test with run_earlier: %d %v", code, m)
	}
	id := fmt.Sprint(run["id"])
	if done := a.waitRunEnded(t, id); done["status"] != "complete" {
		t.Fatalf("the test ends %v", done["status"])
	}
	_, views, _ := a.call(t, "GET", "/v1/runs/"+id+"/steps", nil)
	if got := stepStatuses(views); fmt.Sprint(got) != "map[dump:ok notify:not_run upload:ok]" {
		t.Fatalf("the steps of the test: %v", views)
	}
	if b, err := os.ReadFile(filepath.Join(home.RunStepDir(id), "upload.1.in.json")); err != nil || string(b) != `{"path":"/tmp/dump.sql","size":42}` {
		t.Fatalf("the input of upload: %q (err %v)", b, err)
	}
}

// TestStepShowTested: step_show gives the name and the type of each value of
// the last good test, also of a value that the step does not declare. A step
// with no good test gives none.
// TestStepTestLoop tests a loop, and a step of a loop, for one item. The
// printed line of a step names the values that it read.
func TestStepTestLoop(t *testing.T) {
	a := newStepAPI(t)
	a.stepJob(t, "loop", `---
runtime: steps
steps:
  - id: new
    run: echo '{"day":"monday","items":[{"org":"Acme"},{"org":"Blue"}]}'
    outputs: {items: {type: list}, day: {type: string}}
  - id: each
    for_each: steps.new.items
    label: "{{ item.org }}"
    steps:
      - id: cause
        run: 'echo "{\"title\":\"$TREBI_STEP_ID\"}"'
        outputs: {title: {type: string}}
      - id: tell
        if: item.org != ""
        run: echo {{ item.org }} {{ steps.cause.title }} {{ steps.new.day }}
---
`)
	a.stepJob(t, "onevents", `---
runtime: steps
steps:
  - {id: each, for_each: run.events, steps: [{id: tell, run: "echo {{ item.sender }}"}]}
---
`)
	_, m, _ := a.call(t, "POST", "/v1/jobs/ops%2Floop/run", map[string]any{"workspace": a.wsID})
	past := fmt.Sprint(m["id"])
	if done := a.waitRunEnded(t, past); done["status"] != "complete" {
		t.Fatalf("the past run ends %v", done)
	}
	for _, tc := range []struct {
		job, step string
		body      map[string]any
		printed   string // by the tested step
		missing   string
		err       string
	}{
		{job: "loop", step: "tell", body: map[string]any{"from_run": past, "item": 2}, printed: "Blue cause@2 monday"},
		{job: "loop", step: "tell", body: map[string]any{"from_run": past}, printed: "Acme cause@1 monday"},
		{job: "loop", step: "tell", body: map[string]any{"run_earlier": true}, printed: "Acme cause@1 monday"},
		{job: "loop", step: "tell", body: map[string]any{"inputs": map[string]any{"item.org": "Cora", "steps.cause.title": "x", "steps.new.day": "friday"}}, printed: "Cora x friday"},
		{job: "loop", step: "each", body: map[string]any{"from_run": past}, printed: "Acme cause@1 monday"},
		{job: "onevents", step: "each", body: map[string]any{"inputs": map[string]any{"item.sender": "Ann"}}, printed: "Ann"},
		{job: "onevents", step: "tell", body: map[string]any{"inputs": map[string]any{"item": map[string]any{"sender": "Bob"}}}, printed: "Bob"},
		{job: "loop", step: "tell", body: map[string]any{}, missing: "[steps.cause.title steps.new.day item.org]"},
		{job: "loop", step: "each", body: map[string]any{}, missing: "[steps.new.items steps.new.day]"},
		{job: "onevents", step: "each", body: map[string]any{}, missing: "[item.sender]"},
		{job: "onevents", step: "tell", body: map[string]any{"run_earlier": true}, err: "a test has no events"},
		{job: "loop", step: "tell", body: map[string]any{"from_run": past, "item": 3}, err: "has no item 3"},
		{job: "loop", step: "new", body: map[string]any{"from_run": past, "item": 1}, err: "item is the number"},
		{job: "loop", step: "tell", body: map[string]any{"item": 1}, err: "item is the number"},
	} {
		code, m := a.stepTest(t, tc.job, tc.step, tc.body)
		if tc.printed == "" {
			details, _ := m["error"].(map[string]any)["details"].(map[string]any)
			if code != http.StatusBadRequest || !strings.Contains(errMsg(m), tc.err) || tc.missing != "" && fmt.Sprint(details["missing"]) != tc.missing {
				t.Errorf("%s %v: %d %v", tc.step, tc.body, code, m)
			}
			continue
		}
		run, _ := m["run"].(map[string]any)
		if code != http.StatusCreated || run["role"] != "test" || run["from_step"] != tc.step {
			t.Errorf("%s %v: %d %v", tc.step, tc.body, code, m)
			continue
		}
		id := fmt.Sprint(run["id"])
		done := a.waitRunEnded(t, id)
		b, err := os.ReadFile(home.RunStepOutPath(id, "tell@1", 1))
		if done["status"] != "complete" || err != nil || strings.TrimSpace(string(b)) != tc.printed {
			t.Errorf("%s %v: ends %v, prints %q (%v), want %q", tc.step, tc.body, done["status"], b, err, tc.printed)
		}
	}
	// The show mode keeps the shape of the command when no source gives a value.
	_, m = a.stepTest(t, "loop", "tell", map[string]any{"show": true, "inputs": map[string]any{"steps.new.day": "friday"}})
	if got := fmt.Sprint(m["command"]); !strings.Contains(got, "{{ item.org }}") || !strings.Contains(got, "friday") || m["if_result"] != false && m["if_result"] != nil {
		t.Errorf("show with no item: %v", m)
	}
	// The form offers the values of the last test of a step of a loop.
	_, m = a.stepTest(t, "loop", "cause", map[string]any{})
	a.waitRunEnded(t, fmt.Sprint(m["run"].(map[string]any)["id"]))
	_, m, _ = a.call(t, "GET", "/v1/jobs/ops%2Floop/steps/cause", nil)
	if tested, _ := m["tested"].(map[string]any); fmt.Sprint(m["index"]) != "1" || tested["title"] == nil {
		t.Errorf("the last test of a step of a loop: %v", m)
	}
}

func TestStepShowTested(t *testing.T) {
	a := newStepAPI(t)
	out := filepath.Join(t.TempDir(), "out.json")
	a.stepJob(t, "gives", `---
runtime: steps
steps:
  - {id: json, run: "cat `+out+`", outputs: {rows: {type: list}}}
  - {id: open, run: "cat `+out+`"}
  - {id: text, run: "echo 7 files", extract: "({files: Number(event.stdout.split(' ')[0]), all: event.stdout})", outputs: {files: {type: integer}}}
  - {id: words, run: echo hello}
---
`)
	tested := func(step string) string {
		code, m, _ := a.call(t, "GET", "/v1/jobs/ops%2Fgives/steps/"+step+"?workspace="+a.wsID, nil)
		if code != http.StatusOK || m["id"] != step {
			t.Fatalf("show %s: %d %v", step, code, m)
		}
		types, _ := m["tested"].(map[string]any)
		return strings.TrimSuffix(strings.TrimPrefix(fmt.Sprint(types), "map["), "]")
	}
	const values = "big:number count:integer name:string ok:boolean rows:list"
	for _, tc := range []struct{ step, print, status, want string }{
		{"json", "", "", ""}, // no test yet
		{"json", `{"rows": [{"id": 1}], "count": 5, "big": 1.5, "name": "a", "ok": true, "none": null, "map": {"a": 1}, "not-a-name": 1}`, "complete", values},
		{"json", "not an object", "failed", values},
		{"open", `{"count": 5}`, "complete", "count:integer"},
		{"text", "", "complete", "all:string files:integer"},
		{"words", "", "complete", ""},
	} {
		if tc.status != "" {
			if err := os.WriteFile(out, []byte(tc.print), 0o600); err != nil {
				t.Fatal(err)
			}
			code, m := a.stepTest(t, "gives", tc.step, map[string]any{})
			run, _ := m["run"].(map[string]any)
			if code != http.StatusCreated {
				t.Fatalf("test %s: %d %v", tc.step, code, m)
			}
			if done := a.waitRunEnded(t, fmt.Sprint(run["id"])); done["status"] != tc.status {
				t.Fatalf("the test of %s ends %v, want %s", tc.step, done["status"], tc.status)
			}
		}
		if got := tested(tc.step); got != tc.want {
			t.Fatalf("%s after %q: %q, want %q", tc.step, tc.print, got, tc.want)
		}
	}
}

// TestStepTestScope: the owner agent of the job may test a step, by the
// name of the job and by its id. Another agent and a job run of another
// agent get 403.
func TestStepTestScope(t *testing.T) {
	a := newStepAPI(t)
	a.stepJob(t, "pipeline", testPipeline)
	ensureAgent(t, a.base, a.wsID, "cmo")
	other, owner := "other-token-00000000000000000000000", "owner-token-00000000000000000000000"
	insertAgentCaller(t, a.st, a.wsID, "cmo", other, "running")
	insertAgentCaller(t, a.st, a.wsID, "ops", owner, "running")
	body := map[string]any{"inputs": map[string]any{"steps.dump.path": "/x", "steps.dump.size": 1}, "show": true}
	if code, m := doScoped(t, "POST", a.base+"/v1/jobs/ops%2Fpipeline/steps/upload/test", other, body); code != http.StatusForbidden || errCode(m) != "forbidden" {
		t.Fatalf("another agent: %d %v, want 403", code, m)
	}
	if code, m := doScoped(t, "POST", a.base+"/v1/jobs/ops%2Fpipeline/steps/upload/test", owner, body); code != http.StatusOK || m["step"] != "upload" {
		t.Fatalf("the owner agent: %d %v", code, m)
	}
	if code, m := doScoped(t, "POST", a.base+"/v1/jobs/"+a.jobID(t, "pipeline")+"/steps/upload/test", owner, body); code != http.StatusOK || m["step"] != "upload" {
		t.Fatalf("the owner agent by the id of the job: %d %v", code, m)
	}
	if code, m, _ := a.call(t, "POST", "/v1/jobs", map[string]any{"workspace": a.wsID, "name": "digest", "agent": "cmo", "markdown": "Count."}); code != http.StatusCreated {
		t.Fatalf("create the job of cmo: %d %v", code, m)
	}
	jobTok := "job-run-token-000000000000000000000"
	insertRunCaller(t, a.st, a.wsID, "cmo/digest", "job", jobTok)
	delete(body, "show")
	if code, m := doScoped(t, "POST", a.base+"/v1/jobs/ops%2Fpipeline/steps/upload/test", jobTok, body); code != http.StatusForbidden || errCode(m) != "forbidden" {
		t.Fatalf("a job run of another agent: %d %v, want 403", code, m)
	}
}

// TestStepTestPausedJob: a pause that covers the job does not stop a test.
// The owner agent starts it, and the reply has no pause text.
func TestStepTestPausedJob(t *testing.T) {
	a := newStepAPI(t)
	a.stepJob(t, "pipeline", testPipeline)
	if code, p, _ := a.call(t, "POST", "/v1/pauses", map[string]any{"scope": "agent", "target": "ops", "workspace": a.wsID}); code != http.StatusCreated {
		t.Fatalf("the pause: %d %v", code, p)
	}
	owner := "owner-token-00000000000000000000000"
	insertAgentCaller(t, a.st, a.wsID, "ops", owner, "running")
	code, m := doScoped(t, "POST", a.base+"/v1/jobs/ops%2Fpipeline/steps/upload/test", owner,
		map[string]any{"inputs": map[string]any{"steps.dump.path": "/x", "steps.dump.size": 1}})
	run, _ := m["run"].(map[string]any)
	if code != http.StatusCreated || run["role"] != "test" || m["warning"] != nil {
		t.Fatalf("a test of a paused job: %d %v", code, m)
	}
	if done := a.waitRunEnded(t, fmt.Sprint(run["id"])); done["status"] != "complete" {
		t.Fatalf("the test ends %v", done["status"])
	}
}

func TestRunsListRoleAndCounts(t *testing.T) {
	a := newStepAPI(t)
	createTestJob(t, a.base, a.wsID, "listed")
	normal, test, child := "01M45YXHC82B1BZ20D138P8KFA", "01M45YXHC82B1BZ20D138P8KFB", "01M45YXHC82B1BZ20D138P8KFC"
	a.seedRun(t, normal, a.jobID(t, "listed"), "job", "complete", "result", nil)
	a.seedRun(t, test, a.jobID(t, "listed"), "job", "failed", "step", map[string]any{"role": "test"})
	a.seedRun(t, child, a.jobID(t, "listed"), "job", "complete", "result", map[string]any{"role": "step", "parent_run_id": normal})
	list := func(query string) (int, map[string]any) {
		code, m, _ := a.call(t, "GET", "/v1/runs?workspace="+a.wsID+query, nil)
		return code, m
	}
	for _, tc := range []struct {
		query string
		ids   []string
		count string
	}{
		{"", []string{normal}, `{"complete":1,"exited":0,"failed":0,"parked":0,"running":0,"skipped":0,"timed_out":0}`},
		{"&role=test", []string{test}, `{"complete":0,"exited":0,"failed":1,"parked":0,"running":0,"skipped":0,"timed_out":0}`},
		// A step child is not a run of its own: the parent query lists it (T2b).
		{"&role=all", []string{test, normal}, `{"complete":1,"exited":0,"failed":1,"parked":0,"running":0,"skipped":0,"timed_out":0}`},
	} {
		code, m := list(tc.query)
		if raw, _ := json.Marshal(m["counts"]); code != http.StatusOK || fmt.Sprint(runsOf(m)) != fmt.Sprint(tc.ids) || string(raw) != tc.count {
			t.Errorf("%q: %d %v", tc.query, code, m)
		}
	}
	// The counts ride the first page only.
	_, m := list("&cursor=" + normal)
	if _, has := m["counts"]; has || len(runsOf(m)) != 0 {
		t.Fatalf("a next page: %v", m)
	}
	if code, m := list("&role=bogus"); code != http.StatusBadRequest || errCode(m) != "validation" {
		t.Fatalf("an unknown role: %d %v", code, m)
	}
}

// TestStepTestAsk: show opens no question. The test asks a real question with
// a mark and a short limit, and ends with the answer.
func TestStepTestAsk(t *testing.T) {
	a := newPlanStepAPI(t, string(entitle.Requests))
	a.stepJob(t, "asks", askJob)
	requests := func() []any {
		_, m, _ := a.call(t, "GET", "/v1/requests", nil)
		list, _ := m["requests"].([]any)
		return list
	}
	typed := map[string]any{"inputs": map[string]any{"title": "Bug 7"}, "show": true}
	code, m := a.stepTest(t, "asks", "ask", typed)
	if code != http.StatusOK || m["type"] != "ask" || m["prompt"] != "Open an issue for Bug 7?" || fmt.Sprint(m["inputs"]) != "map[title:Bug 7]" || len(requests()) != 0 {
		t.Fatalf("show: %d %v", code, m)
	}
	delete(typed, "show")
	code, m = a.stepTest(t, "asks", "ask", typed)
	run, _ := m["run"].(map[string]any)
	if code != http.StatusCreated || run["role"] != "test" {
		t.Fatalf("test: %d %v", code, m)
	}
	waittest.Until(t, "the question", func() bool { return len(requests()) == 1 })
	req := requests()[0].(map[string]any)
	until, err := time.Parse(time.RFC3339Nano, fmt.Sprint(req["expires_at"]))
	if err != nil || time.Until(until) > 10*time.Minute || req["title"] != "Test: Open an issue for Bug 7?" || req["run_id"] != run["id"] {
		t.Fatalf("the question: %v (%v)", req, err)
	}
	if code, m, _ := a.call(t, "POST", fmt.Sprintf("/v1/requests/%v/answer", req["id"]), answerAll(map[string]any{"decision": "approve"}, 0)); code != http.StatusOK {
		t.Fatalf("answer: %d %v", code, m)
	}
	done := a.waitRunEnded(t, fmt.Sprint(run["id"]))
	if steps := a.steps(t, fmt.Sprint(run["id"])); done["status"] != "complete" || steps[1].(map[string]any)["summary"] != "Approve" || steps[2].(map[string]any)["status"] != "not_run" {
		t.Fatalf("the test: %v %v", done["status"], steps)
	}
}

func (a *stepAPI) call(t *testing.T, method, path string, body any) (int, map[string]any, http.Header) {
	t.Helper()
	return doJSON(t, method, a.base+path, body)
}

// jobID gives the index id of a job of ops.
func (a *stepAPI) jobID(t *testing.T, name string) string {
	t.Helper()
	return indexedJobID(t, a.st, a.wsID, "ops/"+name)
}

// stepJob creates a step job of ops from its file text and gives its path.
func (a *stepAPI) stepJob(t *testing.T, name, md string) string {
	t.Helper()
	code, body, _ := a.call(t, "POST", "/v1/jobs", map[string]any{"workspace": a.wsID, "name": name, "agent": "ops", "markdown": md})
	if code != http.StatusCreated {
		t.Fatalf("create job %s: %d %v", name, code, body)
	}
	path, _ := body["path"].(string)
	return path
}

// jobFile is the path of the JOB.md of a job of ops.
func (a *stepAPI) jobFile(name string) string {
	return filepath.Join(a.wsDir, "agents", "ops", name, "JOB.md")
}

// waitRunEnded polls a run until it ends, and gives its last reply.
func (a *stepAPI) waitRunEnded(t *testing.T, id string) map[string]any {
	t.Helper()
	var m map[string]any
	waittest.Until(t, "run "+id+" to end", func() bool {
		_, m, _ = a.call(t, "GET", "/v1/runs/"+id, nil)
		return m != nil && runs.Status(fmt.Sprint(m["status"])).IsTerminal()
	})
	return m
}

// steps reads the steps of a run.
func (a *stepAPI) steps(t *testing.T, runID string) []any {
	t.Helper()
	_, m, _ := a.call(t, "GET", "/v1/runs/"+runID+"/steps", nil)
	steps, _ := m["steps"].([]any)
	return steps
}

// stepAssistant starts an assistant session in the workspace and gives its token.
func (a *stepAPI) stepAssistant(t *testing.T) string {
	t.Helper()
	code, conv, _ := a.call(t, "POST", "/v1/conversations", map[string]any{"workspace": a.wsID, "origin_channel": "cli", "harness": "fake"})
	if code != http.StatusCreated {
		t.Fatalf("conversation %d %v", code, conv)
	}
	tok, hash, err := assistant.MintSessionToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.s.AssistantStore().Update(context.Background(), fmt.Sprint(conv["id"]), func(r *assistant.Record) {
		r.ActorTokenHash, r.Status = hash, assistant.StatusRunning
	}); err != nil {
		t.Fatal(err)
	}
	return tok
}

// stepJobRun inserts a live job run of the job with a token, so that its
// run token acts on the API.
func (a *stepAPI) stepJobRun(t *testing.T, name, token string) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := a.st.DB().Exec(`INSERT INTO runs (id,workspace_id,job_id,kind,status,trace_id,started_at,updated_at,actor_token_hash)
		VALUES (?,?,?,'job','running','trace',?,?,?)`, "run-"+name+"-"+token[:6], a.wsID, a.jobID(t, name), now, now, runs.HashActorToken(token)); err != nil {
		t.Fatal(err)
	}
}

// seedRun inserts a run row of a job, with more columns in extra.
func (a *stepAPI) seedRun(t *testing.T, id, jobID, kind, status, end string, extra map[string]any) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	cols := []string{"id", "workspace_id", "job_id", "kind", "reason", "status", "end_reason", "trace_id", "started_at", "updated_at"}
	vals := []any{id, a.wsID, jobID, kind, "manual", status, end, "trace", now, now}
	for k, v := range extra {
		cols, vals = append(cols, k), append(vals, v)
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(vals)), ",")
	if _, err := a.st.DB().Exec(`INSERT INTO runs (`+strings.Join(cols, ",")+`) VALUES (`+marks+`)`, vals...); err != nil {
		t.Fatal(err)
	}
}

func (a *stepAPI) seedSteps(t *testing.T, runID string, rows ...stepRow) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, r := range rows {
		var ended, match, item any
		if r.ended {
			ended = now
		}
		if r.match != "" {
			match = r.match
		}
		if r.item != "" {
			item = r.item
		}
		if _, err := a.st.DB().Exec(`INSERT INTO run_steps (run_id, step_id, try, idx, type, status, end_reason, exit_code, started_at, ended_at,
			duration_ms, match_json, item_json) VALUES (?,?,?,?,?,?,?,?,?,?,5,?,?)`, runID, r.step, r.try, r.idx, r.typ, r.status, r.end, r.exit, now, ended, match, item); err != nil {
			t.Fatal(err)
		}
	}
}

func (s *sseStream) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.text.String()
}

func (s *sseStream) done() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// follow opens an SSE answer and reads it in the background.
func (a *stepAPI) follow(t *testing.T, path string) *sseStream {
	t.Helper()
	resp, err := http.DefaultClient.Get(a.base + path)
	if err != nil {
		t.Fatal(err)
	}
	st := &sseStream{}
	go func() {
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			s := sc.Text() + "\n"
			st.mu.Lock()
			st.text.WriteString(s)
			st.mu.Unlock()
		}
		st.mu.Lock()
		st.closed = true
		st.mu.Unlock()
	}()
	return st
}

func newStepAPI(t *testing.T) *stepAPI {
	t.Helper()
	s, base, dir := startAPI(t)
	return stepAPIOn(t, s, base, dir)
}

// newPlanStepAPI is newStepAPI on a machine with harnesses, whose plan has
// features.
func newPlanStepAPI(t *testing.T, features ...string) *stepAPI {
	t.Helper()
	s, base := startTestServerSeeded(t, api.Options{}, func(st *store.Store) { grantCloud(t, st, features) })
	return stepAPIOn(t, s, base, os.Getenv("TREBI_HOME"))
}

// stepAPIOn adds a workspace with the agent ops to a server.
func stepAPIOn(t *testing.T, s *api.Server, base, dir string) *stepAPI {
	t.Helper()
	wsDir := t.TempDir()
	writeAgentFile(t, wsDir, "ops")
	a := &stepAPI{s: s, st: mustOpenStore(t, filepath.Join(dir, "trebi.db")), base: base, wsDir: wsDir}
	a.wsID = addWorkspace(t, base, wsDir, "steps-ws")
	a.ops = indexedJobID(t, a.st, a.wsID, "ops")
	return a
}

// addConnections makes a connection for each slug, with a program and a read
// operation. Its title is the slug in upper case.
func addConnections(t *testing.T, base string, slugs ...string) {
	t.Helper()
	for _, slug := range slugs {
		def := map[string]any{"type": slug, "slug": slug, "title": strings.ToUpper(slug), "from": "inline", "manifest": map[string]any{
			"schema": "trebi-connector/1", "name": slug, "title": slug, "description": "Test connector", "version": "1.0.0",
			"actions": map[string]any{"cli": map[string]any{"commands": []string{slug + "-cli"}}, "operations": []map[string]any{
				{"name": "rows", "label": "Rows", "readonly": true, "default": "on", "command": []string{"echo", "rows"}},
			}},
		}}
		if code, body, _ := doJSON(t, "POST", base+"/v1/connectors", def); code != http.StatusCreated {
			t.Fatalf("connection %s: %d %v", slug, code, body)
		}
	}
}

// stepIDs lists the ids of the steps of a JOB.md.
func stepIDs(t *testing.T, path string) []string {
	t.Helper()
	j, err := job.ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(j.Steps))
	for _, st := range j.Steps {
		ids = append(ids, st.ID)
	}
	return ids
}

func issuePath(body map[string]any, i int) string {
	e, _ := body["error"].(map[string]any)
	d, _ := e["details"].(map[string]any)
	issues, _ := d["issues"].([]any)
	if i >= len(issues) {
		return ""
	}
	is, _ := issues[i].(map[string]any)
	return fmt.Sprint(is["path"])
}

// runsOf lists the ids of the runs of a list reply.
func runsOf(m map[string]any) []string {
	out := []string{}
	runs, _ := m["runs"].([]any)
	for _, raw := range runs {
		out = append(out, raw.(map[string]any)["id"].(string))
	}
	return out
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// planJSON is the plan snapshot of the steps of a JOB.md.
func planJSON(t *testing.T, path string) string {
	t.Helper()
	j, err := job.ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(runs.StepRunPlan{Steps: j.Steps})
	return string(raw)
}

// stepStatuses gives the status of each step of a run, by step id.
func stepStatuses(m map[string]any) map[string]string {
	out := map[string]string{}
	steps, _ := m["steps"].([]any)
	for _, raw := range steps {
		if v, ok := raw.(map[string]any); ok {
			out[fmt.Sprint(v["step"])] = fmt.Sprint(v["status"])
		}
	}
	return out
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}
