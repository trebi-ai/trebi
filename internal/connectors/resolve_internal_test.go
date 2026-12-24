package connectors

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/routing"
	"github.com/trebi-ai/trebi/internal/secrets"
)

// TestTriggerIssues checks the trigger of a job against the event schema of
// a manifest.
func TestTriggerIssues(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	schema := `{"type":"object","required":["subject"],"properties":{"subject":{"type":"string"},"body":{"type":"string"}}}`
	if err := os.WriteFile(filepath.Join(dir, "mail.json"), []byte(schema), 0o644); err != nil {
		t.Fatal(err)
	}
	r := Resolved{Title: "Gmail", Dir: dir, Manifest: manifest.Manifest{Events: &manifest.Events{
		Types: []manifest.EventType{{Type: "mail.received", Schema: "mail.json"}},
	}}}
	md := "---\nharness: fake\ninputs:\n  body: {type: string, required: true}\n  topic: {type: string, required: true}\n" +
		"  note: {type: string, required: true}\n" +
		"---\n\n{{body}} {{topic}} {{note}}\n"
	j, err := job.ParseBytes("a/JOB.md", []byte(md))
	if err != nil || j.ParseError != "" {
		t.Fatalf("parse: %v %s", err, j.ParseError)
	}
	tr := routing.Route{Gets: routing.GetsEveryMessage, Filter: job.TriggerYAML{Types: []string{"mail.sent"}},
		Inputs: job.InputMap{{Name: "note", Value: "{{data.missing}}"}}}.Trigger("gmail")
	got := map[string]string{}
	for _, is := range r.triggerIssues(j, "route", tr) {
		got[is.Path] = is.Code
	}
	if got["route.types"] != job.CodeEventTypeUnknown || len(got) != 1 {
		t.Fatalf("unknown type: %v", got)
	}

	tr.Types = []string{"mail.received"}
	got = map[string]string{}
	for _, is := range r.triggerIssues(j, "route", tr) {
		got[is.Path] = is.Code
	}
	want := map[string]string{
		"route.inputs.body":  job.CodeMayBeEmpty,
		"route.inputs.topic": job.CodeRequiredUnfilled,
		"route.inputs.note":  job.CodeFieldUnknown,
	}
	if len(got) != len(want) {
		t.Fatalf("issues = %v", got)
	}
	for p, c := range want {
		if got[p] != c {
			t.Errorf("%s = %q, want %q", p, got[p], c)
		}
	}
}

// TestTriggerAccess checks the access of the runs that an event trigger
// starts, and the issue it gives.
func TestTriggerAccess(t *testing.T) {
	t.Parallel()
	read := manifest.Operation{Name: "search", Label: "Search mail", ReadOnly: true}
	write := manifest.Operation{Name: "label", Label: "Add a label"}
	conn := func(ops []manifest.Operation, channel bool) Resolved {
		r := Resolved{ID: "con_1", Slug: "gmail-3", Title: "Gmail (a@b.c)", Manifest: manifest.Manifest{Actions: &manifest.Actions{Operations: ops}}}
		if channel {
			r.Manifest.Channel = &manifest.Channel{}
		}
		return r
	}
	cases := []struct {
		name  string
		r     Resolved
		names []string
		want  TriggerAccess
		code  string
	}{
		{"named by slug", conn([]manifest.Operation{write}, false), []string{"gmail-3"}, AccessFull, ""},
		{"named by id", conn(nil, false), []string{"con_1"}, AccessFull, ""},
		{"read only", conn([]manifest.Operation{read, write}, false), []string{"other"}, AccessReadOnly, job.CodeTriggerAccessReadOnly},
		{"none", conn([]manifest.Operation{write}, false), nil, AccessNone, job.CodeTriggerAccessNone},
		{"channel", conn(nil, true), nil, AccessChannel, ""},
	}
	for _, tc := range cases {
		if got := tc.r.TriggerAccess(tc.r.Named(tc.names)); got != tc.want {
			t.Errorf("%s: access = %s, want %s", tc.name, got, tc.want)
		}
		issues := tc.r.accessIssues("route", tc.names)
		if tc.code == "" && len(issues) != 0 || tc.code != "" && (len(issues) != 1 || issues[0].Code != tc.code || issues[0].Path != "route") {
			t.Errorf("%s: issues = %+v", tc.name, issues)
		}
	}
	msg := conn([]manifest.Operation{read, write}, false).accessIssues("route", nil)[0].Message
	if msg != "Runs that Gmail (a@b.c) starts can read it: Search mail. They cannot change it." {
		t.Errorf("message = %q", msg)
	}
}

type stubSecrets struct{ rev int }

func (s *stubSecrets) Expand(_ context.Context, env map[string]string, _ secrets.Use) (secrets.Expanded, error) {
	return secrets.Expanded{Env: env}, nil
}

func (s *stubSecrets) Peek(_ context.Context, names []string) map[string]string {
	out := map[string]string{}
	for _, n := range names {
		out[n] = fmt.Sprintf("%s@%d", n, s.rev)
	}
	return out
}

func (s *stubSecrets) Bindings(context.Context, []string) map[string]secrets.Binding { return nil }

// The fingerprint follows the revision of a bound name, never its value.
func TestFingerprintUsesRevision(t *testing.T) {
	t.Parallel()
	stub := &stubSecrets{rev: 1}
	svc := &Service{secretSrc: stub}
	r := Resolved{Inputs: map[string]string{"TOKEN": "secret:gh"}}
	a := svc.fingerprint(r)
	if svc.fingerprint(r) != a {
		t.Fatal("the fingerprint is not stable")
	}
	stub.rev = 2
	if svc.fingerprint(r) == a {
		t.Fatal("a rebind did not change the fingerprint")
	}
}

// TestResolvedSendMode checks the default and the set send mode.
func TestResolvedSendMode(t *testing.T) {
	t.Parallel()
	chan2 := func(f ...string) Resolved {
		return Resolved{ID: "con_1", Slug: "chat", Manifest: manifest.Manifest{Channel: &manifest.Channel{Features: f}}}
	}
	cases := []struct {
		name string
		r    Resolved
		set  map[string]job.SendMode
		want job.SendMode
	}{
		{"history and rooms go through Trebi", chan2(manifest.FeatureHistory, manifest.FeatureRoomsList), nil, job.SendTrebi},
		{"no history is direct", chan2(manifest.FeatureRoomsList), nil, job.SendDirect},
		{"no channel is direct", Resolved{Slug: "x"}, nil, job.SendDirect},
		{"slug sets direct", chan2(manifest.FeatureHistory, manifest.FeatureRoomsList), map[string]job.SendMode{"chat": job.SendDirect}, job.SendDirect},
		{"id sets trebi", chan2(), map[string]job.SendMode{"con_1": job.SendTrebi}, job.SendTrebi},
		{"invalid mode is ignored", chan2(), map[string]job.SendMode{"chat": "bogus"}, job.SendDirect},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.r.SendMode(tc.set); got != tc.want {
				t.Fatalf("mode = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestWriteCheckedCommands proves that a connection that sends through Trebi
// gets a stub of each CLI command that refuses and names trebi channel send.
func TestWriteCheckedCommands(t *testing.T) {
	t.Parallel()
	r := Resolved{ID: "con_checked", Slug: "chat", Title: "Chat", Manifest: manifest.Manifest{
		Actions: &manifest.Actions{CLI: &manifest.CLIAction{Commands: []string{"chat-cli", "../x", ""}}},
		Channel: &manifest.Channel{},
	}}
	dir, err := r.writeCheckedCommands()
	if err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != "chat-cli" {
		t.Fatalf("stubs = %v, want chat-cli only", entries)
	}
	if again, err := r.writeCheckedCommands(); err != nil || again != dir {
		t.Fatalf("second write = %q, %v", again, err)
	}
	var stderr strings.Builder
	cmd := exec.Command(filepath.Join(dir, "chat-cli"), "send", "text")
	cmd.Stderr = &stderr
	var exit *exec.ExitError
	if err := cmd.Run(); !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("run = %v, want exit 1", err)
	}
	if !strings.Contains(stderr.String(), "chat sends through Trebi in this run; use trebi channel send --via chat") {
		t.Fatalf("stderr = %q", stderr.String())
	}
	none := Resolved{ID: "con_mcp", Manifest: manifest.Manifest{Actions: &manifest.Actions{}}}
	if dir, err := none.writeCheckedCommands(); dir != "" || err != nil {
		t.Fatalf("no CLI = %q, %v", dir, err)
	}
}
