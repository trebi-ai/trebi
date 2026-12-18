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

// A caller looks up the MCP command in its own PATH, so a command in the bin
// folder gets its full path.
func TestMCPServerBinCommand(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "tool"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	for cmd, want := range map[string]string{
		"tool":       filepath.Join(dir, "bin", "tool"),
		"npx":        "npx",
		"/usr/bin/x": "/usr/bin/x",
	} {
		r := Resolved{Slug: "demo", Dir: dir, Manifest: manifest.Manifest{Actions: &manifest.Actions{MCP: &manifest.MCPAction{Command: cmd}}}}
		srv, _, err := (&Service{}).MCPServer(context.Background(), r)
		if err != nil {
			t.Fatal(err)
		}
		if srv.Command != want {
			t.Errorf("%s: command = %q, want %q", cmd, srv.Command, want)
		}
	}
}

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

// TestJobSendIssuesJobModeWins proves that the mode of a job wins over the
// kit of its owner, and that a job connection counts once.
func TestJobSendIssuesJobModeWins(t *testing.T) {
	t.Parallel()
	r := Resolved{ID: "con_1", Slug: "slack", Manifest: manifest.Manifest{
		Actions: &manifest.Actions{CLI: &manifest.CLIAction{Commands: []string{"slack-cli"}}},
		Channel: &manifest.Channel{},
		Events:  &manifest.Events{Types: []manifest.EventType{{Type: manifest.EventMessage}}},
	}}
	resolve := func(string) (Resolved, bool) { return r, true }
	owner := &job.KitYAML{Connectors: []string{"slack"}, Send: map[string]job.SendMode{"slack": job.SendTrebi}}
	j := &job.Job{Kind: "job", Prompt: "Send it with slack-cli send.", Connectors: []string{"slack"}}
	if got := kitSendIssues(j, owner, resolve); len(got) != 1 {
		t.Fatalf("issues = %+v, want one", got)
	}
	j.ConnectorSend = map[string]job.SendMode{"slack": job.SendDirect}
	if got := kitSendIssues(j, owner, resolve); len(got) != 0 {
		t.Fatalf("issues = %+v, want none: the job sends directly", got)
	}
}

// TestSendIssues checks the send warnings of an agent kit and of an owned job.
func TestSendIssues(t *testing.T) {
	t.Parallel()
	conn := func(channel bool) Resolved {
		r := Resolved{ID: "con_1", Slug: "slack", Title: "Slack", Manifest: manifest.Manifest{
			Actions: &manifest.Actions{CLI: &manifest.CLIAction{Commands: []string{"slack-cli"}}},
		}}
		if channel {
			r.Manifest.Channel = &manifest.Channel{}
			r.Manifest.Events = &manifest.Events{Types: []manifest.EventType{{Type: manifest.EventMessage}}}
		}
		return r
	}
	trebi := map[string]job.SendMode{"slack": job.SendTrebi}
	cases := []struct {
		name     string
		channel  bool
		kind     string
		send     map[string]job.SendMode
		body     string
		followup string
		want     []string // code, path, and message part
	}{
		{"direct by default", true, "agent", nil, "Hello.", "",
			[]string{"send_unchecked kit.connectors slack sends with its own tools"}},
		{"direct set", true, "agent", map[string]job.SendMode{"slack": job.SendDirect}, "Hello.", "",
			[]string{"send_unchecked kit.connectors Set send: trebi on slack"}},
		{"direct warns about privacy", true, "agent", map[string]job.SendMode{"slack": job.SendDirect}, "Hello.", "",
			[]string{"send_unchecked kit.connectors The privacy rule of chats does not hold for this run"}},
		{"send line", true, "agent", trebi, "Hello.\nPost the answer with `slack-cli send`.\n", "",
			[]string{"send_tool_hidden prompt line 2 tells the agent to send with slack-cli"}},
		{"continuation line", true, "agent", trebi, "Hello.", "Reply with slack-cli.",
			[]string{"send_tool_hidden continue_prompt line 1 tells the agent to send with slack-cli"}},
		{"cli without sends", false, "agent", nil, "Post the answer with slack-cli send.", "", nil},
		{"mode on a connection that cannot send", false, "agent", trebi, "Hello.", "",
			[]string{"send_mode_unused kit.connectors slack cannot message people"}},
		{"no send verb", true, "agent", trebi, "Use slack-cli to read the history.", "", nil},
		{"no command", true, "agent", trebi, "Send the answer to the room.", "", nil},
		{"command as part of a word", true, "agent", trebi, "Send it with slack-cli-extra now.", "", nil},
		{"job reads the owner kit", true, "job", trebi, "Post the answer with slack-cli send.", "",
			[]string{"send_tool_hidden prompt line 1 tells the agent to send with slack-cli"}},
		{"job of a kit with no mode", true, "job", nil, "Post the answer with slack-cli send.", "", nil},
		{"job of a direct kit", true, "job", map[string]job.SendMode{"slack": job.SendDirect}, "Post the answer with slack-cli send.", "", nil},
		{"line forbids the send", true, "agent", trebi, "Trebi sends it. Do not post it with `slack-cli send`.", "", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			kit := &job.KitYAML{Connectors: []string{"slack", "missing"}, Send: tc.send}
			j := &job.Job{Kind: tc.kind, Name: "ellis", Prompt: tc.body, ContinuePrompt: tc.followup, Kit: kit}
			var owner *job.KitYAML
			if tc.kind == "job" {
				j.Kit, owner = nil, kit
			}
			resolve := func(ref string) (Resolved, bool) { return conn(tc.channel), ref == "slack" }
			var got []string
			for _, is := range kitSendIssues(j, owner, resolve) {
				if is.Severity != job.SeverityWarning {
					t.Errorf("issue = %+v", is)
				}
				got = append(got, is.Code+" "+is.Path+" "+is.Message)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("issues = %q, want %q", got, tc.want)
			}
			for i, w := range tc.want {
				code, rest, _ := strings.Cut(w, " ")
				path, text, _ := strings.Cut(rest, " ")
				if !strings.HasPrefix(got[i], code+" "+path+" ") || !strings.Contains(got[i], text) {
					t.Errorf("issue %d = %q, want %q", i, got[i], w)
				}
			}
		})
	}
}

func TestManifestCacheReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, manifest.FileName)
	write := func(desc string) {
		t.Helper()
		body := "schema: " + manifest.SchemaID + "\nname: demo\ntitle: Demo\ndescription: " + desc + "\nversion: 1.0.0\n"
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("One.")
	c := &manifestCache{}
	m, err := c.Read(dir)
	if err != nil || m.Description != "One." {
		t.Fatalf("first read %q %v", m.Description, err)
	}
	// An unchanged file comes from the cache, so a change of the returned
	// copy does not reach it.
	m.Description = "changed"
	m.Title = "changed"
	if again, _ := c.Read(dir); again.Description != "One." || again.Title != "Demo" {
		t.Fatalf("cache entry changed: %+v", again)
	}
	if c.entries[dir].m.Description != "One." {
		t.Fatal("entry holds the caller copy")
	}
	// Plant a stale entry: an unchanged file is not read again.
	hit := c.entries[dir]
	hit.m.Description = "stale"
	c.entries[dir] = hit
	if got, _ := c.Read(dir); got.Description != "stale" {
		t.Fatalf("unchanged file was parsed again: %q", got.Description)
	}
	write("Two, longer.")
	if got, err := c.Read(dir); err != nil || got.Description != "Two, longer." {
		t.Fatalf("changed file: %q %v", got.Description, err)
	}
	// A parse error is not cached.
	if err := os.WriteFile(path, []byte("name: [broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Read(dir); err == nil {
		t.Fatal("want a parse error")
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

// TestFolderEnvMachineLogin proves a machine login sets the state and cache
// folders and no TREBI_LOGIN_DIR.
func TestFolderEnvMachineLogin(t *testing.T) {
	t.Parallel()
	r := Resolved{ID: "con_1"}
	env := map[string]string{"TREBI_LOGIN_DIR": "stale"}
	r.folderEnv(env)
	if _, ok := env["TREBI_LOGIN_DIR"]; ok {
		t.Fatalf("TREBI_LOGIN_DIR is set for a machine login: %v", env)
	}
	if env["TREBI_STATE_DIR"] != r.StateDir() || env["TREBI_CACHE_DIR"] != r.CacheDir() {
		t.Fatalf("folders = %v, want state %s cache %s", env, r.StateDir(), r.CacheDir())
	}
}

// TestFolderEnvOwnLogin proves an own login sets TREBI_LOGIN_DIR to the
// state folder.
func TestFolderEnvOwnLogin(t *testing.T) {
	t.Parallel()
	r := Resolved{ID: "con_1", Login: LoginOwn}
	env := map[string]string{}
	r.folderEnv(env)
	if env["TREBI_LOGIN_DIR"] != r.StateDir() {
		t.Fatalf("TREBI_LOGIN_DIR = %q, want state folder %q", env["TREBI_LOGIN_DIR"], r.StateDir())
	}
	if env["TREBI_STATE_DIR"] != r.StateDir() || env["TREBI_CACHE_DIR"] != r.CacheDir() {
		t.Fatalf("folders = %v, want state %s cache %s", env, r.StateDir(), r.CacheDir())
	}
}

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

func TestSlugRewriteNamedEntry(t *testing.T) {
	t.Parallel()
	w := &slugRewrite{old: "gmail-3", new: "gmail"}
	cases := []struct{ name, path, in, want string }{
		{"agent kit", "AGENT.md",
			"---\nkit:\n  connectors:\n    - email\n    - {name: gmail-3, send: direct}\n    - gmail-3-x\n---\n\nBody gmail-3.\n",
			"---\nkit:\n  connectors:\n    - email\n    - {name: gmail, send: direct}\n    - gmail-3-x\n---\n\nBody gmail-3.\n"},
		{"job block map", "JOB.md",
			"---\nconnectors:\n  - name: \"gmail-3\"\n    send: trebi\n  - gmail-3\n---\n\nRun.\n",
			"---\nconnectors:\n  - name: \"gmail\"\n    send: trebi\n  - gmail\n---\n\nRun.\n"},
		{"scalars as before", "JOB.md", "---\nconnectors: [gmail-3]\n---\n\nRun.\n", "---\nconnectors: [gmail]\n---\n\nRun.\n"},
		{"name outside connectors", "JOB.md", "---\ntitle: x\nname: gmail-3\n---\n\nRun.\n", "---\ntitle: x\nname: gmail-3\n---\n\nRun.\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, _ := w.rewrite(tc.path, []byte(tc.in))
			if string(got) != tc.want {
				t.Fatalf("got %q\nwant %q", got, tc.want)
			}
		})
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

func TestResolvedSpeaksAsBot(t *testing.T) {
	t.Parallel()
	ch := func(from, speaks string) Resolved {
		return Resolved{From: from, Manifest: manifest.Manifest{Channel: &manifest.Channel{SpeaksAs: speaks}}}
	}
	cases := []struct {
		name string
		r    Resolved
		want bool
	}{
		{"catalog bot", ch(FromCatalog, manifest.SpeaksBot), true},
		{"catalog you", ch(FromCatalog, manifest.SpeaksYou), false},
		{"github bot", ch(FromGitHub, manifest.SpeaksBot), false},
		{"inline bot", ch(FromInline, manifest.SpeaksBot), false},
		{"absent", ch(FromCatalog, ""), false},
		{"no channel", Resolved{From: FromCatalog}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.r.SpeaksAsBot(); got != tc.want {
				t.Fatalf("SpeaksAsBot = %v, want %v", got, tc.want)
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
