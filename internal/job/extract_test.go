package job_test

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/job"
)

// triageSrc is a step job of ops. Its Prompt step reads the output of the
// command step, an input of the job, an input of the run, and the folders.
const triageSrc = `---
runtime: steps
inputs:
  region: {type: string, label: Region, help: Where to look, enum: [us, eu], required: true}
steps:
  - {id: collect, run: 'echo "{\"errors\":\"ERR-1\",\"count\":\"2\"}"', outputs: {errors: {type: string}, count: {type: integer}}}
  - id: triage
    name: Triage
    prompt: |
      Triage the errors of {{ steps.collect.errors }} in {{ inputs.region }}.
      Count {{ count }} at {{ run.date }}. Folder {{ job_dir }}.
    inputs: {count: steps.collect.count}
    outputs: {severity: {type: string, required: true, enum: [none, low, high]}}
    harness: claude
    model: opus
    if: steps.collect.count > 0
    retry: {attempts: 3, delay: 5s}
    timeout: 20m
    on_fail: continue
---
`

const (
	extractPath = "/ws/agents/ops/error-triage/JOB.md"
	newPath     = "/ws/agents/ops/pick-worst-error/JOB.md"
)

// parsed is triageSrc as the job ops/error-triage.
func parsed(t *testing.T) *job.Job {
	t.Helper()
	j, err := job.ParseBytes(extractPath, []byte(triageSrc))
	if err != nil {
		t.Fatal(err)
	}
	j.Name = "ops/error-triage"
	return j
}

// extract parses src and moves its step triage into the job pick-worst-error
// of the same agent.
func extract(src string, o job.ExtractOpts) (*job.Job, *job.Extraction, error) {
	j, err := job.ParseBytes(extractPath, []byte(src))
	if err != nil {
		return nil, nil, err
	}
	j.Name = "ops/error-triage"
	o.StepID, o.Name, o.SourceText = cmp.Or(o.StepID, "triage"), cmp.Or(o.Name, "pick-worst-error"), src
	o.SourceDirRel = cmp.Or(o.SourceDirRel, "../error-triage")
	ex, err := j.ExtractStep(o)
	return j, ex, err
}

// extracted is extract, and the test ends when the extraction fails.
func extracted(t *testing.T, src string, o job.ExtractOpts) *job.Extraction {
	t.Helper()
	_, ex, err := extract(src, o)
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	return ex
}

// newJob parses the JOB.md of an extraction.
func newJob(t *testing.T, ex *job.Extraction) *job.Job {
	t.Helper()
	nj, err := job.ParseBytes(newPath, []byte(ex.JobMarkdown))
	if err != nil {
		t.Fatalf("the new JOB.md:\n%s\n%v", ex.JobMarkdown, err)
	}
	return nj
}

// applied puts the edit of an extraction on the steps of src and parses the
// file that comes out.
func applied(t *testing.T, src, step string, set map[string]any) *job.Job {
	t.Helper()
	d, err := job.ParseStepsDoc([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Set(step, set); err != nil {
		t.Fatal(err)
	}
	after, err := d.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	j, err := job.ParseBytes(extractPath, after)
	if err != nil {
		t.Fatalf("the source after the edit:\n%s\n%v", after, err)
	}
	return j
}

// stepNames lists each input of a step as name=ref or name=<a literal>.
func stepNames(list job.StepInputs) []string {
	out := make([]string, len(list))
	for i, in := range list {
		out[i] = in.Name + "=<a literal>"
		if in.Ref != "" {
			out[i] = in.Name + "=" + in.Ref
		}
	}
	return out
}

// contracts lists each input of a job as name:type, with ! when required.
func contracts(list job.Inputs) []string {
	out := make([]string, len(list))
	for i, in := range list {
		out[i] = fmt.Sprintf("%s:%s%s", in.Name, in.Type, map[bool]string{true: "!", false: ""}[in.Required])
	}
	return out
}

func TestExtractPromptAndOutputs(t *testing.T) {
	ex := extracted(t, triageSrc, job.ExtractOpts{})
	nj := newJob(t, ex)
	if want := "Triage the errors of {{errors}} in {{region}}.\nCount {{count}} at {{run_date}}. Folder {{job_dir}}."; nj.Prompt != want {
		t.Errorf("the prompt:\n%q\nwant\n%q", nj.Prompt, want)
	}
	if nj.Description != "Made from step triage of ops/error-triage." || nj.Harness != "claude" || nj.Model != "opus" ||
		nj.Session.MaxDuration != "20m" || nj.Runtime != "" || len(nj.Outputs) != 1 {
		t.Errorf("the settings of the new job: %q %q %q %q %q %v", nj.Description, nj.Harness, nj.Model, nj.Session.MaxDuration, nj.Runtime, nj.Outputs)
	}
	if sev, _ := nj.Outputs.Get("severity"); sev.Type != job.InputString || !sev.Required || fmt.Sprint(sev.Enum) != "[none low high]" {
		t.Errorf("the outputs of the new job: %+v", nj.Outputs)
	}
	if got := fmt.Sprint(contracts(ex.Inputs)); got != "[count:integer! errors:string! region:string! run_date:string!]" {
		t.Errorf("the inputs of the new job: %s", got)
	}
	if got := fmt.Sprint(stepNames(ex.StepInputs)); got != "[count=steps.collect.count errors=steps.collect.errors region=inputs.region run_date=run.date]" {
		t.Errorf("the inputs of the Job step: %s", got)
	}
	for key, want := range map[string]any{"job": "pick-worst-error", "prompt": nil, "prompt_file": nil, "outputs": nil, "harness": nil, "model": nil} {
		if got := ex.Set[key]; got != want {
			t.Errorf("set %s: %v, want %v", key, got, want)
		}
	}
	st, _, _ := applied(t, triageSrc, "triage", ex.Set).Steps.Get("triage")
	if st.Type() != job.StepJob || st.Job != "pick-worst-error" || st.Prompt != "" || st.PromptFile != "" || len(st.Outputs) != 0 ||
		st.Harness.Name != "" || st.Model != "" || st.ID != "triage" || st.Name != "Triage" || st.If != "steps.collect.count > 0" ||
		st.Retry.Attempts != 3 || st.Retry.Delay != "5s" || st.Timeout != "20m" || st.OnFail != job.OnFailContinue {
		t.Errorf("the Job step: %+v", st)
	}
}

func TestExtractStepInputs(t *testing.T) {
	// The input count of the step is an input of the new job with the type of
	// the output that it reads. The prompt uses it by its name.
	ex := extracted(t, triageSrc, job.ExtractOpts{})
	if in, _ := newJob(t, ex).Inputs.Get("count"); in.Type != job.InputInteger || !in.Required || len(ex.Inputs) != 4 {
		t.Errorf("count: %+v, inputs %v", in, contracts(ex.Inputs))
	}
	// A literal keeps its value and gets the type of it.
	src := strings.Replace(triageSrc, "inputs: {count: steps.collect.count}", "inputs: {count: 3, where: here, exact: {value: steps.collect.errors}}", 1)
	ex = extracted(t, src, job.ExtractOpts{})
	nj := newJob(t, ex)
	for name, typ := range map[string]string{"count": job.InputInteger, "where": job.InputString, "exact": job.InputString} {
		if in, ok := nj.Inputs.Get(name); !ok || in.Type != typ || !in.Required {
			t.Errorf("%s: %+v", name, in)
		}
	}
	st, _, _ := applied(t, src, "triage", ex.Set).Steps.Get("triage")
	if len(st.Inputs) != 6 || st.Inputs[0].Value != 3 || st.Inputs[1].Value != "here" || st.Inputs[2].Value != "steps.collect.errors" || st.Inputs[2].Ref != "" {
		t.Errorf("the inputs of the Job step: %+v", st.Inputs)
	}
}

func TestExtractStepRef(t *testing.T) {
	src := strings.NewReplacer("inputs: {count: steps.collect.count}", "", "Count {{ count }} at", "Count at").Replace(triageSrc)
	ex := extracted(t, src, job.ExtractOpts{})
	nj := newJob(t, ex)
	if in, _ := nj.Inputs.Get("errors"); in.Type != job.InputString || !in.Required || !strings.Contains(nj.Prompt, "Triage the errors of {{errors}}") {
		t.Errorf("errors: %+v\n%s", in, nj.Prompt)
	}
	if got := fmt.Sprint(stepNames(ex.StepInputs)); got != "[errors=steps.collect.errors region=inputs.region run_date=run.date]" {
		t.Errorf("the inputs of the Job step: %s", got)
	}
}

func TestExtractNameClash(t *testing.T) {
	src := `---
runtime: steps
steps:
  - {id: a, run: echo, outputs: {title: {type: string}}}
  - {id: collect, run: echo, outputs: {title: {type: string}}}
  - {id: triage, prompt: "{{ steps.a.title }} then {{ steps.collect.title }}"}
---
`
	ex := extracted(t, src, job.ExtractOpts{})
	if got := fmt.Sprint(contracts(ex.Inputs)); got != "[title:string! collect_title:string!]" ||
		fmt.Sprint(stepNames(ex.StepInputs)) != "[title=steps.a.title collect_title=steps.collect.title]" ||
		!strings.Contains(newJob(t, ex).Prompt, "{{title}} then {{collect_title}}") {
		t.Errorf("inputs %s, step %v", got, stepNames(ex.StepInputs))
	}
	// A built-in name is taken: an input cannot take it.
	ex = extracted(t, strings.ReplaceAll(src, "title", "job_dir"), job.ExtractOpts{})
	if got := fmt.Sprint(contracts(ex.Inputs)); got != "[a_job_dir:string! collect_job_dir:string!]" {
		t.Errorf("inputs %s", got)
	}
}

func TestExtractJobInput(t *testing.T) {
	// A bare name that is an input of the job, and the inputs.N form, are the
	// same input. It gets the full contract of the job input.
	for _, src := range []string{triageSrc, strings.Replace(triageSrc, "{{ inputs.region }}", "{{ region }}", 1)} {
		ex := extracted(t, src, job.ExtractOpts{})
		nj := newJob(t, ex)
		in, _ := nj.Inputs.Get("region")
		if in.Label != "Region" || in.Help != "Where to look" || fmt.Sprint(in.Enum) != "[us eu]" || !in.Required || len(nj.Inputs) != 4 ||
			!strings.Contains(nj.Prompt, "in {{region}}.") || !slices.Contains(stepNames(ex.StepInputs), "region=inputs.region") {
			t.Errorf("region: %+v, inputs %v, step %v", in, contracts(nj.Inputs), stepNames(ex.StepInputs))
		}
	}
	// An input of the job that no value must give stays optional, and one that
	// the job does not declare is a string.
	src := strings.Replace(triageSrc, "required: true}", "}", 1)
	if in, _ := newJob(t, extracted(t, src, job.ExtractOpts{})).Inputs.Get("region"); in.Required {
		t.Errorf("region is required: %+v", in)
	}
	ex := extracted(t, "---\nruntime: steps\nsteps:\n  - {id: triage, prompt: Hi, inputs: {town: inputs.town}}\n---\n", job.ExtractOpts{})
	if got := fmt.Sprint(contracts(ex.Inputs)); got != "[town:string]" {
		t.Errorf("an input of the job that the job does not declare: %s", got)
	}
}

func TestExtractRunRef(t *testing.T) {
	ex := extracted(t, "---\nruntime: steps\nsteps:\n  - {id: triage, prompt: \"On {{ run.date }} for {{ run.id }}\"}\n---\n", job.ExtractOpts{})
	if got := fmt.Sprint(contracts(ex.Inputs)); got != "[run_date:string! run_id:string!]" || fmt.Sprint(stepNames(ex.StepInputs)) != "[run_date=run.date run_id=run.id]" ||
		newJob(t, ex).Prompt != "On {{run_date}} for {{run_id}}" {
		t.Errorf("inputs %s, step %v", got, stepNames(ex.StepInputs))
	}
}

func TestExtractRefRefused(t *testing.T) {
	for _, tc := range []struct{ prompt, ref, text string }{
		{"{{ event.subject }}", "event.subject", "which a called job cannot get"},
		{"{{ secrets.token }}", "secrets.token", "which a called job cannot get"},
		{"{{ run.foo }}", "run.foo", "which a called job cannot get"},
		{"{{ mystery }}", "mystery", "which no value gives"},
		{"{{ steps.a-b.c }}", "steps.a-b.c", "which a called job cannot get"},
	} {
		_, _, err := extract("---\nruntime: steps\nsteps:\n  - {id: triage, prompt: \"See "+tc.prompt+"\"}\n---\n", job.ExtractOpts{})
		var refused *job.ExtractError
		if !errors.As(err, &refused) || fmt.Sprint(refused.Refs) != "["+tc.ref+"]" ||
			err.Error() != "The prompt uses "+tc.ref+", "+tc.text+". Give it to the step as an input first." {
			t.Errorf("%s: %v", tc.prompt, err)
		}
	}
}

func TestExtractJobDirWarning(t *testing.T) {
	if ex := extracted(t, triageSrc, job.ExtractOpts{}); len(ex.Warnings) != 1 || ex.Warnings[0] != "The prompt uses job_dir. It now points to the folder of pick-worst-error." {
		t.Errorf("warnings: %v", ex.Warnings)
	}
	if ex := extracted(t, strings.Replace(triageSrc, " Folder {{ job_dir }}.", "", 1), job.ExtractOpts{}); ex.Warnings != nil {
		t.Errorf("warnings: %v", ex.Warnings)
	}
	if nj := newJob(t, extracted(t, strings.Replace(triageSrc, "{{ job_dir }}", "{{workspace_dir}}", 1), job.ExtractOpts{})); !strings.Contains(nj.Prompt, "Folder {{workspace_dir}}.") {
		t.Errorf("workspace_dir does not stay: %q", nj.Prompt)
	}
}

func TestExtractPromptFile(t *testing.T) {
	src := strings.Replace(triageSrc, "    prompt: |\n      Triage the errors of {{ steps.collect.errors }} in {{ inputs.region }}.\n      Count {{ count }} at {{ run.date }}. Folder {{ job_dir }}.\n",
		"    prompt_file: prompts/triage.md\n", 1)
	ex := extracted(t, src, job.ExtractOpts{PromptFileText: "Triage {{ steps.collect.errors }} from a file."})
	if nj := newJob(t, ex); nj.Prompt != "Triage {{errors}} from a file." || ex.Set["prompt_file"] != nil {
		t.Errorf("the prompt: %q", nj.Prompt)
	}
	if st, _, _ := applied(t, src, "triage", ex.Set).Steps.Get("triage"); st.PromptFile != "" {
		t.Errorf("prompt_file stays: %+v", st)
	}
}

func TestExtractWorkingDir(t *testing.T) {
	const none = "runtime: steps\nsteps:\n  - {id: triage, prompt: Hi}\n---\n"
	for _, tc := range []struct {
		name, front, agent, want string
	}{
		{"a relative folder of the source", "working_dir: data\n", "/ws/agents/ops", "../error-triage/data"},
		{"the source folder itself", "working_dir: .\n", "", "../error-triage"},
		{"an absolute folder", "working_dir: /srv/data\n", "/ws/agents/ops", "/srv/data"},
		{"a home folder", "working_dir: ~/data\n", "/ws/agents/ops", "~/data"},
		{"no folder, and none from the agent", "", "", "../error-triage"},
		{"no folder, and the agent sets one", "", "/ws/agents/ops", ""},
	} {
		if nj := newJob(t, extracted(t, "---\n"+tc.front+none, job.ExtractOpts{AgentWorkingDir: tc.agent})); nj.WorkingDir != tc.want {
			t.Errorf("%s: working_dir %q, want %q", tc.name, nj.WorkingDir, tc.want)
		}
	}
}

func TestExtractSettingsCopied(t *testing.T) {
	src := `---
runtime: steps
skills: [writing, review]
connectors: [slack, {name: mail, send: direct}]
env: {TONE: warm}
env_file: false
memory: {require_note: true, max_bytes: 20000}
state:
  seen:
    description: What the job saw
    ttl: 90d
triggers:
  - cron: 0 3 * * *
alerts: {on: [usage]}
on_fail: alert
inputs:
  region: {type: string}
steps:
  - {id: triage, prompt: Hi}
---
`
	nj := newJob(t, extracted(t, src, job.ExtractOpts{}))
	if fmt.Sprint(nj.Skills) != "[writing review]" || fmt.Sprint(nj.Connectors) != "[slack mail]" || nj.ConnectorSend["mail"] != job.SendDirect ||
		nj.Env["TONE"] != "warm" || nj.EnvFile == nil || *nj.EnvFile || !nj.Memory || nj.MemoryOpts.MaxBytes == nil || *nj.MemoryOpts.MaxBytes != 20000 ||
		nj.MemoryOpts.RequireNote == nil || !*nj.MemoryOpts.RequireNote || nj.State["seen"].TTL != "90d" || nj.State["seen"].Description != "What the job saw" {
		t.Errorf("the copied settings:\n%s", extracted(t, src, job.ExtractOpts{}).JobMarkdown)
	}
	if len(nj.Triggers) != 0 || nj.AlertsSet || nj.OnFail != "" || len(nj.Inputs) != 0 || len(nj.Steps) != 0 || nj.ID != "" {
		t.Errorf("the new job keeps keys of the source: triggers %d alerts %v on_fail %q inputs %v steps %d id %q",
			len(nj.Triggers), nj.AlertsSet, nj.OnFail, nj.Inputs, len(nj.Steps), nj.ID)
	}
}

func TestExtractNotPromptStep(t *testing.T) {
	if _, err := parsed(t).ExtractStep(job.ExtractOpts{StepID: "collect", Name: "pick", SourceText: triageSrc}); !errors.Is(err, job.ErrNotPromptStep) {
		t.Errorf("a command step: %v", err)
	}
}

func TestExtractUnknownStep(t *testing.T) {
	if _, err := parsed(t).ExtractStep(job.ExtractOpts{StepID: "nope", Name: "pick", SourceText: triageSrc}); !errors.Is(err, job.ErrUnknownStep) {
		t.Errorf("no step: %v", err)
	}
}

func TestExtractBadName(t *testing.T) {
	for _, name := range []string{"", "a/b", `a\b`, ".pick", ".."} {
		if _, err := parsed(t).ExtractStep(job.ExtractOpts{StepID: "triage", Name: name, SourceText: triageSrc}); !errors.Is(err, job.ErrBadJobName) {
			t.Errorf("name %q: %v", name, err)
		}
	}
}

func TestExtractRoundTrip(t *testing.T) {
	ex := extracted(t, triageSrc, job.ExtractOpts{})
	if issues := newJob(t, ex).Issues(false); len(issues) != 0 {
		t.Errorf("the issues of the new job: %v", issues)
	}
	// The source after the edit has the same step ids, and no new issue.
	if issues := applied(t, triageSrc, "triage", ex.Set).Issues(false); issues.Err() != nil {
		t.Errorf("the issues of the source after the edit: %v", issues)
	}
}

func TestExtractSetKeepsFile(t *testing.T) {
	src := `---
runtime: steps
title: Nightly
steps:
  # the collect step
  - id: collect
    run: echo hi
  - id: triage
    prompt: Triage {{ steps.collect.x }}
# a foot comment
other: 1
---
`
	ex := extracted(t, src, job.ExtractOpts{})
	d, err := job.ParseStepsDoc([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Set("triage", ex.Set); err != nil {
		t.Fatal(err)
	}
	after, err := d.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"title: Nightly\n", "  # the collect step\n  - id: collect\n    run: echo hi\n", "# a foot comment\nother: 1\n", "  - id: triage\n    job: pick-worst-error\n"} {
		if !strings.Contains(string(after), text) {
			t.Errorf("the file after the edit has no %q:\n%s", text, after)
		}
	}
}
