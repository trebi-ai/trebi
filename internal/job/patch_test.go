package job_test

import (
	"os"
	"path/filepath"
	"reflect"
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

func TestMergePatchFrontmatterConnectors(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "AGENT.md")
	src := "---\nharness: fake\nkit:\n  connectors: [kitone]\nconnectors:\n  - old\n  - older\ntitle: T\n---\n\nBody.\n"
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := job.MergePatchFrontmatter(path, map[string]any{"connectors": []any{"github", "slack"}}); err != nil {
		t.Fatal(err)
	}
	j, err := job.ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(j.Connectors, []string{"github", "slack"}) {
		t.Fatalf("connectors = %v", j.Connectors)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), "  connectors: [kitone]\n") || strings.Contains(string(data), "old") {
		t.Fatalf("patch touched the kit list or kept old items: %s", data)
	}
	if j.Title != "T" {
		t.Fatalf("title = %q", j.Title)
	}

	// An empty list clears the job list, so the kit list applies.
	if err := job.MergePatchFrontmatter(path, map[string]any{"connectors": []any{}}); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(path)
	if !strings.Contains(string(data), "\nconnectors: []\n") {
		t.Fatalf("clear: %s", data)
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

func TestMergePatchContactsOther(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, src, value, want string }{
		{"no key", "---\ntitle: T\n---\n", "block", "title: T\ncontacts_other: block\n"},
		{"replace", "---\ncontacts_other: block\ncontacts: [admins]\n---\n", "Ask", "contacts_other: ask\ncontacts: [admins]\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "AGENT.md")
			if err := os.WriteFile(path, []byte(tc.src), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := job.MergePatchFrontmatter(path, map[string]any{"contacts_other": tc.value}); err != nil {
				t.Fatal(err)
			}
			data, _ := os.ReadFile(path)
			if got := strings.SplitN(string(data), "---\n", 3)[1]; got != tc.want {
				t.Fatalf("got\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
	path := filepath.Join(t.TempDir(), "AGENT.md")
	_ = os.WriteFile(path, []byte("---\ncontacts_other: block\ntitle: T\n---\n"), 0o644)
	if err := job.MergePatchFrontmatter(path, map[string]any{"contacts_other": nil}); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); strings.Contains(string(data), "contacts_other") {
		t.Fatalf("null kept the key: %s", data)
	}
	for _, bad := range []any{"maybe", 1, []any{"ask"}} {
		if err := job.MergePatchFrontmatter(path, map[string]any{"contacts_other": bad}); err == nil {
			t.Fatalf("%v passed", bad)
		}
	}
	jobPath := filepath.Join(t.TempDir(), "JOB.md")
	_ = os.WriteFile(jobPath, []byte("---\ntitle: T\n---\n"), 0o644)
	if err := job.MergePatchFrontmatter(jobPath, map[string]any{"contacts_other": "block"}); err == nil || !strings.Contains(err.Error(), "AGENT.md") {
		t.Fatalf("job file: %v", err)
	}
}

func TestSpecRenderContactsOther(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]bool{"": false, "ask": false, "block": true} {
		out, err := job.Spec{Prompt: "Go.", Harness: "claude", ContactsOther: value}.Render()
		if err != nil || strings.Contains(out, "contacts_other: block") != want {
			t.Errorf("%q: %v\n%s", value, err, out)
		}
	}
	if _, err := (job.Spec{Prompt: "Go.", ContactsOther: "maybe"}).Render(); err == nil {
		t.Fatal("maybe passed")
	}
}

func TestMergePatchEmailAcceptUnknownKey(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "AGENT.md")
	_ = os.WriteFile(path, []byte("---\ntitle: T\n---\n"), 0o644)
	err := job.MergePatchFrontmatter(path, map[string]any{"email_accept": []any{"x@y.com"}})
	if err == nil || !strings.Contains(err.Error(), "unknown patch field") || !strings.Contains(err.Error(), "contacts") {
		t.Fatalf("error = %v", err)
	}
}

func TestMergePatchFolder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "JOB.md")
	if err := os.WriteFile(path, []byte("---\nharness: claude\n---\n\nBody.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	folder := func() string {
		t.Helper()
		j, err := job.ParseFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return j.Folder
	}
	steps := []struct {
		value any
		want  string
	}{
		{"SEO", "SEO"},
		{"Growth: Q4", "Growth: Q4"},
		{"", ""},
	}
	for _, s := range steps {
		if err := job.MergePatchFrontmatter(path, map[string]any{"folder": s.value}); err != nil {
			t.Fatalf("patch %v: %v", s.value, err)
		}
		if got := folder(); got != s.want {
			t.Fatalf("after %v: folder=%q want %q", s.value, got, s.want)
		}
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), "folder") {
		t.Fatalf("empty folder left the key:\n%s", data)
	}
	before := data
	if err := job.MergePatchFrontmatter(path, map[string]any{"folder": "a/b", "title": "X"}); err == nil {
		t.Fatal("folder a/b accepted")
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatalf("a bad folder changed the file:\n%s", after)
	}
}

func TestMergePatchFolderOnAgent(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "agents", "cmo", "AGENT.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("---\nharness: claude\n---\n\nLead.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := job.MergePatchFrontmatter(path, map[string]any{"folder": "SEO"})
	if err == nil || !strings.Contains(err.Error(), "applies only to a job") {
		t.Fatalf("err=%v", err)
	}
}

func TestMergePatchEnvFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "JOB.md")
	if err := os.WriteFile(path, []byte("---\nharness: fake\n---\n\nBody.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	read := func() *job.Job {
		t.Helper()
		j, err := job.ParseFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	for _, tc := range []struct {
		v    any
		want *bool
	}{{false, new(false)}, {"true", new(true)}, {nil, nil}} {
		if err := job.MergePatchFrontmatter(path, map[string]any{"env_file": tc.v}); err != nil {
			t.Fatal(err)
		}
		if got := read().EnvFile; !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("env_file %v: got %v, want %v", tc.v, got, tc.want)
		}
	}
	if err := job.MergePatchFrontmatter(path, map[string]any{"env_file": "maybe"}); err == nil {
		t.Fatal("bad env_file value accepted")
	}
}

func TestPatchRefusesArchivedAt(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "JOB.md")
	if err := os.WriteFile(path, []byte("---\nharness: fake\n---\n\nBody.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := job.MergePatchFrontmatter(path, map[string]any{"archived_at": "2026-11-18T10:00:00Z"}); err == nil {
		t.Fatal("patch of archived_at must fail")
	}
}

func TestPatchBackupFalseScalarToMap(t *testing.T) {
	t.Parallel()
	s, j := patchJob(t, "---\nharness: claude-btd\ntitle: T\n---\nbody\n", map[string]any{"backup": false})
	if !strings.Contains(s, "harness:\n  name: claude-btd\n  backup: false\n") || !strings.Contains(s, "title: T") {
		t.Fatalf("file: %s", s)
	}
	if j.Harness != "claude-btd" || j.Backup == nil || *j.Backup {
		t.Fatalf("parsed: %q %v", j.Harness, j.Backup)
	}
	// A string value works, and a node with no name stays valid.
	s, j = patchJob(t, "---\ntitle: T\n---\nbody\n", map[string]any{"backup": "false"})
	if !strings.Contains(s, "harness:\n  backup: false\n") || j.Harness != "" || j.Backup == nil {
		t.Fatalf("no name: %s", s)
	}
}

func TestPatchBackupNullRemoves(t *testing.T) {
	t.Parallel()
	src := "---\nharness:\n  name: claude-btd\n  backup: false\n---\nbody\n"
	for _, v := range []any{nil, true} {
		s, j := patchJob(t, src, map[string]any{"backup": v})
		if strings.Contains(s, "backup") || !strings.Contains(s, "harness: claude-btd\n") || j.Backup != nil {
			t.Fatalf("value %v: %s", v, s)
		}
	}
	// A node that holds only the opt-out goes away.
	s, _ := patchJob(t, "---\nharness:\n  backup: false\ntitle: T\n---\nbody\n", map[string]any{"backup": nil})
	if strings.Contains(s, "harness") || !strings.Contains(s, "title: T") {
		t.Fatalf("empty node: %s", s)
	}
	path := filepath.Join(t.TempDir(), "JOB.md")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := job.MergePatchFrontmatter(path, map[string]any{"backup": "maybe"}); err == nil {
		t.Fatal("a bad backup value was accepted")
	}
}

func TestPatchUnknownKeyListsBackup(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "JOB.md")
	if err := os.WriteFile(path, []byte("---\nharness: claude\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := job.MergePatchFrontmatter(path, map[string]any{"nope": 1})
	if err == nil || !strings.Contains(err.Error(), "model, effort, backup") {
		t.Fatalf("err = %v", err)
	}
}

func patchJob(t *testing.T, src string, patch map[string]any) (string, *job.Job) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "JOB.md")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := job.MergePatchFrontmatter(path, patch); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	j, err := job.ParseFile(path)
	if err != nil {
		t.Fatalf("parse %s: %v", data, err)
	}
	return string(data), j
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

func TestMergePatchMemory(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"AGENT.md", "JOB.md"} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), file)
			src := "---\nharness: fake\nmemory: false\n---\n\nBody.\n"
			if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := job.MergePatchFrontmatter(path, map[string]any{"memory": true}); err != nil {
				t.Fatal(err)
			}
			if data, _ := os.ReadFile(path); !strings.Contains(string(data), "memory: true\n") {
				t.Fatalf("true:\n%s", data)
			}
			if err := job.MergePatchFrontmatter(path, map[string]any{"memory": nil}); err != nil {
				t.Fatal(err)
			}
			data, _ := os.ReadFile(path)
			if strings.Contains(string(data), "memory") {
				t.Fatalf("null kept the key:\n%s", data)
			}
			for _, bad := range []any{map[string]any{"max_bytes": 10}, []any{"x"}, "maybe"} {
				err := job.MergePatchFrontmatter(path, map[string]any{"memory": bad})
				if err == nil || !strings.Contains(err.Error(), "memory: want true, false, or null") {
					t.Fatalf("%v: err = %v", bad, err)
				}
				if after, _ := os.ReadFile(path); string(after) != string(data) {
					t.Fatalf("%v changed the file:\n%s", bad, after)
				}
			}
		})
	}
}
