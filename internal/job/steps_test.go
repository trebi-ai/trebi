package job_test

import (
	"encoding/json"
	"reflect"
	"slices"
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
      list: [a, 1.5, steps.dump.size]
      map: {k: v, size: steps.dump.size}
      one: {value: {value: v}}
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
		{"check on a value", "- match: steps.new.count > 0\n", job.Step{Match: "steps.new.count > 0"}, job.StepCheck},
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
		{
			"connection action", "- connection: github\n  action: create_issue\n  inputs:\n    title: steps.triage.title\n    labels: [bug, steps.triage.severity]\n    fields: {team: ops, value: 3}\n    forced: {value: [a, 2]}\n    one: {value: {value: x}}\n",
			job.Step{
				Connection: "github", Action: "create_issue",
				Inputs: job.StepInputs{
					{Name: "title", Ref: "steps.triage.title"}, {Name: "labels", Value: []any{"bug", "steps.triage.severity"}},
					{Name: "fields", Value: map[string]any{"team": "ops", "value": 3}}, {Name: "forced", Value: []any{"a", 2}},
					{Name: "one", Value: map[string]any{"value": "x"}},
				},
			}, job.StepAction,
		},
		{
			"for each", "- for_each: steps.new.items\n  label: \"{{ item.org }}\"\n  max: 20\n  on_item_fail: stop\n  steps:\n    - {id: b, run: echo, inputs: {org: item.org, word: item}}\n",
			job.Step{
				ForEach: "steps.new.items", Label: "{{ item.org }}", Max: 20, OnItemFail: job.ItemFailStop,
				Steps: job.Steps{{ID: "b", Run: "echo", Inputs: job.StepInputs{{Name: "org", Ref: "item.org"}, {Name: "word", Value: "item"}}}},
			}, job.StepEach,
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
		{"a check on a value", "steps:\n  - {id: b, run: echo, outputs: {rows: {type: list}}}\n  - {id: a, match: steps.b.rows.count > 0 && steps.b.status == 'ok'}\n", nil},
		{"a check on a value that a step does not give", "steps:\n  - {id: b, run: echo, outputs: {rows: {type: list}}}\n  - {id: a, match: steps.b.size > 0}\n",
			[]string{"steps.a.match step_output_unknown/error"}},
		{"a check on a value with the keys of a command", step("    match: \"true\"\n    retry: 3\n    timeout: 5m\n    cwd: /tmp\n    env: {A: b}\n    allow_exit: [1]\n    inputs: {a: 1}\n    outputs: {a: {type: string}}\n    extract: \"({a: 1})\"\n"),
			[]string{"steps.a.outputs step_invalid/error", "steps.a.extract step_invalid/error", "steps.a.cwd step_invalid/error", "steps.a.env step_invalid/error",
				"steps.a.allow_exit step_invalid/error", "steps.a.retry step_invalid/error", "steps.a.timeout step_invalid/error", "steps.a.inputs step_invalid/error"}},
		{"the outputs of a records step", "steps:\n  - {id: new, connection: records, action: keep_new, inputs: {table: seen, items: [a]}}\n  - {id: b, run: echo, inputs: {l: steps.new.items, n: steps.new.total}}\n", nil},
		{"a save gives nothing", "steps:\n  - {id: s, connection: records, action: save}\n  - {id: b, run: echo, inputs: {n: steps.s.count}}\n", []string{"steps.b.inputs.n step_output_unknown/error"}},
		{"outputs of a records step", step("    connection: records\n    action: find\n    outputs: {rows: {type: list}}\n"), []string{"steps.a.outputs step_invalid/error"}},
		{"a repair", repairJob("on_fail: continue", "repairs: b, outputs: {n: {type: integer, required: true}}"), nil},
		{"a repair of a step that is not there", repairJob("on_fail: continue", "repairs: z"), []string{"steps.a.repairs step_ref/error", "steps.c.inputs.n step_ref_maybe_empty/warning"}},
		{"a repair of a later step", "steps:\n  - {id: a, run: echo, repairs: b}\n  - {id: b, run: echo, on_fail: continue}\n", []string{"steps.a.repairs step_ref/error"}},
		{"a repair of a step that stops the run", repairJob("on_fail: stop", "repairs: b, outputs: {n: {type: integer, required: true}}"), []string{"steps.a.repairs step_invalid/error"}},
		{"a repair with if and another type", repairJob("on_fail: continue", "repairs: b, if: always(), outputs: {n: {type: string}}"),
			[]string{"steps.a.repairs step_invalid/error", "steps.a.repairs step_invalid/error"}},
		{"two repairs of a step", "steps:\n  - {id: b, run: echo, on_fail: continue}\n  - {id: a, run: echo, repairs: b}\n  - {id: c, run: echo, repairs: b}\n", []string{"steps.c.repairs step_invalid/error"}},
		{"a repair that can fail and go on", repairJob("on_fail: continue", "repairs: b, on_fail: continue, outputs: {n: {type: integer, required: true}}"),
			[]string{"steps.c.inputs.n step_ref_maybe_empty/warning"}},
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
			"inputs bad entry", step("    run: echo\n    inputs:\n      a: [[1]]\n      b: {ref: [x]}\n"),
			[]string{"steps.a.inputs.a step_invalid/error", "steps.a.inputs.b step_invalid/error"},
		},
		{"connection with an action", step("    connection: github\n    action: create_issue\n    timeout: 1m\n    retry: 2\n    outputs: {number: {type: integer}}\n"), nil},
		{"connection with no action", step("    connection: github\n"), []string{"steps.a.action step_invalid/error"}},
		{"action with no connection", step("    action: send\n"), []string{"steps.a.connection step_invalid/error"}},
		{"connection and run", step("    connection: github\n    action: send\n    run: echo\n"), []string{"steps.a step_invalid/error"}},
		{
			"command keys on a connection", step("    connection: github\n    action: send\n    env: {A: \"1\"}\n    cwd: x\n    allow_exit: [1]\n    match: \"true\"\n"),
			[]string{"steps.a.match step_invalid/error", "steps.a.cwd step_invalid/error", "steps.a.env step_invalid/error", "steps.a.allow_exit step_invalid/error"},
		},
		{
			"a text of an input", "steps:\n  - {id: a, run: echo, inputs: {x: \"{{ steps.b.n }}\", y: \"{{ title }}\", z: \"{{ secrets.KEY }}\", ok: \"{{ run.date }}\"}}\n  - {id: b, run: echo, outputs: {n: {type: integer}}}\n",
			[]string{"steps.a.inputs.x step_ref/error", "steps.a.inputs.y step_ref/error", "steps.a.inputs.z step_ref/error"},
		},
		{
			"a later step in a list and a map", "steps:\n  - {id: a, run: echo, inputs: {x: [ok, steps.b.n], y: {k: steps.b.n}}}\n  - {id: b, run: echo, outputs: {n: {type: integer}}}\n",
			[]string{"steps.a.inputs.x step_ref/error", "steps.a.inputs.y step_ref/error"},
		},
		{"output bad type", step("    run: echo\n    outputs: {size: {type: text}}\n"), []string{"steps.a.outputs.size.type input_type/error"}},
		{"count of a list", "steps:\n  - {id: a, run: echo, outputs: {rows: {type: list}}}\n  - {id: b, run: 'echo {{ steps.a.rows.count }}', if: steps.a.rows.count > 0, inputs: {n: steps.a.rows.count}}\n", nil},
		{
			"count of a text", "steps:\n  - {id: a, run: echo, outputs: {note: {type: string}}}\n  - {id: b, run: echo, if: steps.a.note.count > 0, inputs: {n: steps.a.note.count}}\n",
			[]string{"steps.b.if step_output_unknown/error", "steps.b.inputs.n step_output_unknown/error"},
		},
		{"a list as a job input", "inputs:\n  rows: {type: list}\n" + step("    run: echo {{ inputs.rows }}\n"), []string{"inputs.rows.type input_type/error"}},
		{"enum on a list", step("    run: echo\n    outputs: {rows: {type: list, enum: [a]}}\n"), []string{"steps.a.outputs.rows.enum input_invalid/error"}},
		{"a loop", loopJob("max: 500, on_item_fail: stop, on_fail: continue", "{id: a, prompt: 'Fix {{ item.error }} {{ item }}', outputs: {n: {type: integer}}}",
			"{id: c, run: 'echo {{ item.x }}', if: item.x.y > 0 && steps.a.n > 1, inputs: {n: steps.a.n, all: '{{ item }}', x: item.x, w: steps.new.rows.count}}",
			"{id: d, on_fail: continue, match: item.x == 1}") + "  - {id: z, run: echo, inputs: {r: steps.each.results, n: steps.each.failed}}\noutputs: {done: {type: integer}}\n", nil},
		{"a loop over the events", "steps:\n  - {id: each, for_each: run.events, steps: [{id: a, run: 'echo {{ item.summary }}'}]}\n", nil},
		{"a loop in a loop", loopJob("", "{id: a, for_each: steps.new.rows, steps: [{id: b, run: echo}]}"), []string{"steps.a step_loop/error"}},
		{"an ask step in a loop", loopJob("", "{id: a, ask: Is it OK}"), []string{"steps.a step_loop/error"}},
		{"a loop with no step", loopJob(""), []string{"steps.each.steps step_loop/error"}},
		{"a loop with no list", "steps:\n  - {id: each, steps: [{id: a, run: echo}]}\n", []string{"steps.each.for_each step_loop/error"}},
		{"a loop over a value that is no list", "steps:\n  - {id: new, run: echo, outputs: {n: {type: integer}}}\n  - {id: each, for_each: steps.new.n, steps: [{id: a, run: echo}]}\n",
			[]string{"steps.each.for_each step_loop/error"}},
		{"max below the range", loopJob("max: 0", "{id: a, run: echo}"), []string{"steps.each.max step_loop/error"}},
		{"max above the range", loopJob("max: 501", "{id: a, run: echo}"), []string{"steps.each.max step_loop/error"}},
		{"the word of on_item_fail", loopJob("on_item_fail: maybe", "{id: a, run: echo}"), []string{"steps.each.on_item_fail step_loop/error"}},
		{"keys that a loop does not use", loopJob("retry: 2, timeout: 5m, inputs: {a: 1}, outputs: {b: {type: string}}, cwd: x, env: {A: b}, items: steps.new.rows, no_answer: stop", "{id: a, run: echo}"),
			[]string{"steps.each.retry step_loop/error", "steps.each.timeout step_loop/error", "steps.each.inputs step_loop/error", "steps.each.outputs step_loop/error",
				"steps.each.cwd step_loop/error", "steps.each.env step_loop/error", "steps.each.items step_loop/error", "steps.each.no_answer step_loop/error"}},
		{"the keys of a loop on another step", step("    run: echo\n    max: 3\n    on_item_fail: stop\n"), []string{"steps.a.max step_loop/error", "steps.a.on_item_fail step_loop/error"}},
		{"a loop with a command", loopJob("run: echo", "{id: a, run: echo}"), []string{"steps.each step_invalid/error"}},
		{"on_fail agent in a loop", loopJob("", "{id: a, run: echo, on_fail: agent}"), []string{"steps.a.on_fail step_loop/error"}},
		{"an item outside a loop", "steps:\n  - {id: a, run: 'echo {{ item.x }} {{ item }}', if: item.x > 1, inputs: {x: item.x, y: '{{ item }}'}}\n  - {id: b, prompt: 'Fix {{ item.x }}'}\n",
			[]string{"steps.a.run step_ref/error", "steps.a.run step_ref/error", "steps.a.if step_ref/error", "steps.a.inputs.x step_ref/error", "steps.a.inputs.y step_ref/error", "steps.b.prompt step_ref/error"}},
		{"an expression that names its own item", "steps:\n  - {id: b, run: echo, outputs: {rows: {type: list}}}\n  - {id: a, run: echo, if: 'steps.b.rows.some(item => item.x > 1)'}\n", nil},
		{"a part of a field of an item", loopJob("", "{id: a, run: 'echo {{ item.x.y }}'}"), []string{"steps.a.run step_ref/error"}},
		{"a read of a step in a loop", loopJob("", "{id: a, run: echo, outputs: {n: {type: integer}}}") + "  - {id: z, run: 'echo {{ steps.a.n }}'}\n", []string{"steps.z.run step_ref/error"}},
		{"a read of a later step and of the loop", loopJob("", "{id: a, run: 'echo {{ steps.b.n }} {{ steps.z.n }} {{ steps.each.done }}'}", "{id: b, run: echo, outputs: {n: {type: integer}}}") + "  - {id: z, run: echo, outputs: {n: {type: integer}}}\n",
			[]string{"steps.a.run step_ref/error", "steps.a.run step_ref/error", "steps.a.run step_ref/error"}},
		{"an id in a loop that is there already", loopJob("", "{id: new, run: echo}", "{id: z, run: echo}") + "  - {id: z, run: echo}\n", []string{"steps.new.id step_invalid/error", "steps.z.id step_invalid/error"}},
		{"a step in a loop with no id and a bad key", loopJob("", "{run: echo, colour: red}"), []string{"steps.each.steps[0].colour step_invalid/error", "steps.each.steps[0].id step_invalid/error"}},
		{"a repair in a loop", loopJob("", "{id: a, run: echo, on_fail: continue}", "{id: b, run: echo, repairs: a}", "{id: c, run: echo, repairs: new}"), []string{"steps.c.repairs step_ref/error"}},
		{"an output of a step in a loop as a job output", loopJob("", "{id: a, run: echo, outputs: {n: {type: integer}}}") + "outputs: {n: {type: integer}}\n", []string{"outputs.n output_source/error"}},
		{"an input named item in a loop", loopJob("", "{id: a, prompt: Hi, inputs: {item: 1}}"), []string{"steps.a.inputs.item step_invalid/error"}},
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

// TestAskStepParse: each answer kind reads and writes with no change, and a
// set changes the options and no_answer.
func TestAskStepParse(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, keys string
		want       job.Step
	}{
		{"approve or reject", "  ask: Send it?\n", job.Step{ID: "a", Ask: "Send it?"}},
		{"list", "  ask: Which one?\n  options:\n    - High\n    - Low\n  no_answer: reject\n",
			job.Step{ID: "a", Ask: "Which one?", Options: []string{"High", "Low"}, NoAnswer: job.NoAnswerReject}},
		{"text", "  ask: What is the title?\n  answer: text\n  timeout: 2h\n",
			job.Step{ID: "a", Ask: "What is the title?", Answer: job.AnswerText, Timeout: "2h"}},
		{"items", "  ask: Which ones?\n  items: steps.new.items\n  label: '{{ item.org }}'\n  fields:\n    - subject\n    - name: text\n      label: Message\n      multiline: true\n  while_waiting: release\n",
			job.Step{ID: "a", Ask: "Which ones?", Items: "steps.new.items", Label: "{{ item.org }}", WhileWaiting: job.WhileWaitingRelease,
				Fields: []job.AskField{{Name: "subject"}, {Name: "text", Label: "Message", Multiline: true}}}},
		{"options of a step", "  ask: Which one?\n  options: steps.new.names\n", job.Step{ID: "a", Ask: "Which one?", OptionsFrom: "steps.new.names"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			text := "- id: a\n" + tc.keys
			var steps job.Steps
			if err := yaml.Unmarshal([]byte(text), &steps); err != nil {
				t.Fatal(err)
			}
			if len(steps) != 1 || !reflect.DeepEqual(steps[0], tc.want) || steps[0].Type() != job.StepAsk {
				t.Fatalf("step = %+v\nwant %+v", steps, tc.want)
			}
			out, err := yaml.Marshal(steps)
			if err != nil || string(out) != text {
				t.Fatalf("%v\n%s\nwant\n%s", err, out, text)
			}
		})
	}
	set := job.StepEdit{Op: job.StepOpSet, Step: "a", Set: map[string]any{"options": []any{"One", "Two"}, "no_answer": "reject", "fields": []any{"n", map[string]any{"name": "m", "label": "M"}}}}
	after, _, err := set.Apply([]byte("---\nsteps:\n  - id: a\n    ask: Which one?\n---\n"))
	if err != nil {
		t.Fatal(err)
	}
	got := parseStepsJob(t, string(after)).Steps[0]
	if !reflect.DeepEqual(got.Options, []string{"One", "Two"}) || got.NoAnswer != job.NoAnswerReject ||
		!slices.Equal(got.Fields, []job.AskField{{Name: "n"}, {Name: "m", Label: "M"}}) {
		t.Fatalf("after the set: %+v\n%s", got, after)
	}
}

func TestAskStepIssues(t *testing.T) {
	t.Parallel()
	many := strings.TrimSuffix(strings.Repeat("x, ", 51), ", ")
	cases := []struct {
		name, keys string
		want       []string // path code/severity
	}{
		{"approve or reject", "ask: Send it?", nil},
		{"list", "ask: Which one?\n    options: [High, Low]\n    timeout: 1h\n    no_answer: reject\n    on_fail: agent", nil},
		{"text", "ask: What is the title?\n    answer: text\n    no_answer: stop", nil},
		{"options and answer", "ask: Hi?\n    options: [a, b]\n    answer: text", []string{"steps.a.answer step_invalid/error"}},
		{"answer word", "ask: Hi?\n    answer: number", []string{"steps.a.answer step_invalid/error"}},
		{"one option", "ask: Hi?\n    options: [a]", []string{"steps.a.options step_invalid/error"}},
		{"too many options", "ask: Hi?\n    options: [" + many + "]", []string{"steps.a.options step_invalid/error"}},
		{"empty option", "ask: Hi?\n    options: [a, \" \"]", []string{"steps.a.options step_invalid/error"}},
		{"double option", "ask: Hi?\n    options: [a, a]", []string{"steps.a.options step_invalid/error"}},
		{"option reject", "ask: Hi?\n    options: [a, reject]", []string{"steps.a.options step_invalid/error"}},
		{"no_answer word", "ask: Hi?\n    no_answer: maybe", []string{"steps.a.no_answer step_invalid/error"}},
		{"outputs", "ask: Hi?\n    outputs: {x: {type: string}}", []string{"steps.a.outputs step_invalid/error"}},
		{"retry", "ask: Hi?\n    retry: 2", []string{"steps.a.retry step_invalid/error"}},
		{"on_fail continue", "ask: Hi?\n    on_fail: continue", []string{"steps.a.on_fail step_invalid/error"}},
		{"two types", "ask: Hi?\n    run: echo", []string{"steps.a step_invalid/error"}},
		{"keys with no ask", "run: echo\n    items: steps.get.items\n    label: x\n    fields: [t]\n    options: [a, b]\n    answer: text\n    no_answer: stop\n    while_waiting: hold",
			[]string{"steps.a.items step_invalid/error", "steps.a.label step_invalid/error", "steps.a.fields step_invalid/error", "steps.a.options step_invalid/error",
				"steps.a.answer step_invalid/error", "steps.a.no_answer step_invalid/error", "steps.a.while_waiting step_invalid/error"}},
		{"items", "ask: Hi?\n    items: steps.get.items\n    label: '{{ item.org }} {{ item }}'\n    fields: [draft]\n    while_waiting: release", nil},
		{"a draft", "ask: Hi?\n    inputs: {draft: steps.get.text}\n    fields: [{name: draft, label: Mail}]\n    while_waiting: hold", nil},
		{"options of a step", "ask: Hi?\n    options: steps.get.items", nil},
		{"items and options", "ask: Hi?\n    items: steps.get.items\n    options: [a, b]", []string{"steps.a.items step_invalid/error"}},
		{"items and answer", "ask: Hi?\n    items: steps.get.items\n    answer: text", []string{"steps.a.items step_invalid/error"}},
		{"fields and options", "ask: Hi?\n    inputs: {t: x}\n    fields: [t]\n    options: steps.get.items", []string{"steps.a.fields step_invalid/error"}},
		{"fields and answer", "ask: Hi?\n    inputs: {t: x}\n    fields: [t]\n    answer: text", []string{"steps.a.fields step_invalid/error"}},
		{"label with no items", "ask: Hi?\n    label: x", []string{"steps.a.label step_invalid/error"}},
		{"double field", "ask: Hi?\n    items: steps.get.items\n    fields: [t, t]", []string{"steps.a.fields step_invalid/error"}},
		{"reserved field", "ask: Hi?\n    items: steps.get.items\n    fields: [note]", []string{"steps.a.fields step_invalid/error"}},
		{"unknown key of a field", "ask: Hi?\n    items: steps.get.items\n    fields: [{name: t, type: x}]", []string{"steps.a.fields step_invalid/error"}},
		{"field with no input", "ask: Hi?\n    fields: [t]", []string{"steps.a.fields step_invalid/error"}},
		{"while_waiting word", "ask: Hi?\n    while_waiting: go", []string{"steps.a.while_waiting step_invalid/error"}},
		{"items is no list", "ask: Hi?\n    items: steps.get.text", []string{"steps.a.items step_invalid/error"}},
		{"items is no reference", "ask: Hi?\n    items: leads", []string{"steps.a.items step_invalid/error"}},
		{"items that no step gives", "ask: Hi?\n    items: steps.get.leads", []string{"steps.a.items step_output_unknown/error"}},
		{"options is no list", "ask: Hi?\n    options: steps.get.text", []string{"steps.a.options step_invalid/error"}},
		{"options is no reference", "ask: Hi?\n    options: High", []string{"steps.a.options step_invalid/error"}},
		{"an item in the question", "ask: \"{{ item.org }}?\"", []string{"steps.a.ask step_ref/error"}},
		{"a secret in the question", "ask: \"{{ secrets.KEY }}?\"", []string{"steps.a.ask step_ref/error"}},
		{"a name that no input gives", "ask: \"{{ title }}?\"", []string{"steps.a.ask step_ref/warning"}},
		{"a value of the step", "ask: \"{{ title }}?\"\n    inputs: {title: x}", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			get := "steps:\n  - {id: get, run: echo, outputs: {items: {type: list}, text: {type: string}}}\n"
			if got := stepIssues(t, get+"  - id: a\n    "+tc.keys+"\n"); !slices.Equal(got, tc.want) {
				t.Fatalf("issues = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestAskStepGives: a later step and a job output read the outputs of an ask
// step, and nothing else.
func TestAskStepGives(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, fm string
		want     []string
	}{
		{"answer and note", "steps:\n  - {id: ask, ask: Send it}\n  - {id: b, run: echo, if: 'steps.ask.answer == \"approve\"', inputs: {note: steps.ask.note}}\n", nil},
		{"another field", "steps:\n  - {id: ask, ask: Send it}\n  - {id: b, run: echo, inputs: {x: steps.ask.text}}\n", []string{"steps.b.inputs.x step_output_unknown/error"}},
		{"job output", "outputs:\n  answer: {type: string}\nsteps:\n  - {id: ask, ask: Send it}\n", nil},
		{"items", "steps:\n  - {id: get, run: echo, outputs: {items: {type: list}}}\n  - {id: ask, ask: Send them, items: steps.get.items}\n" +
			"  - {id: b, run: echo, inputs: {a: steps.ask.approved, n: steps.ask.rejected.count, t: steps.ask.note, x: steps.ask.answer}}\n", []string{"steps.b.inputs.x step_output_unknown/error"}},
		{"a draft", "steps:\n  - {id: ask, ask: Send it, inputs: {text: Hi}, fields: [text]}\n  - {id: b, run: echo, inputs: {a: steps.ask.answer, t: steps.ask.text, x: steps.ask.approved}}\n",
			[]string{"steps.b.inputs.x step_output_unknown/error"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := stepIssues(t, tc.fm); !slices.Equal(got, tc.want) {
				t.Fatalf("issues = %v, want %v", got, tc.want)
			}
		})
	}
	view := parseStepsJob(t, "---\nruntime: steps\nsteps:\n  - {id: ask, ask: Pick one, options: [High, Low]}\n---\n").StepViews()[0]
	if f, ok := view.Outputs.Get("answer"); !ok || !slices.Equal(f.Enum, []string{"High", "Low", "reject"}) {
		t.Fatalf("outputs of the view: %+v", view.Outputs)
	}
}

func TestRulesText(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		step  job.Step
		onJob job.OnFail
		want  string
	}{
		{"ask", job.Step{Ask: "Hi?"}, "", "Waits at most 24 h · With no answer, stops the run, then wakes the agent"},
		{"ask, alert", job.Step{Ask: "Hi?"}, job.OnFailAlert, "Waits at most 24 h · With no answer, stops the run, then sends an alert"},
		{"ask, set time", job.Step{Ask: "Hi?", Timeout: "90m", If: "steps.a.n > 1"}, "", "Waits at most 1 h 30 min · With no answer, stops the run, then wakes the agent · Only when steps.a.n > 1"},
		{"ask, no answer is reject", job.Step{Ask: "Hi?", NoAnswer: job.NoAnswerReject}, "", "Waits at most 24 h · With no answer, goes on as if the answer is Reject"},
		{"ask, release", job.Step{Ask: "Hi?", WhileWaiting: job.WhileWaitingRelease, If: "steps.a.n > 1"}, "",
			"Waits at most 24 h · With no answer, stops the run, then wakes the agent · Lets the next runs start while it waits · Only when steps.a.n > 1"},
		{"command", job.Step{Run: "echo"}, "", "No retry · No time limit for the step · Stops the run if it fails, then wakes the agent"},
		{"check on a value", job.Step{Match: "steps.a.n > 1"}, "", "Else the run is Skipped, with no alert"},
		{"repair", job.Step{Run: "echo", Repairs: "get"}, "", "No retry · No time limit for the step · Stops the run if it fails, then wakes the agent · Only when Get the items fails"},
		{"loop", job.Step{ForEach: "steps.a.rows", If: "steps.a.n > 1"}, "", "Goes on with the next item if one fails · Only when steps.a.n > 1"},
		{"loop that stops", job.Step{ForEach: "steps.a.rows", OnItemFail: job.ItemFailStop}, "", "Stops the run if an item fails"},
		{"in a loop", job.Step{ID: "in", Run: "echo", If: "always()"}, "", "No retry · No time limit for the step · Stops the item if it fails · Also when the item fails"},
		{"check in a loop", job.Step{ID: "in", Match: "item.n > 1"}, "", "Else the item is Skipped"},
		{"always", job.Step{Match: "steps.a.n > 1", If: "always()"}, "", "Else the run is Skipped, with no alert · Also when the run stops early"},
		{"connection", job.Step{Connection: "github", Action: "create_issue"}, "", "No retry · Time limit 10 min · Stops the run if it fails, then wakes the agent"},
	} {
		if got := tc.step.RulesText(tc.onJob, job.Steps{{ID: "get", Name: "Get the items"}, {ID: "each", ForEach: "steps.get.rows", Steps: job.Steps{{ID: "in"}}}}); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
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
    inputs: {text: "Size {{ steps.dump.size }}", list: [a, steps.dump.size], map: {n: "{{ steps.dump.size }}"}}
---
Notes.
`)
	want := []job.StepRef{
		{From: "upload", Key: "run", Step: "dump", Field: "size"},
		{From: "upload", Key: "if", Step: "dump", Field: "size"},
		{From: "upload", Key: "inputs.size", Step: "dump", Field: "size"},
		{From: "notify", Key: "run", Step: "upload", Field: "size"},
		{From: "notify", Key: "inputs.text", Step: "dump", Field: "size"},
		{From: "notify", Key: "inputs.list", Step: "dump", Field: "size"},
		{From: "notify", Key: "inputs.map", Step: "dump", Field: "size"},
	}
	if got := j.StepRefs(); !reflect.DeepEqual(got, want) {
		t.Fatalf("refs = %+v\nwant %+v", got, want)
	}
	// Only the reference to upload is a fault: upload gives no output size.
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

func TestStepInputsNested(t *testing.T) {
	t.Parallel()
	step := func(inputs string) job.Step {
		return parseStepsJob(t, "---\nsteps:\n  - id: a\n    connection: c\n    action: x\n    inputs: "+inputs+"\n---\n").Steps[0]
	}
	values := job.StdinValues{Inputs: map[string]string{"n": "4"}, Declared: job.Inputs{{Name: "n", Type: job.InputInteger}},
		Steps: map[string]map[string]any{"t": {"size": int64(3), "tags": []any{"x"}}}, Run: map[string]string{"date": "2026-12-25"}}
	got, err := step(`{list: [a, 1, steps.t.size, inputs.n, "{{ steps.t.size }} at {{ run.date }}"], map: {n: steps.t.size, text: "n {{ inputs.n }}"}, count: steps.t.tags.count}`).InputValues(values)
	want := map[string]any{
		"list": []any{"a", 1, int64(3), int64(4), "3 at 2026-12-25"},
		"map":  map[string]any{"n": int64(3), "text": "n 4"}, "count": int64(1),
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("values = %#v, %v\nwant %#v", got, err, want)
	}
	for _, bad := range []string{`{x: ["{{ secrets.KEY }}"]}`, `{x: {k: "{{ secrets.KEY }}"}}`, `{x: [steps.t.nope]}`, `{x: steps.t.size.count}`} {
		if got, err := step(bad).InputValues(values); err == nil {
			t.Errorf("%s gives %v, want an error", bad, got)
		}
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
		{"empty required list", job.Outputs{{Name: "rows", Type: job.InputList, Required: true}}, map[string]any{"rows": []any{}}, map[string]any{"rows": []any{}}, nil, false},
		{"missing required list", job.Outputs{{Name: "rows", Type: job.InputList, Required: true}}, map[string]any{"rows": ""}, map[string]any{}, []string{"rows missing/is required and has no value"}, false},
		{"list with a newline", job.Outputs{{Name: "rows", Type: job.InputList}}, map[string]any{"rows": []any{"a\nb"}}, map[string]any{"rows": []any{"a\nb"}}, nil, false},
		{"object for a list", job.Outputs{{Name: "rows", Type: job.InputList}}, map[string]any{"rows": map[string]any{"a": 1}}, map[string]any{}, []string{"rows type/must be a list"}, false},
		{"text of a list", job.Outputs{{Name: "rows", Type: job.InputList}}, map[string]any{"rows": `["a", {"b": true}]`}, map[string]any{"rows": []any{"a", map[string]any{"b": true}}}, nil, false},
		{"text that is no list", job.Outputs{{Name: "rows", Type: job.InputList}}, map[string]any{"rows": "[a"}, map[string]any{}, []string{"rows type/must be a list"}, false},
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

func TestStepsMapText(t *testing.T) {
	t.Parallel()
	// The keys that hold no text for MapText: an id, a number, or a fixed word.
	other := []string{"id", "allow_exit", "prompt_file", "answer", "no_answer", "while_waiting", "outputs", "retry", "timeout", "on_fail", "repairs", "max", "on_item_fail", "steps"}
	source := func() job.Steps {
		return job.Steps{{
			ID: "a", Name: "name", Run: "run", Match: "match", Extract: "extract", Prompt: "prompt",
			Harness: job.HarnessSpec{Name: "codex", Model: "gpt", Effort: "high"}, Model: "model", Job: "job", Ask: "ask",
			Options: []string{"one", "two"}, Connection: "browser", Action: "run_script", If: "if", Cwd: "cwd",
			Items: "steps.x.list", Label: "label", Fields: []job.AskField{{Name: "draft", Label: "Message"}, {Name: "note"}}, OptionsFrom: "steps.x.names",
			Env: map[string]string{"A": "env"},
			Inputs: job.StepInputs{
				{Name: "ref", Ref: "run.id"}, {Name: "text", Value: "run.id"}, {Name: "n", Value: 3}, {Name: "script", Value: "code"},
				{Name: "list", Value: []any{"x", "run.id", 1.5}}, {Name: "map", Value: map[string]any{"k": "x", "r": "run.id"}},
			},
		}, {Run: "last"}, {ID: "each", ForEach: "steps.x.list", Label: "label", Steps: job.Steps{{ID: "in", Run: "run", Inputs: job.StepInputs{{Name: "text", Value: "x"}}}, {Prompt: "prompt"}}}}
	}
	steps, raw, seen := source(), map[string]bool{}, map[string]bool{"id": true}
	got := steps.MapText(func(path, text string, r bool) string {
		if _, twice := raw[path]; twice {
			t.Errorf("%s: two visits", path)
		}
		raw[path] = r
		if key, ok := strings.CutPrefix(strings.Replace(path, "steps.each.", "steps.a.", 1), "steps.a."); ok {
			key, _, _ = strings.Cut(key, ".")
			key, _, _ = strings.Cut(key, "[")
			seen[key] = true
		}
		return "<" + text + ">"
	})
	want := map[string]bool{
		"steps.a.name": false, "steps.a.prompt": false, "steps.a.ask": false, "steps.a.options[0]": false, "steps.a.options[1]": false,
		"steps.a.inputs.text": false, "steps.a.inputs.list[0]": false, "steps.a.inputs.map.k": false,
		"steps.a.run": true, "steps.a.match": true, "steps.a.extract": true, "steps.a.if": true, "steps.a.cwd": true, "steps.a.env.A": true,
		"steps.a.harness": true, "steps.a.harness.model": true, "steps.a.harness.effort": true, "steps.a.model": true, "steps.a.job": true,
		"steps.a.connection": true, "steps.a.action": true,
		"steps.a.items": true, "steps.a.options": true, "steps.a.label": false,
		"steps.a.fields[0].name": true, "steps.a.fields[0].label": false, "steps.a.fields[1].name": true,
		"steps.a.inputs.ref": true, "steps.a.inputs.script": true, "steps.a.inputs.list[1]": true, "steps.a.inputs.map.r": true,
		"steps[1].run":        true,
		"steps.each.for_each": true, "steps.each.label": false, "steps.in.run": true, "steps.in.inputs.text": false, "steps.each.steps[1].prompt": false,
	}
	if !reflect.DeepEqual(raw, want) {
		t.Errorf("visits %v\nwant   %v", raw, want)
	}
	for _, f := range reflect.VisibleFields(reflect.TypeFor[job.Step]()) {
		key, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if key == "options_from" { // the options key of the file
			key = "options"
		}
		if f.IsExported() && !seen[key] && !slices.Contains(other, key) {
			t.Errorf("MapText does not visit the step key %s", key)
		}
	}
	if !reflect.DeepEqual(steps, source()) {
		t.Errorf("the source changed: %+v", steps)
	}
	if s := got[0]; s.Run != "<run>" || s.Env["A"] != "<env>" || s.Options[1] != "<two>" || s.Inputs[0].Ref != "<run.id>" ||
		!reflect.DeepEqual(s.Inputs[4].Value, []any{"<x>", "<run.id>", 1.5}) || got[1].Run != "<last>" ||
		got[2].Steps[0].Run != "<run>" {
		t.Errorf("result %+v", got)
	}
}

func TestStepsRoundTrip(t *testing.T) {
	t.Parallel()
	asks := `  - id: review
    ask: Which ones?
    items: steps.dump.rows
    label: '{{ item.org }}'
    fields: [subject, {name: text, label: Message, multiline: true}]
    while_waiting: release
  - {id: pick, ask: Pick one, options: steps.dump.rows}
  - {id: one, ask: Pick one, options: [High, Low]}
  - id: each
    for_each: steps.dump.rows
    label: '{{ item.org }}'
    max: 20
    on_item_fail: stop
    steps:
      - {id: cause, prompt: 'Find {{ item.error }}', outputs: {side: {type: string, enum: [a, b]}}}
      - {id: tell, if: steps.cause.side == "a", connection: notify, action: send, inputs: {title: item.org}}
on_fail: agent`
	first := parseStepsJob(t, strings.Replace(stepsYAML, "on_fail: agent", asks, 1)).Steps
	if len(first) != 6 || len(first[5].Steps) != 2 || first[1].Inputs[1].Value != "steps.dump.size" {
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
	if got := string(text); !strings.Contains(got, "one: {value: {value: v}}") || !strings.Contains(got, "  retry:\n") || !strings.Contains(got, "lit: {value: steps.dump.size}") || strings.Contains(got, "on_fail") {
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

// stepIssues parses a step job and lists its issues as "path code/severity".
func stepIssues(t *testing.T, fm string) []string {
	t.Helper()
	var out []string
	for _, is := range parseStepsJob(t, "---\n"+fm+"---\n").Issues(false) {
		out = append(out, is.Path+" "+is.Code+"/"+is.Severity)
	}
	return out
}

// loopJob is a job with a step that gives rows, and a loop over them with the
// keys and the steps.
func loopJob(keys string, steps ...string) string {
	if keys != "" {
		keys = ", " + keys
	}
	return "steps:\n  - {id: new, run: echo, outputs: {rows: {type: list}}}\n  - {id: each, for_each: steps.new.rows" + keys + ", steps: [" + strings.Join(steps, ", ") + "]}\n"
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

// repairJob is a step b with the keys first, a step a with the keys second,
// and a step c that reads the output n of b.
func repairJob(first, second string) string {
	return "steps:\n  - {id: b, run: echo, outputs: {n: {type: integer, required: true}}, " + first + "}\n" +
		"  - {id: a, run: echo, " + second + "}\n  - {id: c, run: echo, inputs: {n: steps.b.n}}\n"
}
