package job_test

import (
	"bytes"
	"errors"
	"reflect"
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

const loopSteps = `---
title: Error spike
steps:
  - {id: new, run: echo}
  # one step for each item
  - id: each
    for_each: steps.new.items # the list
    steps:
      # find it
      - {id: cause, prompt: Hi}
      - {id: tell, run: echo}
  - {id: end, run: echo}
# what happens after a failure
on_fail: alert
---
Notes.
`

// TestStepsDocNested: an edit finds a step in a loop by its id, and a place
// can be in a loop. The rest of the file does not change.
func TestStepsDocNested(t *testing.T) {
	t.Parallel()
	before, _, after := cutAround(t, loopSteps)
	c := map[string]any{"id": "c", "run": "echo c"}
	loop := map[string]any{"id": "l2", "for_each": "steps.new.items", "steps": []any{map[string]any{"run": "echo", "name": "Tell"}}}
	for _, tc := range []struct {
		name  string
		edit  job.StepEdit
		ids   string // the ids in file order
		loop  string // the ids in the loop each
		index int
		steps string // the changed steps of the same change as a file
		err   error
	}{
		{"add in the loop", job.StepEdit{Op: job.StepOpAdd, Definition: c, Pos: job.StepPos{In: "each"}}, "new each cause tell c end", "cause tell c", 3, "c", nil},
		{"add first in the loop", job.StepEdit{Op: job.StepOpAdd, Definition: c, Pos: job.StepPos{In: "each", To: "first"}}, "new each c cause tell end", "c cause tell", 1, "c", nil},
		{"add after a step in the loop", job.StepEdit{Op: job.StepOpAdd, Definition: c, Pos: job.StepPos{After: "cause"}}, "new each cause c tell end", "cause c tell", 2, "c", nil},
		{"add at the top", job.StepEdit{Op: job.StepOpAdd, Definition: c}, "new each cause tell end c", "cause tell", 4, "c", nil},
		{"add a loop with steps", job.StepEdit{Op: job.StepOpAdd, Definition: loop, Pos: job.StepPos{Before: "each"}}, "new l2 tell_2 each cause tell end", "cause tell", 2, "l2 tell_2", nil},
		{"add an id that is in the loop", job.StepEdit{Op: job.StepOpAdd, Definition: map[string]any{"id": "tell", "run": "echo"}}, "", "", 0, "", job.ErrStepExists},
		{"add a loop in the loop", job.StepEdit{Op: job.StepOpAdd, Definition: loop, Pos: job.StepPos{In: "each"}}, "", "", 0, "", job.ErrStepEdit},
		{"in a step that is no loop", job.StepEdit{Op: job.StepOpAdd, Definition: c, Pos: job.StepPos{In: "new"}}, "", "", 0, "", job.ErrStepEdit},
		{"in and after", job.StepEdit{Op: job.StepOpAdd, Definition: c, Pos: job.StepPos{In: "each", After: "tell"}}, "", "", 0, "", job.ErrStepEdit},
		{"in an unknown step", job.StepEdit{Op: job.StepOpAdd, Definition: c, Pos: job.StepPos{In: "nope"}}, "", "", 0, "", job.ErrUnknownStep},
		{"set", job.StepEdit{Op: job.StepOpSet, Step: "tell", Set: map[string]any{"run": "echo two"}}, "new each cause tell end", "cause tell", 0, "tell", nil},
		{"set a key of the loop", job.StepEdit{Op: job.StepOpSet, Step: "each", Set: map[string]any{"max": 20}}, "new each cause tell end", "cause tell", 0, "each", nil},
		{"remove", job.StepEdit{Op: job.StepOpRemove, Step: "cause"}, "new each tell end", "tell", 1, "cause", nil},
		{"move in the loop", job.StepEdit{Op: job.StepOpMove, Step: "tell", Pos: job.StepPos{Before: "cause"}}, "new each tell cause end", "tell cause", 1, "", nil},
		{"move into the loop", job.StepEdit{Op: job.StepOpMove, Step: "end", Pos: job.StepPos{In: "each"}}, "new each cause tell end", "cause tell end", 3, "end", nil},
		{"move out of the loop", job.StepEdit{Op: job.StepOpMove, Step: "cause", Pos: job.StepPos{After: "each"}}, "new each tell cause end", "tell", 3, "cause", nil},
		{"move the loop into itself", job.StepEdit{Op: job.StepOpMove, Step: "each", Pos: job.StepPos{After: "tell"}}, "", "", 0, "", job.ErrStepEdit},
	} {
		out, res, err := tc.edit.Apply([]byte(loopSteps))
		if !errors.Is(err, tc.err) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.err)
		}
		if err != nil || tc.err != nil {
			continue
		}
		d, err := job.ParseStepsDoc(out)
		if err != nil {
			t.Fatalf("%s: %v\n%s", tc.name, err, out)
		}
		each, _, _ := parseStepsJob(t, string(out)).Steps.Get("each")
		var in []string
		for _, s := range each.Steps {
			in = append(in, s.ID)
		}
		if got := strings.Join(d.IDs(), " "); got != tc.ids || strings.Join(in, " ") != tc.loop || res.Index != tc.index {
			t.Errorf("%s: ids %q, in the loop %q, index %d; want %q, %q, %d", tc.name, got, in, res.Index, tc.ids, tc.loop, tc.index)
		}
		if b, _, a := cutAround(t, string(out)); b != before || a != after {
			t.Errorf("%s: bytes outside the block changed:\n%s", tc.name, out)
		}
		for _, note := range []string{"# one step for each item", "# the list"} {
			if !strings.Contains(string(out), note) {
				t.Errorf("%s: lost %q:\n%s", tc.name, note, out)
			}
		}
		_, res, err = (job.StepEdit{Op: job.StepOpFile, Content: out}).Apply([]byte(loopSteps))
		if got := strings.Join(res.Steps, " "); err != nil || got != tc.steps {
			t.Errorf("%s: the file changed the steps %q, %v; want %q", tc.name, got, err, tc.steps)
		}
	}
}

func TestStepsDocAddID(t *testing.T) {
	t.Parallel()
	base := "---\nsteps:\n  - {id: dump, name: Dump the database, run: pg_dump}\n---\n"
	def := map[string]any{"name": "Dump again", "run": "pg_dump"}
	_, res, err := (job.StepEdit{Op: job.StepOpAdd, Definition: def}).Apply([]byte(base))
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
	after, _, err := (job.StepEdit{Op: job.StepOpAdd, Definition: def}).Apply([]byte(base))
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
	// The repair of a step is a key as each other one.
	base = "---\nsteps:\n  - {id: dump, run: pg_dump}\n---\n"
	if after, _, err = (job.StepEdit{Op: job.StepOpSet, Step: "dump", Set: map[string]any{"repairs": "get"}}).Apply([]byte(base)); err != nil || !strings.Contains(string(after), "{id: dump, run: pg_dump, repairs: get}") {
		t.Fatalf("set repairs: %v\n%s", err, after)
	}
	if after, _, err = (job.StepEdit{Op: job.StepOpSet, Step: "dump", Set: map[string]any{"repairs": nil}}).Apply(after); err != nil || string(after) != base {
		t.Fatalf("remove repairs: %v\n%s", err, after)
	}
	// The same value is no change.
	base = "---\nsteps:\n  - {id: dump, run: pg_dump, timeout: 20m}\n---\n"
	if _, res, err = (job.StepEdit{Op: job.StepOpSet, Step: "dump", Set: map[string]any{"timeout": "20m"}}).Apply([]byte(base)); err != nil || len(res.Changed) != 0 || len(res.Steps) != 0 {
		t.Fatalf("same value: %v %+v", err, res)
	}
	// The key id, an unknown key, and a value of the wrong kind are refused.
	for key, v := range map[string]any{"id": "other", "colour": "red", "timeout": []any{float64(5)}, "allow_exit": "1,75", "nope.x": "y", "inputs.n": map[string]any{"a": []any{1}}} {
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

func TestStepsDocSetAction(t *testing.T) {
	t.Parallel()
	base := "---\nsteps:\n  - id: ticket # the ticket\n    connection: github\n    action: close_issue # was close\n    inputs:\n      labels: bug # the labels\n---\n"
	out, res := edit(t, base, job.StepEdit{Op: job.StepOpSet, Step: "ticket", Set: map[string]any{"action": "create_issue", "inputs.labels": []any{"bug", "steps.a.b"}, "inputs.meta": map[string]any{"team": "ops"}}})
	if !slices.Equal(res.Changed, []string{"action", "inputs.labels", "inputs.meta"}) {
		t.Fatalf("changed %v", res.Changed)
	}
	for _, want := range []string{"id: ticket # the ticket\n", "action: create_issue # was close\n", "# the labels\n", "- steps.a.b\n", "team: ops\n"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	view := parseStepsJob(t, string(out)).StepViews()[0]
	if view.Type != job.StepAction || view.Connection != "github" || view.Action != "create_issue" || view.Inputs["labels"] != "bug, steps.a.b" ||
		!reflect.DeepEqual(view.InputValues, map[string]any{"labels": []any{"bug", "steps.a.b"}, "meta": map[string]any{"team": "ops"}}) {
		t.Fatalf("view: %+v", view)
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
