package job_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/job"
)

func TestMergePatchFrontmatter(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "JOB.md")
	src := "---\nharness: fake\ntitle: Old\n# important comment\nsession:\n  idle_timeout: 5m\n---\n\nBody.\n"
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	err := job.MergePatchFrontmatter(path, map[string]any{
		"harness":  "claude",
		"title":    "New",
		"session":  map[string]any{"if_running": "replace", "idle_timeout": "10m", "continue": "7d"},
		"disabled": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	s := string(data)
	if !strings.Contains(s, "harness: claude") {
		t.Fatalf("harness: %s", s)
	}
	if !strings.Contains(s, "title: New") {
		t.Fatalf("title: %s", s)
	}
	if !strings.Contains(s, "if_running: replace") {
		t.Fatalf("if_running: %s", s)
	}
	if !strings.Contains(s, "idle_timeout: 10m") {
		t.Fatalf("idle_timeout: %s", s)
	}
	if !strings.Contains(s, "# important comment") {
		t.Fatalf("comment lost: %s", s)
	}
	if !strings.Contains(s, "disabled: true") {
		t.Fatalf("disabled: %s", s)
	}
	j, err := job.ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if j.Harness != "claude" || !j.Disabled || j.Session.IfRunning != "replace" || j.Session.Continue != "7d" {
		t.Fatalf("%+v", j)
	}
}

func TestMergePatchContacts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, src, want string }{
		{"block list", "---\ncontacts:\n  - admins\n  - \"@acme.com\"\ntitle: T\n---\n", "contacts: [\"admins\", \"a@b.com\"]\ntitle: T\n"},
		{"flow list", "---\ncontacts: [admins]\n---\n", "contacts: [\"admins\", \"a@b.com\"]\n"},
		{"no key", "---\ntitle: T\n---\n", "title: T\ncontacts: [\"admins\", \"a@b.com\"]\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "AGENT.md")
			if err := os.WriteFile(path, []byte(tc.src), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := job.MergePatchFrontmatter(path, map[string]any{"contacts": []string{"admins", "A@b.com"}}); err != nil {
				t.Fatal(err)
			}
			data, _ := os.ReadFile(path)
			if got := strings.SplitN(string(data), "---\n", 3)[1]; got != tc.want {
				t.Fatalf("got\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
	path := filepath.Join(t.TempDir(), "AGENT.md")
	_ = os.WriteFile(path, []byte("---\ncontacts: [admins]\ntitle: T\n---\n"), 0o644)
	if err := job.MergePatchFrontmatter(path, map[string]any{"contacts": nil}); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); strings.Contains(string(data), "contacts") {
		t.Fatalf("null kept the key: %s", data)
	}
	for _, bad := range []any{[]any{"not an address"}, []any{"allowlist"}, []any{1}, "admins"} {
		if err := job.MergePatchFrontmatter(path, map[string]any{"contacts": bad}); err == nil {
			t.Fatalf("%v passed", bad)
		}
	}
}

// TestMergePatchAtomic: a refused field leaves the file bytes as they were,
// also when an earlier field of the same patch is valid.
func TestMergePatchAtomic(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, file, src string }{
		{"job", "JOB.md", "---\nharness: fake\ndescription: old\n---\n\nBody.\n"},
		{"agent", "AGENT.md", "---\nharness: fake\ndescription: old\ncontacts: [admins]\n---\n\nBody.\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), tc.file)
			if err := os.WriteFile(path, []byte(tc.src), 0o644); err != nil {
				t.Fatal(err)
			}
			err := job.MergePatchFrontmatter(path, map[string]any{"description": "new", "contacts": "[admins]"})
			if err == nil {
				t.Fatal("bad contacts passed")
			}
			if data, _ := os.ReadFile(path); string(data) != tc.src {
				t.Fatalf("file changed:\n%s", data)
			}
		})
	}
}

// TestMergePatchAtomicAgent: the scratch copy keeps the AGENT.md rules, so a
// key that only an agent holds passes, and a job-only key fails.
func TestMergePatchAtomicAgent(t *testing.T) {
	t.Parallel()
	src := "---\nharness: fake\ndescription: old\n---\n\nBody.\n"
	path := filepath.Join(t.TempDir(), "AGENT.md")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := job.MergePatchFrontmatter(path, map[string]any{"description": "new", "folder": "SEO"}); err == nil {
		t.Fatal("folder passed on an agent")
	}
	if data, _ := os.ReadFile(path); string(data) != src {
		t.Fatalf("file changed:\n%s", data)
	}
	if err := job.MergePatchFrontmatter(path, map[string]any{"description": "new", "contacts_other": "block"}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), "description: new") || !strings.Contains(string(data), "contacts_other: block") {
		t.Fatalf("patch lost:\n%s", data)
	}
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
		t.Fatalf("scratch left in the folder: %v", entries)
	}
}
