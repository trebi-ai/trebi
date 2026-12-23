package job_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/job"
)

func TestSetDisabledPreservesComment(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "JOB.md")
	content := "---\n# keep me\nharness: claude\nworking_dir: .\ndisabled: false\n---\nbody\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := job.SetDisabled(path, true); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	if !strings.Contains(s, "# keep me") {
		t.Fatal("comment lost")
	}
	if !strings.Contains(s, "disabled: true") {
		t.Fatalf("%s", s)
	}
}

func TestMergePatchHarnessModel(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "JOB.md")
	content := "---\n# keep me\nharness: claude\nworking_dir: .\n---\nbody\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := job.MergePatchFrontmatter(path, map[string]any{"model": "opus"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	if !strings.Contains(s, "# keep me") {
		t.Fatal("comment lost")
	}
	if !strings.Contains(s, "harness:\n  name: claude\n  model: opus\n") {
		t.Fatalf("harness block: %s", s)
	}
	if strings.Contains(s, "effort:") {
		t.Fatalf("effort must stay unset: %s", s)
	}
	parsed, err := job.ParseBytes(path, data)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Harness != "claude" || parsed.Model != "opus" || parsed.Effort != "" {
		t.Fatalf("parsed: %+v", parsed)
	}

	// Clearing model collapses the node back to the scalar form.
	if err := job.MergePatchFrontmatter(path, map[string]any{"model": ""}); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(path)
	s = string(data)
	if !strings.Contains(s, "harness: claude\n") || strings.Contains(s, "model:") {
		t.Fatalf("collapse: %s", s)
	}
}

func TestPatchRelated(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "JOB.md")
	if err := os.WriteFile(path, []byte("---\nharness: claude\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	related := func() *bool {
		t.Helper()
		j, err := job.ParseFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return j.Related
	}
	if err := job.MergePatchFrontmatter(path, map[string]any{"related": false}); err != nil {
		t.Fatal(err)
	}
	if r := related(); r == nil || *r {
		t.Fatalf("related false: %v", r)
	}
	if err := job.MergePatchFrontmatter(path, map[string]any{"related": nil}); err != nil {
		t.Fatal(err)
	}
	if r := related(); r != nil {
		t.Fatalf("related null: %v", *r)
	}
	if err := job.MergePatchFrontmatter(path, map[string]any{"related": "no"}); err == nil || !strings.Contains(err.Error(), "related: must be true, false, or null") {
		t.Fatalf("related string: %v", err)
	}
}

func TestMergePatchKeepRuns(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "JOB.md")
	if err := os.WriteFile(path, []byte("---\nharness: claude\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	read := func() *job.Job {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		j, err := job.ParseBytes(path, data)
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	// A JSON number arrives as float64.
	if err := job.MergePatchFrontmatter(path, map[string]any{"keep_runs": float64(5)}); err != nil {
		t.Fatal(err)
	}
	if j := read(); j.KeepRuns == nil || *j.KeepRuns != 5 {
		t.Fatalf("keep_runs 5: %v", j.KeepRuns)
	}
	if err := job.MergePatchFrontmatter(path, map[string]any{"keep_runs": float64(0)}); err != nil {
		t.Fatal(err)
	}
	if j := read(); j.KeepRuns == nil || *j.KeepRuns != 0 {
		t.Fatalf("keep_runs 0: %v", j.KeepRuns)
	}
	if err := job.MergePatchFrontmatter(path, map[string]any{"keep_runs": nil}); err != nil {
		t.Fatal(err)
	}
	if j := read(); j.KeepRuns != nil {
		t.Fatalf("keep_runs null: %v", *j.KeepRuns)
	}
	for _, bad := range []any{float64(-1), 1.5, "3"} {
		if err := job.MergePatchFrontmatter(path, map[string]any{"keep_runs": bad}); err == nil {
			t.Fatalf("keep_runs %v accepted", bad)
		}
	}
	// A negative value in the file is a parse error.
	if j, _ := job.ParseBytes(path, []byte("---\nharness: claude\nkeep_runs: -2\n---\nbody\n")); j == nil || !strings.Contains(j.ParseError, "keep_runs") {
		t.Fatalf("negative keep_runs parsed: %+v", j)
	}
}

func TestMergePatchHarnessEffortKeepsModel(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "JOB.md")
	content := "---\nharness:\n  name: codex\n  model: gpt-5.4\n---\nbody\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := job.MergePatchFrontmatter(path, map[string]any{"effort": "high"}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	s := string(data)
	if !strings.Contains(s, "  model: gpt-5.4\n") || !strings.Contains(s, "  effort: high\n") {
		t.Fatalf("effort merge: %s", s)
	}
	if strings.Count(s, "harness:") != 1 {
		t.Fatalf("harness duplicated: %s", s)
	}
}

func TestSpecRender(t *testing.T) {
	t.Parallel()
	md, err := job.Spec{Prompt: "Run the sync.", Cron: "0 3 * * *", Harness: "codex"}.Render()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(md, "harness: codex") || !strings.Contains(md, "cron: 0 3 * * *") {
		t.Fatalf("front matter: %s", md)
	}
	if !strings.HasSuffix(md, "Run the sync.\n") {
		t.Fatalf("body: %q", md)
	}
	parsed, err := job.ParseBytes("sync/JOB.md", []byte(md))
	if err != nil {
		t.Fatalf("compose must produce a parseable job: %v", err)
	}
	if parsed.Harness != "codex" || len(parsed.Triggers) != 1 {
		t.Fatalf("%+v", parsed)
	}

	if _, err := (job.Spec{}).Render(); err == nil {
		t.Fatal("an empty spec must fail")
	}
	if md, _ := (job.Spec{Content: "---\nharness: claude\n---\n\nhi\n", Prompt: "ignored"}).Render(); !strings.Contains(md, "hi") {
		t.Fatalf("content must win: %s", md)
	}
}

func TestSpecRenderOmitsUnsetFields(t *testing.T) {
	t.Parallel()
	md, err := job.Spec{ID: "agt_0123456789", Prompt: "Go.", Description: "Watch usage."}.Render()
	if err != nil {
		t.Fatal(err)
	}
	// No harness key: the owner agent or the config default applies.
	want := "---\nid: agt_0123456789\ndescription: Watch usage.\n---\n\nGo.\n"
	if md != want {
		t.Fatalf("got:\n%s\nwant:\n%s", md, want)
	}
}

func TestSpecRenderFolder(t *testing.T) {
	t.Parallel()
	md, err := job.Spec{Prompt: "Go.", Description: "Watch.", Folder: " SEO "}.Render()
	if err != nil {
		t.Fatal(err)
	}
	if want := "description: Watch.\nfolder: SEO\n"; !strings.Contains(md, want) {
		t.Fatalf("got:\n%s", md)
	}
	if _, err := (job.Spec{Prompt: "Go.", Folder: "a/b"}).Render(); err == nil {
		t.Fatal("folder a/b accepted")
	}
	if _, err := (job.Spec{Content: "---\nharness: claude\n---\n\nhi\n", Folder: "SEO"}).Render(); err == nil {
		t.Fatal("folder with content accepted")
	}
}

func TestSpecRenderNestedHarness(t *testing.T) {
	t.Parallel()
	md, err := job.Spec{Prompt: "Run.", Harness: "claude", Model: "opus", Effort: "xhigh"}.Render()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(md, "harness:\n    name: claude\n    model: opus\n    effort: xhigh\n") {
		t.Fatalf("nested harness: %s", md)
	}
	parsed, err := job.ParseBytes("sync/JOB.md", []byte(md))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Harness != "claude" || parsed.Model != "opus" || parsed.Effort != "xhigh" {
		t.Fatalf("%+v", parsed)
	}
}

func TestSetArchived(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "JOB.md")
	src := "---\nharness: fake\n# keep me\ntitle: Old\n---\n\nBody.\n"
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	first := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	if err := job.SetArchived(path, first); err != nil {
		t.Fatal(err)
	}
	j, err := job.ParseFile(path)
	if err != nil || j.ArchivedAt != "2026-11-18T10:00:00Z" || !j.IsArchived() {
		t.Fatalf("archived_at = %q, %v", j.ArchivedAt, err)
	}
	if err := job.SetArchived(path, first.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if j, _ = job.ParseFile(path); j.ArchivedAt != "2026-11-18T10:00:00Z" {
		t.Fatalf("second archive changed the time: %q", j.ArchivedAt)
	}
	if err := job.SetArchived(path, time.Time{}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if string(data) != src {
		t.Fatalf("unarchive left changes:\n%s", data)
	}
}

func TestKeepArchived(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(name, text string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	lost := write("lost.md", "---\nharness: fake\n---\n\nBody.\n")
	if err := job.KeepArchived(lost, "2026-11-18T10:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if j, _ := job.ParseFile(lost); j.ArchivedAt != "2026-11-18T10:00:00Z" {
		t.Fatalf("lost key not restored: %q", j.ArchivedAt)
	}
	kept := write("kept.md", "---\nharness: fake\narchived_at: 2026-11-19T10:00:00Z\n---\n\nBody.\n")
	if err := job.KeepArchived(kept, "2026-11-18T10:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if j, _ := job.ParseFile(kept); j.ArchivedAt != "2026-11-19T10:00:00Z" {
		t.Fatalf("new value changed: %q", j.ArchivedAt)
	}
	plain := write("plain.md", "---\nharness: fake\n---\n\nBody.\n")
	if err := job.KeepArchived(plain, ""); err != nil {
		t.Fatal(err)
	}
	if j, _ := job.ParseFile(plain); j.ArchivedAt != "" {
		t.Fatalf("empty prev wrote %q", j.ArchivedAt)
	}
}

func TestTeamKeysPerKind(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, file, team string
		wantErr          string
	}{
		{"job can_ask", "JOB.md", "can_ask: [legal]", "team.can_ask and team.chains belong in AGENT.md"},
		{"job chains", "JOB.md", "chains: false", "team.can_ask and team.chains belong in AGENT.md"},
		{"agent handoff", "AGENT.md", "handoff: true", "team.handoff belongs in the JOB.md"},
		{"job handoff", "JOB.md", "handoff: true", ""},
		{"agent can_ask", "AGENT.md", "can_ask: [legal]", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			data := "---\ndescription: Test.\nharness: claude\nteam:\n  " + tc.team + "\n---\nbody\n"
			j, err := job.ParseBytes(filepath.Join("ops", tc.file), []byte(data))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err %v; want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || j == nil {
				t.Fatalf("parse: %v", err)
			}
			if tc.file == "JOB.md" && (j.Team == nil || j.Team.Handoff == nil || !*j.Team.Handoff) {
				t.Fatalf("team %+v", j.Team)
			}
		})
	}
}

func TestPatchTeamHandoff(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "JOB.md")
	if err := os.WriteFile(path, []byte("---\n# keep me\nharness: claude\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	read := func() *job.Job {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		j, err := job.ParseBytes(path, data)
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	for _, p := range []map[string]any{{"team.handoff": true}, {"team": map[string]any{"handoff": true}}} {
		if err := job.MergePatchFrontmatter(path, p); err != nil {
			t.Fatal(err)
		}
		if j := read(); j.Team == nil || j.Team.Handoff == nil || !*j.Team.Handoff {
			t.Fatalf("true: %+v", j.Team)
		}
	}
	if err := job.MergePatchFrontmatter(path, map[string]any{"team.handoff": false}); err != nil {
		t.Fatal(err)
	}
	if j := read(); j.Team == nil || j.Team.Handoff == nil || *j.Team.Handoff {
		t.Fatalf("false: %+v", j.Team)
	}
	if err := job.MergePatchFrontmatter(path, map[string]any{"team.handoff": nil}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if j := read(); j.Team != nil || strings.Contains(string(data), "team") || !strings.Contains(string(data), "# keep me") {
		t.Fatalf("null: %+v\n%s", j.Team, data)
	}
	if err := job.MergePatchFrontmatter(path, map[string]any{"team.handoff": "yes"}); err == nil {
		t.Fatal("string accepted")
	}
	agent := filepath.Join(t.TempDir(), "AGENT.md")
	if err := os.WriteFile(agent, []byte("---\ndescription: Test.\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := job.MergePatchFrontmatter(agent, map[string]any{"team.handoff": true}); err == nil {
		t.Fatal("agent patch accepted")
	}
}

func TestMergePatchSteps(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "JOB.md")
	if err := os.WriteFile(path, []byte("---\nharness: claude\n# keep me\ntriggers:\n  - cron: \"0 9 * * *\"\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	patch := map[string]any{
		"steps": []any{map[string]any{
			"id": "dump", "run": "pg_dump -Fc out.dump", "retry": map[string]any{"attempts": float64(3)},
			"inputs":  map[string]any{"size": map[string]any{"ref": "steps.a.b"}, "count": map[string]any{"value": float64(3)}},
			"outputs": []any{map[string]any{"name": "size", "type": "integer"}},
		}},
		"on_fail": "alert",
	}
	if err := job.MergePatchFrontmatter(path, patch); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(data); !strings.Contains(s, "# keep me\ntriggers:") || !strings.Contains(s, "\nsteps:\n  - id: dump\n") || !strings.Contains(s, "on_fail: alert\n") {
		t.Fatalf("file:\n%s", s)
	}
	j, err := job.ParseBytes(path, data)
	if err != nil || len(j.Steps) != 1 || len(j.Triggers) != 1 || j.OnFail != job.OnFailAlert {
		t.Fatalf("parsed: %v %+v", err, j)
	}
	dump := j.Steps[0]
	if dump.Retry.Attempts != 3 || len(dump.Outputs) != 1 || len(dump.Inputs) != 2 {
		t.Fatalf("step = %+v", dump)
	}
	// The JSON object keeps the names: a reference and a literal value.
	for _, in := range dump.Inputs {
		switch in.Name {
		case "size":
			if in.Ref != "steps.a.b" || in.Value != nil {
				t.Fatalf("size = %+v", in)
			}
		case "count":
			if in.Ref != "" || in.Value != 3 {
				t.Fatalf("count = %+v", in)
			}
		default:
			t.Fatalf("unknown input %+v", in)
		}
	}
	// A null value removes the block and keeps the other keys.
	if err := job.MergePatchFrontmatter(path, map[string]any{"steps": nil}); err != nil {
		t.Fatal(err)
	}
	if data, _ = os.ReadFile(path); strings.Contains(string(data), "steps") || !strings.Contains(string(data), "on_fail: alert") || !strings.Contains(string(data), "# keep me") {
		t.Fatalf("after remove:\n%s", data)
	}
	if err := job.MergePatchFrontmatter(path, map[string]any{"steps": map[string]any{"id": "a"}}); err == nil || !strings.Contains(err.Error(), "want a list of steps") {
		t.Fatalf("a map of steps: %v", err)
	}
	if err := job.MergePatchFrontmatter(path, map[string]any{"on_fail": "stop"}); err == nil {
		t.Fatal("on_fail stop accepted at job level")
	}
	if err := job.MergePatchFrontmatter(path, map[string]any{"on_fail": nil}); err != nil {
		t.Fatal(err)
	}
	if data, _ = os.ReadFile(path); strings.Contains(string(data), "on_fail") {
		t.Fatalf("on_fail must be removed:\n%s", data)
	}
}

// TestMergePatchOutputs: a patch sets, changes, and removes the outputs
// block. A default and a bad entry are errors before any write, and only a
// JOB.md holds the block.
func TestMergePatchOutputs(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "reply", "JOB.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("---\nharness: claude\n# keep me\n---\n\nReply.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	set := func(entries ...map[string]any) error {
		list := make([]any, len(entries))
		for i, e := range entries {
			list[i] = e
		}
		return job.MergePatchFrontmatter(path, map[string]any{"outputs": list})
	}
	severity := map[string]any{"name": "severity", "type": "string", "required": true, "enum": []any{"none", "low", "high"}}
	if err := set(severity, map[string]any{"name": "count", "type": "integer", "min": 1}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(data); !strings.Contains(s, "# keep me\noutputs:\n  severity: {type: string, required: true, enum: [none, low, high]}\n") {
		t.Fatalf("file:\n%s", s)
	}
	j, err := job.ParseFile(path)
	if err != nil || len(j.Outputs) != 2 || j.Outputs[1].Name != "count" || j.Issues(false).Err() != nil {
		t.Fatalf("parsed: %v %+v issues %+v", err, j.Outputs, j.Issues(false))
	}
	// A change replaces the whole block.
	if err := set(map[string]any{"name": "title", "type": "string"}); err != nil {
		t.Fatal(err)
	}
	if j, _ = job.ParseFile(path); strings.Join(j.Outputs.Names(), ",") != "title" {
		t.Fatalf("after the change: %+v", j.Outputs)
	}
	before, _ := os.ReadFile(path)
	for name, bad := range map[string]map[string]any{
		"default": {"name": "severity", "type": "string", "default": "low"},
		"type":    {"name": "severity", "type": "date"},
		"name":    {"type": "string"},
	} {
		if err := set(bad); err == nil {
			t.Fatalf("a bad %s is accepted", name)
		}
	}
	if err := job.MergePatchFrontmatter(path, map[string]any{"outputs": map[string]any{"name": "severity"}}); err == nil || !strings.Contains(err.Error(), "want a list of outputs") {
		t.Fatalf("a map of outputs: %v", err)
	}
	if err := job.MergePatchFrontmatter(path, map[string]any{"outputs": []any{map[string]any{"name": "severity", "type": "string", "default": "low"}}}); err == nil ||
		!strings.Contains(err.Error(), "outputs.severity: an output has no default") {
		t.Fatalf("a default on an output: %v", err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatalf("a failed patch wrote the file:\n%s", after)
	}
	if err := job.MergePatchFrontmatter(path, map[string]any{"outputs": nil}); err != nil {
		t.Fatal(err)
	}
	if data, _ = os.ReadFile(path); strings.Contains(string(data), "outputs") || !strings.Contains(string(data), "# keep me") {
		t.Fatalf("after remove:\n%s", data)
	}
	agent := filepath.Join(t.TempDir(), "AGENT.md")
	if err := os.WriteFile(agent, []byte("---\ndescription: Test.\n---\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := job.MergePatchFrontmatter(agent, map[string]any{"outputs": []any{severity}}); err == nil || !strings.Contains(err.Error(), "outputs: belongs in a JOB.md") {
		t.Fatalf("an outputs patch on an agent: %v", err)
	}
	if data, _ = os.ReadFile(agent); strings.Contains(string(data), "outputs") {
		t.Fatalf("the agent file holds outputs:\n%s", data)
	}
}

func TestSpecRenderSteps(t *testing.T) {
	t.Parallel()
	spec := job.Spec{Title: "Backup", OnFail: job.OnFailAlert, Steps: job.Steps{{ID: "dump", Run: "pg_dump out.dump", Outputs: job.Outputs{{Name: "size", Type: job.InputInteger}}}}}
	md, err := spec.Render()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(md, "steps:\n") || !strings.Contains(md, "on_fail: alert\n---\n") {
		t.Fatalf("render:\n%s", md)
	}
	j, err := job.ParseBytes("agents/ops/backup/JOB.md", []byte(md))
	if err != nil || j.Runtime != job.RuntimeSteps || j.Prompt != "" || j.Title != "Backup" || j.OnFail != job.OnFailAlert {
		t.Fatalf("parsed: %v runtime %q prompt %q", err, j.Runtime, j.Prompt)
	}
	if dump := j.Steps[0]; dump.Run != "pg_dump out.dump" || len(dump.Outputs) != 1 || j.Issues(false).Err() != nil {
		t.Fatalf("step = %+v, issues = %+v", dump, j.Issues(false))
	}
	// A step job has no prompt: Notes is its body.
	if md, err = (job.Spec{Steps: job.Steps{{ID: "dump", Run: "pg_dump"}}, Notes: "Only on Sundays."}).Render(); err != nil {
		t.Fatal(err)
	}
	if j, _ = job.ParseBytes("agents/ops/backup/JOB.md", []byte(md)); !strings.HasSuffix(md, "---\n\nOnly on Sundays.\n") || j.Notes != "Only on Sundays." {
		t.Fatalf("notes: %q\n%s", j.Notes, md)
	}
	// A step job with no step keeps runtime: steps and steps: [].
	md, err = (job.Spec{ID: "jb_0123456789", StepJob: true}).Render()
	if err != nil || !strings.HasPrefix(md, "---\nid: jb_0123456789\n") || !strings.Contains(md, "runtime: steps\nsteps: []\n---\n") || strings.Contains(md, "harness") {
		t.Fatalf("empty step job: %v\n%s", err, md)
	}
	if j, err = job.ParseBytes("agents/ops/backup/JOB.md", []byte(md)); err != nil || !j.IsSteps() || len(j.Steps) != 0 || j.Notes != "" || j.Issues(false).Err() != nil {
		t.Fatalf("parsed empty step job: %v %+v issues %+v", err, j, j.Issues(false))
	}
	// A prompt or a harness with steps is an error.
	for _, bad := range []job.Spec{
		{StepJob: true, Prompt: "Do it."},
		{Steps: job.Steps{{ID: "dump", Run: "pg_dump"}}, Prompt: "Do it."},
		{StepJob: true, Harness: "claude"},
		{StepJob: true, Model: "opus"},
		{StepJob: true, Effort: "high"},
	} {
		if _, err = bad.Render(); err == nil || !strings.Contains(err.Error(), "a step job has no prompt and no harness") {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	if _, err := (job.Spec{}).Render(); err == nil || !strings.Contains(err.Error(), "prompt or content is required") {
		t.Fatalf("an empty spec: %v", err)
	}
}

func TestMergePatchBytes(t *testing.T) {
	t.Parallel()
	orig := "---\n# keep me\nharness: claude\non_fail: alert\nsteps:\n  - id: a\n    run: pg_dump\n---\n\nNotes.\n"
	patch := func() map[string]any {
		return map[string]any{"title": "Nightly", "steps": []any{map[string]any{"id": "a", "run": "pg_dump", "timeout": "20m"}}}
	}
	data := []byte(orig)
	out, err := job.MergePatchBytes(data, patch())
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != orig {
		t.Fatalf("MergePatchBytes changed its input:\n%s", data)
	}
	path := filepath.Join(t.TempDir(), "JOB.md")
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := job.MergePatchFrontmatter(path, patch()); err != nil {
		t.Fatal(err)
	}
	file, _ := os.ReadFile(path)
	if string(out) != string(file) || !strings.Contains(string(out), "# keep me") || !strings.Contains(string(out), "timeout: 20m") {
		t.Fatalf("bytes and file differ:\n%s\n%s", out, file)
	}
	if same, err := job.MergePatchBytes(data, nil); err != nil || string(same) != orig {
		t.Fatalf("an empty patch: %v %s", err, same)
	}
	if _, err := job.MergePatchBytes(data, map[string]any{"nope": 1}); err == nil || !strings.Contains(err.Error(), "unknown patch field") {
		t.Fatalf("an unknown field: %v", err)
	}
	if _, err := job.MergePatchBytes([]byte("no front matter"), patch()); err == nil {
		t.Fatal("a file with no front matter")
	}
}
