package job_test

import (
	"testing"

	"github.com/trebi-ai/trebi/internal/job"
)

func TestReportIssues(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, prompt, followup string
		want                   []string
	}{
		{name: "html file", prompt: "Run trebi email send --to a@b.c --html-file out.html.", want: []string{"prompt"}},
		{name: "html flag", prompt: "trebi email send --subject x --html \"<p>hi</p>\"", want: []string{"prompt"}},
		{name: "html file on a later line", prompt: "- Body: send `/tmp/d.html` with `--html-file` and no `--text`.", want: []string{"prompt"}},
		{name: "inbox-cli", prompt: "Mail it with inbox-cli send --to a@b.c.", want: []string{"prompt"}},
		{name: "by hand", prompt: "Write clean, Gmail-safe HTML by hand.", want: []string{"prompt"}},
		{name: "write the mail to a file", prompt: "Write the email to /tmp/digest.html.", want: []string{"prompt"}},
		{name: "email HTML", prompt: "The script writes the full email HTML.", want: []string{"prompt"}},
		{name: "email as html", prompt: "Email the digest as HTML to `a@b.c`.", want: []string{"prompt"}},
		{name: "html email", prompt: "Send one HTML email each week.", want: []string{"prompt"}},
		{name: "continuation", prompt: "Check the list.", followup: "Write the HTML of the email again.", want: []string{"continue_prompt"}},
		{name: "both", prompt: "inbox-cli send", followup: "inbox-cli send", want: []string{"prompt", "continue_prompt"}},
		{name: "artifact send", prompt: "trebi artifact put weekly --data data.json\ntrebi email send --artifact weekly"},
		{name: "server-rendered", prompt: "WebFetch is only for plain server-rendered HTML pages (the Tier 1/2 portals listed below)."},
		{name: "html in another sentence", prompt: "Write a short summary. The page is server-rendered HTML."},
		{name: "html format of a render", prompt: "trebi artifact render weekly --format html --out weekly.html"},
		{name: "html element flag", prompt: "Use the --html5 parser."},
		{name: "rewrite", prompt: "Rewrite the HTML of the email."},
		{name: "html page", prompt: "1. Write an HTML report to `./reports/<host>-health.html`. Keep it clean. Send one short email when a host is down."},
		{name: "rule against hand html", prompt: "The report layout is fixed. Do not write HTML or Markdown for the email."},
		{name: "never use the html flag", prompt: "Never use --html-file. Run trebi email send --artifact weekly."},
		{name: "negation and a real send", prompt: "Do not write HTML by hand. Then send /tmp/x.html with --html-file.", want: []string{"prompt"}},
		{name: "html field of a draft", prompt: "Save a reply draft in Gmail.\n- Write the body as HTML in the `html` field."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			j := job.Job{Prompt: c.prompt, ContinuePrompt: c.followup}
			got := j.ReportIssues()
			if len(got) != len(c.want) {
				t.Fatalf("issues = %+v, want paths %v", got, c.want)
			}
			for i, is := range got {
				if is.Path != c.want[i] || is.Code != job.CodeEmailHTMLByHand || is.Severity != job.SeverityWarning {
					t.Fatalf("issue %d = %+v, want path %s", i, is, c.want[i])
				}
			}
			if len(c.want) > 0 && len(j.Issues(false).Messages(job.SeverityWarning)) == 0 {
				t.Fatal("Issues does not list the warning")
			}
		})
	}
}
