package templates

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/trebi-ai/trebi/internal/githublink"
	"github.com/trebi-ai/trebi/internal/githublink/ghfake"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
)

const (
	linkTplV2 = "---\ntitle: Weekly\ndescription: A weekly template.\ninputs:\n  - key: tone\n    required: true\n---\n\nPlan the week. Use a {{input.tone}} tone.\n"
	linkJobV2 = "---\ntitle: Brief\nsuggested_triggers:\n  - every: 12h\n---\n\nWrite the brief.\n"
)

// linkEnv has a ghfake repository with one template folder, installed from a
// branch link for all workspaces.
type linkEnv struct {
	*env
	gh    *ghfake.Server
	files map[string]ghfake.File
	sha   string
}

// push stores a new head with the given changes (an empty body removes the file).
func (e *linkEnv) push(changes map[string]string) string {
	for k, v := range changes {
		if v == "" {
			delete(e.files, k)
			continue
		}
		e.files[k] = ghfake.File{Body: v}
	}
	e.sha = e.gh.Push("acme/pack", "main", e.files)
	return e.sha
}

func (e *linkEnv) install(t *testing.T) Install {
	t.Helper()
	row, err := e.st.TemplateInstall(context.Background(), "", "tpl")
	if err != nil {
		t.Fatal(err)
	}
	return installOf(*row)
}

func TestLinkUpdateCheckRecordsOnce(t *testing.T) {
	e := newLinkEnv(t)
	ctx := context.Background()
	res, err := e.svc.CheckUpdates(ctx, Target{})
	if err != nil || len(res) != 0 {
		t.Fatalf("current: %v %v", res, err)
	}
	if in := e.install(t); in.CheckedAt == "" || in.Update != nil {
		t.Fatalf("after a current check: %+v", in)
	}
	head := e.push(map[string]string{"tpl/trebi-template.yaml": "version: 1.1.0\n", "tpl/TEMPLATE.md": linkTplV2})
	res, err = e.svc.CheckUpdates(ctx, Target{})
	want := []UpdateResult{{Name: "tpl", From: "1.0.0", To: "1.1.0", Commit: head}}
	if err != nil || !reflect.DeepEqual(res, want) {
		t.Fatalf("update: %+v %v", res, err)
	}
	if in := e.install(t); in.Update == nil || in.Update.Version != "1.1.0" || in.Update.Commit != head || in.Version != "1.0.0" {
		t.Fatalf("pending: %+v", in)
	}
	if _, err := e.svc.CheckUpdates(ctx, Target{}); err != nil {
		t.Fatal(err)
	}
	if n := e.count("template.update.available"); n != 1 {
		t.Fatalf("events after the same head: %d", n)
	}
	e.push(map[string]string{"tpl/trebi-template.yaml": "version: 1.2.0\n"})
	if _, err := e.svc.CheckUpdates(ctx, Target{Source: SourceInstalled, Name: "tpl"}); err != nil {
		t.Fatal(err)
	}
	if n := e.count("template.update.available"); n != 2 {
		t.Fatalf("events after a new head: %d", n)
	}
}

func TestLinkCheckRecordsError(t *testing.T) {
	e := newLinkEnv(t)
	ctx := context.Background()
	other := ghfake.New()
	t.Cleanup(other.Close)
	other.Push("acme/pack", "main", e.files)
	other.Private("acme/pack", "secret")
	good := e.svc.src.GitHub
	e.svc.src.GitHub = githublink.NewClient(nil, other.API.URL, nil)
	_, err := e.svc.CheckUpdates(ctx, Target{Source: SourceInstalled, Name: "tpl"})
	if !errors.Is(err, githublink.ErrNotFound) {
		t.Fatalf("single check: %v", err)
	}
	if in := e.install(t); in.CheckError != "not_found" || in.CheckedAt == "" {
		t.Fatalf("after the error: %+v", in)
	}
	e.svc.src.GitHub = good
	e.gh.RateLimit(true)
	if _, err := e.svc.CheckUpdates(ctx, Target{}); err != nil {
		t.Fatalf("all installs log the error: %v", err)
	}
	if in := e.install(t); in.CheckError != "rate_limited" {
		t.Fatalf("after the rate limit: %+v", in)
	}
	e.gh.RateLimit(false)
	if _, err := e.svc.CheckUpdates(ctx, Target{}); err != nil {
		t.Fatal(err)
	}
	if in := e.install(t); in.CheckError != "" {
		t.Fatalf("a good check clears the error: %+v", in)
	}
}

func TestFileAndCommitNeverUpdate(t *testing.T) {
	e := newLinkEnv(t)
	ctx := context.Background()
	if _, err := e.importFile(weeklyBundle(t, "1.0.0"), ImportOpts{Scope: SourceGlobal, Name: "from-file"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Import(ctx, ImportOpts{URL: "acme/pack/tpl@" + e.sha, Scope: SourceWorkspace, WorkspaceID: e.ws, Name: "pinned"}); err != nil {
		t.Fatal(err)
	}
	e.push(map[string]string{"tpl/trebi-template.yaml": "version: 2.0.0\n"})
	res, err := e.svc.CheckUpdates(ctx, Target{})
	if err != nil || len(res) != 1 || res[0].Name != "tpl" {
		t.Fatalf("only the branch link updates: %+v %v", res, err)
	}
	rows, _ := e.st.AllTemplateInstalls(ctx)
	for _, r := range rows {
		if r.Name != "tpl" && (r.CheckedAt != "" || r.UpdateCommit != "") {
			t.Fatalf("install %s was checked: %+v", r.Name, r)
		}
	}
	if _, err := e.svc.PrepareUpdate(ctx, Target{Source: SourceInstalled, Name: "from-file"}); !errors.Is(err, ErrNoUpdate) {
		t.Fatalf("file update: %v", err)
	}
	if _, err := e.svc.PrepareUpdate(ctx, Target{Source: SourceInstalled, Name: "nope"}); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("missing install: %v", err)
	}
}

func TestUpdatePrepareApply(t *testing.T) {
	e := newLinkEnv(t)
	ctx := context.Background()
	tg := Target{Source: SourceInstalled, Name: "tpl"}
	before, err := e.svc.Get(ctx, "", SourceInstalled, "tpl")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.PrepareUpdate(ctx, tg); !errors.Is(err, ErrNoUpdate) {
		t.Fatalf("no update yet: %v", err)
	}
	head := e.push(map[string]string{
		"tpl/trebi-template.yaml": "version: 1.1.0\n", "tpl/TEMPLATE.md": linkTplV2, "tpl/jobs/brief/JOB.md": linkJobV2,
		"tpl/jobs/extra/JOB.md": "---\ntitle: Extra\n---\n\nDo more.\n",
	})
	if _, err := e.svc.CheckUpdates(ctx, Target{}); err != nil {
		t.Fatal(err)
	}
	u, err := e.svc.PrepareUpdate(ctx, tg)
	if err != nil {
		t.Fatal(err)
	}
	if u.From != "1.0.0" || u.To != "1.1.0" || u.Commit != head || u.Check == nil || !u.Check.CanImport || len(u.Check.Conflicts) != 0 {
		t.Fatalf("update: %+v", u)
	}
	ch := u.Changes
	if !ch.Instructions.Changed || len(ch.Jobs.Added) != 1 || ch.Jobs.Added[0].Name != "extra" || !slices.Equal(ch.Jobs.TriggersChanged, []string{"brief"}) ||
		len(ch.Inputs.Added) != 1 || ch.Inputs.Added[0].Key != "tone" || !slices.Equal(u.NewRequired(), []string{"tone"}) {
		t.Fatalf("changes: %+v", ch)
	}
	still, err := e.svc.Get(ctx, "", SourceInstalled, "tpl")
	if err != nil || still.Revision != before.Revision || still.Install.Version != "1.0.0" {
		t.Fatalf("preview changed the install: %+v %v", still, err)
	}
	oldPkg := e.install(t).dir()
	after, err := e.svc.ApplyUpdate(ctx, tg, u.CheckID)
	if err != nil {
		t.Fatal(err)
	}
	if after.ID != before.ID || after.Revision != before.Revision+1 || after.Install.Version != "1.1.0" || after.Install.Update != nil || len(after.Jobs) != 2 {
		t.Fatalf("applied: %+v install %+v", after, after.Install)
	}
	if in := e.install(t); in.Link.Commit != head || in.Trust != TrustCommunity {
		t.Fatalf("row: %+v", in)
	}
	if _, err := os.Stat(oldPkg); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old package stays: %v", err)
	}
	if e.count("template.updated.version") != 1 || e.count("template.updated") != 1 {
		t.Fatalf("events: version %d updated %d", e.count("template.updated.version"), e.count("template.updated"))
	}
	if _, err := e.svc.ApplyUpdate(ctx, tg, u.CheckID); !errors.Is(err, ErrNoUpdate) {
		t.Fatalf("second apply: %v", err)
	}
	if chk, err := e.svc.CheckSource(ctx, CheckRequest{URL: "acme/pack/tpl@main"}); err != nil || chk.Conflicts == nil || len(chk.Conflicts) == 0 {
		t.Fatalf("a normal check still lists the install as a conflict: %+v %v", chk, err)
	}
}

func TestUpdateRefusesOtherChecks(t *testing.T) {
	e := newLinkEnv(t)
	ctx := context.Background()
	tg := Target{Source: SourceInstalled, Name: "tpl"}
	e.push(map[string]string{"tpl/trebi-template.yaml": "version: 1.1.0\n"})
	if _, err := e.svc.CheckUpdates(ctx, Target{}); err != nil {
		t.Fatal(err)
	}
	u, err := e.svc.PrepareUpdate(ctx, tg)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := e.svc.CheckSource(ctx, CheckRequest{URL: "acme/pack/tpl@main"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ApplyUpdate(ctx, tg, plain.ID); !errors.Is(err, ErrCheckExpired) {
		t.Fatalf("a check that is not of the install: %v", err)
	}
	if _, err := e.svc.ApplyUpdate(ctx, tg, "chk_missing"); !errors.Is(err, ErrCheckExpired) {
		t.Fatalf("an unknown check: %v", err)
	}
	e.push(map[string]string{"tpl/trebi-template.yaml": "version: 1.2.0\n"})
	if _, err := e.svc.CheckUpdates(ctx, Target{}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.ApplyUpdate(ctx, tg, u.CheckID); !errors.Is(err, ErrCheckExpired) {
		t.Fatalf("a check of an older commit: %v", err)
	}
	if in := e.install(t); in.Version != "1.0.0" {
		t.Fatalf("a refused apply changed the install: %+v", in)
	}
	if _, err := os.Stat(filepath.Join(home.TemplatePackagesDir(), e.install(t).Package)); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateBadVersionDoesNotApply(t *testing.T) {
	e := newLinkEnv(t)
	ctx := context.Background()
	tg := Target{Source: SourceInstalled, Name: "tpl"}
	e.push(map[string]string{"tpl/TEMPLATE.md": "---\ntitle: W\ninputs:\n  - key: BAD KEY\n---\n\nbody\n"})
	if _, err := e.svc.CheckUpdates(ctx, Target{}); err != nil {
		t.Fatal(err)
	}
	u, err := e.svc.PrepareUpdate(ctx, tg)
	if err != nil || u.Check.CanImport {
		t.Fatalf("broken update: %+v %v", u, err)
	}
	var failed *CheckFailedError
	if _, err := e.svc.ApplyUpdate(ctx, tg, u.CheckID); !errors.As(err, &failed) {
		t.Fatalf("apply: %v", err)
	}
}

func TestDiff(t *testing.T) {
	base := func() *Template {
		return &Template{
			Body:   "Plan.",
			Inputs: []Input{{Key: "a", Type: "string"}},
			Jobs:   []Job{{Name: "brief", Prompt: "Write.", SuggestedTriggers: nil}, {Name: "gone", Prompt: "x"}},
			Skills: []string{"s1"},
		}
	}
	dirs := func(t *testing.T, report string) string {
		t.Helper()
		d := t.TempDir()
		for rel, body := range map[string]string{"jobs/brief/report/trebi.json": report, "skills/s1/SKILL.md": "s"} {
			p := filepath.Join(d, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return d
	}
	tests := []struct {
		name string
		edit func(t *testing.T, n *Template)
		got  func(Changes) any
		want any
	}{
		{"instructions", func(_ *testing.T, n *Template) { n.Body = "Plan more." }, func(c Changes) any { return c.Instructions.Changed }, true},
		{"report file", func(t *testing.T, n *Template) { n.Dir = dirs(t, "{\"v\":2}") }, func(c Changes) any { return c.Jobs.ReportChanged }, []string{"brief"}},
		{"job added", func(_ *testing.T, n *Template) { n.Jobs = append(n.Jobs, Job{Name: "new", Title: "New"}) }, func(c Changes) any { return c.Jobs.Added[0].Name }, "new"},
		{"job removed", func(_ *testing.T, n *Template) { n.Jobs = n.Jobs[:1] }, func(c Changes) any { return c.Jobs.Removed }, []string{"gone"}},
		{"prompt", func(_ *testing.T, n *Template) { n.Jobs[0].Prompt = "Write well." }, func(c Changes) any { return c.Jobs.PromptChanged }, []string{"brief"}},
		{"triggers", func(_ *testing.T, n *Template) {
			n.Jobs[0].SuggestedTriggers = append(n.Jobs[0].SuggestedTriggers, jobTrigger("1h"))
		}, func(c Changes) any { return c.Jobs.TriggersChanged }, []string{"brief"}},
		{"required input", func(_ *testing.T, n *Template) { n.Inputs = append(n.Inputs, Input{Key: "b", Required: true}) }, func(c Changes) any { return c.Inputs.Added[0].Key }, "b"},
		{"input changed", func(_ *testing.T, n *Template) { n.Inputs[0].Label = "A" }, func(c Changes) any { return c.Inputs.Changed }, []string{"a"}},
		{"input removed", func(_ *testing.T, n *Template) { n.Inputs = nil }, func(c Changes) any { return c.Inputs.Removed }, []string{"a"}},
		{"connector", func(_ *testing.T, n *Template) { n.Defaults.Kit = kitWith("slack") }, func(c Changes) any { return c.Defaults.ConnectorsAdded }, []string{"slack"}},
		{"harness", func(_ *testing.T, n *Template) { n.Defaults.Harness.Name = "codex" }, func(c Changes) any { return c.Defaults.HarnessChanged }, true},
		{"skill added", func(_ *testing.T, n *Template) { n.Skills = append(n.Skills, "s2") }, func(c Changes) any { return c.Skills.Added }, []string{"s2"}},
		{"skill changed", func(t *testing.T, n *Template) {
			n.Dir = dirs(t, "{}")
			if err := os.WriteFile(filepath.Join(n.Dir, "skills", "s1", "SKILL.md"), []byte("other"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, func(c Changes) any { return c.Skills.Changed }, []string{"s1"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			old, next := base(), base()
			old.Dir = dirs(t, "{}")
			if tc.name != "report file" && tc.name != "skill changed" {
				next.Dir = old.Dir
			}
			next.Jobs[0].Report = "report"
			old.Jobs[0].Report = "report"
			tc.edit(t, next)
			if got := tc.got(Diff(old, next)); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %#v, want %#v", got, tc.want)
			}
		})
	}
	same := base()
	if c := Diff(same, base()); c.Instructions.Changed || len(c.Jobs.Added)+len(c.Jobs.Removed)+len(c.Inputs.Added)+len(c.Skills.Added) != 0 {
		t.Fatalf("same template: %+v", c)
	}
}

func jobTrigger(every string) job.TriggerYAML { return job.TriggerYAML{Every: every} }

func kitWith(connector string) *job.KitYAML { return &job.KitYAML{Connectors: []string{connector}} }

func newLinkEnv(t *testing.T) *linkEnv {
	t.Helper()
	e := &linkEnv{env: newEnv(t), gh: ghfake.New()}
	t.Cleanup(e.gh.Close)
	e.svc.WithSources(Sources{GitHub: githublink.NewClient(nil, e.gh.API.URL, nil)})
	e.files = map[string]ghfake.File{
		"tpl/TEMPLATE.md":         {Body: weeklyTpl},
		"tpl/jobs/brief/JOB.md":   {Body: briefJob},
		"tpl/trebi-template.yaml": {Body: "version: 1.0.0\n"},
	}
	e.sha = e.gh.Push("acme/pack", "main", e.files)
	if _, err := e.svc.Import(context.Background(), ImportOpts{URL: "acme/pack/tpl@main", Scope: SourceGlobal}); err != nil {
		t.Fatal(err)
	}
	return e
}
