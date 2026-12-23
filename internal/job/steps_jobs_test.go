package job_test

import (
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/job"
)

func TestResolveStepRef(t *testing.T) {
	t.Parallel()
	cases := map[[2]string]string{
		{"ops/flow", "pick"}:      "ops/pick",
		{"ops/flow", "b/pick"}:    "b/pick",
		{"ops/flow", "x/y/z"}:     "x/y/z",
		{"/root", "pick"}:         "pick",
		{"ops/flow", "pick/file"}: "pick/file",
	}
	for in, want := range cases {
		if got := job.ResolveStepRef(in[0], in[1]); got != want {
			t.Errorf("ResolveStepRef(%q, %q) = %q, want %q", in[0], in[1], got, want)
		}
	}
}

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

// TestStepJobIssuesAgentRef: a ref that names an agent finds no job.
func TestStepJobIssuesAgentRef(t *testing.T) {
	t.Parallel()
	for _, ref := range []string{"ops", "/ops"} {
		got := callIssues(t, "ops/flow", "---\nruntime: steps\nsteps:\n  - {id: pick, job: "+ref+"}\n---\n", stepResolver{})
		if len(got) != 1 || !strings.Contains(got[0], "step_job_missing") {
			t.Fatalf("ref %s: %v", ref, got)
		}
	}
}

// TestStepJobIssuesSelf: a job cannot call itself, by a short ref or by its full name.
func TestStepJobIssuesSelf(t *testing.T) {
	t.Parallel()
	for _, ref := range []string{"flow", "ops/flow"} {
		md := "---\nruntime: steps\nsteps:\n  - {id: pick, job: " + ref + "}\n---\n"
		got := callIssues(t, "ops/flow", md, map[string]string{"ops/flow": md})
		if len(got) != 1 || got[0] != "steps.pick.job step_job_self: a job cannot call itself." {
			t.Fatalf("ref %s: %v", ref, got)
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

// TestStepJobIssuesOtherAgent: a job of another agent of the same workspace is a valid call (U2).
func TestStepJobIssuesOtherAgent(t *testing.T) {
	t.Parallel()
	md := "---\nruntime: steps\nsteps:\n  - {id: pick, job: b/pick, inputs: {count: 3}}\n  - {id: tell, run: 'echo {{ steps.pick.title }}'}\n---\n"
	if got := callIssues(t, "ops/flow", md, map[string]string{"b/pick": pickJob}); len(got) != 0 {
		t.Fatalf("issues = %v", got)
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
	bad := "---\nruntime: steps\nsteps:\n  - {id: pick, job: pick, inputs: {count: 3}}\n  - {id: tell, run: 'echo {{ steps.pick.nope }}'}\n  - {id: later, prompt: 'Say {{ steps.pick.nope }}', inputs: {x: steps.pick.nope}}\n---\n"
	want := []string{
		"steps.tell.run step_output_unknown: ops/pick gives no output nope.",
		"steps.later.prompt step_output_unknown: ops/pick gives no output nope.",
		"steps.later.inputs.x step_output_unknown: ops/pick gives no output nope.",
	}
	if got := callIssues(t, "ops/flow", bad, texts); strings.Join(got, ";") != strings.Join(want, ";") {
		t.Fatalf("issues = %v", got)
	}
}

// TestStepJobIssuesOutputSource: a job output that only a Job step could give
// needs a called job that declares it.
func TestStepJobIssuesOutputSource(t *testing.T) {
	t.Parallel()
	md := "---\nruntime: steps\noutputs: {title: {type: string}}\nsteps:\n  - {id: pick, job: pick, inputs: {count: 3}}\n---\n"
	if got := callIssues(t, "ops/flow", md, map[string]string{"ops/pick": pickJob}); len(got) != 0 {
		t.Fatalf("a called job that gives the output: %v", got)
	}
	plain := "---\ninputs:\n  count: {type: integer, required: true}\n---\nGo.\n"
	if got := callIssues(t, "ops/flow", md, map[string]string{"ops/pick": plain}); strings.Join(got, ";") != "outputs.title output_source: no step gives this output" {
		t.Fatalf("a called job that gives no output: %v", got)
	}
	// Two Job steps: one called job that gives the output is enough.
	two := "---\nruntime: steps\noutputs: {title: {type: string}}\nsteps:\n  - {id: pick, job: pick, inputs: {count: 3}}\n  - {id: other, job: ops/other}\n---\n"
	if got := callIssues(t, "ops/flow", two, map[string]string{"ops/pick": pickJob, "ops/other": "---\n---\nGo.\n"}); len(got) != 0 {
		t.Fatalf("two Job steps: %v", got)
	}
}

// TestStepCallIssues: the issues of one Job step of a caller leave the other
// Job step out.
func TestStepCallIssues(t *testing.T) {
	t.Parallel()
	md := "---\nruntime: steps\nsteps:\n  - {id: pick, job: pick}\n  - {id: other, job: ops/other}\n  - {id: tell, run: 'echo {{ steps.pick.title }} {{ steps.other.size }}'}\n---\n"
	j := parseCaller(t, "ops/flow", md)
	res := stepResolver(map[string]string{"ops/pick": pickJob, "ops/other": "---\n---\nGo.\n"})
	first := j.StepCallIssues(res, 0)
	if len(first) != 1 || first[0].Code != job.CodeStepJobRequired {
		t.Fatalf("issues of pick: %+v", first)
	}
	second := j.StepCallIssues(res, 1)
	if len(second) != 1 || second[0].Path != "steps.tell.run" || second[0].Message != "ops/other gives no output size." {
		t.Fatalf("issues of other: %+v", second)
	}
	if all := j.StepJobIssues(res); len(all) != 2 {
		t.Fatalf("all issues: %+v", all)
	}
	for _, i := range []int{-1, 2, 3} {
		if got := j.StepCallIssues(res, i); got != nil {
			t.Fatalf("step %d: %+v", i, got)
		}
	}
}

// TestStepJobIssuesBrokenTarget: a called job whose file does not parse is
// no job for its caller. The first issue names the first line of the error
// of that file. The step gets no issue about its inputs, and a later step
// none about the output that it reads.
func TestStepJobIssuesBrokenTarget(t *testing.T) {
	t.Parallel()
	md := "---\nruntime: steps\noutputs: {title: {type: string}}\nsteps:\n  - {id: pick, job: pick, inputs: {count: 3}}\n  - {id: tell, run: 'echo {{ steps.pick.title }}'}\n---\n"
	got := parseCaller(t, "ops/flow", md).StepJobIssues(brokenTarget{})
	if len(got) == 0 || got[0].Code != job.CodeStepJobMissing || got[0].Path != "steps.pick.job" ||
		got[0].Message != "ops/pick has an error in its file: outputs: belongs in a JOB.md" {
		t.Fatalf("issues = %+v", got)
	}
	for _, is := range got[1:] {
		if strings.HasPrefix(is.Path, "steps.") {
			t.Fatalf("an issue of a step after a broken target: %+v", is)
		}
	}
}

// TestStepJobIssuesNilResolver: with no resolver a Job step gives no issue,
// and the outputs of a Job step are not checked at the step level.
func TestStepJobIssuesNilResolver(t *testing.T) {
	t.Parallel()
	j := parseCaller(t, "ops/flow", "---\nruntime: steps\noutputs: {title: {type: string}}\nsteps:\n  - {id: pick, job: pick}\n  - {id: tell, run: 'echo {{ steps.pick.nope }}'}\n---\n")
	if got := j.StepJobIssues(nil); got != nil {
		t.Fatalf("issues = %+v", got)
	}
	for _, is := range j.Issues(false) {
		if is.Code == job.CodeStepOutputUnknown || strings.HasPrefix(is.Code, "step_job") {
			t.Fatalf("an issue of a Job step without a resolver: %+v", is)
		}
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

// brokenTarget resolves each ref to a job whose file does not parse, as the
// index of a workspace holds it.
type brokenTarget struct{}

func (brokenTarget) StepJob(ref string) (*job.Job, bool) {
	return &job.Job{Name: ref, Owner: job.OwnerOf(ref), ParseError: "outputs: belongs in a JOB.md\ninputs: belongs in a JOB.md"}, true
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
