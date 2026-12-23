package job_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/job"
)

const commentedSteps = `---
# the title note stays
title: Nightly sync
# the steps of the job
steps: # the steps
  - id: dump
    name: Dump the database # dump note
    run: pg_dump -Fc "$DATABASE_URL" -f out.dump
  # the upload step
  - id: upload
    run: rclone copy out.dump r2:backups/
    timeout: 20m
# what happens after a failure
on_fail: alert
---

Notes of the job.
`

// cutAround splits s at the start and the end of the steps block.
func cutAround(t *testing.T, s string) (before, block, after string) {
	t.Helper()
	start, end := strings.Index(s, "steps:"), strings.Index(s, "# what happens")
	if start < 0 || end < start {
		t.Fatalf("no steps block in:\n%s", s)
	}
	return s[:start], s[start:end], s[end:]
}

func edit(t *testing.T, data string, e job.StepEdit) ([]byte, job.StepEditResult) {
	t.Helper()
	after, res, err := e.Apply([]byte(data))
	if err != nil {
		t.Fatalf("apply %s: %v", e.Op, err)
	}
	return after, res
}

func TestStepsDocKeepsRestOfFile(t *testing.T) {
	t.Parallel()
	before, _, after := cutAround(t, commentedSteps)

	// Add at the end: the comments of the steps it does not touch stay.
	out, res := edit(t, commentedSteps, job.StepEdit{Op: job.StepOpAdd,
		Definition: map[string]any{"name": "Prune Old Copies", "run": "rclone delete r2:backups --min-age 30d"}, Pos: job.StepPos{}})
	if res.Step != "prune_old_copies" || res.Index != 3 || !reflect.DeepEqual(res.Steps, []string{"prune_old_copies"}) {
		t.Fatalf("result %+v", res)
	}
	for _, want := range []string{"steps: # the steps\n", "name: Dump the database # dump note\n", "  # the upload step\n", "prune_old_copies\n"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if b, _, a := cutAround(t, string(out)); b != before || a != after {
		t.Errorf("bytes outside the block changed:\nbefore %q != %q\nafter %q != %q\n%s", b, before, a, after, out)
	}

	// Set changes one value node; the other comments stay.
	out, res = edit(t, string(out), job.StepEdit{Op: job.StepOpSet, Step: "upload", Set: map[string]any{"timeout": "1h30m", "retry": map[string]any{"attempts": 3}}})
	if !reflect.DeepEqual(res.Changed, []string{"retry", "timeout"}) || !reflect.DeepEqual(res.Steps, []string{"upload"}) {
		t.Errorf("set result %+v", res)
	}
	for _, want := range []string{"# dump note\n", "  # the upload step\n", "timeout: 1h30m\n", "retry:\n      attempts: 3\n"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}

	// Move puts dump last.
	out, res = edit(t, string(out), job.StepEdit{Op: job.StepOpMove, Step: "dump", Pos: job.StepPos{To: "last"}})
	if res.Index != 3 || !reflect.DeepEqual(res.Steps, []string{"dump"}) || !bytes.HasPrefix(out, []byte(before)) {
		t.Errorf("move result %+v\n%s", res, out)
	}

	// Remove takes upload out.
	out, res = edit(t, string(out), job.StepEdit{Op: job.StepOpRemove, Step: "upload"})
	if res.Index != 1 || strings.Contains(string(out), "upload") {
		t.Errorf("remove result %+v\n%s", res, out)
	}
	if _, _, a := cutAround(t, string(out)); a != after {
		t.Errorf("bytes after the block changed:\n%s", out)
	}
}

func TestStepsDocAddPositions(t *testing.T) {
	t.Parallel()
	base := "---\nsteps:\n  - {id: a, run: echo a}\n  - {id: b, run: echo b}\n---\n"
	for _, tc := range []struct {
		name string
		pos  job.StepPos
		want []string
	}{
		{"zero", job.StepPos{}, []string{"a", "b", "c"}},
		{"last", job.StepPos{To: "last"}, []string{"a", "b", "c"}},
		{"first", job.StepPos{To: "first"}, []string{"c", "a", "b"}},
		{"after", job.StepPos{After: "a"}, []string{"a", "c", "b"}},
		{"before", job.StepPos{Before: "b"}, []string{"a", "c", "b"}},
	} {
		def := map[string]any{"id": "c", "run": "echo c"}
		after, res, err := (job.StepEdit{Op: job.StepOpAdd, Definition: def, Pos: tc.pos}).Apply([]byte(base))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if d, err := job.ParseStepsDoc(after); err != nil || !reflect.DeepEqual(d.IDs(), tc.want) || res.Index != slices.Index(tc.want, "c")+1 {
			t.Errorf("%s: ids %v (err %v), index %d; want %v", tc.name, d, err, res.Index, tc.want)
		}
	}
	_, _, err := (job.StepEdit{Op: job.StepOpAdd, Definition: map[string]any{"id": "c"}, Pos: job.StepPos{After: "nope"}}).Apply([]byte(base))
	if !errors.Is(err, job.ErrUnknownStep) {
		t.Errorf("unknown anchor: %v", err)
	}
	_, _, err = (job.StepEdit{Op: job.StepOpAdd, Definition: map[string]any{"id": "c"}, Pos: job.StepPos{After: "a", To: "first"}}).Apply([]byte(base))
	if !errors.Is(err, job.ErrStepEdit) {
		t.Errorf("two fields: %v", err)
	}
	_, _, err = (job.StepEdit{Op: job.StepOpMove, Step: "a", Pos: job.StepPos{After: "a"}}).Apply([]byte(base))
	if !errors.Is(err, job.ErrStepEdit) {
		t.Errorf("move after itself: %v", err)
	}
}

func TestStepsDocAddID(t *testing.T) {
	t.Parallel()
	base := "---\nsteps:\n  - {id: dump, name: Dump the database, run: pg_dump}\n---\n"
	def := map[string]any{"name": "Dump again", "run": "pg_dump"}
	after, res, err := (job.StepEdit{Op: job.StepOpAdd, Definition: def}).Apply([]byte(base))
	if err != nil || res.Step != "dump_again" {
		t.Fatalf("no id: step %q err %v", res.Step, err)
	}
	def = map[string]any{"name": "Dump the database", "run": "pg_dump"}
	if _, res, err = (job.StepEdit{Op: job.StepOpAdd, Definition: def}).Apply([]byte(base)); err != nil || res.Step != "dump_the_database" {
		t.Fatalf("name id: %q %v", res.Step, err)
	}
	// A taken slug gets _2; a taken given id is refused.
	base = "---\nsteps:\n  - {id: dump_again, name: Dump again, run: pg_dump}\n  - {id: other, run: x}\n---\n"
	def = map[string]any{"name": "Dump again", "run": "pg_dump"}
	if _, res, err = (job.StepEdit{Op: job.StepOpAdd, Definition: def}).Apply([]byte(base)); err != nil || res.Step != "dump_again_2" {
		t.Fatalf("taken name: %q %v", res.Step, err)
	}
	if _, _, err = (job.StepEdit{Op: job.StepOpAdd, Definition: map[string]any{"id": "dump_again", "run": "pg_dump"}}).Apply([]byte(base)); !errors.Is(err, job.ErrStepExists) {
		t.Fatalf("taken id: %v", err)
	}
	if _, _, err = (job.StepEdit{Op: job.StepOpAdd, Definition: map[string]any{"id": "Bad-ID", "run": "pg_dump"}}).Apply([]byte(base)); !errors.Is(err, job.ErrStepEdit) {
		t.Fatalf("bad id: %v", err)
	}
	// An unknown key is refused before any write.
	if _, _, err = (job.StepEdit{Op: job.StepOpAdd, Definition: map[string]any{"run": "x", "colour": "red"}}).Apply([]byte(base)); !errors.Is(err, job.ErrStepEdit) || !strings.Contains(err.Error(), "colour") || !strings.Contains(err.Error(), "allow_exit") {
		t.Fatalf("unknown key: %v", err)
	}
	// Inputs use the file form: a reference as text, a literal in braces.
	def = map[string]any{"id": "use", "run": "echo", "inputs": map[string]any{"size": "steps.dump.size", "lit": map[string]any{"value": "steps.dump.size"}, "n": float64(3)}}
	after, _, err = (job.StepEdit{Op: job.StepOpAdd, Definition: def}).Apply([]byte(base))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"size: steps.dump.size\n", "lit: {value: steps.dump.size}\n", "n: 3\n"} {
		if !strings.Contains(string(after), want) {
			t.Errorf("inputs lack %q:\n%s", want, after)
		}
	}
}

func TestStepsDocSetKeys(t *testing.T) {
	t.Parallel()
	base := "---\nsteps:\n  - {id: dump, run: pg_dump, retry: 2, inputs: {size: 1, note: ok}, env: {A: '1', B: '2'}}\n---\n"
	after, res, err := (job.StepEdit{Op: job.StepOpSet, Step: "dump", Set: map[string]any{"retry.on_exit": []any{float64(1), float64(75)}, "inputs.extra": "steps.x.y", "env.C": "3"}}).Apply([]byte(base))
	if err != nil || !reflect.DeepEqual(res.Changed, []string{"env.C", "inputs.extra", "retry.on_exit"}) {
		t.Fatalf("set: %v %+v", err, res)
	}
	// The step stays in the brace form of the file.
	for _, want := range []string{"retry: {attempts: 2, on_exit: [1, 75]}", "extra: steps.x.y", "C: "} {
		if !strings.Contains(string(after), want) {
			t.Errorf("output lacks %q:\n%s", want, after)
		}
	}
	// A nil value removes a key; the removal of the last child removes the parent.
	edit := job.StepEdit{Op: job.StepOpSet, Step: "dump", Set: map[string]any{
		"retry.attempts": nil, "retry.on_exit": nil, "inputs.size": nil, "inputs.note": nil, "inputs.extra": nil, "env.A": nil, "env.B": nil, "env.C": nil,
	}}
	after, res, err = edit.Apply(after)
	want := []string{"env.A", "env.B", "env.C", "inputs.extra", "inputs.note", "inputs.size", "retry.attempts", "retry.on_exit"}
	if err != nil || !reflect.DeepEqual(res.Changed, want) {
		t.Fatalf("remove: %v %+v", err, res)
	}
	for _, gone := range []string{"retry", "inputs", "env", "on_exit", "extra"} {
		if strings.Contains(string(after), gone) {
			t.Errorf("output still has %q:\n%s", gone, after)
		}
	}
	if !strings.Contains(string(after), "{id: dump, run: pg_dump}") {
		t.Errorf("output lost the step:\n%s", after)
	}
	// A key under retry: 2 turns the number into a map.
	if after, _, err = (job.StepEdit{Op: job.StepOpSet, Step: "dump", Set: map[string]any{"retry.delay": "30s"}}).Apply([]byte(base)); err != nil || !strings.Contains(string(after), "retry: {attempts: 2, delay: 30s}") {
		t.Fatalf("retry map: %v\n%s", err, after)
	}
	// The same value is no change.
	base = "---\nsteps:\n  - {id: dump, run: pg_dump, timeout: 20m}\n---\n"
	if _, res, err = (job.StepEdit{Op: job.StepOpSet, Step: "dump", Set: map[string]any{"timeout": "20m"}}).Apply([]byte(base)); err != nil || len(res.Changed) != 0 || len(res.Steps) != 0 {
		t.Fatalf("same value: %v %+v", err, res)
	}
	// The key id, an unknown key, and a value of the wrong kind are refused.
	for key, v := range map[string]any{"id": "other", "colour": "red", "timeout": []any{float64(5)}, "allow_exit": "1,75", "nope.x": "y", "inputs.n": map[string]any{"a": 1}} {
		if _, _, err = (job.StepEdit{Op: job.StepOpSet, Step: "dump", Set: map[string]any{key: v}}).Apply([]byte(base)); !errors.Is(err, job.ErrStepEdit) {
			t.Errorf("%s: %v, want ErrStepEdit", key, err)
		}
	}
	if _, _, err = (job.StepEdit{Op: job.StepOpSet, Step: "dump", Set: map[string]any{"colour": "red"}}).Apply([]byte(base)); !strings.Contains(err.Error(), "retry.attempts") || !strings.Contains(err.Error(), "run") {
		t.Errorf("the message does not list the valid keys: %v", err)
	}
	if _, _, err = (job.StepEdit{Op: job.StepOpSet, Step: "nope", Set: map[string]any{"run": "x"}}).Apply([]byte(base)); !errors.Is(err, job.ErrUnknownStep) {
		t.Errorf("unknown step: %v", err)
	}
}

func TestStepsDocSetKeepsComments(t *testing.T) {
	t.Parallel()
	base := "---\nsteps:\n  - id: dump\n    run: pg_dump # the command\n    timeout: 20m\n  - id: upload # uploader\n    run: rclone\n---\n"
	after, _, err := (job.StepEdit{Op: job.StepOpSet, Step: "dump", Set: map[string]any{"timeout": "10m"}}).Apply([]byte(base))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"run: pg_dump # the command\n", "timeout: 10m\n", "id: upload # uploader\n"} {
		if !strings.Contains(string(after), want) {
			t.Errorf("output lacks %q:\n%s", want, after)
		}
	}
}

func TestStepsDocEmptyList(t *testing.T) {
	t.Parallel()
	base := "---\nruntime: steps\nsteps: []\n---\nNotes.\n"
	after, res, err := (job.StepEdit{Op: job.StepOpAdd, Definition: map[string]any{"id": "dump", "run": "pg_dump"}}).Apply([]byte(base))
	if err != nil || res.Index != 1 || !strings.HasPrefix(string(after), "---\nruntime: steps\nsteps:\n  - id: dump\n") || !strings.HasSuffix(string(after), "---\nNotes.\n") {
		t.Fatalf("add to an empty list: %v %+v\n%s", err, res, after)
	}
	// A null steps key reads as an empty list.
	if after, _, err = (job.StepEdit{Op: job.StepOpAdd, Definition: map[string]any{"id": "dump", "run": "pg_dump"}}).Apply([]byte("---\nsteps:\n---\n")); err != nil || !strings.Contains(string(after), "  - id: dump\n") {
		t.Fatalf("add to a null list: %v\n%s", err, after)
	}
	// The removal of the last step writes steps: [].
	if after, _, err = (job.StepEdit{Op: job.StepOpRemove, Step: "dump"}).Apply(after); err != nil || !strings.HasPrefix(string(after), "---\nsteps: []\n---\n") {
		t.Fatalf("remove the last step: %v\n%s", err, after)
	}
}

func TestParseStepsDocNotStepJob(t *testing.T) {
	t.Parallel()
	if _, err := job.ParseStepsDoc([]byte("---\nharness: claude\n---\n\nDo the task.\n")); !errors.Is(err, job.ErrNotStepJob) {
		t.Errorf("a prompt job: %v, want ErrNotStepJob", err)
	}
	if _, err := job.ParseStepsDoc([]byte("no front matter")); err == nil {
		t.Error("a file with no front matter parses")
	}
}

func TestStepEditPatchAndFile(t *testing.T) {
	t.Parallel()
	base := "---\nsteps:\n  - {id: a, run: echo a}\n  - {id: b, run: echo b}\n---\n"
	after, res, err := (job.StepEdit{Op: job.StepOpPatch, Patch: map[string]any{"steps": []any{map[string]any{"id": "a", "run": "echo A"}, map[string]any{"id": "b", "run": "echo b"}}}}).Apply([]byte(base))
	if err != nil || !reflect.DeepEqual(res.Steps, []string{"a"}) || strings.Contains(string(after), "echo a\n") {
		t.Fatalf("patch: %v %+v\n%s", err, res, after)
	}
	after, res, err = (job.StepEdit{Op: job.StepOpPatch, Patch: map[string]any{"title": "X"}}).Apply([]byte(base))
	if err != nil || len(res.Steps) != 0 || !strings.Contains(string(after), "title: X") {
		t.Fatalf("patch outside the steps: %v %+v\n%s", err, res, after)
	}
	next := "---\nsteps:\n  - {id: c, run: echo c}\n  - {id: b, run: echo B}\n---\n"
	if after, res, err = (job.StepEdit{Op: job.StepOpFile, Content: []byte(next)}).Apply([]byte(base)); err != nil || string(after) != next || !reflect.DeepEqual(res.Steps, []string{"c", "b", "a"}) {
		t.Fatalf("file: %v %+v\n%s", err, res, after)
	}
	if _, _, err = (job.StepEdit{Op: "nope"}).Apply([]byte(base)); !errors.Is(err, job.ErrStepEdit) {
		t.Errorf("an unknown op: %v", err)
	}
}

func TestNewStepID(t *testing.T) {
	t.Parallel()
	idRule := regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)
	for _, tc := range []struct {
		name  string
		taken []string
		want  string
	}{
		{"Dump the database", nil, "dump_the_database"},
		{"  --Upload--  ", nil, "upload"},
		{"r2: backups/copy!", nil, "r2_backups_copy"},
		{"when", nil, "step"},
		{"", nil, "step"},
		{"!!!", nil, "step"},
		{"3 copies", nil, "step_3_copies"},
		{"a very long step name that goes past the limit of forty characters", nil, "a_very_long_step_name_that_goes_past_the"},
		{"dump", []string{"dump"}, "dump_2"},
		{"dump", []string{"dump", "dump_2"}, "dump_3"},
		{"a very long step name that goes past the limit of forty characters", []string{"a_very_long_step_name_that_goes_past_the"}, "a_very_long_step_name_that_goes_past_t_2"},
	} {
		if got := job.NewStepID(tc.name, tc.taken); got != tc.want || !idRule.MatchString(got) {
			t.Errorf("NewStepID(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestStepRulesText(t *testing.T) {
	t.Parallel()
	jobOnFail := ""
	retry := func(attempts int, delay string, backoff float64, onExit []int) *job.Retry {
		return &job.Retry{Attempts: attempts, Delay: delay, Backoff: backoff, OnExit: onExit}
	}
	for _, tc := range []struct {
		name string
		step job.Step
		want string
	}{
		{"retry", job.Step{Run: "x", Retry: *retry(3, "30s", 2, nil)}, "Tries 3 times, 30 s apart, then twice as long · No time limit for the step · Stops the run if it fails, then wakes the agent"},
		{"timeout", job.Step{Run: "x", Timeout: "20m"}, "No retry · Time limit 20 min · Stops the run if it fails, then wakes the agent"},
		{"continue", job.Step{Run: "x", OnFail: job.OnFailContinue}, "No retry · No time limit for the step · Goes on if it fails"},
		{"if", job.Step{Run: "x", If: `steps.triage.severity == "high"`}, "No retry · No time limit for the step · Stops the run if it fails, then wakes the agent · Only when steps.triage.severity == \"high\""},
		{"failed", job.Step{Run: "x", If: "failed() && steps.a.status == 'ok'"}, "No retry · No time limit for the step · Stops the run if it fails, then wakes the agent · Only after a failure"},
		{"check", job.Step{Run: "pg_isready", Match: "event.exit === 0"}, "No retry · No time limit for the step · Goes on when the result is true. Else the run is Skipped."},
		{"defaults", job.Step{Run: "x"}, "No retry · No time limit for the step · Stops the run if it fails, then wakes the agent"},
		{"alert", job.Step{Run: "x"}, "No retry · No time limit for the step · Stops the run if it fails, then sends an alert"},
		{"exit codes", job.Step{Run: "x", Retry: *retry(4, "", 0, []int{1, 75}), Timeout: "1h30m"}, "Tries 4 times, only for exit 1, 75 · Time limit 1 h 30 min · Stops the run if it fails, then wakes the agent"},
	} {
		onFail := job.OnFail(jobOnFail)
		if tc.name == "alert" {
			onFail = job.OnFailAlert
		}
		if got := tc.step.RulesText(onFail); got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, got, tc.want)
		}
	}
	for _, step := range []job.Step{{Run: "x"}, {Run: "x", Retry: *retry(3, "30s", 2, []int{1})}, {Run: "x", Match: "event.exit === 0", Timeout: "20m", If: "always()"}} {
		if text := step.RulesText(job.OnFailAlert); strings.Contains(text, "stdin") || strings.Contains(text, "stdout") || strings.Contains(text, "stderr") || strings.Contains(text, "exit code") {
			t.Errorf("rules text has a developer word: %q", text)
		}
	}
}

func TestJobStepViewsUsedBy(t *testing.T) {
	t.Parallel()
	j, err := job.ParseBytes("agents/ops/nightly/JOB.md", []byte(stepsYAML))
	if err != nil {
		t.Fatal(err)
	}
	views := j.StepViews()
	if len(views) != 2 {
		t.Fatalf("views %+v", views)
	}
	dump, upload := views[0], views[1]
	if dump.Index != 1 || dump.Name != "Dump the database" || dump.Type != job.StepCommand || dump.Timeout != "20m" || dump.Retry != nil || dump.OnFail != job.OnFailStop {
		t.Errorf("dump = %+v", dump)
	}
	if !reflect.DeepEqual(dump.UsedBy, []job.StepUse{{Step: "upload", Fields: []string{"size"}}}) {
		t.Errorf("dump.UsedBy = %+v", dump.UsedBy)
	}
	if want := map[string]string{"size": "steps.dump.size", "lit": "steps.dump.size", "note": "ok"}; !reflect.DeepEqual(upload.Inputs, want) {
		t.Errorf("upload.Inputs = %v, want %v", upload.Inputs, want)
	}
	if upload.Retry == nil || upload.Retry.Attempts != 3 || len(upload.UsedBy) != 0 || upload.ChangedBy != nil {
		t.Errorf("upload = %+v", upload)
	}
	// Every key is on the wire, also when empty.
	raw, _ := json.Marshal(upload)
	for _, key := range []string{`"match":""`, `"allow_exit":[]`, `"job_agent":""`, `"harness":""`, `"retry":{`, `"used_by":[]`, `"changed_by":null`} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("wire lacks %s: %s", key, raw)
		}
	}
	raw, _ = json.Marshal(dump)
	for _, key := range []string{`"inputs":{}`, `"outputs":[`, `"retry":null`, `"used_by":[{"step":"upload","fields":["size"]}]`, `"rules":"No retry · Time limit 20 min · Stops the run if it fails, then wakes the agent"`} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("wire lacks %s: %s", key, raw)
		}
	}
}
