package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// stepCall is one request that the fake daemon had.
type stepCall struct {
	method, path string
	body         map[string]any
	header       http.Header
}

func TestJobStepAddBody(t *testing.T) {
	client, calls := stepServer(t, func(c stepCall) (int, string) {
		if c.method == http.MethodGet {
			return ok(`{"job":"ops/nightly","steps":[{"id":"dump"},{"id":"upload"}]}`)
		}
		return ok(`{"job":"ops/nightly","step":"upload","action":"step_add","changed":[],"index":2,"hash":"abc","issues":[{"path":"inputs.size","severity":"warning","message":"no step uses it"}],"change_id":"","undo":null}`)
	})
	out, err := runCLI(t, client, "job", "step", "add", "ops/nightly", "upload",
		"--run", "./upload.sh", "--input", "size=steps.dump.size", "--output", "count=integer", "--output", "note=text", "--required", "count",
		"--retry", "3", "--retry-delay", "30s", "--retry-backoff", "2", "--retry-on-exit", "1,75", "--allow-exit", "0,75", "--timeout", "20m",
		"--if", "steps.dump.size > 0", "--on-fail", "continue", "--cwd", "out", "--env", "A=1", "--after", "dump", "--note", "why", "--if-match", "h1", "-w", "ws1")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Added step upload (2 of 2).", "Outputs: count, note."} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if sent := daemonCalls(calls); len(sent) != 2 || sent[0].method != "POST" || sent[0].path != "/v1/jobs/ops%2Fnightly/steps?workspace=ws1" || sent[0].header.Get("If-Match") != "h1" {
		t.Fatalf("calls: %+v", sent)
	}
	def := map[string]any{
		"id": "upload", "run": "./upload.sh", "inputs": map[string]any{"size": "steps.dump.size"}, "env": map[string]any{"A": "1"}, "cwd": "out",
		"outputs": map[string]any{
			"count": map[string]any{"type": "integer", "required": true},
			"note":  map[string]any{"type": "string", "format": "multiline"},
		},
		"retry":      map[string]any{"attempts": 3, "delay": "30s", "backoff": 2, "on_exit": []int{1, 75}},
		"allow_exit": []int{0, 75}, "timeout": "20m", "if": "steps.dump.size > 0", "on_fail": "continue",
	}
	if body := daemonCalls(calls)[0].body; !reflect.DeepEqual(body["definition"], roundTrip(t, def)) || body["after"] != "dump" || body["note"] != "why" {
		t.Errorf("add body: %v", body)
	}

	// Each step type, and the short forms of the flags.
	for _, tc := range []struct {
		args []string
		def  map[string]any
		pos  map[string]any
	}{
		{
			[]string{"--check", "pg_isready", "--match", "event.exit === 0", "--first"},
			map[string]any{"id": "ready", "run": "pg_isready", "match": "event.exit === 0"},
			map[string]any{"to": "first"},
		},
		{
			[]string{"--prompt", "Read the tickets.", "--harness", "claude", "--model", "opus", "--before", "dump"},
			map[string]any{"id": "triage", "prompt": "Read the tickets.", "harness": "claude", "model": "opus"},
			map[string]any{"before": "dump"},
		},
		{
			[]string{"--job", "notify", "--input", "title=steps.triage.title"},
			map[string]any{"id": "send", "job": "notify", "inputs": map[string]any{"title": "steps.triage.title"}},
			nil,
		},
		{
			[]string{"--name", "Prune old copies", "--run", "rclone delete", "--retry", "2"},
			map[string]any{"name": "Prune old copies", "run": "rclone delete", "retry": 2},
			nil,
		},
	} {
		args := []string{"job", "step", "add", "ops/nightly"}
		if id, ok := tc.def["id"]; ok {
			args = append(args, id.(string))
		}
		args = append(args, tc.args...)
		*calls = nil
		if _, err := runCLI(t, client, args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		sent := daemonCalls(calls)
		body := sent[0].body
		if len(sent) != 2 || !reflect.DeepEqual(body["definition"], roundTrip(t, tc.def)) {
			t.Errorf("%v: definition %v", args, body["definition"])
		}
		for k, v := range tc.pos {
			if body[k] != v {
				t.Errorf("%v: %s = %v, want %v", args, k, body[k], v)
			}
		}
	}

	// A flag that does not fit stops the command before the call.
	for _, args := range [][]string{
		{"job", "step", "add", "ops/nightly", "x", "--check", "pg_isready"},
		{"job", "step", "add", "ops/nightly", "x", "--required", "nope", "--output", "count=integer"},
		{"job", "step", "add", "ops/nightly", "x", "--output", "count=strange"},
		{"job", "step", "add", "ops/nightly", "x", "--retry", "11", "--run", "echo"},
		{"job", "step", "add", "ops/nightly", "x", "--run", "echo", "--after", "a", "--first"},
	} {
		*calls = nil
		if _, err := runCLI(t, client, args...); err == nil || len(daemonCalls(calls)) != 0 {
			t.Errorf("%v: err %v, calls %d; want an error and no call", args, err, len(daemonCalls(calls)))
		}
	}
	// --json gives the reply as it came.
	*calls = nil
	out, err = runCLI(t, client, "job", "step", "add", "ops/nightly", "upload", "--run", "./upload.sh", "--json")
	if err != nil || !strings.Contains(out, `"action": "step_add"`) || !strings.Contains(out, `"change_id": ""`) || len(daemonCalls(calls)) != 1 {
		t.Fatalf("json: %v\n%s", err, out)
	}
}

func TestJobStepSetBody(t *testing.T) {
	client, calls := stepServer(t, func(stepCall) (int, string) {
		return ok(`{"job":"ops/nightly","step":"upload","action":"step_set","changed":["if","retry.on_exit","timeout"],"index":0,"hash":"abc","issues":[]}`)
	})
	out, err := runCLI(t, client, "job", "step", "set", "ops/nightly", "upload", "timeout=5m", "retry.on_exit=1,75", "if=", "--note", "n", "--if-match", "h2")
	if err != nil || !strings.Contains(out, "Changed if, retry.on_exit, timeout of step upload.") {
		t.Fatalf("set: %v\n%s", err, out)
	}
	call := daemonCalls(calls)[0]
	want := map[string]any{"timeout": "5m", "retry.on_exit": []int{1, 75}, "if": nil}
	if call.method != "PATCH" || call.path != "/v1/jobs/ops%2Fnightly/steps/upload" || call.header.Get("If-Match") != "h2" ||
		!reflect.DeepEqual(call.body["set"], roundTrip(t, want)) || call.body["note"] != "n" {
		t.Fatalf("set call: %+v", call)
	}
	*calls = nil
	if out, err = runCLI(t, client, "job", "step", "set", "ops/nightly", "upload", "run=echo", "--json"); err != nil || strings.Contains(out, "Changed") || !strings.Contains(out, `"action": "step_set"`) {
		t.Fatalf("set json: %v\n%s", err, out)
	}
}

func TestJobStepListTable(t *testing.T) {
	client, calls := stepServer(t, func(stepCall) (int, string) {
		return ok(`{"job":"ops/nightly","workspace":"ws1","hash":"abc","open_changes":[],"issues":[],"steps":[
			{"id":"dump","index":1,"type":"command","name":"Dump","rules":"No retry · Time limit 20 min · Stops the run if it fails, then wakes the agent"},
			{"id":"ready","index":2,"type":"check","rules":"Goes on when the result is true. Else the run is Skipped."}]}`)
	})
	out, err := runCLI(t, client, "job", "step", "list", "ops/nightly", "-w", "ws1")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"#", "ID", "TYPE", "NAME", "RULES", "dump", "Dump", "check", "Time limit 20 min", "Goes on when the result is true"} {
		if !strings.Contains(out, want) {
			t.Errorf("the table lacks %q:\n%s", want, out)
		}
	}
	if sent := daemonCalls(calls); sent[0].path != "/v1/jobs/ops%2Fnightly/steps?workspace=ws1" {
		t.Fatalf("list path: %v", sent)
	}
	*calls = nil
	out, err = runCLI(t, client, "job", "step", "show", "ops/nightly", "dump", "--json")
	if err != nil || !strings.Contains(out, `"rules": "No retry`) || daemonCalls(calls)[0].path != "/v1/jobs/ops%2Fnightly/steps/dump" {
		t.Fatalf("show json: %v\n%s", err, out)
	}
	client, _ = stepServer(t, func(stepCall) (int, string) {
		return ok(`{"id":"dump","index":1,"type":"command","run":"pg_dump","on_fail":"stop","timeout":"20m","inputs":{"size":"steps.x.size"},"outputs":[],"used_by":[{"step":"load","fields":["size"]}]}`)
	})
	out, err = runCLI(t, client, "job", "step", "show", "ops/nightly", "dump")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"id: dump\n", "run: pg_dump\n", "timeout: 20m\n", "inputs: {\"size\":\"steps.x.size\"}\n", "Used by: load (size)\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("show lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "on_fail") {
		t.Errorf("show prints a key that is not set:\n%s", out)
	}
}

func TestJobStepRemoveAlias(t *testing.T) {
	client, calls := stepServer(t, func(stepCall) (int, string) {
		return ok(`{"job":"ops/nightly","step":"prune","action":"step_remove","changed":[],"index":2,"hash":"abc","issues":[]}`)
	})
	for _, name := range []string{"remove", "rm"} {
		*calls = nil
		out, err := runCLI(t, client, "job", "step", name, "ops/nightly", "prune", "--force", "--note", "old")
		if err != nil || !strings.Contains(out, "Removed step prune from job ops/nightly.") {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
		if sent := daemonCalls(calls); len(sent) != 1 || sent[0].path != "/v1/jobs/ops%2Fnightly/steps/prune?confirm=1&note=old" {
			t.Errorf("%s: calls %+v", name, sent)
		}
	}
	*calls = nil
	_, err := runCLI(t, client, "job", "step", "rm", "ops/nightly", "prune")
	if err == nil || !strings.Contains(err.Error(), "--force") || len(daemonCalls(calls)) != 0 {
		t.Fatalf("with no --force: %v, calls %v", err, daemonCalls(calls))
	}
	client, calls = stepServer(t, func(stepCall) (int, string) {
		return ok(`{"job":"ops/nightly","step":"prune","action":"step_move","changed":[],"index":1,"hash":"abc","issues":[]}`)
	})
	out, err := runCLI(t, client, "job", "step", "move", "ops/nightly", "prune", "--first")
	if sent := daemonCalls(calls); err != nil || !strings.Contains(out, "Moved step prune to position 1.") || !reflect.DeepEqual(sent[0].body, map[string]any{"to": "first"}) {
		t.Fatalf("move: %v\n%s%v", err, out, sent)
	}
	*calls = nil
	if _, err = runCLI(t, client, "job", "step", "move", "ops/nightly", "prune", "--after", "a", "--last"); err == nil || len(daemonCalls(calls)) != 0 {
		t.Fatalf("two positions: %v, calls %v", err, daemonCalls(calls))
	}
}

// TestJobStepExtractFlags: --to is required. The body and the header are right.
func TestJobStepExtractFlags(t *testing.T) {
	client, calls := stepServer(t, func(stepCall) (int, string) {
		return ok(`{"job":"ops/pick-worst-error","path":"/x/JOB.md","hash":"abc","step":"triage","source_hash":"def","inputs":[],"outputs":[],"warnings":["Undo puts back the step. The job pick-worst-error stays."],"change_id":""}`)
	})
	if _, err := runCLI(t, client, "job", "step", "extract", "ops/nightly", "triage"); err == nil || !strings.Contains(err.Error(), "--to") || len(daemonCalls(calls)) != 0 {
		t.Fatalf("with no --to: %v, calls %v", err, daemonCalls(calls))
	}
	out, err := runCLI(t, client, "job", "step", "extract", "ops/nightly", "triage", "--to", "pick-worst-error", "--note", "why", "--if-match", "h1", "-w", "ws1")
	sent := daemonCalls(calls)
	if err != nil || !strings.Contains(out, "Made job pick-worst-error from step triage. Step triage now runs it.\nUndo puts back the step. The job pick-worst-error stays.\n") ||
		len(sent) != 1 || sent[0].method != "POST" || sent[0].path != "/v1/jobs/ops%2Fnightly/steps/triage/extract?workspace=ws1" ||
		sent[0].header.Get("If-Match") != "h1" || !reflect.DeepEqual(sent[0].body, map[string]any{"to": "pick-worst-error", "note": "why"}) {
		t.Fatalf("extract: %v\n%s%+v", err, out, sent)
	}
	*calls = nil
	if out, err = runCLI(t, client, "job", "step", "extract", "ops/nightly", "triage", "--to", "pick-worst-error", "--json"); err != nil || !strings.Contains(out, `"source_hash": "def"`) || len(daemonCalls(calls)) != 1 {
		t.Fatalf("extract --json: %v\n%s", err, out)
	}
}

// TestJobStepWriteRefused: a refused write prints the message of each error
// issue, and exits with 1.
func TestJobStepWriteRefused(t *testing.T) {
	client, _ := stepServer(t, func(stepCall) (int, string) {
		return http.StatusBadRequest, `{"error":{"code":"validation","message":"steps.ticket.if: reads a value from step triage","details":{"issues":[{"path":"steps.ticket.if","code":"step_ref","severity":"error","message":"reads a value from step triage"}]}}}`
	})
	code := captureExit(t)
	out, _ := runCLI(t, client, "job", "step", "set", "ops/nightly", "ticket", "if=steps.triage.cost > 0")
	if *code != 1 || !strings.Contains(out, "error: steps.ticket.if: reads a value from step triage\n") {
		t.Fatalf("exit %d out %q", *code, out)
	}
}

func TestJobCreateSteps(t *testing.T) {
	client, calls := stepServer(t, func(stepCall) (int, string) {
		return ok(`{"name":"ops/nightly","path":"/x/JOB.md","hash":"abc"}`)
	})
	out, err := runCLI(t, client, "job", "create", "nightly", "--agent", "ops", "--steps")
	if err != nil || !strings.Contains(out, "Created ops/nightly (steps, 0 steps). Add a step with trebi job step add.") {
		t.Fatalf("create: %v\n%s", err, out)
	}
	if body := daemonCalls(calls)[0].body; !reflect.DeepEqual(body["steps"], []any{}) || body["prompt"] != nil {
		t.Fatalf("create body: %v", body)
	}
	*calls = nil
	for _, args := range [][]string{
		{"job", "create", "nightly", "--agent", "ops", "--steps", "--prompt", "x"},
		{"job", "create", "nightly", "--agent", "ops", "--steps", "--harness", "claude"},
	} {
		if _, err := runCLI(t, client, args...); err == nil || len(daemonCalls(calls)) != 0 {
			t.Errorf("%v: err %v, calls %d; want an error and no call", args, err, len(daemonCalls(calls)))
		}
	}
}

// TestJobStepChangesTable: the list prints the Check column for a complete,
// a failed and a missing check run. Keep prints the change, and a blocked undo
// names the newer changes.
func TestJobStepChangesTable(t *testing.T) {
	client, calls := stepServer(t, func(stepCall) (int, string) {
		return ok(`{"changes":[
			{"id":"chg_1","job":"ops/nightly","action":"step_set","steps":["upload"],"author":{"kind":"agent","name":"ops"},"status":"open","created_at":"2026-12-23T10:00:00Z","check_run":{"id":"01A","status":"complete","steps":[{"step":"upload","name":"Upload","status":"ok","tries":1}]},"undo_blocked_by":[]},
			{"id":"chg_2","job":"ops/nightly","action":"step_add","steps":["prune"],"author":{"kind":"assistant","name":"assistant"},"status":"open","created_at":"2026-12-23T09:00:00Z","check_run":{"id":"01B","status":"failed"}},
			{"id":"chg_3","job":"ops/nightly","action":"job_patch","steps":[],"author":{"kind":"agent","name":"ops"},"status":"kept","created_at":"2026-12-23T08:00:00Z"}],"next_cursor":""}`)
	})
	out, err := runCLI(t, client, "job", "step", "changes", "ops/nightly", "--status", "all", "-w", "ws1")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ID", "WHEN", "WHO", "STEPS", "STATUS", "CHECK", "chg_1", "upload", "✓ Complete", "✕ Failed", "– no run yet", "assistant", "kept"} {
		if !strings.Contains(out, want) {
			t.Errorf("the table lacks %q:\n%s", want, out)
		}
	}
	if sent := daemonCalls(calls); sent[0].path != "/v1/jobs/ops%2Fnightly/changes?status=all&workspace=ws1" {
		t.Fatalf("list path: %v", sent)
	}
	*calls = nil
	if out, err = runCLI(t, client, "job", "step", "changes", "ops/nightly", "--json"); err != nil || !strings.Contains(out, `"next_cursor": ""`) ||
		daemonCalls(calls)[0].path != "/v1/jobs/ops%2Fnightly/changes" {
		t.Fatalf("list json: %v\n%s", err, out)
	}
	client, calls = stepServer(t, func(c stepCall) (int, string) {
		if strings.HasSuffix(c.path, "/undo") {
			return http.StatusConflict, `{"error":{"code":"conflict","message":"job changed after chg_1; undo chg_2 first","details":{"blocked_by":["chg_2","chg_3"]}}}`
		}
		return ok(`{"id":"chg_1","job":"ops/nightly","status":"kept"}`)
	})
	if out, err = runCLI(t, client, "job", "step", "keep", "ops/nightly", "chg_1"); err != nil || !strings.Contains(out, "Kept change chg_1 of ops/nightly.") {
		t.Fatalf("keep: %v\n%s", err, out)
	}
	if sent := daemonCalls(calls); sent[0].method != "POST" || sent[0].path != "/v1/jobs/ops%2Fnightly/changes/chg_1/keep" {
		t.Errorf("keep call: %+v", sent)
	}
	if _, err = runCLI(t, client, "job", "step", "undo", "ops/nightly", "chg_1"); err == nil || !strings.Contains(err.Error(), "undo these first: chg_2, chg_3") {
		t.Fatalf("a blocked undo: %v", err)
	}
	if sent := daemonCalls(calls); sent[1].method != "POST" || sent[1].path != "/v1/jobs/ops%2Fnightly/changes/chg_1/undo" {
		t.Errorf("undo call: %+v", sent)
	}
}

// TestJobStepUndoLatest: no change argument calls …/changes/latest/undo and
// prints the steps that are back.
func TestJobStepUndoLatest(t *testing.T) {
	client, calls := stepServer(t, func(stepCall) (int, string) {
		return ok(`{"change":{"id":"chg_9","job":"ops/nightly","steps":["upload","load"],"status":"undone"},"hash":"abc"}`)
	})
	out, err := runCLI(t, client, "job", "step", "undo", "ops/nightly", "-w", "ws1")
	if err != nil || !strings.Contains(out, "Undid change chg_9. Steps upload, load are back as they were.") {
		t.Fatalf("undo: %v\n%s", err, out)
	}
	if sent := daemonCalls(calls); len(sent) != 1 || sent[0].method != "POST" || sent[0].path != "/v1/jobs/ops%2Fnightly/changes/latest/undo?workspace=ws1" {
		t.Fatalf("calls: %+v", sent)
	}
	// --json gives the reply as it came.
	*calls = nil
	if out, err = runCLI(t, client, "job", "step", "undo", "ops/nightly", "--json"); err != nil || !strings.Contains(out, `"hash": "abc"`) {
		t.Fatalf("undo json: %v\n%s", err, out)
	}
}

// TestJobStepTestShow: --show prints what the step starts with and says
// that nothing runs. The typed values take their JSON form, and --json
// gives the reply as it came.
func TestJobStepTestShow(t *testing.T) {
	client, calls := stepServer(t, func(stepCall) (int, string) {
		return ok(`{"show":true,"step":"upload","type":"command","command":"rclone copy '/tmp/dump.sql' remote:bucket","stdin":{"path":"/tmp/dump.sql","size":42},
			"prompt":"","job":"","inputs":{"path":"/tmp/dump.sql","size":42},"env":["TREBI_SECRET_api-key"],"working_dir":"/w/agents/ops/nightly","if":"steps.dump.size > 0","if_result":true,"missing":[]}`)
	})
	out, err := runCLI(t, client, "job", "step", "test", "ops/nightly", "upload", "--show",
		"--input", "path=/tmp/dump.sql", "--input", "steps.dump.size=42", "--input", "flag=true", "--input", "tags=[\"a\",\"b\"]", "-w", "ws1")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"step upload (command)\n", "command rclone copy '/tmp/dump.sql' remote:bucket\n", `stdin {"path":"/tmp/dump.sql","size":42}` + "\n",
		"env TREBI_SECRET_api-key\n", "working dir /w/agents/ops/nightly\n", "if steps.dump.size > 0 → true\n", "(--show: nothing runs)\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	sent := daemonCalls(calls)[0]
	// The daemon types each text. A JSON list or object keeps its form.
	want := map[string]any{"path": "/tmp/dump.sql", "steps.dump.size": "42", "flag": "true", "tags": []any{"a", "b"}}
	if sent.method != "POST" || sent.path != "/v1/jobs/ops%2Fnightly/steps/upload/test?workspace=ws1" || sent.body["show"] != true ||
		!reflect.DeepEqual(sent.body["inputs"], roundTrip(t, want)) {
		t.Fatalf("the call: %+v", sent)
	}
	// A value that is not there is a hint, and the condition has no result.
	client, _ = stepServer(t, func(stepCall) (int, string) {
		return ok(`{"show":true,"step":"upload","type":"command","command":"rclone copy","if":"steps.dump.size > 0","if_result":null,"missing":["steps.dump.size"]}`)
	})
	code := captureExit(t)
	if out, err = runCLI(t, client, "job", "step", "test", "ops/nightly", "upload", "--show"); err != nil || *code != -1 ||
		!strings.Contains(out, "if steps.dump.size > 0 → not known, a value is missing\n") ||
		!strings.Contains(out, "Missing: steps.dump.size. Use --input, --from-run or --run-earlier.\n") || !strings.Contains(out, "command rclone copy\n") {
		t.Fatalf("show with a missing value: exit %d %v\n%s", *code, err, out)
	}
	*calls = nil
	if _, err = runCLI(t, client, "job", "step", "test", "ops/nightly", "upload", "--show", "--json"); err != nil {
		t.Fatal(err)
	}
}

// TestJobStepTestMissing: a test that lacks a value prints the list and
// the hint, and exits with 1.
func TestJobStepTestMissing(t *testing.T) {
	client, calls := stepServer(t, func(stepCall) (int, string) {
		return http.StatusBadRequest, `{"error":{"code":"validation","message":"step upload needs steps.dump.path, steps.dump.size; type them, pick a run, or run the earlier steps first","details":{"missing":["steps.dump.path","steps.dump.size"]}}}`
	})
	code := captureExit(t)
	out, _ := runCLI(t, client, "job", "step", "test", "ops/nightly", "upload")
	if *code != 1 || !strings.Contains(out, "Missing: steps.dump.path, steps.dump.size. Use --input, --from-run or --run-earlier.\n") {
		t.Fatalf("exit %d out %q", *code, out)
	}
	// Both sources stop the command before the call. So does a missing step.
	*calls = nil
	if _, err := runCLI(t, client, "job", "step", "test", "ops/nightly", "upload", "--from-run", "01ABC", "--run-earlier"); err == nil || len(daemonCalls(calls)) != 0 {
		t.Fatalf("both sources: err %v, calls %d; want an error and no call", err, len(daemonCalls(calls)))
	}
	*calls = nil
	if _, err := runCLI(t, client, "job", "step", "test", "ops/nightly"); err == nil || len(daemonCalls(calls)) != 0 {
		t.Fatalf("no step: err %v, calls %d", err, len(daemonCalls(calls)))
	}
	// The sources ride the body, and the start prints the run.
	client, calls = stepServer(t, func(stepCall) (int, string) {
		return ok(`{"run":{"id":"01TEST","status":"running","role":"test"},"step":"upload","show":false}`)
	})
	out, err := runCLI(t, client, "job", "step", "test", "ops/nightly", "upload", "--from-run", "01ABC")
	if err != nil || out != "Started test 01TEST of step upload.\n" {
		t.Fatalf("the start: %v %q", err, out)
	}
	if sent := daemonCalls(calls)[0]; !reflect.DeepEqual(sent.body, map[string]any{"from_run": "01ABC"}) {
		t.Fatalf("the call: %+v", sent)
	}
	*calls = nil
	out, err = runCLI(t, client, "job", "step", "test", "ops/nightly", "upload", "--run-earlier", "--json")
	if err != nil || !strings.Contains(out, `"show": false`) || daemonCalls(calls)[0].body["run_earlier"] != true {
		t.Fatalf("json: %v %s %v", err, out, daemonCalls(calls))
	}
}

// TestJobStepTestFollow: --follow prints the step lines of the test until
// it ends, then the end of the run. The exit code is that of the run.
func TestJobStepTestFollow(t *testing.T) {
	const id = "01MAHCPJDKXGMMCQBG9A5C7ZD6"
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/steps/upload/test"):
			_, _ = fmt.Fprintf(w, `{"run":{"id":%q,"job":"ops/nightly","status":"running","runtime":"steps","role":"test"},"step":"upload","show":false}`, id)
		case r.URL.Path == "/v1/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "data: {\"seq\":1,\"topic\":\"run.updated\",\"entity\":\"run\",\"id\":%q,\"attrs\":{\"status\":\"complete\",\"end_reason\":\"result\"}}\n\n", id)
		case strings.HasSuffix(r.URL.Path, "/steps"):
			_, _ = fmt.Fprintf(w, `{"run_id":%q,"runtime":"steps","help":null,"steps":[{"step":"upload","index":1,"type":"command","status":"ok","duration_ms":300,"max_tries":1,"tries":[{"try":1,"status":"ok"}]}]}`, id)
		case strings.HasSuffix(r.URL.Path, id):
			status := "running"
			if r.URL.Query().Get("wait_ms") != "" {
				status = "complete"
			}
			_, _ = fmt.Fprintf(w, `{"id":%q,"job":"ops/nightly","status":%q,"runtime":"steps"}`, id, status)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	code := captureExit(t)
	out, err := runCLI(t, client, "job", "step", "test", "ops/nightly", "upload", "--follow")
	if err != nil || *code != -1 {
		t.Fatalf("follow: exit %d err %v\n%s", *code, err, out)
	}
	for _, want := range []string{"Started test " + id + " of step upload.\n", "✓ 1 upload 300ms\n", "run " + id + " status=complete\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
}

// stepServer is a fake daemon. It records each call, and reply gives the
// status and the answer to a call.
func stepServer(t *testing.T, reply func(stepCall) (int, string)) (*APIClient, *[]stepCall) {
	t.Helper()
	calls := &[]stepCall{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		*calls = append(*calls, stepCall{method: r.Method, path: r.URL.RequestURI(), body: body, header: r.Header.Clone()})
		status, text := reply(stepCall{method: r.Method, path: r.URL.RequestURI()})
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(text))
	}))
	t.Cleanup(srv.Close)
	return &APIClient{base: srv.URL, httpClient: srv.Client()}, calls
}

// daemonCalls gives the calls of a recording after the lookups of the
// workspace hint, which the client makes before each call.
func daemonCalls(calls *[]stepCall) []stepCall {
	out := []stepCall{}
	for _, c := range *calls {
		if c.path != "/v1/workspaces" {
			out = append(out, c)
		}
	}
	return out
}

// ok is an answer of the fake daemon with the status 200.
func ok(text string) (int, string) { return http.StatusOK, text }

// roundTrip gives a value as the daemon decodes it from JSON.
func roundTrip(t *testing.T, v any) any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
