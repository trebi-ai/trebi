package job_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/job"
	"gopkg.in/yaml.v3"
)

const stepsYAML = `---
steps:
  - id: dump
    name: Dump the database
    run: pg_dump -Fc "$DATABASE_URL" -f out/trebi.dump
    timeout: 20m
    outputs:
      size: {type: integer, label: Size in bytes}
  - id: upload
    run: rclone copy out/trebi.dump r2:backups/{{ run.date }}/
    retry: {attempts: 3, delay: 30s, backoff: 2, on_exit: [1]}
    inputs:
      size: steps.dump.size
      lit: {value: steps.dump.size}
      note: ok
on_fail: agent
---
Notes for the job.
`

func TestParseSteps(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		yaml     string
		want     job.Step
		wantType job.StepType
	}{
		{"command", "- run: echo hi\n", job.Step{Run: "echo hi"}, job.StepCommand},
		{"check", "- run: pg_isready\n  match: exit === 0\n", job.Step{Run: "pg_isready", Match: "exit === 0"}, job.StepCheck},
		{"prompt", "- prompt: Summarize the inbox.\n", job.Step{Prompt: "Summarize the inbox."}, job.StepPrompt},
		{"prompt_file", "- prompt_file: prompts/summary.md\n", job.Step{PromptFile: "prompts/summary.md"}, job.StepPrompt},
		{"job", "- job: digest\n", job.Step{Job: "digest"}, job.StepJob},
		{"retry number", "- run: echo hi\n  retry: 3\n", job.Step{Run: "echo hi", Retry: job.Retry{Attempts: 3}}, job.StepCommand},
		{
			"retry map", "- run: echo hi\n  retry: {attempts: 3, delay: 30s, backoff: 2, on_exit: [1]}\n",
			job.Step{Run: "echo hi", Retry: job.Retry{Attempts: 3, Delay: "30s", Backoff: 2, OnExit: []int{1}}}, job.StepCommand,
		},
		{
			"inputs", "- run: echo hi\n  harness: codex\n  env: {A: \"1\"}\n  allow_exit: [1, 2]\n  inputs:\n    size: steps.dump.size\n    count: 3\n    lit: {value: steps.a.b}\n    on: true\n    empty:\n",
			job.Step{
				Run: "echo hi", Harness: job.HarnessSpec{Name: "codex"}, Env: map[string]string{"A": "1"}, AllowExit: []int{1, 2},
				Inputs: job.StepInputs{
					{Name: "size", Ref: "steps.dump.size"}, {Name: "count", Value: 3}, {Name: "lit", Value: "steps.a.b"},
					{Name: "on", Value: true}, {Name: "empty"},
				},
			}, job.StepCommand,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var steps job.Steps
			if err := yaml.Unmarshal([]byte(tc.yaml), &steps); err != nil {
				t.Fatal(err)
			}
			if len(steps) != 1 || !reflect.DeepEqual(steps[0], tc.want) {
				t.Fatalf("step = %+v\nwant %+v", steps, tc.want)
			}
			if got := steps[0].Type(); got != tc.wantType {
				t.Fatalf("type = %q, want %q", got, tc.wantType)
			}
		})
	}
}

func TestStepsIssues(t *testing.T) {
	t.Parallel()
	step := func(keys string) string { return "steps:\n  - id: a\n" + keys }
	cases := []struct {
		name string
		fm   string
		want []string // path code/severity
	}{
		{"id missing", "steps:\n  - run: echo hi\n", []string{"steps[0].id step_invalid/error"}},
		{"id shape", "steps:\n  - id: Dump\n    run: echo\n", []string{"steps.Dump.id step_invalid/error"}},
		{"id when", "steps:\n  - id: when\n    run: echo\n", []string{"steps.when.id step_invalid/error"}},
		{"id twice", "steps:\n  - {id: a, run: echo}\n  - {id: a, run: echo}\n", []string{"steps.a.id step_invalid/error"}},
		{"no type", step("    name: Nothing\n"), []string{"steps.a step_invalid/error"}},
		{"two types", step("    run: echo\n    prompt: Hi\n"), []string{"steps.a step_invalid/error"}},
		{"match without run", step("    prompt: Hi\n    match: \"true\"\n    extract: \"({a: 1})\"\n"),
			[]string{"steps.a.match step_invalid/error", "steps.a.extract step_invalid/error"}},
		{"outputs on a check", step("    run: echo\n    match: \"true\"\n    outputs: {size: {type: integer}}\n"), []string{"steps.a.outputs step_invalid/error"}},
		{"extract without outputs", step("    run: echo\n    extract: \"({a: 1})\"\n"), []string{"steps.a.extract step_invalid/error"}},
		{"timeout", step("    run: echo\n    timeout: soon\n"), []string{"steps.a.timeout step_invalid/error"}},
		{"timeout zero", step("    run: echo\n    timeout: 0s\n"), []string{"steps.a.timeout step_invalid/error"}},
		{"retry delay", step("    run: echo\n    retry: {delay: 5}\n"), []string{"steps.a.retry.delay step_invalid/error"}},
		{"retry attempts", step("    run: echo\n    retry: {attempts: 11}\n"), []string{"steps.a.retry.attempts step_invalid/error"}},
		{"retry backoff", step("    run: echo\n    retry: {backoff: 0.5}\n"), []string{"steps.a.retry.backoff step_invalid/error"}},
		{"on_fail alert", step("    run: echo\n    on_fail: alert\n"), []string{"steps.a.on_fail step_invalid/error"}},
		{"on_fail word", step("    run: echo\n    on_fail: maybe\n"), []string{"steps.a.on_fail step_invalid/error"}},
		{"if does not parse", step("    run: echo\n    if: \"(x >\"\n"), []string{"steps.a.if step_invalid/error"}},
		{"match does not parse", step("    run: echo\n    match: \"((\"\n"), []string{"steps.a.match step_invalid/error"}},
		{"extract does not parse", step("    run: echo\n    extract: \"{a\"\n    outputs: {a: {type: integer}}\n"), []string{"steps.a.extract step_invalid/error"}},
		{"single quotes", "inputs:\n  x: {type: string}\n" + step("    run: \"'echo {{ inputs.x }}'\"\n"), []string{"steps.a.run step_quote/error"}},
		{"unknown scope", step("    run: echo {{ foo.x }}\n"), []string{"steps.a.run step_ref/error"}},
		{"later step", "steps:\n  - {id: b, run: \"echo {{ steps.a.size }}\"}\n  - {id: a, run: echo}\n", []string{"steps.b.run step_ref/error"}},
		{"same step", "steps:\n  - id: self\n    run: echo {{ steps.self.x }}\n    outputs: {x: {type: integer}}\n", []string{"steps.self.run step_ref/error"}},
		{"unknown step", step("    run: echo {{ steps.nope.x }}\n"), []string{"steps.a.run step_ref/error"}},
		{
			"undeclared output", "steps:\n  - {id: dump, run: echo, outputs: {size: {type: integer}}}\n  - {id: upload, run: echo, inputs: {size: steps.dump.size2}}\n",
			[]string{"steps.upload.inputs.size step_output_unknown/error"},
		},
		{
			"undeclared input", "inputs:\n  region: {type: string}\n" + step("    run: echo {{ inputs.zone }} {{ inputs.region }}\n"),
			[]string{"steps.a.run step_ref/warning"},
		},
		{
			"step can fail and go on", "steps:\n  - {id: dump, run: echo, on_fail: continue, outputs: {size: {type: integer}}}\n  - {id: upload, run: echo, inputs: {size: steps.dump.size}}\n",
			[]string{"steps.upload.inputs.size step_ref_maybe_empty/warning"},
		},
		{
			"step can be skipped", "steps:\n  - {id: dump, run: echo, if: \"true\", outputs: {size: {type: integer}}}\n  - {id: upload, run: echo, if: steps.dump.size > 3}\n",
			[]string{"steps.upload.if step_ref_maybe_empty/warning"},
		},
		{"status in if", "steps:\n  - {id: dump, run: echo, on_fail: continue}\n  - {id: upload, run: echo, if: 'steps.dump.status == \"ok\"'}\n", nil},
		{"exit in if", "steps:\n  - {id: dump, run: echo}\n  - {id: upload, run: echo, if: steps.dump.exit == 0}\n", nil},
		{"unknown key", step("    run: echo\n    colour: red\n"), []string{"steps.a.colour step_invalid/error"}},
		{"bad value", step("    run: [a, b]\n"), []string{"steps.a.run step_invalid/error", "steps.a step_invalid/error"}},
		{"inputs not a map", step("    run: echo\n    inputs: [a]\n"), []string{"steps.a.inputs step_invalid/error"}},
		{
			"inputs bad entry", step("    run: echo\n    inputs:\n      a: [1]\n      b: {ref: steps.a.b}\n"),
			[]string{"steps.a.inputs.a step_invalid/error", "steps.a.inputs.b step_invalid/error"},
		},
		{"output bad type", step("    run: echo\n    outputs: {size: {type: text}}\n"), []string{"steps.a.outputs.size.type input_type/error"}},
		{"not a map", "steps:\n  - echo hi\n", []string{"steps[0] step_invalid/error", "steps[0].id step_invalid/error", "steps[0] step_invalid/error"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := stepIssues(t, tc.fm); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("issues =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
	for _, bad := range []string{"steps: {}\n", "steps: echo\n"} {
		if _, err := job.ParseBytes("agents/ops/backup/JOB.md", []byte("---\n"+bad+"---\n")); err == nil || !strings.Contains(err.Error(), "steps: want a list of steps") {
			t.Fatalf("%q: err = %v, want a parse error", bad, err)
		}
	}
}

func TestStepRefs(t *testing.T) {
	t.Parallel()
	j := parseStepsJob(t, `---
inputs:
  region: {type: string}
steps:
  - id: dump
    run: pg_dump -f {{ run.date }}.dump
    outputs: {size: {type: integer}}
  - id: upload
    run: rclone copy {{ steps.dump.size }} {{ inputs.region }} {{ secrets.key }}
    if: steps.dump.size > 3
    inputs: {size: steps.dump.size, region: inputs.region}
  - id: notify
    run: echo {{ steps.upload.size }}
---
Notes.
`)
	want := []job.StepRef{
		{From: "upload", Key: "run", Step: "dump", Field: "size"},
		{From: "upload", Key: "if", Step: "dump", Field: "size"},
		{From: "upload", Key: "inputs.size", Step: "dump", Field: "size"},
		{From: "notify", Key: "run", Step: "upload", Field: "size"},
	}
	if got := j.StepRefs(); !reflect.DeepEqual(got, want) {
		t.Fatalf("refs = %+v\nwant %+v", got, want)
	}
	// Only the last reference is a fault: upload gives no output size.
	if is := j.Issues(false); len(is) != 1 || is[0].Path != "steps.notify.run" || is[0].Code != job.CodeStepOutputUnknown {
		t.Fatalf("issues = %+v", is)
	}
	if s, i, ok := j.Steps.Get("upload"); !ok || i != 1 || s.Run == "" {
		t.Fatalf("get upload = %+v, %d, %v", s, i, ok)
	}
	if _, _, ok := j.Steps.Get("nope"); ok {
		t.Fatal("an unknown step was found")
	}
}

func TestRetryWait(t *testing.T) {
	t.Parallel()
	r := job.Retry{Attempts: 3, Delay: "30s", Backoff: 2}
	if r.Wait(1) != 30*time.Second || r.Wait(2) != 60*time.Second || r.Tries() != 3 {
		t.Fatalf("retry: %s, %s, %d tries", r.Wait(1), r.Wait(2), r.Tries())
	}
	d := job.Retry{}
	if d.Wait(1) != 10*time.Second || d.Wait(2) != 10*time.Second || d.Tries() != 1 {
		t.Fatalf("default: %s, %s, %d tries", d.Wait(1), d.Wait(2), d.Tries())
	}
}

func TestRetryRetries(t *testing.T) {
	t.Parallel()
	onExit := job.Retry{Attempts: 3, OnExit: []int{1}}
	free := job.Retry{Attempts: 3}
	cases := []struct {
		name     string
		r        job.Retry
		exit     int
		timedOut bool
		want     bool
	}{
		{"on_exit lists the exit", onExit, 1, false, true},
		{"on_exit lists another exit", onExit, 2, false, false},
		{"on_exit and a timeout", onExit, 1, true, false},
		{"no on_exit", free, 2, false, true},
		{"no on_exit and a timeout", free, 0, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.r.Retries(tc.exit, tc.timedOut); got != tc.want {
				t.Fatalf("Retries(%d, %v) = %v, want %v", tc.exit, tc.timedOut, got, tc.want)
			}
		})
	}
}

func TestStepTimeoutDefault(t *testing.T) {
	t.Parallel()
	if got := (job.Step{Run: "echo"}).TimeoutD(); got != 0 {
		t.Fatalf("no timeout: %s, want 0", got)
	}
	if got := (job.Step{Timeout: "20m"}).TimeoutD(); got != 20*time.Minute {
		t.Fatalf("timeout 20m: %s", got)
	}
}

func TestOutputsValidate(t *testing.T) {
	t.Parallel()
	one, five := 1.0, 5.0
	cases := []struct {
		name      string
		outputs   job.Outputs
		raw       map[string]any
		want      map[string]any
		problems  []string // field code/message
		unchanged bool
	}{
		{"missing required", job.Outputs{{Name: "size", Type: job.InputInteger, Required: true}}, map[string]any{}, map[string]any{}, []string{"size missing/is required and has no value"}, false},
		{"wrong type", job.Outputs{{Name: "size", Type: job.InputInteger}}, map[string]any{"size": "big"}, map[string]any{}, []string{"size type/must be a number"}, false},
		{"enum miss", job.Outputs{{Name: "tone", Type: job.InputString, Enum: []string{"friendly", "formal"}}}, map[string]any{"tone": "short"}, map[string]any{}, []string{"tone enum/must be one of friendly, formal"}, false},
		{"min", job.Outputs{{Name: "n", Type: job.InputNumber, Min: &one}}, map[string]any{"n": 0.0}, map[string]any{}, []string{"n min/must be at least 1"}, false},
		{"max", job.Outputs{{Name: "n", Type: job.InputNumber, Max: &five}}, map[string]any{"n": 6.0}, map[string]any{}, []string{"n max/must be at most 5"}, false},
		{"newline in a line field", job.Outputs{{Name: "note", Type: job.InputString}}, map[string]any{"note": "a\nb"}, map[string]any{}, []string{"note format/has more than one line; the field takes one line"}, false},
		{"newline allowed", job.Outputs{{Name: "note", Type: job.InputString, Format: job.FormatMultiline}}, map[string]any{"note": "a\nb"}, map[string]any{"note": "a\nb"}, nil, false},
		{"extra key dropped", job.Outputs{{Name: "size", Type: job.InputInteger}}, map[string]any{"size": 3, "extra": 1}, map[string]any{"size": int64(3)}, nil, false},
		{"text for an integer", job.Outputs{{Name: "size", Type: job.InputInteger}}, map[string]any{"size": "3"}, map[string]any{"size": int64(3)}, nil, false},
		{"empty optional", job.Outputs{{Name: "size", Type: job.InputInteger}, {Name: "note", Type: job.InputString}}, map[string]any{"size": " ", "note": ""}, map[string]any{}, nil, false},
		{"empty contract", nil, map[string]any{"a": 1.0}, nil, nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			values, problems := tc.outputs.Validate(tc.raw)
			var got []string
			for _, p := range problems {
				got = append(got, p.Field+" "+p.Code+"/"+p.Message)
			}
			if !reflect.DeepEqual(got, tc.problems) {
				t.Fatalf("problems = %v\nwant %v", got, tc.problems)
			}
			if tc.unchanged {
				// An empty contract gives the same map, not a copy.
				values["b"] = 2.0
				if _, same := tc.raw["b"]; !same {
					t.Fatalf("values = %v is a copy", values)
				}
				return
			}
			if !reflect.DeepEqual(values, tc.want) {
				t.Fatalf("values = %#v\nwant %#v", values, tc.want)
			}
		})
	}
	one1 := 1.0
	all := job.Outputs{{Name: "size", Type: job.InputNumber, Min: &one1, Required: true}}
	if values, problems := all.Validate(nil); len(values) != 0 || len(problems) != 1 || problems[0].Code != "missing" {
		t.Fatalf("nil raw: %v, %v", values, problems)
	}
	two := job.FieldProblems{{Field: "a", Message: "must be a number"}, {Field: "b", Message: "is required and has no value"}}
	if got, want := two.Error(), "outputs.a: must be a number\noutputs.b: is required and has no value"; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
}

// TestStepStdin: the input of a step is one object with a value for each
// entry of its inputs block, and it is nil when the step has no inputs.
func TestStepStdin(t *testing.T) {
	t.Parallel()
	steps := map[string]map[string]any{"a": {"count": int64(3), "title": "hi"}}
	integer := job.Inputs{{Name: "x", Type: job.InputInteger}}
	cases := []struct {
		name string
		yaml string
		v    job.StdinValues
		want string // the input as JSON; empty is no input
		err  error  // the error that err holds; a nil err wants no error unless bad is set
		bad  bool   // some error
		note string // the text that the error names
	}{
		{"no inputs", "- {id: a, run: echo}\n", job.StdinValues{}, "", nil, false, ""},
		{"an integer output stays a number", "- {id: b, inputs: {n: steps.a.count}}\n", job.StdinValues{Steps: steps}, `{"n":3}`, nil, false, ""},
		{"a string output", "- {id: b, inputs: {t: steps.a.title}}\n", job.StdinValues{Steps: steps}, `{"t":"hi"}`, nil, false, ""},
		{"a declared integer input", "- {id: b, inputs: {n: inputs.x}}\n", job.StdinValues{Inputs: map[string]string{"x": "5"}, Declared: integer}, `{"n":5}`, nil, false, ""},
		{"an input that the job does not declare", "- {id: b, inputs: {n: inputs.x}}\n", job.StdinValues{Inputs: map[string]string{"x": "5"}}, `{"n":"5"}`, nil, false, ""},
		{"a value of the run", "- {id: b, inputs: {r: run.id}}\n", job.StdinValues{Run: map[string]string{"id": "r1"}}, `{"r":"r1"}`, nil, false, ""},
		{"a literal keeps the type of the file", "- {id: b, inputs: {on: true, n: 3, f: 1.5, s: ok}}\n", job.StdinValues{}, `{"f":1.5,"n":3,"on":true,"s":"ok"}`, nil, false, ""},
		{"a literal that reads as a reference", "- {id: b, inputs: {lit: {value: steps.a.count}}}\n", job.StdinValues{Steps: steps}, `{"lit":"steps.a.count"}`, nil, false, ""},
		{"a literal with parts", "- {id: b, inputs: {s: 'n = {{ steps.a.count }} and {{ inputs.x }}', r: '{{ run.id }}'}}\n", job.StdinValues{Steps: steps, Inputs: map[string]string{"x": "y"}, Run: map[string]string{"id": "r1"}}, `{"r":"r1","s":"n = 3 and y"}`, nil, false, ""},
		{"a value that no step gave", "- {id: b, inputs: {n: steps.a.nope}}\n", job.StdinValues{Steps: steps}, "", job.ErrStepValueMissing, true, "steps.a.nope"},
		{"a step that has no values", "- {id: b, inputs: {n: steps.a.count}}\n", job.StdinValues{}, "", job.ErrStepValueMissing, true, "steps.a.count"},
		{"a secret in a literal", "- {id: b, inputs: {s: '{{ secrets.tok }}'}}\n", job.StdinValues{}, "", nil, true, ""},
		{"an input that is not a number", "- {id: b, inputs: {n: inputs.x}}\n", job.StdinValues{Inputs: map[string]string{"x": "abc"}, Declared: integer}, "", nil, true, ""},
		{"an input over 1 MiB", "- {id: b, inputs: {s: inputs.x}}\n", job.StdinValues{Inputs: map[string]string{"x": strings.Repeat("a", job.MaxStepInput)}}, "", nil, true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var list job.Steps
			if err := yaml.Unmarshal([]byte(tc.yaml), &list); err != nil {
				t.Fatal(err)
			}
			got, err := list[0].Stdin(tc.v)
			switch {
			case tc.bad:
				if err == nil || (tc.err != nil && !errors.Is(err, tc.err)) || (tc.note != "" && !strings.Contains(err.Error(), tc.note)) {
					t.Fatalf("err = %v, want one that holds %v and names %q", err, tc.err, tc.note)
				}
			case err != nil:
				t.Fatal(err)
			case tc.want == "" && got != nil, tc.want != "" && string(got) != tc.want:
				t.Fatalf("input = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestStepOutputMode: a step gives no outputs, one object, or text that its
// extract reads.
func TestStepOutputMode(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		yaml string
		want job.OutputMode
	}{
		{"no outputs", "- {id: a, run: echo}\n", job.OutputNone},
		{"outputs", "- {id: a, run: echo, outputs: {size: {type: integer}}}\n", job.OutputJSON},
		{"outputs and extract", "- {id: a, run: echo, extract: '({size: Number(stdout)})', outputs: {size: {type: integer}}}\n", job.OutputText},
		{"a check step", "- {id: a, run: echo, match: 'true'}\n", job.OutputNone},
		{"a prompt step", "- {id: a, prompt: hi}\n", job.OutputNone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var list job.Steps
			if err := yaml.Unmarshal([]byte(tc.yaml), &list); err != nil {
				t.Fatal(err)
			}
			if got := list[0].OutputMode(); got != tc.want {
				t.Fatalf("OutputMode() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestStepsRoundTrip(t *testing.T) {
	t.Parallel()
	first := parseStepsJob(t, stepsYAML).Steps
	if len(first) != 2 || first[1].Inputs[1].Value != "steps.dump.size" {
		t.Fatalf("steps = %+v", first)
	}
	text, err := yaml.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	var second job.Steps
	if err := yaml.Unmarshal(text, &second); err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("yaml round trip:\n%s\ngot %+v\nwant %+v", text, second, first)
	}
	if got := string(text); !strings.Contains(got, "  retry:\n") || !strings.Contains(got, "lit: {value: steps.dump.size}") || strings.Contains(got, "on_fail") {
		t.Fatalf("yaml text =\n%s", got)
	}
	// A retry with only attempts is one number.
	num, _ := yaml.Marshal(job.Steps{{ID: "a", Run: "echo", Retry: job.Retry{Attempts: 3}}})
	if string(num) != "- id: a\n  run: echo\n  retry: 3\n" {
		t.Fatalf("retry text = %q", num)
	}
	raw, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	var third job.Steps
	if err := json.Unmarshal(raw, &third); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	if again, _ := json.Marshal(third); string(again) != string(raw) || !reflect.DeepEqual(first, third) {
		t.Fatalf("json round trip:\n%s\ngot %+v", raw, third)
	}
}

func TestStepsIssueWords(t *testing.T) {
	t.Parallel()
	fm := `steps:
  - id: Dump
    colour: red
    run: [a, b]
    match: "(("
    extract: "{a"
    if: "(x >"
    timeout: soon
    retry: {attempts: 11, delay: 5, backoff: 0.5}
    on_fail: alert
    inputs: [a]
    outputs: {size: {type: text}}
  - id: dump
    run: 'echo {{ foo.x }}'
    outputs: {size: {type: integer}}
  - id: when
    prompt: hi
  - id: dump
    job: digest
    on_fail: continue
  - id: self
    run: echo {{ steps.self.size }} {{ steps.nope.x }} {{ inputs.zone }}
  - id: soft
    run: echo
    on_fail: continue
    outputs: {x: {type: integer}}
  - id: late
    run: echo {{ steps.dump.size2 }}
    if: steps.dump.size >
    inputs: {x: steps.soft.x}
on_fail: maybe
`
	j := parseStepsJob(t, "---\n"+fm+"---\n")
	issues := j.Issues(false)
	if len(issues) < 25 {
		t.Fatalf("only %d issues; the test must reach each check: %+v", len(issues), issues)
	}
	for _, is := range issues {
		msg := strings.ToLower(is.Message)
		for _, word := range []string{"stdin", "stdout", "exit code", "env var", "json"} {
			if strings.Contains(msg, word) {
				t.Errorf("%s: the message says %q: %s", is.Path, word, is.Message)
			}
		}
	}
}

// stepIssues parses a step job and lists its issues as "path code/severity".
func stepIssues(t *testing.T, fm string) []string {
	t.Helper()
	var out []string
	for _, is := range parseStepsJob(t, "---\n"+fm+"---\n").Issues(false) {
		out = append(out, is.Path+" "+is.Code+"/"+is.Severity)
	}
	return out
}

// parseStepsJob parses a step job file in an agent folder.
func parseStepsJob(t *testing.T, md string) *job.Job {
	t.Helper()
	j, err := job.ParseBytes("agents/ops/backup/JOB.md", []byte(md))
	if err != nil {
		t.Fatalf("parse:\n%s\n%v", md, err)
	}
	return j
}
