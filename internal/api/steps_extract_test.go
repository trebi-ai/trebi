package api_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/job"
)

// triageJob is a step job of ops whose Prompt step reads the output of the
// first step.
const triageJob = `---
runtime: steps
steps:
  - {id: collect, run: 'echo "{\"errors\":\"ERR-42\"}"', outputs: {errors: {type: string}}}
  - id: triage
    prompt: Triage the errors of {{ steps.collect.errors }}.
    outputs: {severity: {type: string, required: true}}
---
`

const extractPath = "/v1/jobs/ops%2Ferror-triage/steps/triage/extract"

// extract moves the Prompt step triage of the job error-triage into the job
// to, as a person.
func (a *stepAPI) extract(t *testing.T, name, step, to string) (int, map[string]any, http.Header) {
	t.Helper()
	return a.call(t, "POST", "/v1/jobs/ops%2F"+name+"/steps/"+step+"/extract", map[string]any{"to": to})
}

func TestStepExtractWritesBoth(t *testing.T) {
	a := newStepAPI(t)
	path := a.stepJob(t, "error-triage", triageJob)
	code, m, hdr := a.extract(t, "error-triage", "triage", "pick-worst-error")
	newPath := a.jobFile("pick-worst-error")
	if code != http.StatusCreated || m["job"] != "ops/pick-worst-error" || m["path"] != newPath || m["step"] != "triage" ||
		m["hash"] != job.ContentHash(mustRead(t, newPath)) || m["source_hash"] != job.ContentHash(mustRead(t, path)) ||
		hdr.Get("ETag") != `"`+m["source_hash"].(string)+`"` || m["change_id"] != "" ||
		fmt.Sprint(m["warnings"]) != "[Undo puts back the step. The job pick-worst-error stays.]" {
		t.Fatalf("the reply: %d %v", code, m)
	}
	if len(m["inputs"].([]any)) != 1 || len(m["outputs"].([]any)) != 1 {
		t.Fatalf("the inputs and the outputs of the reply: %v %v", m["inputs"], m["outputs"])
	}
	in, out := m["inputs"].([]any)[0].(map[string]any), m["outputs"].([]any)[0].(map[string]any)
	if in["name"] != "errors" || in["type"] != "string" || in["required"] != true || out["name"] != "severity" || out["required"] != true {
		t.Errorf("the inputs and the outputs of the reply: %v %v", in, out)
	}
	nj, err := job.ParseFile(newPath)
	if err != nil || nj.Prompt != "Triage the errors of {{errors}}." || nj.WorkingDir != "../error-triage" || len(nj.Inputs) != 1 || len(nj.Outputs) != 1 ||
		nj.Description != "Made from step triage of ops/error-triage." {
		t.Fatalf("the new job: %+v %v\n%s", nj, err, mustRead(t, newPath))
	}
	src, err := job.ParseFile(path)
	st, _, _ := src.Steps.Get("triage")
	if err != nil || st.Type() != job.StepJob || st.Job != "pick-worst-error" || len(st.Outputs) != 0 || fmt.Sprint(st.Inputs) != "[{errors steps.collect.errors <nil>}]" {
		t.Fatalf("the source after the extract: %+v %v\n%s", st, err, mustRead(t, path))
	}
	// The index has the new job, and the source passes the check of its Job step.
	if code, m, _ := a.call(t, "GET", "/v1/jobs/ops%2Fpick-worst-error", nil); code != http.StatusOK || m["name"] != "ops/pick-worst-error" {
		t.Errorf("the new job in the index: %d %v", code, m)
	}
	if _, m, _ := a.call(t, "GET", "/v1/jobs/ops%2Ferror-triage/steps", nil); len(m["issues"].([]any)) != 0 {
		t.Errorf("the issues of the source after the extract: %v", m["issues"])
	}
	if a.busRows(t, "job.created", a.jobID(t, "pick-worst-error")) != 1 || a.busRows(t, "job.updated", a.jobID(t, "error-triage")) < 1 {
		t.Error("the bus has no job.created for the new job or no job.updated for the source")
	}
}

func TestStepExtractRefused(t *testing.T) {
	a := newStepAPI(t)
	a.stepJob(t, "error-triage", strings.Replace(triageJob, "    outputs: {severity: {type: string, required: true}}\n",
		"    outputs: {severity: {type: string, required: true}}\n  - {id: notify, run: 'echo {{ steps.triage.title }}'}\n", 1))
	a.stepJob(t, "there", "---\nruntime: steps\n---\n")
	a.stepJob(t, "clean", triageJob)
	a.stepJob(t, "file", "---\nruntime: steps\nsteps:\n  - {id: triage, prompt_file: prompts/none.md}\n---\n")
	for _, tc := range []struct {
		src, step, to, code, msg string
		want                     int
	}{
		{"error-triage", "triage", "pick-worst-error", "validation", "steps.notify.run: ops/pick-worst-error gives no output title.", http.StatusBadRequest},
		{"clean", "triage", "there", "conflict", "A job named there already exists.", http.StatusConflict},
		{"error-triage", "triage", "a/b", "validation", "The name of the new job cannot be empty, hold a slash, or start with a dot.", http.StatusBadRequest},
		{"error-triage", "triage", "", "validation", "The name of the new job cannot be empty, hold a slash, or start with a dot.", http.StatusBadRequest},
		{"error-triage", "collect", "pick-worst-error", "conflict", "only a Prompt step can become a job", http.StatusConflict},
		{"error-triage", "nope", "pick-worst-error", "not_found", "step nope not found", http.StatusNotFound},
		{"file", "triage", "pick-worst-error", "validation", "The prompt file prompts/none.md is missing.", http.StatusBadRequest},
	} {
		path := a.jobFile(tc.src)
		before := mustRead(t, path)
		code, m, _ := a.extract(t, tc.src, tc.step, tc.to)
		if code != tc.want || errCode(m) != tc.code || errMsg(m) != tc.msg {
			t.Errorf("%s %s to %q: %d %v, want %d %s %q", tc.src, tc.step, tc.to, code, m, tc.want, tc.code, tc.msg)
		}
		if file := mustRead(t, path); string(file) != string(before) {
			t.Errorf("%s: the source changed:\n%s", tc.src, file)
		}
	}
	// The issue of the later step is in the details of the refused extract.
	if code, m, _ := a.extract(t, "error-triage", "triage", "pick-worst-error"); code != http.StatusBadRequest || issuePath(m, 0) != "steps.notify.run" {
		t.Errorf("the details of the refused extract: %d %v", code, m)
	}
	for _, name := range []string{"pick-worst-error", "a"} {
		if _, err := os.Stat(a.jobFile(name)); !os.IsNotExist(err) {
			t.Errorf("the extract wrote the job %s", name)
		}
	}
}

func TestStepExtractHashConflict(t *testing.T) {
	a := newStepAPI(t)
	path := a.stepJob(t, "error-triage", strings.Replace(triageJob, "runtime: steps\n", "runtime: steps\nmemory: true\n", 1))
	before := mustRead(t, path)
	headers := map[string]string{"Content-Type": "application/json", "If-Match": "stale"}
	code, m, _ := doRaw(t, "POST", a.base+extractPath, headers, []byte(`{"to":"pick-worst-error"}`))
	if code != http.StatusPreconditionFailed || errCode(m) != "precondition_failed" {
		t.Fatalf("a stale hash: %d %v, want 412", code, m)
	}
	if file := mustRead(t, path); string(file) != string(before) {
		t.Fatalf("the source changed:\n%s", file)
	}
	// The files of the new job are gone, with the folder.
	if _, err := os.Stat(filepath.Dir(a.jobFile("pick-worst-error"))); !os.IsNotExist(err) {
		t.Errorf("the folder of the new job is there: %v", err)
	}
	// The hash of the reply lets the caller try again.
	hash := job.ContentHash(before)
	headers["If-Match"] = hash
	if code, m, _ := doRaw(t, "POST", a.base+extractPath, headers, []byte(`{"to":"pick-worst-error"}`)); code != http.StatusCreated || m["hash"] == "" {
		t.Fatalf("the extract with the current hash: %d %v", code, m)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(a.jobFile("pick-worst-error")), "MEMORY.md")); err != nil {
		t.Errorf("the new job with memory has no MEMORY.md: %v", err)
	}
}

func TestStepExtractAgentScope(t *testing.T) {
	a := newStepAPI(t)
	path := a.stepJob(t, "error-triage", triageJob)
	before := mustRead(t, path)
	ensureAgent(t, a.base, a.wsID, "cmo")
	token := "live-token-000000000000000000000000"
	insertAgentCaller(t, a.st, a.wsID, "cmo", token, "running")
	code, m := doScoped(t, "POST", a.base+extractPath, token, map[string]any{"to": "pick-worst-error"})
	if code != http.StatusForbidden || errCode(m) != "forbidden" {
		t.Fatalf("another agent: %d %v, want 403", code, m)
	}
	if file := mustRead(t, path); string(file) != string(before) {
		t.Fatalf("the source changed:\n%s", file)
	}
	if _, err := os.Stat(a.jobFile("pick-worst-error")); !os.IsNotExist(err) {
		t.Errorf("the refused extract wrote the new job: %v", err)
	}
}

func TestStepExtractSendDirect(t *testing.T) {
	a := newStepAPI(t)
	a.stepJob(t, "error-triage", strings.Replace(triageJob, "runtime: steps\n", "runtime: steps\nconnectors: [{name: slack, send: direct}]\n", 1))
	token := a.agentToken(t)
	code, m := doScoped(t, "POST", a.base+extractPath, token, map[string]any{"to": "pick-worst-error"})
	if code != http.StatusForbidden || errCode(m) != "forbidden" || errMsg(m) != "Only a person can set slack to send directly." {
		t.Fatalf("an agent run: %d %v, want 403", code, m)
	}
	if _, err := os.Stat(a.jobFile("pick-worst-error")); !os.IsNotExist(err) {
		t.Errorf("the refused extract wrote the new job: %v", err)
	}
	if code, m, _ := a.extract(t, "error-triage", "triage", "pick-worst-error"); code != http.StatusCreated {
		t.Fatalf("a person: %d %v", code, m)
	}
	if nj, err := job.ParseFile(a.jobFile("pick-worst-error")); err != nil || nj.ConnectorSend["slack"] != job.SendDirect {
		t.Errorf("the new job: %+v %v", nj, err)
	}
}

func TestStepExtractChangeRecord(t *testing.T) {
	a := newStepAPI(t)
	a.stepJob(t, "error-triage", triageJob)
	code, m := doScoped(t, "POST", a.base+extractPath, a.agentToken(t), map[string]any{"to": "pick-worst-error", "note": "the person asked for a job"})
	id := fmt.Sprint(m["change_id"])
	if code != http.StatusCreated || !strings.HasPrefix(id, "chg_") {
		t.Fatalf("the extract of the agent: %d %v", code, m)
	}
	changes := a.changes(t, "error-triage", "")
	if len(changes) != 1 {
		t.Fatalf("%d changes, want 1", len(changes))
	}
	c, author := changes[0], authorOf(t, changes[0])
	if c["id"] != id || c["job"] != "ops/error-triage" || c["action"] != "step_extract" || c["note"] != "the person asked for a job" ||
		fmt.Sprint(c["steps"]) != "[triage]" || fmt.Sprint(c["keys"]) != "[]" || c["status"] != "open" || author["kind"] != "agent" || author["name"] != "ops" {
		t.Errorf("the record: %v %v", c, author)
	}
}

func TestStepExtractUndoKeepsJob(t *testing.T) {
	a := newStepAPI(t)
	path := a.stepJob(t, "error-triage", triageJob)
	before := mustRead(t, path)
	token := a.agentToken(t)
	code, m := doScoped(t, "POST", a.base+extractPath, token, map[string]any{"to": "pick-worst-error"})
	id := fmt.Sprint(m["change_id"])
	if code != http.StatusCreated || !strings.HasPrefix(id, "chg_") {
		t.Fatalf("the extract of the agent: %d %v", code, m)
	}
	code, m = doScoped(t, "POST", a.base+"/v1/jobs/ops%2Ferror-triage/changes/"+id+"/undo", token, nil)
	if code != http.StatusOK || m["hash"] != job.ContentHash(before) {
		t.Fatalf("the undo: %d %v", code, m)
	}
	// The Prompt step is back, and the new job stays as a job that no step calls.
	if file := mustRead(t, path); string(file) != string(before) {
		t.Fatalf("the source after the undo:\n%s", file)
	}
	if nj, err := job.ParseFile(a.jobFile("pick-worst-error")); err != nil || len(nj.Steps) != 0 || nj.Prompt == "" {
		t.Errorf("the new job after the undo: %+v %v", nj, err)
	}
	if code, m, _ := a.call(t, "GET", "/v1/jobs/ops%2Fpick-worst-error", nil); code != http.StatusOK {
		t.Errorf("the new job after the undo: %d %v", code, m)
	}
}

// TestStepExtractSameOutputs: a run of the workflow gives the outputs of the
// Prompt step, and a run of the new job with the value of the step gives the
// same outputs. The test server has no queue: a Job step cannot start the
// called run here, so the test starts that run itself. TestJobStepDaemon in
// internal/daemon proves that hop.
func TestStepExtractSameOutputs(t *testing.T) {
	a := newStepAPI(t)
	// The fake harness answers with the code that it reads in its prompt.
	t.Setenv("TREBI_FAKE_HARNESS_CMD", `code=$(printf %s "$TREBI_FAKE_PROMPT" | grep -o 'ERR-[0-9]*' | head -1); printf '%s' "{\"severity\":\"$code\"}" > "$TREBI_FAKE_ANSWER"; echo "$TREBI_RUN_COMPLETE"`)
	a.stepJob(t, "error-triage", triageJob)
	code, m, _ := a.call(t, "POST", "/v1/jobs/ops%2Ferror-triage/run?workspace="+a.wsID, nil)
	if code != http.StatusCreated {
		t.Fatalf("the run of the workflow: %d %v", code, m)
	}
	id := fmt.Sprint(m["id"])
	if done := a.waitRunEnded(t, id); done["status"] != "complete" {
		t.Fatalf("the run of the workflow: %v", done)
	}
	_, steps, _ := a.call(t, "GET", "/v1/runs/"+id+"/steps", nil)
	before := steps["steps"].([]any)[1].(map[string]any)["outputs"].(map[string]any)["severity"]
	if before != "ERR-42" {
		t.Fatalf("the outputs of the Prompt step: %v", before)
	}
	if code, m, _ := a.extract(t, "error-triage", "triage", "pick-worst-error"); code != http.StatusCreated {
		t.Fatalf("the extract: %d %v", code, m)
	}
	for _, want := range []string{"ERR-42", "ERR-7"} {
		_, m, _ := a.call(t, "POST", "/v1/jobs/ops%2Fpick-worst-error/run?workspace="+a.wsID, map[string]any{"inputs": map[string]any{"errors": want}})
		done := a.waitRunEnded(t, fmt.Sprint(m["id"]))
		outputs, _ := done["outputs"].(map[string]any)
		if sev := fmt.Sprint(outputs["severity"]); done["status"] != "complete" || sev != want {
			t.Errorf("the run of the new job with %s: %v %q", want, done["status"], sev)
		}
	}
}
