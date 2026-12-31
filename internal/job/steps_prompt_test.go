package job_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/job"
)

// TestRenderPrompt: each part of the prompt of a step takes its value as
// plain text. A name that no value gives stays. A secret is an error.
func TestRenderPrompt(t *testing.T) {
	t.Parallel()
	v := job.PromptValues{
		StepInputs: map[string]any{"severity": "high", "count": int64(3)},
		Values: job.CommandValues{
			Inputs: map[string]string{"region": "eu-west", "empty": ""},
			Steps:  map[string]map[string]any{"dump": {"size": int64(42), "note": "it's here"}},
			Run:    map[string]string{"id": "01RUN", "date": "2026-12-23", "job": "ops/backup"},
		},
		JobDir: "/ws/agents/ops/backup", WorkspaceDir: "/ws",
	}
	cases := map[string]string{
		"Triage {{severity}} now":                      "Triage high now",
		"Size {{ steps.dump.size }} bytes":             "Size 42 bytes",
		"Size {{steps.dump.size}}":                     "Size 42",
		"Note: {{ steps.dump.note }}":                  "Note: it's here",
		"Region {{ inputs.region }}":                   "Region eu-west",
		"On {{ run.date }} the job {{ run.job }} ran":  "On 2026-12-23 the job ops/backup ran",
		"Run {{ run.id }}":                             "Run 01RUN",
		"Files in {{ job_dir }} and {{workspace_dir}}": "Files in /ws/agents/ops/backup and /ws",
		"A job input by its name: {{ region }}":        "A job input by its name: eu-west",
		"Unknown {{ mystery }} stays":                  "Unknown {{ mystery }} stays",
		"A quote ' and a {{ severity }}":               "A quote ' and a high",
		"Open {{ severity":                             "Open {{ severity",
		"Count {{ count }} and {{ nope }}":             "Count 3 and {{ nope }}",
	}
	for text, want := range cases {
		if got, err := job.RenderPrompt(text, v); err != nil || got != want {
			t.Errorf("RenderPrompt(%q) = %q, %v; want %q", text, got, err, want)
		}
	}
	for text, want := range map[string]string{
		"{{ secrets.db-pass }}": "a prompt cannot read a secret",
		"{{ foo.bar }}":         "is not a value that a prompt can read",
	} {
		if _, err := job.RenderPrompt(text, v); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("RenderPrompt(%q) err = %v, want one with %q", text, err, want)
		}
	}
	if _, err := job.RenderPrompt("{{ steps.dump.nope }}", v); !errors.Is(err, job.ErrCommandRef) {
		t.Errorf("a value that no step gave: err = %v, want ErrCommandRef", err)
	}
	// A step in a loop reads its item. A field that is not there stops it.
	each := job.PromptValues{Values: job.CommandValues{Item: map[string]any{"org": "Acme", "n": int64(3), "none": nil}}}
	if got, err := job.RenderPrompt("{{ item.org }}: {{item.n}}, {{ item }}", each); err != nil || got != `Acme: 3, {"n":3,"none":null,"org":"Acme"}` {
		t.Errorf("an item: %q, %v", got, err)
	}
	for _, text := range []string{"{{ item.nope }}", "{{ item.none }}"} {
		if _, err := job.RenderPrompt(text, each); !errors.Is(err, job.ErrCommandRef) {
			t.Errorf("%s: err = %v, want ErrCommandRef", text, err)
		}
	}
	// With no inputs, a bare name stays.
	got, err := job.RenderPrompt("See {{ severity }}", job.PromptValues{JobDir: "/j", WorkspaceDir: "/w"})
	if err != nil || got != "See {{ severity }}" {
		t.Errorf("no inputs: %q, %v", got, err)
	}
}

// TestPromptRefsIssues: the prompt of a step is not a command. A quote is
// text, a secret and a scope that a prompt cannot read are errors, a name
// that no input gives is a warning, and the rules of a step reference stay.
func TestPromptRefsIssues(t *testing.T) {
	t.Parallel()
	refs, issues := job.PromptRefs("It's {{severity}}; {{ secrets.X }}; {{ steps.a.size }}; {{ foo.bar }}")
	if len(refs) != 4 || refs[0].Scope != "severity" || refs[0].Path != "" || refs[1].Scope != "secrets" || refs[2].Path != "a.size" {
		t.Fatalf("refs = %+v", refs)
	}
	if len(issues) != 2 || issues[0].Code != job.CodeStepRef || issues[1].Code != job.CodeStepRef {
		t.Fatalf("issues = %+v", issues)
	}
	if issues[0].Message != "a prompt cannot read a secret" || !strings.Contains(issues[1].Message, "not a value that a prompt can read") {
		t.Fatalf("issue texts = %q, %q", issues[0].Message, issues[1].Message)
	}
	if _, issues := job.PromptRefs("Open {{ severity"); len(issues) != 1 || issues[0].Code != job.CodeStepInvalid {
		t.Fatalf("a part that does not close: %+v", issues)
	}
	// StepRefs lists a value of an earlier step that the prompt reads.
	steps := parseStepsJob(t, "---\nsteps:\n  - {id: a, run: echo, outputs: {size: {type: integer}}}\n  - {id: b, prompt: \"Use {{ steps.a.size }}\"}\n---\n")
	want := []job.StepRef{{From: "b", Key: "prompt", Step: "a", Field: "size"}}
	if got := steps.StepRefs(); !reflect.DeepEqual(got, want) {
		t.Fatalf("refs = %+v, want %+v", got, want)
	}

	step := func(keys string) string { return "steps:\n  - id: a\n    " + keys }
	cases := []struct {
		name string
		fm   string
		want []string // path code/severity
	}{
		{"apostrophe", step("prompt: It's {{ x }} fine\n    inputs: {x: 3}\n"), nil},
		{"secret", step("prompt: Use {{ secrets.key }}\n"), []string{"steps.a.prompt step_ref/error"}},
		{"scope", step("prompt: Use {{ foo.bar }}\n"), []string{"steps.a.prompt step_ref/error"}},
		{"a name that no input gives", step("prompt: See {{ mystery }}\n"), []string{"steps.a.prompt step_ref/warning"}},
		{"a built-in", step("prompt: In {{ job_dir }} and {{ workspace_dir }}\n"), nil},
		{
			"a job input by its name", "inputs:\n  region: {type: string}\n" + step("prompt: In {{ region }}\n"), nil,
		},
		{
			"an input of the step", "inputs:\n  region: {type: string}\n" + step("prompt: In {{ zone }}\n    inputs: {zone: inputs.region}\n"), nil,
		},
		{
			"later step", "steps:\n  - {id: b, prompt: \"Use {{ steps.a.size }}\"}\n  - {id: a, run: echo, outputs: {size: {type: integer}}}\n",
			[]string{"steps.b.prompt step_ref/error"},
		},
		{
			"output that a step does not give", "steps:\n  - {id: a, run: echo, outputs: {size: {type: integer}}}\n  - {id: b, prompt: \"Use {{ steps.a.nope }}\"}\n",
			[]string{"steps.b.prompt step_output_unknown/error"},
		},
		{"reserved input", step("prompt: hi\n    inputs: {job_dir: /tmp}\n"), []string{"steps.a.inputs.job_dir step_invalid/error"}},
		{"scope as input", step("prompt: hi\n    inputs: {secrets: x}\n"), []string{"steps.a.inputs.secrets step_invalid/error"}},
		{"on_exit", step("prompt: hi\n    retry: {attempts: 2, on_exit: [1]}\n"), []string{"steps.a.retry.on_exit step_invalid/error"}},
		{"on_exit on a command", step("run: echo\n    retry: {attempts: 2, on_exit: [1]}\n"), nil},
		{"a prompt file", step("prompt_file: prompts/triage.md\n"), nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := stepIssues(t, tc.fm); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("issues =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
	// A prompt that names a job input by its name uses it.
	j := parseStepsJob(t, "---\ninputs:\n  region: {type: string}\n"+step("prompt: In {{ region }}\n")+"---\n")
	if is := j.Issues(false); is.Err() != nil || len(is.Messages(job.SeverityWarning)) != 0 {
		t.Fatalf("issues = %+v", is)
	}
}
