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

	ucli "github.com/urfave/cli/v3"

	"github.com/trebi-ai/trebi-artifacts/elements"

	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/cli"
)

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
	for _, name := range []string{"SKILL.md", "deno.md", "python.md"} {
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
