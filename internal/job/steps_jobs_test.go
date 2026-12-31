package job_test

import (
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/job"
)

// TestStepJobIssuesMissing: a ref that names no job of the workspace is an
// error. A short ref is a job of the owner of the caller.
func TestStepJobIssuesMissing(t *testing.T) {
	t.Parallel()
	for _, md := range []string{
		"---\nruntime: steps\nsteps:\n  - {id: pick, job: nope}\n---\n",
		"---\nruntime: steps\nsteps:\n  - {id: pick, job: /nope}\n---\n",
	} {
		want := "no job ops/nope in this workspace."
		if strings.Contains(md, "/nope") {
			want = "no job /nope in this workspace."
		}
		if got := callIssues(t, "ops/flow", md, map[string]string{"ops/pick": pickJob}); len(got) != 1 || got[0] != "steps.pick.job step_job_missing: "+want {
			t.Fatalf("issues = %v", got)
		}
	}
}

// TestStepJobIssuesCycle: the jobs that a called job calls lead back to the
// caller. The message names the loop.
func TestStepJobIssuesCycle(t *testing.T) {
	t.Parallel()
	a := "---\nruntime: steps\nsteps:\n  - {id: pick, job: pick}\n---\n"
	b := "---\nruntime: steps\nsteps:\n  - {id: call, job: ops/mid}\n---\n"
	c := "---\nruntime: steps\nsteps:\n  - {id: back, job: a}\n---\n"
	texts := map[string]string{"ops/a": a, "ops/pick": b, "ops/mid": c}
	if got := callIssues(t, "ops/a", a, texts); strings.Join(got, ";") != "steps.pick.job step_job_cycle: ops/pick calls this job back (ops/a, ops/pick, ops/mid, ops/a)." {
		t.Fatalf("issues of a: %v", got)
	}
	if got := callIssues(t, "ops/pick", b, texts); len(got) != 1 || !strings.HasSuffix(got[0], "(ops/pick, ops/mid, ops/a, ops/pick).") {
		t.Fatalf("issues of pick: %v", got)
	}
	// A loop that does not pass through the caller is not its error.
	if got := callIssues(t, "ops/flow", "---\nruntime: steps\nsteps:\n  - {id: pick, job: pick}\n---\n", texts); len(got) != 0 {
		t.Fatalf("a caller outside the loop: %v", got)
	}
}

// TestStepJobIssuesInputs: an input that the called job does not have, a
// required input with no value, and a literal of the wrong type are errors. A
// reference and a default need no check.
func TestStepJobIssuesInputs(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"---\nruntime: steps\nsteps:\n  - {id: pick, job: pick, inputs: {count: 3, nope: 1}}\n---\n": "steps.pick.inputs.nope step_job_input: ops/pick has no input nope.",
		"---\nruntime: steps\nsteps:\n  - {id: pick, job: pick}\n---\n":                              "steps.pick.inputs step_job_required: ops/pick needs count.",
		"---\nruntime: steps\nsteps:\n  - {id: pick, job: pick, inputs: {count: abc}}\n---\n":        "steps.pick.inputs.count step_job_input: Count: must be a number",
	}
	for md, want := range cases {
		if got := callIssues(t, "ops/flow", md, map[string]string{"ops/pick": pickJob}); strings.Join(got, ";") != want {
			t.Fatalf("%s: issues = %v, want %s", md, got, want)
		}
	}
	texts := map[string]string{"ops/pick": pickJob, "ops/soft": "---\ninputs:\n  count: {type: integer, required: true, default: 1}\n---\nGo.\n"}
	for _, md := range []string{
		"---\nruntime: steps\ninputs: {n: {type: integer}}\nsteps:\n  - {id: a, run: echo}\n  - {id: pick, job: pick, inputs: {count: steps.a.status}}\n---\n",
		"---\nruntime: steps\nsteps:\n  - {id: pick, job: soft}\n---\n",
	} {
		if got := callIssues(t, "ops/flow", md, texts); len(got) != 0 {
			t.Fatalf("%s: issues = %v", md, got)
		}
	}
}

// TestStepJobIssuesOutputRef: a later step reads an output of the Job step.
// The called job must declare it. The status and the exit of the step are not
// outputs.
func TestStepJobIssuesOutputRef(t *testing.T) {
	t.Parallel()
	texts := map[string]string{"ops/pick": pickJob}
	ok := "---\nruntime: steps\nsteps:\n  - {id: pick, job: pick, inputs: {count: 3}}\n  - {id: tell, run: 'echo {{ steps.pick.title }}', if: steps.pick.status == \"ok\"}\n  - {id: later, prompt: 'Say {{ steps.pick.title }}'}\n---\n"
	if got := callIssues(t, "ops/flow", ok, texts); len(got) != 0 {
		t.Fatalf("issues = %v", got)
	}
	lists := map[string]string{"ops/pick": "---\noutputs: {rows: {type: list}, title: {type: string}}\n---\n\nPick.\n"}
	count := "---\nruntime: steps\nsteps:\n  - {id: pick, job: pick}\n  - {id: tell, run: 'echo {{ steps.pick.rows.count }}', inputs: {n: steps.pick.title.count}}\n---\n"
	if got := callIssues(t, "ops/flow", count, lists); len(got) != 1 || got[0] != "steps.tell.inputs.n step_output_unknown: the output title of ops/pick has no count: only a list has a count." {
		t.Fatalf("issues = %v", got)
	}
	bad := "---\nruntime: steps\nsteps:\n  - {id: pick, job: pick, inputs: {count: 3}}\n  - {id: tell, run: 'echo {{ steps.pick.nope }}'}\n  - {id: later, prompt: 'Say {{ steps.pick.nope }}', inputs: {x: steps.pick.nope}}\n---\n"
	want := []string{
		"steps.tell.run step_output_unknown: ops/pick gives no output nope.",
		"steps.later.prompt step_output_unknown: ops/pick gives no output nope.",
		"steps.later.inputs.x step_output_unknown: ops/pick gives no output nope.",
	}
	if got := callIssues(t, "ops/flow", bad, texts); strings.Join(got, ";") != strings.Join(want, ";") {
		t.Fatalf("issues = %v", got)
	}
	// A Job step in a loop has the same checks, and so has a step in a loop that reads a Job step.
	loop := "---\nruntime: steps\nsteps:\n  - {id: pick, job: pick, inputs: {count: 3}}\n  - {id: each, for_each: run.events, steps: [" +
		"{id: one, job: pick, inputs: {n: item.n}}, {id: tell, run: 'echo {{ steps.pick.nope }} {{ steps.one.title }} {{ steps.one.nope }}'}, {id: gone, job: nope}]}\n---\n"
	want = []string{
		"steps.tell.run step_output_unknown: ops/pick gives no output nope.",
		"steps.one.inputs.n step_job_input: ops/pick has no input n.",
		"steps.one.inputs step_job_required: ops/pick needs count.",
		"steps.tell.run step_output_unknown: ops/pick gives no output nope.",
		"steps.gone.job step_job_missing: no job ops/nope in this workspace.",
	}
	if got := callIssues(t, "ops/flow", loop, texts); strings.Join(got, ";") != strings.Join(want, ";") {
		t.Fatalf("issues = %v", got)
	}
}

// namedJob parses the JOB.md of the job name, as the index names it.
func namedJob(name, md string) (*job.Job, error) {
	j, err := job.ParseBytes(job.Dir(name)+"/JOB.md", []byte(md))
	if j != nil {
		j.Name, j.Owner = name, job.OwnerOf(name)
	}
	return j, err
}

// stepResolver resolves the refs of Job steps over the texts of job files by full name.
type stepResolver map[string]string

func (r stepResolver) StepJob(ref string) (*job.Job, bool) {
	text, ok := r[ref]
	if !ok {
		return nil, false
	}
	j, err := namedJob(ref, text)
	return j, err == nil && j != nil
}

// pickJob declares the input count and the output title.
const pickJob = "---\ninputs:\n  count: {type: integer, required: true, label: Count}\noutputs: {title: {type: string}}\n---\n\nPick {{ count }} errors.\n"

// parseCaller parses the job caller of md. The test fails on a file that does not parse.
func parseCaller(t *testing.T, name, md string) *job.Job {
	t.Helper()
	j, err := namedJob(name, md)
	if err != nil || j.ParseError != "" {
		t.Fatalf("parse %s: %v %s", name, err, j.ParseError)
	}
	return j
}

// callIssues lists the issues of the Job steps of a caller as "path code: message".
func callIssues(t *testing.T, caller, md string, texts map[string]string) []string {
	t.Helper()
	var out []string
	for _, is := range parseCaller(t, caller, md).StepJobIssues(stepResolver(texts)) {
		out = append(out, is.Path+" "+is.Code+": "+is.Message)
	}
	return out
}
