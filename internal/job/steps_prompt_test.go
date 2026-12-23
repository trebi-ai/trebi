package job_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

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

// TestStepChoice: the harness and model of a Prompt step win; with none, the
// agent kit wins, then the default.
func TestStepChoice(t *testing.T) {
	writeConfig(t, "defaults:\n  command: codex\ntools:\n  codex:\n    model: gpt-5\n    effort: low\n  claude:\n    model: sonnet\n")
	agent := &job.KitYAML{Harness: "claude", Model: "opus", Effort: "high"}
	j := job.Job{Runtime: job.RuntimeSteps, Kind: "job"}
	cases := []struct {
		name string
		st   job.Step
		kit  *job.KitYAML
		want job.HarnessChoice
	}{
		{"none", job.Step{}, agent, job.HarnessChoice{
			Harness: "claude", HarnessSource: job.ChoiceAgent, Model: "opus", ModelSource: job.ChoiceAgent, Effort: "high", EffortSource: job.ChoiceAgent}},
		{"step harness and model", job.Step{Harness: job.HarnessSpec{Name: "codex"}, Model: "o3"}, agent, job.HarnessChoice{
			Harness: "codex", HarnessSource: job.ChoiceJob, Model: "o3", ModelSource: job.ChoiceJob, Effort: "low", EffortSource: job.ChoiceDefault}},
		{"harness node", job.Step{Harness: job.HarnessSpec{Name: "codex", Model: "o3", Effort: "high"}}, agent, job.HarnessChoice{
			Harness: "codex", HarnessSource: job.ChoiceJob, Model: "o3", ModelSource: job.ChoiceJob, Effort: "high", EffortSource: job.ChoiceJob}},
		{"same harness as the agent", job.Step{Harness: job.HarnessSpec{Name: "claude"}}, agent, job.HarnessChoice{
			Harness: "claude", HarnessSource: job.ChoiceJob, Model: "opus", ModelSource: job.ChoiceAgent, Effort: "high", EffortSource: job.ChoiceAgent}},
		{"no kit", job.Step{}, nil, job.HarnessChoice{
			Harness: "codex", HarnessSource: job.ChoiceDefault, Model: "gpt-5", ModelSource: job.ChoiceDefault, Effort: "low", EffortSource: job.ChoiceDefault}},
	}
	for _, tc := range cases {
		tc.want.Backup, tc.want.BackupSource = true, job.ChoiceDefault
		if got := j.StepChoice(tc.kit, tc.st); got != tc.want {
			t.Errorf("%s: got %+v want %+v", tc.name, got, tc.want)
		}
	}
	// The job is a step job: its own choice stays empty.
	if got := j.Choice(nil); got != (job.HarnessChoice{}) {
		t.Fatalf("Choice = %+v", got)
	}
}

// TestStepInputValues: the input of a step as a map gives the same values
// as Stdin.
func TestStepInputValues(t *testing.T) {
	t.Parallel()
	steps := map[string]map[string]any{"a": {"count": int64(3), "title": "hi"}}
	integer := job.Inputs{{Name: "x", Type: job.InputInteger}}
	cases := []struct {
		name string
		yaml string
		v    job.StdinValues
		want map[string]any
	}{
		{"no inputs", "- {id: a, run: echo}\n", job.StdinValues{}, nil},
		{"an output and a literal", "- {id: b, inputs: {n: steps.a.count, t: steps.a.title, s: ok, on: true}}\n",
			job.StdinValues{Steps: steps}, map[string]any{"n": int64(3), "t": "hi", "s": "ok", "on": true}},
		{"a declared input", "- {id: b, inputs: {n: inputs.x}}\n", job.StdinValues{Inputs: map[string]string{"x": "5"}, Declared: integer}, map[string]any{"n": int64(5)}},
		{"a literal with parts", "- {id: b, inputs: {s: 'n = {{ steps.a.count }}'}}\n", job.StdinValues{Steps: steps}, map[string]any{"s": "n = 3"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var list job.Steps
			if err := yaml.Unmarshal([]byte(tc.yaml), &list); err != nil {
				t.Fatal(err)
			}
			got, err := list[0].InputValues(tc.v)
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("InputValues = %#v, %v; want %#v", got, err, tc.want)
			}
			want, err := list[0].Stdin(tc.v)
			if err != nil {
				t.Fatal(err)
			}
			if (want == nil) != (got == nil) {
				t.Fatalf("Stdin gives %s and InputValues gives %#v", want, got)
			}
			if got == nil {
				return
			}
			b, err := json.Marshal(got)
			if err != nil || string(b) != string(want) {
				t.Fatalf("Stdin gives %s and InputValues gives %s (%v)", want, b, err)
			}
		})
	}
	var list job.Steps
	if err := yaml.Unmarshal([]byte("- {id: b, inputs: {n: steps.a.nope}}\n"), &list); err != nil {
		t.Fatal(err)
	}
	if _, err := list[0].InputValues(job.StdinValues{Steps: steps}); !errors.Is(err, job.ErrStepValueMissing) {
		t.Fatalf("a value that no step gave: err = %v, want ErrStepValueMissing", err)
	}
}
