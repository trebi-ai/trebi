package api_test

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/runs"
)

// uploadJob is a step job of ops with two command steps.
const uploadJob = "---\nruntime: steps\nsteps:\n  - {id: dump, run: pg_dump}\n  - {id: upload, run: rclone}\n---\n"

// agentToken gives a live run token of the agent ops, the owner of each job of the step API.
func (a *stepAPI) agentToken(t *testing.T) string {
	t.Helper()
	token := "owner-token-00000000000000000000000"
	insertAgentCaller(t, a.st, a.wsID, "ops", token, "running")
	return token
}

// changes lists the changes of a step job of ops. query adds to the path.
func (a *stepAPI) changes(t *testing.T, name, query string) []map[string]any {
	t.Helper()
	code, m, _ := a.call(t, "GET", "/v1/jobs/ops%2F"+name+"/changes"+query, nil)
	if code != http.StatusOK {
		t.Fatalf("list the changes of %s: %d %v", name, code, m)
	}
	out := []map[string]any{}
	for _, raw := range m["changes"].([]any) {
		out = append(out, raw.(map[string]any))
	}
	return out
}

// setStep changes one key of one step and gives the id of its change record.
func (a *stepAPI) setStep(t *testing.T, name, token, step, key, value string) string {
	t.Helper()
	code, m := doScoped(t, "PATCH", a.base+"/v1/jobs/ops%2F"+name+"/steps/"+step, token, map[string]any{
		"set": map[string]any{key: value}, "note": "why " + step + " changed",
	})
	id := fmt.Sprint(m["change_id"])
	if code != http.StatusOK || !strings.HasPrefix(id, "chg_") {
		t.Fatalf("set %s of %s: %d %v", key, name, code, m)
	}
	return id
}

// busRows counts the bus rows of a topic on an entity.
func (a *stepAPI) busRows(t *testing.T, topic, id string) int {
	t.Helper()
	var n int
	if err := a.st.DB().QueryRow(`SELECT COUNT(*) FROM event_log WHERE topic=? AND entity_id=?`, topic, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestStepWriteByAgentRecordsChange(t *testing.T) {
	a := newStepAPI(t)
	a.stepJob(t, "nightly", uploadJob)
	root := "/v1/jobs/ops%2Fnightly"
	code, m := doScoped(t, "PATCH", a.base+root+"/steps/upload", a.agentToken(t), map[string]any{
		"set": map[string]any{"timeout": "5m"}, "note": "the upload took too long",
	})
	id := fmt.Sprint(m["change_id"])
	if code != http.StatusOK || !strings.HasPrefix(id, "chg_") || m["undo"] != "job.step_undo {name: ops/nightly, change: "+id+"}" {
		t.Fatalf("the write of the agent: %d %v", code, m)
	}
	changes := a.changes(t, "nightly", "")
	if len(changes) != 1 {
		t.Fatalf("%d changes, want 1", len(changes))
	}
	c, author := changes[0], authorOf(t, changes[0])
	if _, has := c["diff"]; has {
		t.Error("a list item has a diff")
	}
	if c["id"] != id || c["job"] != "ops/nightly" || c["path"] != "agents/ops/nightly/JOB.md" || c["action"] != "step_set" ||
		fmt.Sprint(c["steps"]) != "[upload]" || fmt.Sprint(c["keys"]) != "[timeout]" || c["note"] != "the upload took too long" ||
		c["status"] != "open" || c["can_undo"] != true || fmt.Sprint(c["undo_blocked_by"]) != "[]" || c["check_run"] != nil ||
		c["trigger_run_id"] != "" || c["added"].(float64) < 1 || c["removed"].(float64) < 1 || c["revision"] != float64(1) || c["created_at"] == nil {
		t.Errorf("the record: %v", c)
	}
	if author["kind"] != "agent" || author["name"] != "ops" || author["agent"] != "ops" || author["agent_id"] != a.ops ||
		author["run_id"] != "run-ops-running" || author["conversation_id"] != "" {
		t.Errorf("the author: %v", author)
	}
	// One change has its diff.
	code, one, _ := a.call(t, "GET", root+"/changes/"+id, nil)
	diff := fmt.Sprint(one["diff"])
	if code != http.StatusOK || !strings.Contains(diff, "--- JOB.md (before)\n") || !strings.Contains(diff, "+++ JOB.md (after)\n") ||
		!strings.Contains(diff, "\n-") || !strings.Contains(diff, "\n+") || one["truncated"] != false || one["id"] != id {
		t.Errorf("get the change: %d %v", code, one)
	}
	// The steps show who changed upload, and the page lists the open change.
	_, list, _ := a.call(t, "GET", root+"/steps", nil)
	steps := list["steps"].([]any)
	by, _ := steps[1].(map[string]any)["changed_by"].(map[string]any)
	open := list["open_changes"].([]any)
	if by["change_id"] != id || by["author_kind"] != "agent" || by["author_name"] != "ops" || by["at"] == nil ||
		steps[0].(map[string]any)["changed_by"] != nil || len(open) != 1 || open[0].(map[string]any)["id"] != id {
		t.Errorf("the steps after the change: %v", list)
	}
	if _, one, _ = a.call(t, "GET", root+"/steps/upload", nil); fmt.Sprint(one["changed_by"].(map[string]any)["change_id"]) != id {
		t.Errorf("one step after the change: %v", one)
	}
	if a.busRows(t, "job.change.created", id) != 1 {
		t.Error("the bus has no job.change.created frame")
	}
}

func TestStepWriteByPersonNoChange(t *testing.T) {
	a := newStepAPI(t)
	a.stepJob(t, "nightly", uploadJob)
	code, m, _ := a.call(t, "PATCH", "/v1/jobs/ops%2Fnightly/steps/upload", map[string]any{"set": map[string]any{"timeout": "5m"}})
	if code != http.StatusOK || m["change_id"] != "" || m["undo"] != nil {
		t.Fatalf("the write of a person: %d %v, want no change record", code, m)
	}
	if changes := a.changes(t, "nightly", ""); len(changes) != 0 {
		t.Fatalf("a person made a record: %v", changes)
	}
}

func TestStepWriteByAssistantRecordsChange(t *testing.T) {
	a := newStepAPI(t)
	a.stepJob(t, "nightly", uploadJob)
	tok := a.stepAssistant(t)
	code, m := doScoped(t, "PATCH", a.base+"/v1/jobs/ops%2Fnightly/steps/upload", tok, map[string]any{
		"set": map[string]any{"timeout": "5m"}, "note": "the person asked for more time",
	})
	if code != http.StatusOK || !strings.HasPrefix(fmt.Sprint(m["change_id"]), "chg_") {
		t.Fatalf("the write of the assistant: %d %v", code, m)
	}
	var conv string
	if err := a.st.DB().QueryRow(`SELECT conversation_id FROM assistant_sessions WHERE actor_token_hash=?`, runs.HashActorToken(tok)).Scan(&conv); err != nil {
		t.Fatal(err)
	}
	changes := a.changes(t, "nightly", "")
	author := authorOf(t, changes[0])
	if len(changes) != 1 || author["kind"] != "assistant" || author["name"] != "assistant" || author["conversation_id"] != conv ||
		author["run_id"] != "" || author["agent"] != "" || changes[0]["note"] != "the person asked for more time" || changes[0]["can_undo"] != true {
		t.Fatalf("the record of the assistant: %v", changes)
	}
	// Keep closes it with the name of the assistant.
	code, kept := doScoped(t, "POST", a.base+"/v1/jobs/ops%2Fnightly/changes/latest/keep", tok, nil)
	if code != http.StatusOK || kept["status"] != "kept" || kept["decided_by"] != "assistant" || kept["decided_at"] == nil || kept["revision"] != float64(2) {
		t.Fatalf("the assistant keeps: %d %v", code, kept)
	}
}

func TestStepWriteByRemoteRecordsAssistant(t *testing.T) {
	a := newStepAPI(t)
	a.stepJob(t, "nightly", uploadJob)
	cs := remoteSession(t, a.s, remoteTransport{scope: fullScope})
	res, text := mcpCall(t, cs, "job", "step_set", map[string]any{"name": "ops/nightly", "step": "upload", "set": map[string]any{"timeout": "5m"}})
	if res.IsError {
		t.Fatalf("job.step_set from a remote client: %s", text)
	}
	changes := a.changes(t, "nightly", "")
	author := authorOf(t, changes[0])
	if len(changes) != 1 || author["kind"] != "assistant" || !strings.HasPrefix(fmt.Sprint(author["name"]), "remote:") {
		t.Fatalf("the record of a remote client: %v", changes)
	}
}

func TestJobPatchOfStepJobRecordsChange(t *testing.T) {
	a := newStepAPI(t)
	a.stepJob(t, "nightly", uploadJob)
	createTestJob(t, a.base, a.wsID, "prompt")
	token := a.agentToken(t)
	headers := map[string]string{"Content-Type": "application/json", "X-Trebi-Run-Token": token, "X-Trebi-Note": "the upload needs more time"}
	steps := []byte(`{"steps":[{"id":"dump","run":"pg_dump"},{"id":"upload","run":"rclone","timeout":"5m"}]}`)
	code, m, _ := doRaw(t, "PATCH", a.base+"/v1/jobs/ops%2Fnightly", headers, steps)
	if code != http.StatusOK || m["patched"] != true || !strings.HasPrefix(fmt.Sprint(m["change_id"]), "chg_") {
		t.Fatalf("the patch of the agent: %d %v", code, m)
	}
	changes := a.changes(t, "nightly", "")
	if len(changes) != 1 || changes[0]["action"] != "job_patch" || changes[0]["note"] != "the upload needs more time" ||
		!strings.Contains(fmt.Sprint(changes[0]["steps"]), "upload") || authorOf(t, changes[0])["kind"] != "agent" {
		t.Fatalf("the record of the patch: %v", changes)
	}
	// A prompt job makes no record.
	code, m, _ = doRaw(t, "PATCH", a.base+"/v1/jobs/ops%2Fprompt", headers, []byte(`{"title":"A prompt job"}`))
	if code != http.StatusOK || m["change_id"] != nil {
		t.Fatalf("the patch of a prompt job: %d %v, want no change_id", code, m)
	}
	code, m, _ = a.call(t, "GET", "/v1/jobs/ops%2Fprompt/changes", nil)
	if code != http.StatusOK || fmt.Sprint(m["changes"]) != "[]" {
		t.Fatalf("the changes of a prompt job: %d %v", code, m)
	}
}

func TestJobPutOfStepJobRecordsChange(t *testing.T) {
	a := newStepAPI(t)
	a.stepJob(t, "nightly", uploadJob)
	token := a.agentToken(t)
	headers := map[string]string{"Content-Type": "application/json", "X-Trebi-Run-Token": token}
	md := strings.Replace(uploadJob, "run: rclone}", "run: rclone, timeout: 5m}", 1)
	code, m, _ := doRaw(t, "PUT", a.base+"/v1/jobs/ops%2Fnightly", headers, []byte(fmt.Sprintf(`{"markdown":%s}`, mustQuote(md))))
	if code != http.StatusOK || !strings.HasPrefix(fmt.Sprint(m["change_id"]), "chg_") {
		t.Fatalf("the put of the agent: %d %v", code, m)
	}
	changes := a.changes(t, "nightly", "")
	if len(changes) != 1 || changes[0]["action"] != "job_set" || changes[0]["note"] != "" || fmt.Sprint(changes[0]["steps"]) != "[upload]" {
		t.Fatalf("the record of the put: %v", changes)
	}
}

func TestChangeTriggerRun(t *testing.T) {
	a := newStepAPI(t)
	a.stepJob(t, "nightly", uploadJob)
	token := a.agentToken(t)
	// The run of the token woke from a queue row, and the failure_routed event of the failed run names that row.
	if _, err := a.st.DB().Exec(`UPDATE runs SET queue_id='q_help' WHERE id='run-ops-running'`); err != nil {
		t.Fatal(err)
	}
	a.seedRun(t, "01FAILED", a.jobID(t, "nightly"), "job", "failed", "step", nil)
	if _, err := a.st.DB().Exec(`INSERT INTO run_events (run_id, at, kind, source, detail_json, trace_id)
		VALUES ('01FAILED', ?, 'failure_routed', 'escalation', '{"agent_id":"ops","queue_id":"q_help"}', 'trace')`, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	a.setStep(t, "nightly", token, "upload", "timeout", "5m")
	changes := a.changes(t, "nightly", "")
	if len(changes) != 1 || changes[0]["trigger_run_id"] != "01FAILED" {
		t.Fatalf("the record of a woken agent: %v", changes)
	}
}

func TestJobChangeKeepScope(t *testing.T) {
	a := newStepAPI(t)
	a.stepJob(t, "nightly", uploadJob)
	a.stepJob(t, "other", uploadJob)
	root := "/v1/jobs/ops%2Fnightly"
	token := a.agentToken(t)
	first := a.setStep(t, "nightly", token, "upload", "timeout", "5m")
	// A person keeps: the UI shows "you".
	code, m, _ := a.call(t, "POST", root+"/changes/"+first+"/keep", nil)
	if code != http.StatusOK || m["status"] != "kept" || m["decided_by"] != "" || m["decided_at"] == nil || m["can_undo"] != false {
		t.Fatalf("a person keeps: %d %v", code, m)
	}
	// The assistant keeps the newest open change by "latest".
	second := a.setStep(t, "nightly", token, "dump", "timeout", "3m")
	code, m = doScoped(t, "POST", a.base+root+"/changes/latest/keep", a.stepAssistant(t), nil)
	if code != http.StatusOK || m["id"] != second || m["status"] != "kept" || m["decided_by"] != "assistant" {
		t.Fatalf("the assistant keeps: %d %v", code, m)
	}
	// A run token may not keep, also not its own change.
	third := a.setStep(t, "nightly", token, "dump", "timeout", "4m")
	for _, path := range []string{root + "/changes/" + third + "/keep", "/v1/jobs/ops%2Fnightly/changes/" + third + "/keep", root + "/changes/latest/keep"} {
		if code, m = doScoped(t, "POST", a.base+path, token, nil); code != http.StatusForbidden || errCode(m) != "forbidden" ||
			!strings.Contains(errMsg(m), "a run cannot keep a change") {
			t.Fatalf("a run token keeps %s: %d %v, want 403", path, code, m)
		}
	}
	// A decided change is a conflict, an unknown one is missing, and a change of another job is missing here.
	code, m, _ = a.call(t, "POST", root+"/changes/"+first+"/keep", nil)
	if code != http.StatusConflict || errCode(m) != "conflict" || errMsg(m) != "change "+first+" is already kept" {
		t.Fatalf("a second keep: %d %v, want 409", code, m)
	}
	if code, m, _ = a.call(t, "POST", root+"/changes/chg_nope/keep", nil); code != http.StatusNotFound || errCode(m) != "not_found" {
		t.Fatalf("an unknown change: %d %v, want 404", code, m)
	}
	other := a.setStep(t, "other", token, "upload", "timeout", "5m")
	code, m, _ = a.call(t, "POST", root+"/changes/"+other+"/keep", nil)
	if code != http.StatusNotFound || errCode(m) != "not_found" {
		t.Fatalf("a change of another job: %d %v, want 404", code, m)
	}
	// The list filters by status.
	for query, want := range map[string]int{"": 1, "?status=kept": 2, "?status=undone": 0, "?status=all": 3} {
		if changes := a.changes(t, "nightly", query); len(changes) != want {
			t.Errorf("changes%s: %d, want %d", query, len(changes), want)
		}
	}
	if code, m, _ := a.call(t, "GET", root+"/changes?status=later", nil); code != http.StatusBadRequest || errCode(m) != "validation" {
		t.Errorf("a bad status: %d %v, want 400", code, m)
	}
	if code, m, _ := a.call(t, "GET", root+"/changes?cursor=chg_nope", nil); code != http.StatusBadRequest || errCode(m) != "validation" {
		t.Errorf("a bad cursor: %d %v, want 400", code, m)
	}
}

func TestJobChangeUndoScope(t *testing.T) {
	a := newStepAPI(t)
	path := a.stepJob(t, "nightly", uploadJob)
	before := mustRead(t, path)
	root := "/v1/jobs/ops%2Fnightly"
	owner := a.agentToken(t)
	id := a.setStep(t, "nightly", owner, "upload", "timeout", "5m")
	changed := mustRead(t, path)
	// Another agent may not undo, and a job run with no agent may not.
	ensureAgent(t, a.base, a.wsID, "cmo")
	live := "live-token-000000000000000000000000"
	insertAgentCaller(t, a.st, a.wsID, "cmo", live, "running")
	jobRun := "jobrun-token-00000000000000000000"
	a.stepJobRun(t, "nightly", jobRun)
	for _, token := range []string{live, jobRun} {
		if code, m := doScoped(t, "POST", a.base+root+"/changes/"+id+"/undo", token, nil); code != http.StatusForbidden || errCode(m) != "forbidden" ||
			!strings.Contains(errMsg(m), "only the agent that made this change") {
			t.Fatalf("%s undoes: %d %v, want 403", token[:5], code, m)
		}
	}
	if file := mustRead(t, path); !bytes.Equal(file, changed) {
		t.Fatalf("a refused undo changed the file:\n%s", file)
	}
	// The same agent undoes in a later run: the old bytes come back, and the bus tells it.
	updates := a.busRows(t, "job.updated", a.jobID(t, "nightly"))
	code, m := doScoped(t, "POST", a.base+root+"/changes/"+id+"/undo", owner, nil)
	change, _ := m["change"].(map[string]any)
	if code != http.StatusOK || m["hash"] != job.ContentHash(before) || change["status"] != "undone" || change["decided_by"] != "ops" ||
		change["revision"] != float64(2) {
		t.Fatalf("the agent undoes: %d %v", code, m)
	}
	if file := mustRead(t, path); !bytes.Equal(file, before) {
		t.Fatalf("the file after the undo:\n%s", file)
	}
	if a.busRows(t, "job.updated", a.jobID(t, "nightly")) <= updates || a.busRows(t, "job.change.undone", id) != 1 {
		t.Error("the undo wrote no job.updated and no job.change.undone frame")
	}
	// A person and the assistant undo too, and an undone change is a conflict.
	one := a.setStep(t, "nightly", owner, "upload", "timeout", "6m")
	two := a.setStep(t, "nightly", owner, "upload", "timeout", "7m")
	if code, m = doScoped(t, "POST", a.base+root+"/changes/"+two+"/undo", a.stepAssistant(t), nil); code != http.StatusOK || m["hash"] == "" {
		t.Fatalf("the assistant undoes: %d %v", code, m)
	}
	if code, m = doScoped(t, "POST", a.base+root+"/changes/"+one+"/undo", "", nil); code != http.StatusOK || !bytes.Equal(mustRead(t, path), before) {
		t.Fatalf("a person undoes: %d %v", code, m)
	}
	if code, m = doScoped(t, "POST", a.base+root+"/changes/"+one+"/undo", "", nil); code != http.StatusConflict ||
		errMsg(m) != "change "+one+" is already undone" {
		t.Fatalf("a second undo: %d %v, want 409", code, m)
	}
}

func TestJobChangeUndoBlocked(t *testing.T) {
	a := newStepAPI(t)
	path := a.stepJob(t, "nightly", uploadJob)
	before := mustRead(t, path)
	root := "/v1/jobs/ops%2Fnightly"
	token := a.agentToken(t)
	first := a.setStep(t, "nightly", token, "upload", "timeout", "5m")
	middle := mustRead(t, path)
	second := a.setStep(t, "nightly", token, "dump", "timeout", "3m")
	newest := mustRead(t, path)
	code, m, _ := a.call(t, "POST", root+"/changes/"+first+"/undo", nil)
	e, _ := m["error"].(map[string]any)
	details, _ := e["details"].(map[string]any)
	if code != http.StatusConflict || errCode(m) != "conflict" || fmt.Sprint(details["blocked_by"]) != "["+second+"]" ||
		!strings.Contains(errMsg(m), "undo "+second+" first") {
		t.Fatalf("the undo of the older change: %d %v, want 409 that names the newer", code, m)
	}
	if file := mustRead(t, path); !bytes.Equal(file, newest) {
		t.Fatalf("a blocked undo changed the file:\n%s", file)
	}
	// The page says which change can go back now.
	_, older, _ := a.call(t, "GET", root+"/changes/"+first, nil)
	_, newer, _ := a.call(t, "GET", root+"/changes/"+second, nil)
	if older["can_undo"] != false || fmt.Sprint(older["undo_blocked_by"]) != "["+second+"]" || newer["can_undo"] != true {
		t.Fatalf("can_undo: older %v %v, newer %v", older["can_undo"], older["undo_blocked_by"], newer["can_undo"])
	}
	// The newest change goes first.
	if code, m, _ = a.call(t, "POST", root+"/changes/"+second+"/undo", nil); code != http.StatusOK || !bytes.Equal(mustRead(t, path), middle) {
		t.Fatalf("the undo of the newer change: %d %v", code, m)
	}
	if code, m, _ = a.call(t, "POST", root+"/changes/"+first+"/undo", nil); code != http.StatusOK || !bytes.Equal(mustRead(t, path), before) {
		t.Fatalf("the undo of the older change then: %d %v", code, m)
	}
}

func TestJobChangeLatest(t *testing.T) {
	a := newStepAPI(t)
	path := a.stepJob(t, "nightly", uploadJob)
	before := mustRead(t, path)
	root := "/v1/jobs/ops%2Fnightly"
	token := a.agentToken(t)
	first := a.setStep(t, "nightly", token, "upload", "timeout", "5m")
	second := a.setStep(t, "nightly", token, "upload", "timeout", "6m")
	code, m, _ := a.call(t, "GET", root+"/changes/latest", nil)
	if code != http.StatusOK || m["id"] != second || m["diff"] == "" {
		t.Fatalf("the latest change: %d %v", code, m)
	}
	// The list is newest first, a page at a time.
	code, m, _ = a.call(t, "GET", root+"/changes?limit=1", nil)
	if changes := m["changes"].([]any); code != http.StatusOK || len(changes) != 1 || changes[0].(map[string]any)["id"] != second || m["next_cursor"] != second {
		t.Fatalf("the first page: %d %v", code, m)
	}
	if code, m, _ = a.call(t, "GET", root+"/changes?limit=1&cursor="+second, nil); code != http.StatusOK ||
		fmt.Sprint(m["changes"].([]any)[0].(map[string]any)["id"]) != first || m["next_cursor"] != "" {
		t.Fatalf("the second page: %d %v", code, m)
	}
	// "latest" undoes the newest open change, then the one before it.
	for _, want := range []string{second, first} {
		if code, m, _ = a.call(t, "POST", root+"/changes/latest/undo", nil); code != http.StatusOK ||
			m["change"].(map[string]any)["id"] != want {
			t.Fatalf("undo latest: %d %v, want %s", code, m, want)
		}
	}
	if !bytes.Equal(mustRead(t, path), before) {
		t.Fatalf("the file after the two undos:\n%s", mustRead(t, path))
	}
	// With no open change, latest is missing.
	for _, call := range []struct{ method, tail string }{
		{"GET", "/changes/latest"}, {"POST", "/changes/latest/undo"}, {"POST", "/changes/latest/keep"},
	} {
		if code, m, _ := a.call(t, call.method, root+call.tail, nil); code != http.StatusNotFound || errCode(m) != "not_found" {
			t.Errorf("%s %s with no open change: %d %v, want 404", call.method, call.tail, code, m)
		}
	}
}

// TestJobChangesOwnedName: each change route reaches its handler through the
// owned name, which the single-segment {name} patterns cannot match.
func TestJobChangesOwnedName(t *testing.T) {
	a := newStepAPI(t)
	path := a.stepJob(t, "report", uploadJob)
	before := mustRead(t, path)
	root := "/v1/jobs/ops%2Freport"
	token := a.agentToken(t)
	code, m := doScoped(t, "POST", a.base+root+"/steps", token, map[string]any{
		"definition": map[string]any{"id": "load", "run": "rclone"}, "note": "add the load step",
	})
	id := fmt.Sprint(m["change_id"])
	if code != http.StatusCreated || !strings.HasPrefix(id, "chg_") {
		t.Fatalf("the add of the agent: %d %v", code, m)
	}
	// The escaped name matches the patterns of the routes. The plain name goes
	// through the subtree of the jobs. Both reach the same handlers.
	plain := "/v1/jobs/ops/report"
	for _, tc := range []struct {
		method, tail string
		code         int
	}{
		{"GET", "/changes", http.StatusOK}, {"GET", "/changes?status=all", http.StatusOK},
		{"GET", "/changes/" + id, http.StatusOK}, {"GET", "/changes/latest", http.StatusOK}, {"GET", "/changes/nope", http.StatusNotFound},
		{"GET", "/changes/" + id + "/nope", http.StatusNotFound}, {"DELETE", "/changes/" + id, http.StatusNotFound},
	} {
		for _, root := range []string{root, plain} {
			if code, m, _ := a.call(t, tc.method, root+tc.tail, nil); code != tc.code {
				t.Errorf("%s %s%s: %d %v, want %d", tc.method, root, tc.tail, code, m, tc.code)
			}
		}
	}
	if code, m, _ := a.call(t, "POST", plain+"/changes/"+id+"/keep", nil); code != http.StatusOK || m["status"] != "kept" {
		t.Fatalf("keep through the plain name: %d %v", code, m)
	}
	if code, m, _ := a.call(t, "POST", plain+"/changes/"+id+"/undo", nil); code != http.StatusConflict || errCode(m) != "conflict" {
		t.Fatalf("the undo of a kept change: %d %v, want 409", code, m)
	}
	// The undo of the kept change is a conflict, so the file keeps the new step.
	if file := mustRead(t, path); len(file) <= len(before) || !strings.Contains(string(file), "load") {
		t.Fatalf("the add did not change the file:\n%s", file)
	}
}

func authorOf(t *testing.T, c map[string]any) map[string]any {
	t.Helper()
	author, ok := c["author"].(map[string]any)
	if !ok {
		t.Fatalf("the change has no author: %v", c)
	}
	return author
}
