package apps

import (
	"bytes"
	"io/fs"
	"strings"
	"testing"

	"github.com/adrg/frontmatter"
	"gopkg.in/yaml.v3"
)

// frameworkRules is one row for each rule of the skill: its name, and a phrase that the rule must hold.
var frameworkRules = []struct {
	rule    string
	phrases []string
}{
	{"what an app is", []string{"kind `app`", "launchd job", "cron line", "`tailscale serve`"}},
	{"start", []string{"trebi app new <name>", "--service", "trebi app pull <name>", "./<name>", "@<version>"}},
	{"bundle layout", []string{"trebi.json", "pyproject.toml", "uv.lock", ".python-version", "src/<package>/", "migrations/", "web/", "tests/", "skill/SKILL.md"}},
	{"manifest", []string{"trebi-app/1", "[project.scripts]", "`ask`", "narrowest `access`", "`icon`", "64 KiB", `rel="icon"`}},
	{"uv only", []string{"uv add <package>", "uv add --dev <tool>", "uv run --frozen", "pip", "requirements.txt", "setup.py"}},
	{"python", []string{"Python 3.12", "src layout", "src/"}},
	{"libraries", []string{"FastAPI", "uvicorn", "typer", "sqlite3", "pytest"}},
	{"data", []string{"TREBI_APP_DB", "WAL", "JSON files", "TREBI_APP_DATA"}},
	{"one store", []string{"one store class"}},
	{"migrations", []string{"migrations/", "001_init.sql", "002_<what>.sql"}},
	{"classes", []string{"__init__", "main()", "cli.py", "server.py", "utils.py", "helpers.py"}},
	{"records", []string{"frozen dataclasses"}},
	{"types", []string{"ty check", "`ANN`"}},
	{"modules", []string{"server.py", "cli.py"}},
	{"settings", []string{"`Settings` class", "TREBI_APP_*", "PORT", "TREBI_APP_URL"}},
	{"service", []string{"127.0.0.1", "TREBI_APP_BASE", "X-Forwarded-Prefix", "healthz", "SIGTERM", "JSON lines", "never in a `GET` route",
		"`visibilitychange`", "WebSocket code 1012", "`timeout_graceful_shutdown`", "`websockets` package"}},
	{"check mode", []string{"TREBI_APP_CHECK=1", "no Trebi token"}},
	{"tools", []string{"--json", "trebi app tool <app> <tool> [args...]", "goes to the tool unchanged", "before `app`", "trebi --workspace <ws> app tool designs list --json",
		"output of the command", "exit code of the command", "`not_allowed`"}},
	{"tests", []string{"temporary database"}},
	{"skill of the app", []string{"skill/SKILL.md", "in the same version"}},
	{"the save checks", []string{"trebi app check <dir>", "`ty check`"}},
	{"save", []string{"trebi artifact put <name> --dir <dir> --mode replace --note", "`--mode replace`", "one version", "one save", "base64", "curl"}},
	{"default pyproject.toml", []string{"line-length = 100", `["E", "F", "I", "B", "UP", "SIM", "N", "RUF", "PL", "PT", "ANN"]`, "[tool.ty.terminal] error-on-warning = true", "`ruff`, `ty`, `pytest`"}},
	{"when a check fails", []string{"Fix the cause, not the check", "save again"}},
	{"activity", []string{`{"activity": "<text>"}`, "at most 200 characters"}},
}

// frameworkDescription is the description of the skill, as the skills service reads it from the front matter.
const frameworkDescription = `Build, change, check and save a Trebi app (an artifact of kind app with a page, a tool, or a service).` +
	` Use when you make a new app, change an app, add a tool or a service to an app, or fix a failed app check.` +
	` Triggers: "make an app", "build an app", "change the app", "app check failed", "trebi app new".`

// TestFrameworkSkillText proves that YAML reads the front matter of the skill, and that the skill holds each phrase of its rules.
func TestFrameworkSkillText(t *testing.T) {
	t.Parallel()
	entries, err := fs.ReadDir(Framework(), ".")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 1 || names[0] != "SKILL.md" {
		t.Fatalf("the folder of the skill holds %v, want SKILL.md only", names)
	}
	raw, err := fs.ReadFile(Framework(), "SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	var fm struct{ Name, Description string }
	if _, err := frontmatter.MustParse(bytes.NewReader(raw), &fm, frontmatter.NewFormat("---", "---", yaml.Unmarshal)); err != nil {
		t.Fatalf("the front matter is not valid YAML: %v", err)
	}
	if fm.Name != FrameworkSkill {
		t.Errorf("name: %q, want %q", fm.Name, FrameworkSkill)
	}
	if got := strings.Join(strings.Fields(fm.Description), " "); got != frameworkDescription {
		t.Errorf("description:\n got %q\nwant %q", got, frameworkDescription)
	}
	// Each rule is one section of the skill.
	if got := strings.Count(string(raw), "\n## "); got != len(frameworkRules) {
		t.Errorf("the skill has %d sections, want %d rules", got, len(frameworkRules))
	}
	for _, tc := range frameworkRules {
		t.Run(tc.rule, func(t *testing.T) {
			t.Parallel()
			for _, phrase := range tc.phrases {
				if !strings.Contains(string(raw), phrase) {
					t.Errorf("the skill does not hold %q", phrase)
				}
			}
		})
	}
}
