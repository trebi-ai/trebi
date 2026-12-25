package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/guides/guidestest"
	"github.com/urfave/cli/v3"
)

func TestGuideListAndGet(t *testing.T) {
	out, err := runCLI(t, nil, "guide", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"topic"`) || !strings.Contains(out, "getting-started") {
		t.Fatalf("list: %s", out)
	}
	out, err = runCLI(t, nil, "guide", "getting-started")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Fresh install") {
		t.Fatalf("get body: %s", out)
	}
	_, err = runCLI(t, nil, "guide", "no-such-topic")
	if err == nil {
		t.Fatal("want error for unknown topic")
	}
}

func TestGuideCommandDrift(t *testing.T) {
	t.Parallel()
	app := NewApp(Options{})
	files := guideSources(t)
	var failed int
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, inv := range guidestest.Invocations(f, string(data)) {
			if err := resolveCLI(app, inv.Words); err != nil {
				t.Errorf("%s:%d: %s\n  %v", relGuide(f), inv.Line, inv.Raw, err)
				failed++
			}
		}
	}
	if failed > 0 {
		t.Fatalf("%d unknown trebi invocations", failed)
	}
}

func resolveCLI(app *cli.Command, words []string) error {
	cmd := app
	for i, w := range words {
		sub := findNamed(cmd.Commands, w)
		if sub == nil {
			if i == 0 {
				return fmt.Errorf("unknown command %q", w)
			}
			return nil
		}
		cmd = sub
	}
	return nil
}

func findNamed(cmds []*cli.Command, name string) *cli.Command {
	for _, c := range cmds {
		if c == nil {
			continue
		}
		if c.Name == name {
			return c
		}
		for _, a := range c.Aliases {
			if a == name {
				return c
			}
		}
	}
	return nil
}

func guideSources(t *testing.T) []string {
	t.Helper()
	var files []string
	skill := filepath.Join("..", "..", "SKILL.md")
	if _, err := os.Stat(skill); err != nil {
		t.Fatal(err)
	}
	files = append(files, skill)
	dir := filepath.Join("..", "guides")
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".md") {
			files = append(files, filepath.Join(dir, e.Name()))
		}
	}
	return files
}

func relGuide(path string) string {
	return filepath.ToSlash(path)
}
