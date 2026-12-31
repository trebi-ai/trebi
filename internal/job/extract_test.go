package job_test

import (
	"cmp"
	"errors"
	"fmt"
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
	// A step in a loop passes the values of its item.
	loop := "---\nruntime: steps\nsteps:\n  - {id: get, run: echo, outputs: {rows: {type: list}}}\n" +
		"  - {id: each, for_each: steps.get.rows, steps: [{id: triage, prompt: \"{{ org }} {{ item.org }} {{ item.error }} {{ item }}\", inputs: {org: steps.get.rows.count}}]}\n---\n"
	ex = extracted(t, loop, job.ExtractOpts{})
	if got := fmt.Sprint(contracts(ex.Inputs)); got != "[org:integer! item_org:string! error:string! item:string!]" ||
		fmt.Sprint(stepNames(ex.StepInputs)) != "[org=steps.get.rows.count item_org=item.org error=item.error item=<a literal>]" || ex.StepInputs[3].Value != "{{ item }}" {
		t.Errorf("a step in a loop: inputs %s, step %+v", got, ex.StepInputs)
	}
	// A built-in name is taken: an input cannot take it.
	ex = extracted(t, strings.ReplaceAll(src, "title", "job_dir"), job.ExtractOpts{})
	if got := fmt.Sprint(contracts(ex.Inputs)); got != "[a_job_dir:string! collect_job_dir:string!]" {
		t.Errorf("inputs %s", got)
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

func TestExtractList(t *testing.T) {
	src := "---\nruntime: steps\nsteps:\n  - {id: get, run: echo, outputs: {rows: {type: list}}}\n  - {id: triage, prompt: \"See REF\"}\n---\n"
	_, _, err := extract(strings.Replace(src, "REF", "{{ steps.get.rows }}", 1), job.ExtractOpts{})
	var refused *job.ExtractError
	if !errors.As(err, &refused) || fmt.Sprint(refused.Refs) != "[steps.get.rows]" {
		t.Errorf("a list: %v", err)
	}
	ex := extracted(t, strings.Replace(src, "REF", "{{ steps.get.rows.count }}", 1), job.ExtractOpts{})
	if got := fmt.Sprint(contracts(ex.Inputs)); got != "[rows_count:integer!]" {
		t.Errorf("the count of a list: %s", got)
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
