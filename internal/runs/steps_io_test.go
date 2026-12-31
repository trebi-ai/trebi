package runs_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	agentvisor "github.com/trebi-ai/agent-visor"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/redact"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/visor"
)

// endedHost is a visor that reaches a session only after its script ended.
// That happens to a script that ends at once: the holder is gone, and Start
// fails as the visor fails then.
type endedHost struct{ visor.Host }

func (h endedHost) Start(ctx context.Context, spec agentvisor.StartSpec) (agentvisor.Session, error) {
	sess, err := h.Host.Start(ctx, spec)
	if err != nil {
		return sess, err
	}
	s, err := visor.Follow(ctx, h.Host, sess, 0)
	if err != nil {
		return sess, err
	}
	for range s.Events() { // the channel closes when the script ends
	}
	s.Detach(ctx)
	return agentvisor.Session{}, errors.New("holder of " + sess.ID + " ended")
}

// TestStepOutputsJSON: a step that declares outputs gives them as one object
// on its printed output. Trebi checks the object and keeps the typed values.
func TestStepOutputsJSON(t *testing.T) {
	row := oneStep(t, `id: a`+"\n    "+`run: 'printf ''{"count": 3}'''`+"\n    "+`outputs: {count: {type: integer}}`)
	if row.Status != runs.StepOK || row.EndReason != runs.StepEndExit || row.Error != "" ||
		len(row.Outputs) != 1 || row.Outputs["count"] != float64(3) {
		t.Fatalf("row: %+v", row)
	}
}

// TestStepOutputsBad: a printed output that is not one object ends the step
// with no try after it. The error says what is wrong and shows the start of
// the printed output.
func TestStepOutputsBad(t *testing.T) {
	const tail = "outputs: {count: {type: integer}}\n    retry: {attempts: 3, delay: 10ms}"
	const read = "Trebi cannot read the outputs from the printed output: "
	cases := []struct {
		name, run, want string
	}{
		{"text", "echo not-json", read + "it is not one object in braces\nnot-json"},
		{"a list", `printf '[1]'`, read + "it is not one object in braces\n[1]"},
		{"empty", "echo", read + "it is empty"},
		{"cut", `printf '{"count":'`, read + "it ends before the object is complete\n{\"count\":"},
		{"text after the object", `printf '{} extra'`, read + "there is more text after the object\n{} extra"},
		{"two objects", `printf '{} {}'`, read + "there is more text after the object\n{} {}"},
		{"a character that does not fit", `printf '{"count" 3}'`, read + "there is a character that does not fit at position 10\n{\"count\" 3}"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := oneStep(t, "id: a\n    run: "+tc.run+"\n    "+tail)
			if row.Status != runs.StepFailed || row.EndReason != runs.StepEndOutput || row.Try != 1 || row.RetryAt != nil ||
				row.ExitCode == nil || *row.ExitCode != 0 || row.Outputs != nil {
				t.Fatalf("row: %+v, want one try that ended with output", row)
			}
			if row.Error != tc.want {
				t.Fatalf("error = %q, want %q", row.Error, tc.want)
			}
		})
	}
}

// TestStepExtract: a tool that prints plain text gives its outputs through
// extract, which reads the printed output as event.stdout.
func TestStepExtract(t *testing.T) {
	row := oneStep(t, "id: a\n    run: echo 42\n    extract: '({count: Number(event.stdout)})'\n    outputs: {count: {type: integer}}")
	if row.Status != runs.StepOK || row.Error != "" || len(row.Outputs) != 1 || row.Outputs["count"] != float64(42) {
		t.Fatalf("row: %+v", row)
	}
}

// TestStepStdinInputs: a step with an inputs block reads one object on its
// input. A value of an earlier step keeps its type.
func TestStepStdinInputs(t *testing.T) {
	svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText(
		"id: one\n    run: 'printf ''{\"count\": 3}'''\n    outputs: {count: {type: integer}}",
		"id: two\n    run: 'cat >&2; printf ''{\"ok\": true}'''\n    inputs: {n: steps.one.count}\n    outputs: {ok: {type: boolean}}",
	)})
	run := launchSteps(t, svc, "demo")
	if done := waitTerminal(t, svc, run.ID); done.Status != runs.StatusComplete {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, svc, run.ID)
	if len(rows) != 2 || rows[1].Status != runs.StepOK || rows[1].Outputs["ok"] != true {
		t.Fatalf("rows: %+v", rows)
	}
	if lg := stepFile(t, svc, run.ID, "two", true); lg != `{"n":3}` {
		t.Fatalf("the input of step two as its log shows it: %q", lg)
	}
	if _, err := os.Stat(filepath.Join(home.RunStepDir(run.ID), "two.1.in.json")); err != nil {
		t.Fatalf("the input file of step two: %v", err)
	}
}

// TestStepCommandValue: a value with quotes and a command in it cannot change
// the command that runs.
func TestStepCommandValue(t *testing.T) {
	svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText(
		"id: one\n    run: |\n      "+`echo "{\"title\": \"a'b \$(touch x)\", \"list\": [\"a'b \$(touch x)\"]}"`+"\n    outputs: {title: {type: string}, list: {type: list}}",
		"id: two\n    run: echo {{ steps.one.title }}",
		"id: three\n    run: \"echo \\\"{{ steps.one.title }}\\\"\"",
		"id: each\n    for_each: steps.one.list\n    steps:\n      - id: four\n        run: \"echo {{ item }}; echo \\\"{{ item }}\\\"\"",
	)})
	run := launchSteps(t, svc, "demo")
	if done := waitTerminal(t, svc, run.ID); done.Status != runs.StatusComplete {
		t.Fatalf("run: status=%s end=%s rows: %+v", done.Status, done.EndReason, stepRows(t, svc, run.ID))
	}
	if row := stepOne(t, svc, run.ID, "one"); row.Outputs["title"] != `a'b $(touch x)` {
		t.Fatalf("row: %+v", row)
	}
	for _, id := range []string{"two", "three"} {
		if out := stepFile(t, svc, run.ID, id, false); out != `a'b $(touch x)` {
			t.Fatalf("the printed output of step %s: %q", id, out)
		}
	}
	if out := stepFile(t, svc, run.ID, "four@1", false); out != "a'b $(touch x)\na'b $(touch x)" {
		t.Fatalf("the printed output of the step of an item: %q", out)
	}
	if _, err := os.Stat(filepath.Join(run.WorkingDir, "x")); !os.IsNotExist(err) {
		t.Fatalf("the value ran a command in %s: %v", run.WorkingDir, err)
	}
}

// TestStepOutputsRedacted: an output that holds a secret value is stored with
// the marker (D3). The raw copy of the printed output is removed after the
// read.
func TestStepOutputsRedacted(t *testing.T) {
	svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText(
		"id: a\n    run: |\n      " + `printf '{"tok": "%s", "rows": [{"k": ["%s"]}]}' "$TOKEN" "$TOKEN"` + "\n    env: {TOKEN: \"secret:tok\"}\n    outputs: {tok: {type: string}, rows: {type: list}}",
	)})
	svc.WithSecrets(&fakeExpander{vals: map[string]string{"tok": "log-value-12345"}})
	run := launchSteps(t, svc, "demo")
	if done := waitTerminal(t, svc, run.ID); done.Status != runs.StatusComplete {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, svc, run.ID)
	if len(rows) != 1 || rows[0].Status != runs.StepOK || rows[0].Outputs["tok"] != redact.Marker("tok") ||
		!reflect.DeepEqual(rows[0].Outputs["rows"], []any{map[string]any{"k": []any{redact.Marker("tok")}}}) {
		t.Fatalf("rows: %+v", rows)
	}
	if out := stepFile(t, svc, run.ID, "a", false); out != `{"tok": "`+redact.Marker("tok")+`", "rows": [{"k": ["`+redact.Marker("tok")+`"]}]}` {
		t.Fatalf("the redacted copy of the printed output: %q", out)
	}
	if _, err := os.Stat(filepath.Join(home.RunStepDir(run.ID), "a.1.raw")); !os.IsNotExist(err) {
		t.Fatalf("the raw copy of the printed output stays: %v", err)
	}
}

// TestStepSecretInCommand: a secret in a command goes in as an env value and
// never as text (D3).
func TestStepSecretInCommand(t *testing.T) {
	svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText(
		`id: a` + "\n    " + `run: 'printf ''{"key": "%s"}'' "{{ secrets.db-pass }}"'` + "\n    " + `outputs: {key: {type: string}}`,
	)})
	svc.WithSecrets(&fakeExpander{vals: map[string]string{"db-pass": "cmd-value-12345"}})
	run := launchSteps(t, svc, "demo")
	if done := waitTerminal(t, svc, run.ID); done.Status != runs.StatusComplete {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, svc, run.ID)
	if len(rows) != 1 || rows[0].Outputs["key"] != redact.Marker("db-pass") {
		t.Fatalf("rows: %+v", rows)
	}
	b, err := os.ReadFile(filepath.Join(home.RunStepDir(run.ID), "a.1.json"))
	if err != nil || strings.Contains(string(b), "cmd-value-12345") || !strings.Contains(string(b), "${TREBI_SECRET_DB_PASS}") {
		t.Fatalf("the spec of the try: %q (err %v), want the env key and no value", b, err)
	}
}

// TestStepValueMissing: a step that reads a value which an earlier step did
// not give does not start, and the error names the value.
func TestStepValueMissing(t *testing.T) {
	svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText(
		"id: dump\n    run: exit 1\n    on_fail: continue\n    outputs: {size: {type: integer}}",
		"id: upload\n    run: rclone copy {{ steps.dump.size }}\n    retry: {attempts: 3, delay: 10ms}",
		"id: after\n    run: echo hi\n    if: always()",
	)})
	run := launchSteps(t, svc, "demo")
	if done := waitTerminal(t, svc, run.ID); done.Status != runs.StatusFailed || done.EndReason != runs.EndStep {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, svc, run.ID)
	if len(rows) != 3 || rows[1].Status != runs.StepFailed || rows[1].EndReason != runs.StepEndSpawn || rows[1].RetryAt != nil ||
		rows[1].Error != "The step did not start: the command reads a value that is not there: step dump did not give steps.dump.size" {
		t.Fatalf("rows: %+v", rows)
	}
}

// TestRepairStep: a repair runs only when its step failed. A later step then
// reads the values of the repair through the failed step.
func TestRepairStep(t *testing.T) {
	for _, tc := range []struct {
		name, get, fix string
		want           runs.Status
		first, repair  runs.StepStatus
		out            string // what the last step prints
		failed         string // the failed step of the summary
	}{
		{"the step failed", "exit 1", `echo '{"size": 7}'`, runs.StatusComplete, runs.StepFailed, runs.StepOK, "7", "get"},
		{"the step is ok", `echo '{"size": 3}'`, `echo '{"size": 7}'`, runs.StatusComplete, runs.StepOK, runs.StepSkipped, "3", ""},
		{"the repair failed", "exit 1", "exit 2", runs.StatusFailed, runs.StepFailed, runs.StepFailed, "", "fix"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outputs := "\n    outputs: {size: {type: integer, required: true}}"
			svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText(
				"id: get\n    run: |\n      "+tc.get+"\n    on_fail: continue"+outputs,
				"id: fix\n    run: |\n      "+tc.fix+"\n    repairs: get"+outputs,
				"id: use\n    run: echo {{ steps.get.size }}",
			)})
			run := launchSteps(t, svc, "demo")
			done := waitTerminal(t, svc, run.ID)
			if done.Status != tc.want || done.Steps.FailedStep != tc.failed {
				t.Fatalf("run: status=%s end=%s summary=%+v", done.Status, done.EndReason, done.Steps)
			}
			if rows := stepRows(t, svc, run.ID); rows[0].Status != tc.first || rows[1].Status != tc.repair {
				t.Fatalf("rows: %+v", rows)
			}
			if tc.out != "" {
				if out := stepFile(t, svc, run.ID, "use", false); out != tc.out {
					t.Fatalf("the last step prints %q, want %q", out, tc.out)
				}
			}
		})
	}
}

// TestStepRunEndsAtOnce: a script that ends before the visor reaches its
// holder still ends its row from the result file.
func TestStepRunEndsAtOnce(t *testing.T) {
	svc, st, host := stepsFixture(t, stepJobs{"demo": stepText("id: a\n    run: echo hi")})
	svc.SetSessionHost(endedHost{host})
	run := launchSteps(t, svc, "demo")
	if done := waitTerminal(t, svc, run.ID); done.Status != runs.StatusComplete {
		t.Fatalf("run: status=%s end=%s rows: %+v", done.Status, done.EndReason, stepRows(t, svc, run.ID))
	}
	rows := stepRows(t, svc, run.ID)
	if len(rows) != 1 || rows[0].Status != runs.StepOK || rows[0].EndReason != runs.StepEndExit || stepSession(t, st, run.ID, "a") != "" {
		t.Fatalf("rows: %+v", rows)
	}
	if out := stepFile(t, svc, run.ID, "a", false); out != "hi" {
		t.Fatalf("printed output of a: %q", out)
	}
}

// oneStep runs a job with one step and gives its row.
func oneStep(t *testing.T, step string) runs.RunStep {
	t.Helper()
	svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText(step)})
	run := launchSteps(t, svc, "demo")
	waitTerminal(t, svc, run.ID)
	rows := stepRows(t, svc, run.ID)
	if len(rows) != 1 {
		t.Fatalf("rows: %+v, want one", rows)
	}
	return rows[0]
}
