package workspaces_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/routing"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/skills"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

const (
	tplFile = "---\ntitle: Planner\ninputs:\n  - key: tone\n    required: true\n  - key: lang\n    default: en\ndefaults:\n  harness: codex\n---\n\nYou are {{agent_title}}. Use a {{input.tone}} tone.\n"
	tplJob  = "---\ntitle: Weekly\n---\n\nWrite the weekly plan in {{input.tone}} style.\n"
	linkedA = "---\ntitle: Growth lead\ndescription: Test agent.\ntemplate:\n  ref: planner\n  inputs:\n    tone: warm\n---\n\nAsk the CFO first.\n"
	linkedJ = "---\ntemplate: planner/weekly\n---\n\nSkip holidays.\n"
)

func linkedFiles(extra map[string]string) map[string]string {
	files := map[string]string{
		"templates/planner/TEMPLATE.md":        tplFile,
		"templates/planner/jobs/weekly/JOB.md": tplJob,
		"agents/cmo/AGENT.md":                  linkedA,
		"agents/cmo/weekly/JOB.md":             linkedJ,
	}
	for k, v := range extra {
		files[k] = v
	}
	return files
}

func rowOf(t *testing.T, svc *workspaces.Service, wsID, name string) workspaces.JobRow {
	t.Helper()
	rows, err := svc.ListJobs(context.Background(), wsID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("no row %q in %v", name, rows)
	return workspaces.JobRow{}
}

func TestIndexHarnessFromTemplate(t *testing.T) {
	t.Parallel()
	svc, wsID, wsPath := wakeFixture(t, linkedFiles(nil))
	agent, jb := rowOf(t, svc, wsID, "cmo"), rowOf(t, svc, wsID, "cmo/weekly")
	if agent.Harness != "codex" || agent.HarnessSource != job.ChoiceTemplate || agent.TemplateRef != "planner" || agent.TemplateID == "" || agent.TemplateRev != 1 {
		t.Fatalf("agent row = %+v", agent)
	}
	// The job has no own harness, and the agent takes the template default.
	if jb.TemplateRef != "planner/weekly" || jb.OwnerTemplateID != agent.TemplateID {
		t.Fatalf("job row = %+v", jb)
	}
	// An own harness on the agent wins, and the index keeps it empty on the job.
	own := strings.Replace(linkedA, "description: Test agent.", "description: Test agent.\nharness: claude", 1)
	if err := os.WriteFile(filepath.Join(wsPath, "agents", "cmo", "AGENT.md"), []byte(own), 0o644); err != nil {
		t.Fatal(err)
	}
	ws, _ := svc.Get(context.Background(), wsID)
	if err := svc.RebuildIndex(context.Background(), ws); err != nil {
		t.Fatal(err)
	}
	if got := rowOf(t, svc, wsID, "cmo"); got.Harness != "claude" || got.HarnessSource == job.ChoiceTemplate {
		t.Fatalf("agent row with own harness = %+v", got)
	}
}

func TestLoadComposesJobPrompt(t *testing.T) {
	t.Parallel()
	svc, wsID, _ := wakeFixture(t, linkedFiles(nil))
	j, err := svc.Load(context.Background(), rowOf(t, svc, wsID, "cmo/weekly"))
	if err != nil {
		t.Fatal(err)
	}
	want := "Write the weekly plan in warm style.\n\n## Notes for this job\n\nSkip holidays."
	if !strings.Contains(j.Prompt, want) || strings.Contains(j.Prompt, "Ask the CFO first.") {
		t.Fatalf("prompt = %q", j.Prompt)
	}
	if j.Link == nil || !j.Link.Resolved || j.Link.Revision != 1 {
		t.Fatalf("link = %+v", j.Link)
	}
}

func TestComposeAgentWakeLinked(t *testing.T) {
	t.Parallel()
	svc, wsID, _ := wakeFixture(t, linkedFiles(nil))
	got, err := svc.ComposeWakePrompt(context.Background(), runs.WakeScope{WorkspaceID: wsID, Kind: "agent", Name: "cmo"}, runs.WakeOpts{Message: "go"})
	if err != nil {
		t.Fatal(err)
	}
	assertWake(t, got, []string{"# Instructions", "You are Growth lead. Use a warm tone.", "## Notes for this agent", "Ask the CFO first.", "- cmo/weekly kind=job harness=codex"}, []string{"{{input.tone}}"})
}

func TestTemplateEditReachesNextLoad(t *testing.T) {
	t.Parallel()
	svc, wsID, wsPath := wakeFixture(t, linkedFiles(nil))
	row := rowOf(t, svc, wsID, "cmo/weekly")
	path := filepath.Join(wsPath, "templates", "planner", "jobs", "weekly", "JOB.md")
	if err := os.WriteFile(path, []byte(strings.Replace(tplJob, "weekly plan", "monthly plan", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	j, err := svc.Load(context.Background(), row)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(j.Prompt, "monthly plan") || j.Link.Revision != 2 {
		t.Fatalf("prompt = %q, revision = %d", j.Prompt, j.Link.Revision)
	}
}

func TestMismatchParseError(t *testing.T) {
	t.Parallel()
	svc, wsID, _ := wakeFixture(t, linkedFiles(map[string]string{
		"agents/cmo/weekly/JOB.md": "---\ntemplate: other/weekly\n---\n\nNotes.\n",
	}))
	if got := rowOf(t, svc, wsID, "cmo/weekly").ParseError; !strings.HasPrefix(got, "template_mismatch:") {
		t.Fatalf("parse error = %q", got)
	}
	svc, wsID, _ = wakeFixture(t, linkedFiles(map[string]string{"agents/cmo/weekly/JOB.md": "---\ntemplate: planner/nope\n---\n"}))
	if got := rowOf(t, svc, wsID, "cmo/weekly").ParseError; !strings.HasPrefix(got, "template_job_unknown:") {
		t.Fatalf("parse error = %q", got)
	}
	svc, wsID, _ = wakeFixture(t, map[string]string{"agents/cmo/AGENT.md": linkedA})
	if got := rowOf(t, svc, wsID, "cmo").ParseError; !strings.HasPrefix(got, "template_unknown:") {
		t.Fatalf("parse error = %q", got)
	}
}

func TestMissingInputNotParseError(t *testing.T) {
	t.Parallel()
	nolink := strings.Replace(linkedA, "  inputs:\n    tone: warm\n", "", 1)
	svc, wsID, _ := wakeFixture(t, linkedFiles(map[string]string{"agents/cmo/AGENT.md": nolink}))
	row := rowOf(t, svc, wsID, "cmo")
	if row.ParseError != "" {
		t.Fatalf("parse error = %q", row.ParseError)
	}
	use, err := svc.TemplateFor(context.Background(), row.ID)
	var te *runs.TemplateError
	if use != nil || !errors.As(err, &te) || te.Code != job.CodeTemplateInputMissing {
		t.Fatalf("use = %+v, err = %v", use, err)
	}
	if !strings.Contains(te.Message, "tone") {
		t.Fatalf("message = %q", te.Message)
	}
}

func TestInputDefaultNotRendered(t *testing.T) {
	t.Parallel()
	files := linkedFiles(map[string]string{
		"templates/planner/TEMPLATE.md": strings.Replace(tplFile, "Use a {{input.tone}} tone.", "Use a {{input.tone}} tone in {{input.lang}}.", 1),
	})
	svc, wsID, _ := wakeFixture(t, files)
	j, err := svc.Load(context.Background(), rowOf(t, svc, wsID, "cmo"))
	if err != nil {
		t.Fatal(err)
	}
	// Only a saved value renders. The default of lang stays out.
	if !strings.Contains(j.Prompt, "Use a warm tone in .") {
		t.Fatalf("prompt = %q", j.Prompt)
	}
}

func TestRouteTargetsLinkedJob(t *testing.T) {
	t.Parallel()
	svc, wsID, _ := wakeFixture(t, linkedFiles(map[string]string{
		"templates/planner/jobs/weekly/JOB.md": "---\ntitle: Weekly\n---\n\nWrite {{input.tone}}.\n",
	}))
	targets, err := svc.RouteTargets(context.Background(), wsID)
	if err != nil {
		t.Fatal(err)
	}
	var tg routing.Target
	for name, v := range targets {
		if strings.HasSuffix(name, "weekly") {
			tg = v
		}
	}
	if tg.Job == nil || !strings.Contains(tg.Job.Prompt, "Write warm.") {
		t.Fatalf("job = %+v", tg.Job)
	}
}

func TestSkillOwnerTemplate(t *testing.T) {
	t.Parallel()
	svc, wsID, wsPath := wakeFixture(t, linkedFiles(nil))
	agent := rowOf(t, svc, wsID, "cmo")
	o, err := svc.SkillOwner(context.Background(), skills.ScopeTemplate, agent.TemplateID)
	if err != nil {
		t.Fatal(err)
	}
	if o.Dir != filepath.Join(wsPath, "templates", "planner") || o.WorkspaceID != wsID || o.TemplateID != agent.TemplateID {
		t.Fatalf("owner = %+v", o)
	}
	a, err := svc.SkillOwner(context.Background(), skills.ScopeAgent, agent.ID)
	if err != nil || a.TemplateID != agent.TemplateID {
		t.Fatalf("agent owner = %+v, %v", a, err)
	}
	jo, err := svc.SkillOwner(context.Background(), skills.ScopeJob, rowOf(t, svc, wsID, "cmo/weekly").ID)
	if err != nil || jo.TemplateID != agent.TemplateID {
		t.Fatalf("job owner = %+v, %v", jo, err)
	}
	all, err := svc.SkillOwners(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, o := range all {
		found = found || (o.Kind == skills.ScopeTemplate && o.ID == agent.TemplateID)
	}
	if !found {
		t.Fatalf("owners = %+v", all)
	}
}
