package runs_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	agentvisor "github.com/trebi-ai/agent-visor"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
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

// TestStepOutputsContract: a value that does not fit its field ends the step
// with the problem of the field.
func TestStepOutputsContract(t *testing.T) {
	row := oneStep(t, `id: a`+"\n    "+`run: 'printf ''{"count": "x"}'''`+"\n    "+`outputs: {count: {type: integer}}`)
	if row.Status != runs.StepFailed || row.EndReason != runs.StepEndOutput || row.RetryAt != nil ||
		!strings.HasPrefix(row.Error, "outputs.count: ") || row.Outputs != nil {
		t.Fatalf("row: %+v", row)
	}
}

// TestStepOutputsOverCap: a printed output over the parse cap fails the step.
// The redacted copy of the printed output stays.
func TestStepOutputsOverCap(t *testing.T) {
	// 1100 lines of 1000 bytes are past the 1 MiB cap.
	svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText(
		"id: a\n    run: |\n      i=0\n      while [ $i -lt 1100 ]; do printf '" + strings.Repeat("x", 1000) + "'; i=$((i+1)); done\n    outputs: {count: {type: integer}}",
	)})
	run := launchSteps(t, svc, "demo")
	if done := waitTerminal(t, svc, run.ID); done.Status != runs.StatusFailed || done.EndReason != runs.EndStep {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, svc, run.ID)
	if len(rows) != 1 || rows[0].Status != runs.StepFailed || rows[0].EndReason != runs.StepEndOutput || rows[0].Error != "The printed output is over 1 MiB." {
		t.Fatalf("rows: %+v", rows)
	}
	if out := stepFile(t, svc, run.ID, "a", false); len(out) != 1100000 {
		t.Fatalf("the redacted copy of the printed output has %d bytes, want 1100000", len(out))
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
		"id: one\n    run: |\n      "+`echo "{\"title\": \"a'b \$(touch x)\"}"`+"\n    outputs: {title: {type: string}}",
		"id: two\n    run: echo {{ steps.one.title }}",
		"id: three\n    run: \"echo \\\"{{ steps.one.title }}\\\"\"",
	)})
	run := launchSteps(t, svc, "demo")
	if done := waitTerminal(t, svc, run.ID); done.Status != runs.StatusComplete {
		t.Fatalf("run: status=%s end=%s rows: %+v", done.Status, done.EndReason, stepRows(t, svc, run.ID))
	}
	rows := stepRows(t, svc, run.ID)
	if len(rows) != 3 || rows[0].Outputs["title"] != `a'b $(touch x)` {
		t.Fatalf("rows: %+v", rows)
	}
	for _, id := range []string{"two", "three"} {
		if out := stepFile(t, svc, run.ID, id, false); out != `a'b $(touch x)` {
			t.Fatalf("the printed output of step %s: %q", id, out)
		}
	}
	if _, err := os.Stat(filepath.Join(run.WorkingDir, "x")); !os.IsNotExist(err) {
		t.Fatalf("the value ran a command in %s: %v", run.WorkingDir, err)
	}
}

// TestStepOutputsDropped: an output that the step does not declare is
// dropped, and one line at the end of the log names it.
func TestStepOutputsDropped(t *testing.T) {
	svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText(
		`id: a` + "\n    " + `run: 'printf ''{"count": 3, "extra": 1}''; echo log >&2'` + "\n    " + `outputs: {count: {type: integer}}`,
	)})
	run := launchSteps(t, svc, "demo")
	waitTerminal(t, svc, run.ID)
	rows := stepRows(t, svc, run.ID)
	note := "[trebi: these outputs are not declared and are dropped: extra]"
	if len(rows) != 1 || rows[0].Status != runs.StepOK || len(rows[0].Outputs) != 1 || rows[0].Outputs["count"] != float64(3) ||
		rows[0].LogBytes != int64(len("log\n"+note)+1) {
		t.Fatalf("rows: %+v", rows)
	}
	if lg := stepFile(t, svc, run.ID, "a", true); lg != "log\n"+note {
		t.Fatalf("the log: %q, want the note %q at its end", lg, note)
	}
}

// TestStepOutputErrorWords: the errors of a bad printed output use plain
// words (D6).
func TestStepOutputErrorWords(t *testing.T) {
	over := "i=0; while [ $i -lt 1100 ]; do printf '" + strings.Repeat("x", 1000) + "'; i=$((i+1)); done"
	cases := []struct {
		name, step string
	}{
		{"text that is not an object", "id: a\n    run: echo oops\n    outputs: {count: {type: integer}}"},
		{"over the cap", "id: a\n    run: " + over + "\n    outputs: {count: {type: integer}}"},
		{"extract has an error", "id: a\n    run: echo\n    extract: '({count: missing.fn})'\n    outputs: {count: {type: integer}}"},
		{"extract gives no object", "id: a\n    run: echo\n    extract: '42'\n    outputs: {count: {type: integer}}"},
	}
	want := map[string]string{
		"over the cap":            "The printed output is over 1 MiB.",
		"extract has an error":    "Read the text has an error: ",
		"extract gives no object": "Read the text gave no outputs.",
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := oneStep(t, tc.step)
			if row.Status != runs.StepFailed || row.EndReason != runs.StepEndOutput || row.RetryAt != nil {
				t.Fatalf("row: %+v", row)
			}
			if want[tc.name] != "" && !strings.HasPrefix(row.Error, want[tc.name]) {
				t.Fatalf("error = %q, want it to start with %q", row.Error, want[tc.name])
			}
			msg := strings.ToLower(row.Error)
			for _, word := range []string{"stdout", "stdin", "json", "exit code"} {
				if strings.Contains(msg, word) {
					t.Errorf("the error says %q: %s", word, row.Error)
				}
			}
		})
	}
}

// TestStepOutputsRedacted: an output that holds a secret value is stored with
// the marker (D3). The raw copy of the printed output is removed after the
// read.
func TestStepOutputsRedacted(t *testing.T) {
	svc, _, _ := stepsFixture(t, stepJobs{"demo": stepText(
		"id: a\n    run: |\n      " + `printf '{"tok": "%s"}' "$TOKEN"` + "\n    env: {TOKEN: \"secret:tok\"}\n    outputs: {tok: {type: string}}",
	)})
	svc.WithSecrets(&fakeExpander{vals: map[string]string{"tok": "log-value-12345"}})
	run := launchSteps(t, svc, "demo")
	if done := waitTerminal(t, svc, run.ID); done.Status != runs.StatusComplete {
		t.Fatalf("run: status=%s end=%s", done.Status, done.EndReason)
	}
	rows := stepRows(t, svc, run.ID)
	if len(rows) != 1 || rows[0].Status != runs.StepOK || rows[0].Outputs["tok"] != redact.Marker("tok") {
		t.Fatalf("rows: %+v", rows)
	}
	if out := stepFile(t, svc, run.ID, "a", false); out != `{"tok": "`+redact.Marker("tok")+`"}` {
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

// TestPreviewStep: the preview shows the command and the input of a step with
// the outputs of the steps before it, and it runs nothing.
func TestPreviewStep(t *testing.T) {
	text := `---
runtime: steps
inputs:
  x: {type: integer}
steps:
  - id: one
    run: echo
    outputs: {title: {type: string}, count: {type: integer}}
  - id: two
    run: rclone copy {{ steps.one.title }} --n={{ steps.one.count }} "{{ secrets.api-key }}"
    inputs: {n: steps.one.count, s: 'x = {{ steps.one.title }}', x: inputs.x, lit: 7}
    env: {B: "2", A: "1"}
    cwd: out
  - id: three
    run: echo hi
---
Notes.
`
	j, err := (stepJobs{"demo": text}).StepJob(context.Background(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	seed := runs.StepSeed{"one": {"title": "it's here", "count": int64(3)}}
	p, err := runs.PreviewStep(j, "two", seed, map[string]string{"x": "5"}, "r1")
	if err != nil {
		t.Fatal(err)
	}
	if p.StepID != "two" || p.Type != job.StepCommand || p.OutputMode != job.OutputNone || !strings.HasSuffix(p.Dir, "out") {
		t.Fatalf("preview: %+v", p)
	}
	want := `rclone copy 'it'\''s here' --n='3' "${TREBI_SECRET_API_KEY}"`
	if p.Command != want {
		t.Fatalf("command = %q, want %q", p.Command, want)
	}
	if string(p.Stdin) != `{"lit":7,"n":3,"s":"x = it's here","x":5}` {
		t.Fatalf("input = %s", p.Stdin)
	}
	if keys := p.EnvKeys; len(keys) != 3 || keys[0] != "A" || keys[1] != "B" || keys[2] != "TREBI_SECRET_API_KEY" {
		t.Fatalf("env keys: %v", keys)
	}
	plain, err := runs.PreviewStep(j, "three", nil, nil, "r1")
	if err != nil || plain.Command != "echo hi" || plain.Stdin != nil || plain.EnvKeys != nil {
		t.Fatalf("preview of step three: %+v (err %v)", plain, err)
	}
	if _, err := runs.PreviewStep(j, "nope", nil, nil, "r1"); !errors.Is(err, runs.ErrStepUnknown) {
		t.Fatalf("an unknown step: err = %v, want ErrStepUnknown", err)
	}
	if _, err := runs.PreviewStep(j, "two", nil, nil, "r1"); !errors.Is(err, job.ErrCommandRef) || !strings.Contains(err.Error(), "steps.one.title") {
		t.Fatalf("a missing seed value: err = %v, want ErrCommandRef that names steps.one.title", err)
	}
	plainJob, err := (stepJobs{"prompt": "---\nprompt: hi\n---\n"}).StepJob(context.Background(), "prompt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runs.PreviewStep(plainJob, "two", nil, nil, "r1"); !errors.Is(err, runs.ErrNotSteps) {
		t.Fatalf("a job with no steps: err = %v, want ErrNotSteps", err)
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
