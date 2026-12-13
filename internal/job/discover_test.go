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

func TestDiscoverSkipsNestedTrebiYAML(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeJob(t, filepath.Join(root, "a"))
	writeJob(t, filepath.Join(root, "sub", "b"))
	if err := os.WriteFile(filepath.Join(root, "sub", "trebi.yaml"), []byte("id: ws_x\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	disc, err := job.Discover(root)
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

func TestDiscoverAgentFrontmatterNameMismatch(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "agents", "cmo", "AGENT.md"),
		"---\nname: ceo\n---\n\nLead growth.\n")

	disc, err := job.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(disc.Agents) != 1 {
		t.Fatalf("agents=%d want 1", len(disc.Agents))
	}
	ag := disc.Agents[0]
	if ag.Name != "cmo" {
		t.Errorf("name=%q want cmo (folder wins)", ag.Name)
	}
	if !strings.Contains(ag.ParseError, "must equal folder name") {
		t.Errorf("parse_error=%q want name mismatch", ag.ParseError)
	}
}

func TestDiscoverAgentAndJobSameDir(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, "agents", "cmo")
	writeFile(t, filepath.Join(dir, "AGENT.md"), "---\n---\n\nLead growth.\n")
	writeFile(t, filepath.Join(dir, "JOB.md"), discoverJobMD)

	disc, err := job.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	// Exactly one row: the agent row with the parse error.
	if len(disc.Agents) != 1 || len(disc.Jobs) != 0 {
		t.Fatalf("agents=%d jobs=%v want 1 agent, no jobs", len(disc.Agents), jobNames(disc.Jobs))
	}
	if !strings.Contains(disc.Agents[0].ParseError, "same directory") {
		t.Errorf("parse_error=%q want same-directory rule", disc.Agents[0].ParseError)
	}
}

func TestDiscoverDuplicateAgentNames(t *testing.T) {
	t.Parallel()
	// Case-folded duplicates (agents/cmo and agents/Cmo) need a
	// case-sensitive disk. APFS here is case-insensitive, so this covers
	// the clean single-agent path only.
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "agents", "cmo", "AGENT.md"), "---\ndescription: Growth.\n---\n\nA.\n")
	disc, err := job.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(disc.Agents) != 1 || disc.Agents[0].ParseError != "" {
		t.Fatalf("agents=%v want one clean agent", disc.Agents)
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

func TestExpandPromptOverridesJobDir(t *testing.T) {
	t.Parallel()
	got := job.ExpandPrompt("at {{job_dir}} for {{who}}", "/jobs/a", "/ws", map[string]string{
		"job_dir": "/pinned",
		"who":     "fritz",
	})
	want := "at /pinned for fritz"
	if got != want {
		t.Errorf("ExpandPrompt = %q, want %q", got, want)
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

func TestDiscoverInputKeysIgnoresSiblingFiles(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	jobDir := filepath.Join(root, "digest")
	writeFile(t, filepath.Join(jobDir, "JOB.md"),
		"---\nharness: claude\n---\n\nEmail {{to}}. Fill `{{PREHEADER}}` in the template.\n")
	writeFile(t, filepath.Join(jobDir, "templates", "email.html"),
		"<div>{{PREHEADER}} {{DATE_RANGE}} {{INTRO}}</div>\n")
	writeFile(t, filepath.Join(jobDir, "MEMORY.md"), "{{ITEM_TITLE}}\n")

	disc, err := job.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(disc.Jobs) != 1 {
		t.Fatalf("jobs=%d want 1", len(disc.Jobs))
	}
	got := job.DiscoverInputKeys(disc.Jobs[0].Prompt)
	want := []string{"to"}
	if !slices.Equal(got, want) {
		t.Errorf("DiscoverInputKeys = %#v, want %#v (sibling template/memory slots must not count)", got, want)
	}
}

func TestDiscoverSubstitutesAgentVars(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "agents", "cmo", "AGENT.md"),
		"---\n---\n\nBase: {{agent_dir}}\nHome: {{workspace_dir}}\nJobs: {{agent_jobs}}\n")

	disc, err := job.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(disc.Agents) != 1 {
		t.Fatalf("agents=%d want 1", len(disc.Agents))
	}
	body := disc.Agents[0].Prompt
	if !strings.Contains(body, filepath.Join(root, "agents", "cmo")) {
		t.Errorf("body=%q want agent_dir expanded", body)
	}
	if !strings.Contains(body, root) {
		t.Errorf("body=%q want workspace_dir expanded", body)
	}
	if !strings.Contains(body, "{{agent_jobs}}") {
		t.Errorf("body=%q want agent_jobs literal (wake-time)", body)
	}
}

func TestJobUnderAgentFolderWithoutAGENT(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	// A bare JOB.md directly in agents/<name> has no owner: the rule needs a
	// path below agents/<seg> (pure path rule, Part D).
	writeFile(t, filepath.Join(root, "agents", "ghost", "JOB.md"), discoverJobMD)

	disc, err := job.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(disc.Jobs) != 1 || disc.Jobs[0].Owner != "" {
		t.Fatalf("jobs=%v want one unowned job", disc.Jobs)
	}
	if disc.Jobs[0].Name != "/agents/ghost" {
		t.Errorf("name=%q want /agents/ghost", disc.Jobs[0].Name)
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

func TestLayoutIssues(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const ws = "ws1"
	// Real files only where the sibling stat must find them.
	agentMD := "---\nharness: claude\n---\n\nRun the area.\n"

	cases := []struct {
		name  string
		rows  []job.LayoutRow
		extra []string // sibling files the stat must find (not index rows)
		want  []string // codes, in row order
	}{
		{
			name: "canonical agent and owned job are clean",
			rows: []job.LayoutRow{
				{WorkspaceID: ws, Name: "cmo", Path: filepath.Join(root, "agents", "cmo", "AGENT.md"), Kind: "agent"},
				{WorkspaceID: ws, Name: "cmo/weekly", Path: filepath.Join(root, "agents", "cmo", "weekly", "JOB.md"), Kind: "job", Owner: "cmo"},
				{WorkspaceID: ws, Name: "trebi", Path: filepath.Join(root, "TREBI.md"), Kind: "assistant"},
			},
			want: nil,
		},
		{
			name: "misplaced agent",
			rows: []job.LayoutRow{
				{WorkspaceID: ws, Name: "/notes", Path: filepath.Join(root, "notes", "AGENT.md"), Kind: "agent"},
			},
			want: []string{job.CodeAgentMisplaced},
		},
		{
			name: "nested agent",
			rows: []job.LayoutRow{
				{WorkspaceID: ws, Name: "/agents/cmo/scout", Path: filepath.Join(root, "agents", "cmo", "scout", "AGENT.md"), Kind: "agent"},
			},
			want: []string{job.CodeAgentNested},
		},
		{
			name: "JOB.md beside AGENT.md",
			rows: []job.LayoutRow{
				{WorkspaceID: ws, Name: "cmo", Path: filepath.Join(root, "rj", "AGENT.md"), Kind: "agent"},
			},
			extra: []string{filepath.Join(root, "rj", "JOB.md")},
			want:  []string{job.CodeAgentRootJob},
		},
		{
			name: "owned job whose agent row is gone",
			rows: []job.LayoutRow{
				{WorkspaceID: ws, Name: "gone/weekly", Path: filepath.Join(root, "agents", "gone", "weekly", "JOB.md"), Kind: "job", Owner: "gone"},
			},
			want: []string{job.CodeAgentOrphanedJob},
		},
		{
			name: "job at an agent root with no AGENT.md",
			rows: []job.LayoutRow{
				{WorkspaceID: ws, Name: "/agents/ghost", Path: filepath.Join(root, "agents", "ghost", "JOB.md"), Kind: "job"},
			},
			want: []string{job.CodeAgentOrphanedJob},
		},
		{
			name: "owner in another workspace does not adopt",
			rows: []job.LayoutRow{
				{WorkspaceID: "ws2", Name: "cmo", Path: filepath.Join(root, "agents", "cmo", "AGENT.md"), Kind: "agent"},
				{WorkspaceID: ws, Name: "cmo/weekly", Path: filepath.Join(root, "agents", "cmo", "weekly", "JOB.md"), Kind: "job", Owner: "cmo"},
			},
			want: []string{job.CodeAgentOrphanedJob},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, r := range tc.rows {
				content := discoverJobMD
				if r.Kind == "agent" {
					content = agentMD
				}
				writeFile(t, r.Path, content)
			}
			for _, p := range tc.extra {
				writeFile(t, p, discoverJobMD)
			}
			got := job.LayoutIssues(tc.rows)
			var codes []string
			for _, iss := range got {
				codes = append(codes, iss.Code)
				if iss.Severity() == "" || iss.Message() == "" || !strings.Contains(iss.Message(), iss.Path) {
					t.Errorf("issue %+v needs severity and a message naming the path", iss)
				}
			}
			if strings.Join(codes, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("codes=%v want %v", codes, tc.want)
			}
		})
	}
}

func TestLayoutIssueSeverity(t *testing.T) {
	t.Parallel()
	errorCodes := map[string]bool{job.CodeAgentNested: true, job.CodeAgentRootJob: true}
	for _, code := range []string{job.CodeAgentMisplaced, job.CodeAgentNested, job.CodeAgentRootJob, job.CodeAgentOrphanedJob} {
		iss := job.LayoutIssue{Code: code, Path: "/x"}
		want := "warn"
		if errorCodes[code] {
			want = "error"
		}
		if iss.Severity() != want {
			t.Errorf("%s severity=%q want %q", code, iss.Severity(), want)
		}
	}
}

func TestAgentDescriptionRequired(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 201)
	for _, tc := range []struct {
		name, fm, want string
	}{
		{"missing", "", "description is required"},
		{"blank", "description: \"  \"\n", "description is required"},
		{"newline", "description: \"a\\nb\"\n", "one line"},
		{"long", "description: " + long + "\n", "longer than 200"},
		{"bad team", "description: Ok.\nteam:\n  can_ask: [Bad]\n", "team.can_ask"},
		{"ok", "description: Invoices.\nteam:\n  can_ask: [cfo]\n  chains: false\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFile(t, filepath.Join(root, "agents", "cmo", "AGENT.md"), "---\n"+tc.fm+"---\n\nA.\n")
			disc, err := job.Discover(root)
			if err != nil {
				t.Fatal(err)
			}
			got := disc.Agents[0].ParseError
			if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
				t.Fatalf("parse_error=%q want %q", got, tc.want)
			}
			parsed, _ := job.ParseBytes("agents/cmo/AGENT.md", []byte("---\n"+tc.fm+"---\n\nA.\n"))
			if err := job.ValidateAgent(parsed, "cmo"); (err == nil) != (tc.want == "") {
				t.Fatalf("ValidateAgent err=%v want %q", err, tc.want)
			}
		})
	}
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "agents", "cmo", "AGENT.md"), "---\ndescription: Growth.\n---\n\nA.\n")
	writeJob(t, filepath.Join(root, "agents", "cmo", "a"))
	disc, err := job.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if disc.Jobs[0].ParseError != "" {
		t.Fatalf("job without description: %q", disc.Jobs[0].ParseError)
	}
}

func TestDiscoverFolderOwner(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "agents", "cmo", "AGENT.md"), "---\nharness: claude\n---\n\nLead.\n")
	writeFile(t, filepath.Join(root, "agents", "cmo", "a", "JOB.md"), "---\nharness: claude\nfolder: SEO\n---\n\nA.\n")
	writeJob(t, filepath.Join(root, "agents", "cmo", "b"))
	writeFile(t, filepath.Join(root, "reports", "daily", "JOB.md"), "---\nharness: claude\nfolder: SEO\n---\n\nD.\n")

	disc, err := job.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]*job.Job{}
	for _, j := range disc.Jobs {
		byName[j.Name] = j
	}
	if a := byName["cmo/a"]; a == nil || a.Folder != "SEO" || a.ParseError != "" {
		t.Fatalf("a=%+v", a)
	}
	if b := byName["cmo/b"]; b == nil || b.Folder != "" {
		t.Fatalf("b=%+v", b)
	}
	if d := byName["/reports/daily"]; d == nil || !strings.Contains(d.ParseError, job.ErrNoOwner.Error()) {
		t.Fatalf("/reports/daily=%+v", d)
	}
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

func TestOwnerOfName(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"cmo/weekly":        "cmo",
		"cmo/a/b":           "cmo",
		"cmo":               "",
		"/reports/daily":    "",
		"/":                 "",
		"agents/cmo/weekly": "agents",
		"":                  "",
	} {
		if got := job.OwnerOf(name); got != want {
			t.Errorf("OwnerOf(%q)=%q want %q", name, got, want)
		}
	}
}

func TestIsAgentName(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{
		"cmo": true, "assistant": false, "cmo/x": false, "/foo": false, "agt_0123456789": false, "": false,
	} {
		if got := job.IsAgentName(name); got != want {
			t.Errorf("IsAgentName(%q)=%v want %v", name, got, want)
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

func TestDiscoverRootJobName(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "JOB.md"), discoverJobMD)
	disc, err := job.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(disc.Jobs) != 1 || disc.Jobs[0].Name != "/" {
		t.Fatalf("jobs=%v want [/]", jobNames(disc.Jobs))
	}
}

func TestDiscoverReservedAssistantAgent(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "agents", "assistant", "AGENT.md"), "---\nharness: claude\ndescription: Lead.\n---\n\nLead.\n")
	disc, err := job.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(disc.Agents) != 1 || !strings.Contains(disc.Agents[0].ParseError, "reserved") {
		t.Fatalf("agents=%+v want the reserved-name error", disc.Agents)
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

func TestReportArtifactVar(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "agents", "cmo", "AGENT.md"), "---\nharness: claude\n---\n\nLead.\n")
	writeFile(t, filepath.Join(root, "agents", "cmo", "weekly", "JOB.md"),
		"---\nharness: claude\n---\n\nSave the data in {{report_artifact}}.\n")

	disc, err := job.Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(disc.Jobs) != 1 || strings.TrimSpace(disc.Jobs[0].Prompt) != "Save the data in cmo-weekly." {
		t.Fatalf("jobs = %d", len(disc.Jobs))
	}
	if got := job.SubstituteJobVars("{{report_artifact}}", "/j", "/w", "/Daily Digest"); got != "daily-digest" {
		t.Fatalf("name without agent = %q", got)
	}
	if keys := job.DiscoverInputKeys("{{report_artifact}} {{period}}"); len(keys) != 1 || keys[0] != "period" {
		t.Fatalf("input keys = %v", keys)
	}
}
