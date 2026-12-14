package workspaces_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/trebi-ai/trebi/internal/githublink"
	"github.com/trebi-ai/trebi/internal/githublink/ghfake"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/routing"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/skills"
	"github.com/trebi-ai/trebi/internal/templates"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

const (
	tplFile = "---\ntitle: Planner\ninputs:\n  - key: tone\n    required: true\n  - key: lang\n    default: en\ndefaults:\n  harness: codex\n---\n\nYou are {{agent_title}}. Use a {{input.tone}} tone.\n"
	tplJob  = "---\ntitle: Weekly\n---\n\nWrite the weekly plan in {{input.tone}} style.\n"
	linkedA = "---\ntitle: Growth lead\ndescription: Test agent.\ntemplate:\n  ref: planner\n  inputs:\n    tone: warm\n---\n\nAsk the CFO first.\n"
	linkedJ = "---\ntemplate: planner/weekly\n---\n\nSkip holidays.\n"
)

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

func TestLinkAgentCreates(t *testing.T) {
	t.Parallel()
	svc, wsID, wsPath := wakeFixture(t, tplOnly())
	ctx := context.Background()
	res, err := svc.LinkAgent(ctx, linkOpts(wsID))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Created || res.Agent.TemplateRef != "planner" || len(res.Jobs) != 1 || len(res.Conflicts) != 0 {
		t.Fatalf("result = %+v", res)
	}
	jb := rowOf(t, svc, wsID, "cmo/weekly")
	if jb.Active || jb.TemplateRef != "planner/weekly" {
		t.Fatalf("job row = %+v", jb)
	}
	if got := readWS(t, wsPath, "agents", "cmo", "weekly", "JOB.md"); !strings.Contains(got, "template: planner/weekly") || !strings.Contains(got, "disabled: true") || !strings.Contains(got, "title: Weekly") {
		t.Fatalf("JOB.md = %q", got)
	}
	// Errors keep the files as they are.
	o := linkOpts(wsID)
	o.Agent, o.Inputs = "other", nil
	var ie *workspaces.InputsError
	if _, err := svc.LinkAgent(ctx, o); !errors.As(err, &ie) || !errors.Is(err, workspaces.ErrInputMissing) {
		t.Fatalf("missing input: %v", err)
	}
	o.Inputs = map[string]string{"tone": "x", "nope": "y"}
	if _, err := svc.LinkAgent(ctx, o); !errors.Is(err, workspaces.ErrInputUndeclared) {
		t.Fatalf("undeclared input: %v", err)
	}
	o.Inputs, o.Ref = map[string]string{"tone": "x"}, "nothing"
	if _, err := svc.LinkAgent(ctx, o); !errors.Is(err, workspaces.ErrTemplateUnknown) {
		t.Fatalf("unknown template: %v", err)
	}
	o.Ref, o.Agent = "planner", "nobody"
	if _, err := svc.LinkAgent(ctx, o); !errors.Is(err, workspaces.ErrNameReserved) {
		t.Fatalf("reserved name: %v", err)
	}
}

func TestLinkCopiesSuggestedTimezone(t *testing.T) {
	t.Parallel()
	files := tplOnly()
	files["templates/planner/jobs/weekly/JOB.md"] = "---\ntitle: Weekly\nsuggested_triggers:\n  - cron: \"0 8 * * 1\"\n    timezone: America/Sao_Paulo\n---\n\nPlan.\n"
	svc, wsID, wsPath := wakeFixture(t, files)
	if _, err := svc.LinkAgent(context.Background(), linkOpts(wsID)); err != nil {
		t.Fatal(err)
	}
	got := readWS(t, wsPath, "agents", "cmo", "weekly", "JOB.md")
	if !strings.Contains(got, "0 8 * * 1") || !strings.Contains(got, "timezone: America/Sao_Paulo") {
		t.Fatalf("JOB.md = %q", got)
	}
}

func TestLinkAgentConflict(t *testing.T) {
	t.Parallel()
	files := tplOnly()
	own := "---\ntitle: Own weekly\n---\n\nMy own text.\n"
	files["agents/cmo/AGENT.md"] = "---\ntitle: Growth lead\ndescription: Test agent.\n---\n\nOld text.\n"
	files["agents/cmo/weekly/JOB.md"] = own
	svc, wsID, wsPath := wakeFixture(t, files)
	ctx := context.Background()
	res, err := svc.LinkAgent(ctx, linkOpts(wsID))
	if err != nil {
		t.Fatal(err)
	}
	if res.Created || len(res.Conflicts) != 1 || res.Conflicts[0] != "weekly" || len(res.Jobs) != 0 {
		t.Fatalf("result = %+v", res)
	}
	if got := readWS(t, wsPath, "agents", "cmo", "weekly", "JOB.md"); !strings.Contains(got, "My own text.") || strings.Contains(got, "template:") {
		t.Fatalf("the own job changed: %q", got)
	}
	// The old text goes away unless the caller keeps it.
	if got := readWS(t, wsPath, "agents", "cmo", "AGENT.md"); strings.Contains(got, "Old text.") || !strings.Contains(got, "ref: planner") {
		t.Fatalf("AGENT.md = %q", got)
	}
	if _, err := svc.LinkAgent(ctx, linkOpts(wsID)); !errors.Is(err, workspaces.ErrAlreadyLinked) {
		t.Fatalf("second link: %v", err)
	}
}

func TestLinkedJobTitleOwn(t *testing.T) {
	t.Parallel()
	svc, wsID, wsPath := wakeFixture(t, linkedFiles(map[string]string{
		"agents/cmo/weekly/JOB.md": "---\ntitle: My plan\ntemplate: planner/weekly\n---\n",
	}))
	ctx := context.Background()
	path := filepath.Join(wsPath, "templates", "planner", "jobs", "weekly", "JOB.md")
	if err := os.WriteFile(path, []byte(strings.Replace(tplJob, "title: Weekly", "title: Renamed", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	j, err := svc.Load(ctx, rowOf(t, svc, wsID, "cmo/weekly"))
	if err != nil {
		t.Fatal(err)
	}
	if j.Title != "My plan" {
		t.Fatalf("title = %q", j.Title)
	}
}

func TestNewTemplateJobOfferedOnce(t *testing.T) {
	t.Parallel()
	svc, wsID, wsPath := wakeFixture(t, tplOnly())
	ctx := context.Background()
	if _, err := svc.LinkAgent(ctx, linkOpts(wsID)); err != nil {
		t.Fatal(err)
	}
	id := rowOf(t, svc, wsID, "cmo").TemplateID
	add := filepath.Join(wsPath, "templates", "planner", "jobs", "monthly", "JOB.md")
	if err := os.MkdirAll(filepath.Dir(add), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(add, []byte("---\ntitle: Monthly\n---\n\nReview the month.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := svc.TemplateChanged(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := rowOf(t, svc, wsID, "cmo/monthly"); got.Active || got.TemplateRef != "planner/monthly" {
		t.Fatalf("offered job = %+v", got)
	}
	// The user deletes the offered job. It does not come back.
	if err := os.RemoveAll(filepath.Join(wsPath, "agents", "cmo", "monthly")); err != nil {
		t.Fatal(err)
	}
	if err := svc.TemplateChanged(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(wsPath, "agents", "cmo", "monthly")); !os.IsNotExist(err) {
		t.Fatalf("the deleted job came back: %v", err)
	}
}

func TestDeletedTemplateJobUnlinks(t *testing.T) {
	t.Parallel()
	svc, wsID, wsPath := wakeFixture(t, linkedFiles(nil))
	ctx := context.Background()
	id := rowOf(t, svc, wsID, "cmo").TemplateID
	if err := os.RemoveAll(filepath.Join(wsPath, "templates", "planner", "jobs", "weekly")); err != nil {
		t.Fatal(err)
	}
	if err := svc.TemplateChanged(ctx, id); err != nil {
		t.Fatal(err)
	}
	got := readWS(t, wsPath, "agents", "cmo", "weekly", "JOB.md")
	if strings.Contains(got, "template: planner/weekly") || !strings.Contains(got, "unlinked_from:") || !strings.Contains(got, "ref: planner/weekly") ||
		!strings.Contains(got, "Write the weekly plan in warm style.") || !strings.Contains(got, "Skip holidays.") {
		t.Fatalf("JOB.md = %q", got)
	}
	if r := rowOf(t, svc, wsID, "cmo/weekly"); r.TemplateRef != "" || r.UnlinkedRef != "planner/weekly" {
		t.Fatalf("row = %+v", r)
	}
}

func TestDeletedWhileDown(t *testing.T) {
	t.Parallel()
	svc, wsID, wsPath := wakeFixture(t, linkedFiles(nil))
	ctx := context.Background()
	if err := os.RemoveAll(filepath.Join(wsPath, "templates", "planner")); err != nil {
		t.Fatal(err)
	}
	ids, err := svc.Templates().SyncAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if err := svc.TemplateChanged(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	for _, rel := range []string{"AGENT.md", "weekly/JOB.md"} {
		got := readWS(t, wsPath, "agents", "cmo", rel)
		if strings.Contains(got, "\ntemplate:") || !strings.Contains(got, "unlinked_from:") {
			t.Fatalf("%s = %q", rel, got)
		}
	}
	if !strings.Contains(readWS(t, wsPath, "agents", "cmo", "AGENT.md"), "You are Growth lead. Use a warm tone.") {
		t.Fatal("the unlinked agent lost the template text")
	}
	if r := rowOf(t, svc, wsID, "cmo"); r.TemplateRef != "" || r.UnlinkedRef != "planner" {
		t.Fatalf("row = %+v", r)
	}
}

func TestUnlinkRelinkJob(t *testing.T) {
	t.Parallel()
	svc, wsID, wsPath := wakeFixture(t, linkedFiles(nil))
	ctx := context.Background()
	if _, err := svc.UnlinkJob(ctx, wsID, "cmo/weekly"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UnlinkJob(ctx, wsID, "cmo/weekly"); !errors.Is(err, workspaces.ErrNotLinked) {
		t.Fatalf("second unlink: %v", err)
	}
	got := readWS(t, wsPath, "agents", "cmo", "weekly", "JOB.md")
	if strings.Contains(got, "template: planner/weekly") || !strings.Contains(got, "unlinked_from:") || !strings.Contains(got, "Write the weekly plan in warm style.") {
		t.Fatalf("unlinked JOB.md = %q", got)
	}
	if err := svc.RelinkJob(ctx, wsID, "cmo/weekly", workspaces.RelinkOpts{MoveToNotes: true}); err != nil {
		t.Fatal(err)
	}
	got = readWS(t, wsPath, "agents", "cmo", "weekly", "JOB.md")
	if !strings.Contains(got, "template: planner/weekly") || strings.Contains(got, "unlinked_from") {
		t.Fatalf("relinked JOB.md = %q", got)
	}
	j, err := svc.Load(ctx, rowOf(t, svc, wsID, "cmo/weekly"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(j.Prompt, "## Notes for this job") || j.Link == nil || !j.Link.Resolved {
		t.Fatalf("prompt = %q, link = %+v", j.Prompt, j.Link)
	}
	if err := svc.RelinkJob(ctx, wsID, "cmo/weekly", workspaces.RelinkOpts{}); !errors.Is(err, workspaces.ErrNotUnlinked) {
		t.Fatalf("relink of a linked job: %v", err)
	}
}

func TestUnlinkRelinkAgent(t *testing.T) {
	t.Parallel()
	svc, wsID, wsPath := wakeFixture(t, linkedFiles(nil))
	ctx := context.Background()
	res, err := svc.UnlinkAgent(ctx, wsID, "cmo")
	if err != nil {
		t.Fatal(err)
	}
	if res.Unlinked == nil || res.Unlinked.Ref != "planner" || len(res.Jobs) != 1 {
		t.Fatalf("result = %+v", res)
	}
	for _, rel := range []string{"AGENT.md", "weekly/JOB.md"} {
		if got := readWS(t, wsPath, "agents", "cmo", rel); !strings.Contains(got, "unlinked_from:") {
			t.Fatalf("%s = %q", rel, got)
		}
	}
	if err := svc.RelinkAgent(ctx, wsID, "cmo", workspaces.RelinkOpts{Jobs: true}); err != nil {
		t.Fatal(err)
	}
	a, jb := rowOf(t, svc, wsID, "cmo"), rowOf(t, svc, wsID, "cmo/weekly")
	if a.TemplateRef != "planner" || a.UnlinkedRef != "" || jb.TemplateRef != "planner/weekly" || jb.UnlinkedRef != "" {
		t.Fatalf("rows = %+v, %+v", a, jb)
	}
	users, err := svc.TemplateUsers(ctx, a.TemplateID)
	if err != nil || len(users.Agents) != 1 || len(users.Jobs) != 1 {
		t.Fatalf("users = %+v, %v", users, err)
	}
}

func TestUninstallUnlinksAndGC(t *testing.T) {
	t.Parallel()
	const name = "installed-planner"
	files := map[string]string{
		"agents/cmo/AGENT.md":      strings.ReplaceAll(linkedA, "ref: planner", "ref: "+name),
		"agents/cmo/weekly/JOB.md": strings.ReplaceAll(linkedJ, "planner/weekly", name+"/weekly"),
	}
	svc, wsID, wsPath := wakeFixture(t, files)
	ctx := context.Background()
	tree := fstest.MapFS{
		"TEMPLATE.md":        {Data: []byte(tplFile)},
		"jobs/weekly/JOB.md": {Data: []byte(tplJob)},
	}
	tpl, err := templates.LoadFS(tree, name)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := templates.Pack(&buf, tree, tpl.Manifest("1.0.0", nil)); err != nil {
		t.Fatal(err)
	}
	chk, err := svc.Templates().CheckSource(ctx, templates.CheckRequest{Data: buf.Bytes(), FileName: name + ".trebi-template"})
	if err != nil {
		t.Fatal(err)
	}
	inst, err := svc.Templates().Import(ctx, templates.ImportOpts{CheckID: chk.ID, Scope: templates.SourceWorkspace, WorkspaceID: wsID})
	if err != nil {
		t.Fatal(err)
	}
	ws, _ := svc.Get(ctx, wsID)
	if err := svc.RebuildIndex(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if r := rowOf(t, svc, wsID, "cmo"); r.TemplateID != inst.ID || r.TemplateRef != name {
		t.Fatalf("agent row after the import: %+v", r)
	}
	if err := svc.TemplateDeleted(ctx, inst.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.Templates().Delete(ctx, templates.Target{Source: templates.SourceInstalled, WorkspaceID: wsID, Name: name}); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"AGENT.md", "weekly/JOB.md"} {
		got := readWS(t, wsPath, "agents", "cmo", rel)
		if strings.Contains(got, "\ntemplate:") || !strings.Contains(got, "unlinked_from:") {
			t.Fatalf("%s = %q", rel, got)
		}
	}
	if _, err := os.Stat(filepath.Join(home.TemplatePackagesDir(), name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("package after the uninstall: %v", err)
	}
	if _, err := svc.Templates().Get(ctx, wsID, templates.SourceInstalled, name); !errors.Is(err, templates.ErrNotFound) {
		t.Fatalf("get after the uninstall: %v", err)
	}
}

const (
	updTplV1 = "---\ntitle: Updater\ninputs:\n  - key: lang\n    default: en\n---\n\nPlan in {{input.lang}}.\n"
	updTplV2 = "---\ntitle: Updater\ninputs:\n  - key: lang\n    default: en\n  - key: tone\n    required: true\n---\n\nPlan in {{input.lang}} with a {{input.tone}} tone.\n"
)

func TestTemplateUpdatePreviewMissing(t *testing.T) {
	svc, gh, files, wsID := updateFixture(t)
	ctx := context.Background()
	tg := templates.Target{Source: templates.SourceInstalled, WorkspaceID: wsID, Name: "updater"}
	if _, err := svc.TemplateUpdatePreview(ctx, tg); !errors.Is(err, templates.ErrNoUpdate) {
		t.Fatalf("no update yet: %v", err)
	}
	pushV2(gh, files)
	if _, err := svc.Templates().CheckUpdates(ctx, templates.Target{}); err != nil {
		t.Fatal(err)
	}
	u, err := svc.TemplateUpdatePreview(ctx, tg)
	if err != nil {
		t.Fatal(err)
	}
	if len(u.Agents) != 1 || u.Agents[0].Agent != "cmo" || u.Agents[0].Jobs != 2 || !slices.Equal(u.Agents[0].Missing, []string{"tone"}) {
		t.Fatalf("agents: %+v", u.Agents)
	}
	if len(u.Changes.Jobs.Added) != 1 || !slices.Equal(u.Changes.Jobs.Removed, []string{"old"}) {
		t.Fatalf("changes: %+v", u.Changes.Jobs)
	}
	if got := rowOf(t, svc, wsID, "cmo").TemplateRev; got != 1 {
		t.Fatalf("the preview changed the revision: %d", got)
	}
}

func TestApplyTemplateUpdateFlow(t *testing.T) {
	svc, gh, files, wsID := updateFixture(t)
	ctx := context.Background()
	tg := templates.Target{Source: templates.SourceInstalled, WorkspaceID: wsID, Name: "updater"}
	ws, err := svc.Get(ctx, wsID)
	if err != nil {
		t.Fatal(err)
	}
	// The old job is on the agent, turned on by the user.
	if err := job.EditFile(filepath.Join(ws.Path, "agents", "cmo", "old", "JOB.md"), map[string]any{"disabled": nil}, nil); err != nil {
		t.Fatal(err)
	}
	pushV2(gh, files)
	if _, err := svc.Templates().CheckUpdates(ctx, templates.Target{}); err != nil {
		t.Fatal(err)
	}
	u, err := svc.TemplateUpdatePreview(ctx, tg)
	if err != nil {
		t.Fatal(err)
	}
	before := rowOf(t, svc, wsID, "cmo")
	oldPkg := filepath.Join(home.TemplatePackagesDir(), "updater")
	values := map[string]map[string]string{wsID + "/cmo": {"tone": "warm"}, wsID + "/nobody": {"tone": "x"}, wsID + "/cmo2": {"x": "y"}}
	tpl, bad, err := svc.ApplyTemplateUpdate(ctx, tg, u.CheckID, values)
	if err != nil {
		t.Fatal(err)
	}
	if tpl.Install.Version != "1.1.0" || tpl.Revision <= 1 {
		t.Fatalf("template: %+v", tpl.Install)
	}
	if len(bad) != 2 || bad[0].Agent != wsID+"/cmo2" || bad[1].Agent != wsID+"/nobody" {
		t.Fatalf("value errors: %+v", bad)
	}
	if got := readWS(t, ws.Path, "agents", "cmo", "AGENT.md"); !strings.Contains(got, "tone: warm") {
		t.Fatalf("AGENT.md = %q", got)
	}
	after := rowOf(t, svc, wsID, "cmo")
	if after.TemplateID != before.TemplateID || after.TemplateRev != tpl.Revision {
		t.Fatalf("agent row: %+v", after)
	}
	if got := rowOf(t, svc, wsID, "cmo/monthly"); got.Active || got.TemplateRef != "updater/monthly" {
		t.Fatalf("new job: %+v", got)
	}
	if got := readWS(t, ws.Path, "agents", "cmo", "old", "JOB.md"); strings.Contains(got, "template: updater/old") || !strings.Contains(got, "unlinked_from:") {
		t.Fatalf("removed job: %q", got)
	}
	vers, _ := os.ReadDir(oldPkg)
	if len(vers) != 1 || !strings.HasPrefix(vers[0].Name(), "1.1.0+g") {
		t.Fatalf("package folders: %v", vers)
	}
}

func TestApplyNeedsTheCheck(t *testing.T) {
	svc, gh, files, wsID := updateFixture(t)
	ctx := context.Background()
	tg := templates.Target{Source: templates.SourceInstalled, WorkspaceID: wsID, Name: "updater"}
	pushV2(gh, files)
	if _, err := svc.Templates().CheckUpdates(ctx, templates.Target{}); err != nil {
		t.Fatal(err)
	}
	u, err := svc.TemplateUpdatePreview(ctx, tg)
	if err != nil {
		t.Fatal(err)
	}
	files["tpl/trebi-template.yaml"] = ghfake.File{Body: "version: 1.2.0\n"}
	gh.Push("acme/upd", "main", files)
	if _, err := svc.Templates().CheckUpdates(ctx, templates.Target{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.ApplyTemplateUpdate(ctx, tg, u.CheckID, nil); !errors.Is(err, templates.ErrCheckExpired) {
		t.Fatalf("apply with an old check: %v", err)
	}
	if got := rowOf(t, svc, wsID, "cmo"); got.TemplateRev != 1 {
		t.Fatalf("a refused apply changed the agent: %+v", got)
	}
}

// updateFixture installs a link template and links the agent cmo to it.
func updateFixture(t *testing.T) (*workspaces.Service, *ghfake.Server, map[string]ghfake.File, string) {
	t.Helper()
	svc, wsID, _ := wakeFixture(t, map[string]string{"notes.md": "x\n"})
	gh := ghfake.New()
	t.Cleanup(gh.Close)
	svc.Templates().WithSources(templates.Sources{GitHub: githublink.NewClient(nil, gh.API.URL, nil)})
	files := map[string]ghfake.File{
		"tpl/TEMPLATE.md":         {Body: updTplV1},
		"tpl/jobs/weekly/JOB.md":  {Body: "---\ntitle: Weekly\n---\n\nWrite the weekly plan.\n"},
		"tpl/jobs/old/JOB.md":     {Body: "---\ntitle: Old\n---\n\nOld work.\n"},
		"tpl/trebi-template.yaml": {Body: "version: 1.0.0\n"},
	}
	gh.Push("acme/upd", "main", files)
	ctx := context.Background()
	if _, err := svc.Templates().Import(ctx, templates.ImportOpts{URL: "acme/upd/tpl@main", Scope: templates.SourceWorkspace, WorkspaceID: wsID, Name: "updater"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.LinkAgent(ctx, workspaces.LinkOpts{WorkspaceID: wsID, Agent: "cmo", Ref: "updater", Title: "Growth lead", Description: "Test agent."}); err != nil {
		t.Fatal(err)
	}
	return svc, gh, files, wsID
}

func pushV2(gh *ghfake.Server, files map[string]ghfake.File) {
	files["tpl/TEMPLATE.md"] = ghfake.File{Body: updTplV2}
	files["tpl/jobs/monthly/JOB.md"] = ghfake.File{Body: "---\ntitle: Monthly\n---\n\nReview the month.\n"}
	delete(files, "tpl/jobs/old/JOB.md")
	files["tpl/trebi-template.yaml"] = ghfake.File{Body: "version: 1.1.0\n"}
	gh.Push("acme/upd", "main", files)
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

func readWS(t *testing.T, wsPath string, rel ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(append([]string{wsPath}, rel...)...))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func tplOnly() map[string]string {
	return map[string]string{
		"templates/planner/TEMPLATE.md":        tplFile,
		"templates/planner/jobs/weekly/JOB.md": tplJob,
	}
}

func linkOpts(wsID string) workspaces.LinkOpts {
	return workspaces.LinkOpts{
		WorkspaceID: wsID, Agent: "cmo", Ref: "planner", Title: "Growth lead", Description: "Test agent.",
		Inputs: map[string]string{"tone": "warm"},
	}
}

func TestLinkSeedsJobMemory(t *testing.T) {
	t.Parallel()
	files := tplOnly()
	files["templates/planner/jobs/weekly/JOB.md"] = "---\ntitle: Weekly\nmemory: true\n---\n\nPlan.\n"
	files["templates/planner/jobs/daily/JOB.md"] = "---\ntitle: Daily\nmemory: false\n---\n\nCheck.\n"
	svc, wsID, wsPath := wakeFixture(t, files)
	ctx := context.Background()
	if _, err := svc.LinkAgent(ctx, linkOpts(wsID)); err != nil {
		t.Fatal(err)
	}
	if got := readWS(t, wsPath, "agents", "cmo", "weekly", "JOB.md"); !strings.Contains(got, "memory: true") {
		t.Fatalf("weekly JOB.md = %q", got)
	}
	if _, err := os.Stat(filepath.Join(wsPath, "agents", "cmo", "weekly", "MEMORY.md")); err != nil {
		t.Fatalf("weekly MEMORY.md: %v", err)
	}
	if got := readWS(t, wsPath, "agents", "cmo", "daily", "JOB.md"); strings.Contains(got, "memory") {
		t.Fatalf("daily JOB.md = %q", got)
	}
	if _, err := os.Stat(filepath.Join(wsPath, "agents", "cmo", "daily", "MEMORY.md")); !os.IsNotExist(err) {
		t.Fatalf("daily MEMORY.md: %v", err)
	}
	// A job that the template adds later gets its memory too.
	id := rowOf(t, svc, wsID, "cmo").TemplateID
	add := filepath.Join(wsPath, "templates", "planner", "jobs", "monthly", "JOB.md")
	if err := os.MkdirAll(filepath.Dir(add), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(add, []byte("---\ntitle: Monthly\nmemory: true\n---\n\nReview.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A later change to memory: false does not reach the linked job.
	weekly := filepath.Join(wsPath, "templates", "planner", "jobs", "weekly", "JOB.md")
	if err := os.WriteFile(weekly, []byte("---\ntitle: Weekly\nmemory: false\n---\n\nPlan.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := svc.TemplateChanged(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := readWS(t, wsPath, "agents", "cmo", "monthly", "JOB.md"); !strings.Contains(got, "memory: true") {
		t.Fatalf("monthly JOB.md = %q", got)
	}
	if _, err := os.Stat(filepath.Join(wsPath, "agents", "cmo", "monthly", "MEMORY.md")); err != nil {
		t.Fatalf("monthly MEMORY.md: %v", err)
	}
	if got := readWS(t, wsPath, "agents", "cmo", "weekly", "JOB.md"); !strings.Contains(got, "memory: true") {
		t.Fatalf("weekly JOB.md after the change = %q", got)
	}
	j, err := svc.Load(ctx, rowOf(t, svc, wsID, "cmo/weekly"))
	if err != nil || !j.Memory {
		t.Fatalf("loaded weekly memory = %v, %v", j != nil && j.Memory, err)
	}
}

func TestUnlinkRelinkKeepsJobMemory(t *testing.T) {
	t.Parallel()
	files := tplOnly()
	files["templates/planner/jobs/weekly/JOB.md"] = "---\ntitle: Weekly\nmemory: true\n---\n\nPlan.\n"
	svc, wsID, wsPath := wakeFixture(t, files)
	ctx := context.Background()
	if _, err := svc.LinkAgent(ctx, linkOpts(wsID)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UnlinkJob(ctx, wsID, "cmo/weekly"); err != nil {
		t.Fatal(err)
	}
	if err := svc.RelinkJob(ctx, wsID, "cmo/weekly", workspaces.RelinkOpts{MoveToNotes: true}); err != nil {
		t.Fatal(err)
	}
	if got := readWS(t, wsPath, "agents", "cmo", "weekly", "JOB.md"); !strings.Contains(got, "memory: true") || !strings.Contains(got, "template: planner/weekly") {
		t.Fatalf("JOB.md = %q", got)
	}
	if _, err := os.Stat(filepath.Join(wsPath, "agents", "cmo", "weekly", "MEMORY.md")); err != nil {
		t.Fatalf("MEMORY.md: %v", err)
	}
}

func TestLinkJobFollowsTemplateJobHarness(t *testing.T) {
	t.Parallel()
	files := tplOnly()
	files["templates/planner/jobs/weekly/JOB.md"] = "---\ntitle: Weekly\nharness:\n  name: claude\n  effort: high\n---\n\nPlan.\n"
	svc, wsID, _ := wakeFixture(t, files)
	ctx := context.Background()
	if _, err := svc.LinkAgent(ctx, linkOpts(wsID)); err != nil {
		t.Fatal(err)
	}
	j, err := svc.Load(ctx, rowOf(t, svc, wsID, "cmo/weekly"))
	if err != nil {
		t.Fatal(err)
	}
	c := j.Choice(svc.OwnerKit(ctx, wsID, "cmo/weekly"))
	if c.Harness != "claude" || c.HarnessSource != job.ChoiceTemplate || c.Effort != "high" || c.EffortSource != job.ChoiceTemplate {
		t.Fatalf("choice = %+v", c)
	}
}
