package job_test

import (
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/job"
)

const outputsYAML = `---
outputs:
  severity: {type: string, required: true, enum: [none, low, high]}
  count: {type: number, min: 1, max: 5}
  ok: {type: boolean}
---
Triage the alert.
`

func TestOutputsParse(t *testing.T) {
	t.Parallel()
	j, err := job.ParseBytes("agents/ops/triage/JOB.md", []byte(outputsYAML))
	if err != nil || j.ParseError != "" {
		t.Fatalf("parse: %v %s", err, j.ParseError)
	}
	if got := strings.Join(j.Outputs.Names(), ","); got != "severity,count,ok" {
		t.Fatalf("outputs = %q, want the file order severity,count,ok", got)
	}
	severity, _ := j.Outputs.Get("severity")
	count, _ := j.Outputs.Get("count")
	ok, _ := j.Outputs.Get("ok")
	if !severity.Required || strings.Join(severity.Enum, ",") != "none,low,high" || count.Min == nil || *count.Min != 1 ||
		count.Max == nil || *count.Max != 5 || ok.Type != job.InputBoolean || severity.Default != nil {
		t.Fatalf("outputs = %+v", j.Outputs)
	}
	if is := j.Issues(false).Err(); is != nil {
		t.Fatalf("issues: %+v", is)
	}
}

func TestOutputsRefuseDefault(t *testing.T) {
	t.Parallel()
	j, err := job.ParseBytes("agents/ops/triage/JOB.md", []byte("---\noutputs: {severity: {type: string, default: low}}\n---\nTriage.\n"))
	if err != nil || j.ParseError != "" {
		t.Fatalf("parse: %v %s", err, j.ParseError)
	}
	var got []string
	for _, is := range j.Issues(false) {
		got = append(got, is.Path+" "+is.Code+"/"+is.Severity)
	}
	if strings.Join(got, ";") != "outputs.severity.default input_invalid/error" {
		t.Fatalf("issues = %v", got)
	}
}

func TestOutputsRefusedInAgentFile(t *testing.T) {
	t.Parallel()
	j, err := job.ParseBytes("agents/ops/AGENT.md", []byte("---\noutputs: {severity: {type: string}}\n---\nKeep the repository healthy.\n"))
	if err == nil || !strings.Contains(err.Error(), "outputs: belongs in a JOB.md") || j.ParseError == "" {
		t.Fatalf("err %v, parse error %q", err, j.ParseError)
	}
	// An AGENT.md that declares no outputs parses.
	if a, err := job.ParseBytes("agents/ops/AGENT.md", []byte("---\nharness: claude\n---\nKeep the repository healthy.\n")); err != nil || a.Outputs != nil {
		t.Fatalf("an agent with no outputs: %v %+v", err, a.Outputs)
	}
}

func TestIssuesOutputSource(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		fm   string
		want bool
	}{
		{"no step gives it", "runtime: steps\noutputs: {title: {type: string, required: true}}\nsteps:\n  - {id: a, run: echo hi}\n", true},
		{"a command step gives it", "runtime: steps\noutputs: {title: {type: string, required: true}}\nsteps:\n  - {id: a, run: echo hi, outputs: {title: {type: string}}}\n", false},
		{"a prompt step gives it", "runtime: steps\noutputs: {title: {type: string, required: true}}\nsteps:\n  - {id: a, prompt: Summarize., outputs: {title: {type: string}}}\n", false},
		{"a job step gives it", "runtime: steps\noutputs: {title: {type: string, required: true}}\nsteps:\n  - {id: a, job: digest}\n", false},
		{"a prompt job gives it", "outputs: {title: {type: string, required: true}}\n", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			j, err := job.ParseBytes("agents/ops/digest/JOB.md", []byte("---\n"+tc.fm+"---\nRun.\n"))
			if err != nil || j.ParseError != "" {
				t.Fatalf("parse: %v %s", err, j.ParseError)
			}
			var got []string
			for _, is := range j.Issues(false) {
				if is.Code == job.CodeOutputSource {
					got = append(got, is.Path+" "+is.Code+"/"+is.Severity+": "+is.Message)
				}
			}
			if tc.want && strings.Join(got, ";") != "outputs.title output_source/error: no step gives this output" {
				t.Fatalf("output_source issues = %v", got)
			}
			if !tc.want && len(got) != 0 {
				t.Fatalf("unexpected output_source issues %v", got)
			}
		})
	}
}

func TestOutputsFromStepsLastWins(t *testing.T) {
	t.Parallel()
	spec := job.Outputs{{Name: "title", Type: job.InputString}, {Name: "size", Type: job.InputInteger}}
	got := spec.FromSteps([]job.StepValues{
		{StepID: "a", Values: map[string]any{"title": "first", "size": 1, "extra": "dropped"}},
		{StepID: "b", Values: map[string]any{"title": "second"}},
	})
	if len(got) != 2 || got["title"] != "second" || got["size"] != 1 {
		t.Fatalf("outputs = %v, want the title of the later step and the size of the first", got)
	}
}

func TestOutputsText(t *testing.T) {
	t.Parallel()
	spec := job.Outputs{
		{Name: "severity", Type: job.InputString, Required: true, Enum: []string{"none", "low", "high"}, Help: "How urgent it is"},
		{Name: "title", Type: job.InputString, Required: true},
		{Name: "count", Type: job.InputInteger, Min: ptr(1), Max: ptr(5)},
		{Name: "ok", Type: job.InputBoolean},
		{Name: "notes", Type: job.InputString, Format: job.FormatMultiline},
	}
	want := "- severity: string, required, one of none, low, high — How urgent it is\n" +
		"- title: string, required\n" +
		"- count: integer, at least 1, at most 5\n" +
		"- ok: boolean\n" +
		"- notes: string, multiline"
	if got := spec.Text(); got != want {
		t.Fatalf("Text =\n%s\nwant\n%s", got, want)
	}
}

func ptr(f float64) *float64 { return &f }
