package apps_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/adrg/frontmatter"
	"github.com/trebi-ai/trebi-artifacts/elements"
	ucli "github.com/urfave/cli/v3"
	"gopkg.in/yaml.v3"

	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/cli"
)

// frameworkRules is one row for each rule of the skill: its name, and a phrase that the rule must hold.
var frameworkRules = []struct {
	rule    string
	phrases []string
}{
	{"describe records first", []string{"Records alone", "`--level code`", "`--level service`", "`was`", "`drop`", "`remove`", "Inbox",
		"/_t/elements@1/trebi.js", "trebi.records(", "trebi.live(", "No own table"}},
	{"what an app is", []string{"kind `app`", "launchd job", "cron line", "`tailscale serve`"}},
	{"choose the runtime", []string{"Bun (TypeScript) for each app by default", "pandas, polars, numpy, DuckDB, scikit-learn", "1 million rows", "version note", "never the `Bun` global"}},
	{"start", []string{"trebi app new <name>", "--runtime uv", "--service", "trebi app pull <name>", "./<name>", "@<version>"}},
	{"the reference of the runtime", []string{"`bun.md`", "`python.md`"}},
	{"manifest", []string{"trebi-app/1", `{"bun": {}}`, "`ask`", "narrowest `access`", "`icon`", "64 KiB", `rel="icon"`}},
	{"look", []string{"`design` block", "`trebi app design-options`", "1 to 12 characters", "`theme: auto`", "`app.design_set`", "`apple-touch-icon`",
		"`--t-primary`", "offer a change", "_trebi/design.css"}},
	{"the Trebi package", []string{"Do not edit `trebi-app/`", "trebi app upgrade <dir>"}},
	{"what an app can do", []string{"no sandbox", "`TMPDIR`", "only on its port", "declared secrets", "native code", "call the internet"}},
	{"data", []string{"TREBI_APP_DB", "WAL", "JSON files", "TREBI_APP_DATA"}},
	{"one store", []string{"one store class"}},
	{"migrations", []string{"migrations/", "001_init.sql", "002_<what>.sql"}},
	{"classes", []string{"constructor", "`main()`", "`utils`", "`helpers`"}},
	{"types", []string{"missing type"}},
	{"settings", []string{"`Settings` class", "TREBI_APP_*", "PORT", "TREBI_APP_URL"}},
	{"service", []string{"127.0.0.1", "TREBI_APP_BASE", "X-Forwarded-Prefix", "healthz", "SIGTERM", "never in a `GET` route",
		"`visibilitychange`", "WebSocket code 1012", "End each open stream",
		"Do not keep a clock in the service", "`schedules`", "each weekday at HH:MM"}},
	{"check mode", []string{"TREBI_APP_CHECK=1", "no Trebi token"}},
	{"tools", []string{"--json", "trebi app tool <app> <tool> [args...]", "goes to the tool unchanged", "before `app`", "trebi --workspace <ws> app tool designs list --json",
		"output of the command", "exit code of the command", "`not_allowed`"}},
	{"operations", []string{"the route helper", "the AI chooses by them", "`hidden`", "trebi app spec <dir>", "`effect`"}},
	{"pages", []string{"`catalog.md`", "`react@1`", "`trebi app check`", "var(--t-…)", "relative links", "44 × 44 px"}},
	{"tests", []string{"temporary database"}},
	{"skill of the app", []string{"skill/SKILL.md", "in the same version"}},
	{"check before the save", []string{"trebi app check --fix <dir>", "refuses the save"}},
	{"save", []string{"trebi artifact put <name> --dir <dir> --mode replace --note", "`--mode replace`", "one version", "one save", "base64", "curl"}},
	{"when a check fails", []string{"Fix the cause, not the check", "save again"}},
	{"activity", []string{`{"activity": "<text>"}`, "at most 200 characters"}},
	{"logs", []string{"`new JsonLog()`", "`Log.get()`", "`print` or `console.*`", "do not log them again", "`TraceMiddleware`", "`noun.verb`",
		"Never log record content", "`debug`", "--level warn", "--trace <id>"}},
	{"chat", []string{"`t-chat`", "skill/CHAT.md", "tools: read", "app.actions.define", "network: true", "trebi app new <name> --chat"}},
}

// frameworkReferences is the reference file of each runtime, and the phrases that it must hold.
var frameworkReferences = map[string][]string{
	"bun.md": {"`bun.lock`", "`tsconfig.json`", "`trebi-app/`", "tests/*_test.ts", "process.env", "node:test", "never the `Bun` global", "trebi app upgrade <dir>", "npm registry", "`package.json`", `"workspaces": ["trebi-app"]`,
		"`trustedDependencies`", "install script", "`bunfig.toml`", "`.npmrc`", "`.env`", "node:sqlite", "@duckdb/node-api", "AppServer", "`hono`", "`import type`", "web/app.js", "trebi app check --fix", "return type", ":memory:"},
	"python.md": {"uv add <package>", "uv add --dev <tool>", "uv run --frozen", "requirements.txt", "setup.py", "Python 3.12", "src layout", "[project.scripts]",
		"FastAPI", "uvicorn", "typer", "sqlite3", "pytest", "trebi_app", "frozen dataclasses", "`timeout_graceful_shutdown`", "`websockets` package",
		"line-length = 100", `["E", "F", "I", "B", "UP", "SIM", "N", "RUF", "PL", "PT", "ANN"]`, "[tool.ty.terminal] error-on-warning = true", "`ruff`, `ty`, `pytest`"},
}

// frameworkDescription is the description of the skill, as the skills service reads it from the front matter.
const frameworkDescription = `Build, change, check and save a Trebi app (an artifact of kind app with a page, a tool, or a service).` +
	` Use when you make a new app, change an app, add a tool or a service to an app, or fix a failed app check.` +
	` Triggers: "make an app", "build an app", "change the app", "app check failed", "trebi app new", "app page", "app view", "render check failed".`

// TestFrameworkSkillText proves that the skill names each runtime, that YAML reads its front matter, and that each file holds the phrases of its rules.
func TestFrameworkSkillText(t *testing.T) {
	t.Parallel()
	entries, err := fs.ReadDir(apps.Framework(), ".")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if want := []string{"SKILL.md", "bun.md", "catalog.md", "python.md"}; !slices.Equal(names, want) {
		t.Fatalf("the folder of the skill holds %v, want %v", names, want)
	}
	for name, phrases := range frameworkReferences {
		frameworkFile(t, name, phrases)
	}
	raw := frameworkFile(t, "SKILL.md", nil)
	var fm struct{ Name, Description string }
	if _, err := frontmatter.MustParse(strings.NewReader(raw), &fm, frontmatter.NewFormat("---", "---", yaml.Unmarshal)); err != nil {
		t.Fatalf("the front matter is not valid YAML: %v", err)
	}
	if fm.Name != apps.FrameworkSkill {
		t.Errorf("name: %q, want %q", fm.Name, apps.FrameworkSkill)
	}
	if got := strings.Join(strings.Fields(fm.Description), " "); got != frameworkDescription {
		t.Errorf("description:\n got %q\nwant %q", got, frameworkDescription)
	}
	// Each rule is one section of the skill.
	sections := strings.Split(raw, "\n## ")[1:]
	if len(sections) != len(frameworkRules) {
		t.Fatalf("the skill has %d sections, want %d rules", len(sections), len(frameworkRules))
	}
	for i, tc := range frameworkRules {
		for _, phrase := range tc.phrases {
			if !strings.Contains(sections[i], phrase) {
				t.Errorf("the rule %q does not hold %q", tc.rule, phrase)
			}
		}
	}
}

// TestFrameworkSkillMentionsDesign proves that the skill has the Look section, and that the kit has each icon and color of its examples.
func TestFrameworkSkillMentionsDesign(t *testing.T) {
	t.Parallel()
	_, look, ok := strings.Cut(frameworkFile(t, "SKILL.md", nil), ". Look\n")
	look, _, _ = strings.Cut(look, "\n## ")
	rows := regexp.MustCompile("(?m)^\\| [^|`]+ \\| (`.+`) \\| `(.+)` \\|$").FindAllStringSubmatch(look, -1)
	if !ok || len(rows) != 13 {
		t.Fatalf("the Look section has %d examples, want 13", len(rows))
	}
	kit := apps.DefaultDesignKit()
	for _, row := range rows {
		if _, _, err := kit.Color(row[2]); err != nil {
			t.Error(err)
		}
		for _, icon := range regexp.MustCompile("`([a-z-]+)`").FindAllStringSubmatch(row[1], -1) {
			if _, ok := kit.Glyph(icon[1]); !ok {
				t.Errorf("unknown icon %q", icon[1])
			}
		}
	}
}

// TestFrameworkCatalogCurrent proves that catalog.md is the catalog of the embedded library.
func TestFrameworkCatalogCurrent(t *testing.T) {
	t.Parallel()
	lib, err := elements.New(elements.FS())
	if err != nil {
		t.Fatal(err)
	}
	cat, err := apps.LoadViewCatalog(lib)
	if err != nil {
		t.Fatal(err)
	}
	if frameworkFile(t, "catalog.md", nil) != string(cat.Markdown()) {
		t.Fatal("framework/catalog.md is old; run `go generate ./internal/apps`")
	}
}

// appCommandRE is a `trebi app …` command in the text of the skill, up to the end of its code span or line.
var appCommandRE = regexp.MustCompile("trebi (?:--workspace <ws> )?app ([a-z][a-z-]*)([^`\n]*)")

// TestFrameworkSkillCommandsExist proves that each `trebi app` command of the skill, and each of its flags, is in the CLI.
func TestFrameworkSkillCommandsExist(t *testing.T) {
	t.Parallel()
	var app *ucli.Command
	for _, c := range cli.NewApp(cli.Options{}).Commands {
		if c.Name == "app" {
			app = c
		}
	}
	for _, name := range []string{"SKILL.md", "bun.md", "python.md"} {
		for _, m := range appCommandRE.FindAllStringSubmatch(frameworkFile(t, name, nil), -1) {
			cmd := app.Command(m[1])
			if cmd == nil {
				t.Errorf("%s: %q is no command of the CLI", name, m[0])
				continue
			}
			words := strings.Fields(m[2])
			if len(words) > 0 && cmd.Command(words[0]) != nil {
				cmd = cmd.Command(words[0])
			}
			for _, word := range words {
				flag, ok := strings.CutPrefix(strings.Trim(word, "[]"), "--")
				// The words after `tool` go to the tool of the app.
				if ok && m[1] != "tool" && !slices.ContainsFunc(cmd.Flags, func(f ucli.Flag) bool { return slices.Contains(f.Names(), flag) }) {
					t.Errorf("%s: %q: the command has no flag --%s", name, m[0], flag)
				}
			}
		}
	}
}

// TestFrameworkSkillNamesFieldTypes proves that the skill names each field type of the records.
func TestFrameworkSkillNamesFieldTypes(t *testing.T) {
	t.Parallel()
	file, err := parser.ParseFile(token.NewFileSet(), "records/schema.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	ast.Inspect(file, func(n ast.Node) bool {
		if v, ok := n.(*ast.ValueSpec); ok {
			if id, ok := v.Type.(*ast.Ident); ok && id.Name == "FieldType" {
				for _, value := range v.Values {
					if lit, ok := value.(*ast.BasicLit); ok {
						types = append(types, "`"+strings.Trim(lit.Value, `"`)+"`")
					}
				}
			}
		}
		return true
	})
	if len(types) == 0 {
		t.Fatal("records/schema.go has no constant of FieldType")
	}
	frameworkFile(t, "SKILL.md", types)
}

// frameworkFile reads a file of the skill and checks that it holds each phrase.
func frameworkFile(t *testing.T, name string, phrases []string) string {
	t.Helper()
	raw, err := fs.ReadFile(apps.Framework(), name)
	if err != nil {
		t.Fatal(err)
	}
	for _, phrase := range phrases {
		if !strings.Contains(string(raw), phrase) {
			t.Errorf("%s does not hold %q", name, phrase)
		}
	}
	return string(raw)
}
