package job_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/job"
)

const discoverJobMD = "---\nharness: claude\n---\n\nDo the task.\n"

func TestDiscoverSkipsOtherWorkspaceRoots(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeJob(t, filepath.Join(root, "a"))
	writeJob(t, filepath.Join(root, "sub", "b"))

	// Without other roots, both jobs appear.
	disc, err := job.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(disc.Jobs) != 2 {
		t.Fatalf("jobs=%v want 2", jobNames(disc.Jobs))
	}

	// With sub registered as a workspace root, only "a" appears.
	disc, err = job.Discover(root, filepath.Join(root, "sub"))
	if err != nil {
		t.Fatal(err)
	}
	if len(disc.Jobs) != 1 || disc.Jobs[0].Name != "/a" {
		t.Fatalf("jobs=%v want [/a]", jobNames(disc.Jobs))
	}
}

func TestDiscoverValidAgent(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeJob(t, filepath.Join(root, "a"))
	writeFile(t, filepath.Join(root, "agents", "cmo", "AGENT.md"),
		"---\nname: cmo\nharness: codex\ndescription: Growth plans.\n---\n\nLead growth.\n")
	writeJob(t, filepath.Join(root, "agents", "cmo", "duty"))

	disc, err := job.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(disc.Agents) != 1 {
		t.Fatalf("agents=%d want 1", len(disc.Agents))
	}
	ag := disc.Agents[0]
	if ag.Name != "cmo" {
		t.Errorf("name=%q want cmo", ag.Name)
	}
	if ag.Kind != "agent" {
		t.Errorf("kind=%q want agent", ag.Kind)
	}
	if ag.ParseError != "" {
		t.Errorf("parse_error=%q want empty", ag.ParseError)
	}
	if !ag.Memory {
		t.Error("memory=false want true (C.3 default)")
	}
	// Child job under the agent folder carries the owner.
	if len(disc.Jobs) != 2 {
		t.Fatalf("jobs=%v want [/a, cmo/duty]", jobNames(disc.Jobs))
	}
	var duty *job.Job
	for _, j := range disc.Jobs {
		if j.Name == "cmo/duty" {
			duty = j
		}
	}
	if duty == nil {
		t.Fatalf("jobs=%v missing cmo/duty", jobNames(disc.Jobs))
	}
	if duty.Owner != "cmo" {
		t.Errorf("owner=%q want cmo", duty.Owner)
	}
}

func TestDiscoverAgentLayoutRules(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		rel  string // path of AGENT.md under the workspace root
		want string // substring of ParseError
	}{
		{"misplaced root", "AGENT.md", "misplaced AGENT.md"},
		{"misplaced deep", "team/AGENT.md", "misplaced AGENT.md"},
		{"nested root", "agents/cmo/bold/AGENT.md", "nested agent root"},
		{"bad folder name", "agents/Cmo/AGENT.md", "must match [a-z0-9][a-z0-9-]*"},
		{"soul beside", "agents/cmo/SOUL.md", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFile(t, filepath.Join(root, filepath.FromSlash(tc.rel)), "---\n---\n\nBody.\n")
			if tc.name == "soul beside" {
				// rel is the SOUL.md path; place AGENT.md beside it.
				dir := filepath.Dir(filepath.Join(root, filepath.FromSlash(tc.rel)))
				writeFile(t, filepath.Join(dir, "AGENT.md"), "---\n---\n\nBody.\n")
			}
			disc, err := job.Discover(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(disc.Agents) != 1 {
				t.Fatalf("agents=%d want 1", len(disc.Agents))
			}
			ag := disc.Agents[0]
			if ag.ParseError == "" {
				t.Fatal("parse_error empty want a message")
			}
			if !strings.Contains(ag.ParseError, "SOUL.md") && tc.name == "soul beside" {
				t.Fatalf("parse_error=%q want SOUL.md rule", ag.ParseError)
			}
			if tc.want != "" && !strings.Contains(ag.ParseError, tc.want) {
				t.Fatalf("parse_error=%q want %q", ag.ParseError, tc.want)
			}
		})
	}
}

func TestDiscoverSubstitutesJobVars(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	jobDir := filepath.Join(root, "digest")
	writeFile(t, filepath.Join(jobDir, "JOB.md"),
		"---\nharness: claude\n---\n\nRun {{job_dir}}/scripts/x.sh in {{workspace_dir}}\n")

	disc, err := job.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(disc.Jobs) != 1 {
		t.Fatalf("jobs=%d want 1", len(disc.Jobs))
	}
	got := disc.Jobs[0].Prompt
	want := "Run " + jobDir + "/scripts/x.sh in " + root
	if got != want {
		t.Errorf("Prompt = %q, want %q", got, want)
	}
}

func TestDiscoverInputKeys(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		body string
		want []string
	}{
		{
			name: "live placeholders in JOB.md body",
			body: "Hello {{period}} and {{name}} and {{period}}",
			want: []string{"period", "name"},
		},
		{
			name: "skips builtin path vars",
			body: "Run {{job_dir}}/x.sh for {{period}} in {{workspace_dir}}",
			want: []string{"period"},
		},
		{
			name: "skips agent builtins",
			body: "From {{agent_dir}} list {{agent_jobs}}",
			want: []string{},
		},
		{
			name: "skips inline-code template slots",
			body: "Email {{to}}. Template slots `{{PREHEADER}}`, `{{DATE_RANGE}}`.",
			want: []string{"to"},
		},
		{
			name: "skips fenced-code template slots",
			body: "Send to {{to}}.\n```html\n{{PREHEADER}} {{SECTIONS}}\n```\n",
			want: []string{"to"},
		},
		{
			name: "empty body",
			body: "",
			want: []string{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := job.DiscoverInputKeys(tc.body)
			if !slices.Equal(got, tc.want) {
				t.Errorf("DiscoverInputKeys = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func writeJob(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "JOB.md"), []byte(discoverJobMD), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func jobNames(jobs []*job.Job) []string {
	var out []string
	for _, j := range jobs {
		out = append(out, j.Name)
	}
	return out
}

func TestDiscoverReservedSkillsFolder(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeJob(t, filepath.Join(root, "agents", "cmo", "a"))
	writeFile(t, filepath.Join(root, "skills", "deploy", "SKILL.md"), "# deploy\n")
	writeJob(t, filepath.Join(root, "skills", "deploy", "inner"))
	writeJob(t, filepath.Join(root, "agents", "cmo", "a", "skills", "x"))
	writeJob(t, filepath.Join(root, "agents", "cmo", "docs", "skills"))
	writeJob(t, filepath.Join(root, "agents", "cmo", "b", "skills"))
	writeFile(t, filepath.Join(root, "agents", "cmo", "AGENT.md"),
		"---\nname: cmo\nharness: codex\ndescription: Growth plans.\n---\n\nLead growth.\n")
	writeJob(t, filepath.Join(root, "agents", "cmo", "skills"))

	disc, err := job.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	errs := map[string]string{}
	for _, j := range disc.Jobs {
		errs[j.Name] = j.ParseError
	}
	if _, ok := errs["/skills/deploy/inner"]; ok {
		t.Fatalf("job inside the workspace skills folder was read: %v", jobNames(disc.Jobs))
	}
	if _, ok := errs["cmo/a/skills/x"]; ok {
		t.Fatalf("job inside a job skills folder was read: %v", jobNames(disc.Jobs))
	}
	for _, name := range []string{"cmo/docs/skills", "cmo/b/skills"} {
		if errs[name] != "" {
			t.Fatalf("%s is not reserved: %q", name, errs[name])
		}
	}
	if got := errs["cmo/skills"]; !strings.Contains(got, "reserved") {
		t.Fatalf("cmo/skills is in an agent folder: got %q (%v)", got, jobNames(disc.Jobs))
	}
}

func TestIndexName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ kind, rel, want string }{
		{"agent", "agents/cmo", "cmo"},
		{"job", "agents/cmo/weekly", "cmo/weekly"},
		{"job", "agents/cmo/a/b", "cmo/a/b"},
		{"job", "agents/cmo", "/agents/cmo"},
		{"agent", "agents/a/b", "/agents/a/b"},
		{"job", "reports/daily", "/reports/daily"},
		{"agent", "foo", "/foo"},
		{"job", ".", "/"},
		{"agent", ".", "/"},
	} {
		if got := job.IndexName(tc.kind, tc.rel); got != tc.want {
			t.Errorf("IndexName(%s, %s)=%q want %q", tc.kind, tc.rel, got, tc.want)
		}
	}
}

func TestDirInvertsIndexName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ kind, rel string }{
		{"agent", "agents/cmo"},
		{"job", "agents/cmo/weekly"},
		{"job", "agents/cmo/a/b"},
		{"job", "agents/cmo"},
		{"agent", "agents/a/b"},
		{"job", "reports/daily"},
		{"agent", "foo"},
		{"job", "."},
	} {
		if got := job.Dir(job.IndexName(tc.kind, tc.rel)); got != tc.rel {
			t.Errorf("Dir(IndexName(%s, %s))=%q", tc.kind, tc.rel, got)
		}
	}
}

func TestDiscoverOutsideNamesDoNotCollide(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const agentMD = "---\nharness: claude\ndescription: Lead.\n---\n\nLead.\n"
	writeFile(t, filepath.Join(root, "agents", "cmo", "AGENT.md"), agentMD)
	writeJob(t, filepath.Join(root, "agents", "cmo", "weekly"))
	writeFile(t, filepath.Join(root, "cmo", "AGENT.md"), agentMD)
	writeJob(t, filepath.Join(root, "cmo", "weekly"))

	disc, err := job.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, j := range append(disc.Agents, disc.Jobs...) {
		names = append(names, j.Name)
	}
	slices.Sort(names)
	if want := []string{"/cmo", "/cmo/weekly", "cmo", "cmo/weekly"}; !slices.Equal(names, want) {
		t.Fatalf("names=%v want %v", names, want)
	}
}

func TestDiscoverSkipsTemplates(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeJob(t, filepath.Join(root, "agents", "a", "j"))
	tplJob := filepath.Join(root, "templates", "x", "jobs", "y")
	writeJob(t, tplJob)
	writeFile(t, filepath.Join(root, "templates", "x", "TEMPLATE.md"), "---\ntitle: X\n---\n")
	writeJob(t, filepath.Join(root, "agents", "a", "templates", "z"))

	disc, err := job.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range disc.Jobs {
		if strings.Contains(j.FilePath, filepath.Join(root, "templates")) {
			t.Fatalf("indexed a template job: %s", j.FilePath)
		}
	}
	if len(disc.Jobs) != 2 {
		t.Fatalf("jobs=%v want the two outside the templates folder", jobNames(disc.Jobs))
	}
	if _, err := job.DiscoverPath(root, filepath.Join(tplJob, "JOB.md")); !errors.Is(err, job.ErrTemplatePath) {
		t.Fatalf("DiscoverPath = %v, want ErrTemplatePath", err)
	}
	if _, err := job.DiscoverPath(root, filepath.Join(root, "templatesx", "JOB.md")); errors.Is(err, job.ErrTemplatePath) {
		t.Fatal("a sibling folder with the same prefix is not a template path")
	}
}
