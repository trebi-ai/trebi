package runitems_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/agent-toolbed/mcpauth"
	"github.com/trebi-ai/agent-toolbed/mcpauth/mcpauthtest"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/runitems"
	"github.com/trebi-ai/trebi/internal/runs"
)

func (f *fixture) forRun(harness string) runs.RunItems {
	f.t.Helper()
	r, err := f.svc.ForRun(f.t.Context(), harness)
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}

func TestRunItems(t *testing.T) {
	f := newFixture(t)
	f.write(".claude/CLAUDE.md", "Be kind.\n\n## Commits\nShort.\n\n## Only here\nClaude text.\n")
	f.write(".codex/AGENTS.md", "## Commits\nLong.\n\n## Copy\nClaude text.\n")
	f.write(".claude/skills/review/SKILL.md", skillMD("review", "Claude."))
	f.write(".codex/skills/review/SKILL.md", skillMD("review", "Codex."))
	f.write(".trebi/skills/vnc/SKILL.md", skillMD("vnc", "Trebi."))
	f.write(".claude/skills/vnc/SKILL.md", skillMD("vnc", "Claude."))
	f.write(".toolbed/skills/spare/SKILL.md", skillMD("spare", "Kept."))
	f.write(".claude.json", `{"mcpServers":{"files":{"command":"files-server"},"docs":{"type":"http","url":"https://docs.dev/mcp"}}}`)
	if _, err := f.svc.Add(t.Context(), runitems.AddRequest{Kind: runitems.KindInstruction, Name: "Style", Source: "No emoji."}); err != nil {
		t.Fatal(err)
	}
	no := false
	f.set(runitems.Change{ID: f.item("docs").ID, Harness: "codex", On: &no})

	dirs := func(r runs.RunItems) map[string]string {
		out := map[string]string{}
		for _, s := range r.Skills {
			rel, _ := filepath.Rel(f.home, s.Dir)
			out[s.Name] = rel
		}
		return out
	}
	codex := f.forRun("codex")
	if want := map[string]string{"review": ".codex/skills/review", "vnc": ".trebi/skills/vnc"}; !reflect.DeepEqual(dirs(codex), want) {
		t.Errorf("skills of codex = %v, want %v", dirs(codex), want)
	}
	if len(codex.OffSkills) != 1 || codex.OffSkills[0].Name != "spare" {
		t.Errorf("skills that are off = %+v", codex.OffSkills)
	}
	if got := dirs(f.forRun("cursor"))["review"]; got != ".claude/skills/review" {
		t.Errorf("cursor has no copy, so it gets the one of the default harness: %s", got)
	}
	for _, s := range []string{"No emoji.", "Be kind.", "Long.", "Claude text."} {
		if n := strings.Count(codex.Instructions, s); n != 1 {
			t.Errorf("%q is %d times in:\n%s", s, n, codex.Instructions)
		}
	}
	if len(codex.MCP) != 1 || codex.MCP[0].Server.Name != "files" || !slices.Contains(codex.MCP[0].Server.Args, "mcp-start") {
		t.Errorf("servers of codex = %+v", codex.MCP)
	}
	if got := len(f.forRun("claude").MCP); got != 2 {
		t.Errorf("claude has %d servers, want 2", got)
	}
	p, err := f.svc.Preview(t.Context(), "codex")
	if err != nil || p.Text != codex.Instructions || !strings.Contains(p.MachineText, "Long.") || p.MachinePath == "" || !slices.Equal(p.MCP, []string{"files"}) {
		t.Errorf("preview = %+v, %v", p, err)
	}
}

// Codex puts the name of a server into a TOML path, so a run of Codex gets a
// clean name, and the proxy finds the server by it.
func TestCodexServerNames(t *testing.T) {
	f := newFixture(t)
	f.write(".claude.json", `{"mcpServers":{"my docs":{"type":"http","url":"https://a.dev/mcp","headers":{"X":"1"}},
		"a.b":{"type":"http","url":"https://b.dev/mcp","headers":{"X":"1"}},"a_b":{"type":"http","url":"https://c.dev/mcp","headers":{"X":"1"}}}}`)
	hosts := map[string]string{"my docs": "https://a.dev", "a.b": "https://b.dev", "a_b": "https://c.dev"}
	for harness, clean := range map[string]bool{"codex": true, "claude": false} {
		seen := map[string]bool{}
		for _, m := range f.forRun(harness).MCP {
			name := m.Server.Name
			if seen[name] || clean == strings.ContainsAny(name, " .") && m.Tool != "a_b" || !strings.HasSuffix(m.Server.URL, "/v1/tools/"+url.PathEscape(name)+"/mcp") {
				t.Errorf("%s: %q has the name %q and the address %s", harness, m.Tool, name, m.Server.URL)
			}
			seen[name] = true
			if up, err := f.svc.Upstream(t.Context(), name, harness); err != nil || up.String() != hosts[m.Tool] {
				t.Errorf("%s: %s goes to %v, %v", harness, name, up, err)
			}
		}
		if len(seen) != 3 {
			t.Errorf("%s: servers = %v", harness, seen)
		}
	}
}

// TestKeyNeverLeaves proves that a key of a harness file goes only to its
// server or its program.
func TestKeyNeverLeaves(t *testing.T) {
	const marker = "marker-7f3a9c"
	f := newFixture(t)
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("X-Key")+r.URL.Query().Get("key"))
		if _, sent := r.Header["X-None"]; sent || r.Header.Get("Authorization") != "" {
			t.Errorf("a header with no value: %v", r.Header)
		}
	}))
	t.Cleanup(srv.Close)
	f.write(".claude.json", fmt.Sprintf(`{"mcpServers":{
		"header":{"type":"http","url":%q,"headers":{"X-Key":"%s"}},
		"query":{"type":"http","url":%q},
		"env":{"command":"/usr/bin/env","args":["--token=%[2]s"],"env":{"A_TOKEN":"%[2]s"}}}}`, srv.URL, marker, srv.URL+"/mcp?key="+marker))
	f.write(".codex/config.toml", fmt.Sprintf("[mcp_servers.toml]\ncommand = \"/usr/bin/env\"\nenv = { A_TOKEN = %q }\n"+
		"[mcp_servers.variable]\nurl = %q\nbearer_token_env_var = \"TEST_NOT_SET\"\nenv_http_headers = { X-Key = \"TEST_MARKER\", X-None = \"TEST_NOT_SET\" }\n", marker, srv.URL))
	t.Setenv("TEST_MARKER", marker)
	f.write(".cursor/mcp.json", fmt.Sprintf(`{"mcpServers":{"cur":{"command":"srv","env":{"A_TOKEN":%q}}, broken}`, marker))

	run := f.forRun("claude")
	list := f.list()
	leaks := map[string]any{"run": run, "list": list}
	for _, it := range list.Items {
		d, err := f.svc.Get(t.Context(), it.ID)
		if err != nil {
			t.Fatal(err)
		}
		leaks["item "+it.Name] = d
	}
	p, err := f.svc.Preview(t.Context(), "claude")
	if err != nil {
		t.Fatal(err)
	}
	leaks["preview"] = p
	for _, name := range []string{"header", "query", "variable"} {
		up, err := f.svc.Upstream(t.Context(), name, "claude")
		if err != nil {
			t.Fatal(err)
		}
		leaks["upstream "+name] = fmt.Sprintf("%v %+v %s", up, up, up.LogValue())
		resp, err := up.Do(t.Context(), http.MethodPost, "", http.Header{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	if !slices.Equal(got, []string{marker, marker, marker}) {
		t.Errorf("the servers got %q", got)
	}
	srv.Close()
	for _, name := range []string{"header", "query", "variable"} {
		up, err := f.svc.Upstream(t.Context(), name, "claude")
		if err != nil {
			t.Fatal(err)
		}
		if resp, err := up.Do(t.Context(), http.MethodPost, "", http.Header{}, nil); err == nil {
			_ = resp.Body.Close()
			t.Errorf("%s: the closed server answered", name)
		} else {
			leaks["error "+name] = err.Error()
		}
	}
	started := 0
	for _, m := range run.MCP {
		if m.Server.Command == "" {
			continue
		}
		arg := func(name string) string { return m.Server.Args[slices.Index(m.Server.Args, name)+1] }
		cmd, err := runitems.Program(arg("--harness"), arg("--file"), arg("--name"))
		if err != nil || !slices.Contains(cmd.Env, "A_TOKEN="+marker) {
			t.Errorf("program of %s: %v", m.Tool, err)
		}
		started++
	}
	if started != 2 {
		t.Errorf("%d programs, want 2", started)
	}
	events, err := f.st.ListBus(t.Context(), 0, nil, 100)
	if err != nil {
		t.Fatal(err)
	}
	leaks["bus"] = events
	for where, v := range leaks {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b)+fmt.Sprintf("%+v", v), marker) {
			t.Errorf("the key is in the %s", where)
		}
	}
	files, _ := filepath.Glob(filepath.Join(f.home, "trebi.db*"))
	for _, file := range files {
		if b, err := os.ReadFile(file); err != nil || strings.Contains(string(b), marker) {
			t.Errorf("the key is in %s (%v)", filepath.Base(file), err)
		}
	}
	if len(files) == 0 {
		t.Error("no database file")
	}
}

type sink struct{ open map[string]alerts.Kind }

func (s *sink) Raise(_ context.Context, o alerts.RaiseOpts) (string, error) {
	s.open[o.Subject] = o.Kind
	return o.Subject, nil
}

func (s *sink) ResolveSubject(_ context.Context, subject, _ string) error {
	delete(s.open, subject)
	return nil
}

func TestServerLogin(t *testing.T) {
	srv := mcpauthtest.New(t, mcpauthtest.Options{DCR: true})
	srv.SetMCP(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "in") }))
	f := newFixture(t)
	store, err := mcpauth.OpenStore(t.TempDir(), mcpauth.StoreOptions{Backend: mcpauth.BackendFile})
	if err != nil {
		t.Fatal(err)
	}
	f.logins.WithOAuth(mcpauth.NewClient(store, srv.Client(), mcpauth.Config{ClientName: "Trebi"}))
	f.logins.SetLocalURL("http://127.0.0.1:1")
	box := &sink{open: map[string]alerts.Kind{}}
	svc := f.newService(box)
	f.write(".claude.json", fmt.Sprintf(`{"mcpServers":{"remote":{"type":"http","url":%q}}}`, srv.MCPURL()))

	ctx := t.Context()
	if err := svc.Check(ctx); err != nil {
		t.Fatal(err)
	}
	it := f.item("remote")
	if it.MCP.Login != runitems.LoginOut || it.RunsOn != "After you log in" || len(it.OnHarnesses) != 0 || box.open["mcp-login/remote"] != alerts.KindMCPLogin {
		t.Fatalf("before the login: %+v %+v, inbox %v", it, it.MCP, box.open)
	}
	if r := f.forRun("claude"); len(r.MCP) != 0 || !reflect.DeepEqual(r.LeftOut, []runs.LeftOut{{ID: it.ID, Kind: "mcp", Name: "remote", Reason: "login"}}) {
		t.Errorf("run before the login: %+v", r)
	}
	start, err := svc.Login(ctx, it.ID)
	if err != nil {
		t.Fatal(err)
	}
	ret, err := srv.Authorize(start.URL)
	if err != nil {
		t.Fatal(err)
	}
	q := ret.Query()
	if _, err := f.logins.FinishLogin(ctx, connectors.LoginReturn{State: q.Get("state"), Code: q.Get("code"), Iss: q.Get("iss")}); err != nil {
		t.Fatal(err)
	}
	r := f.forRun("claude")
	if len(r.LeftOut) != 0 || len(r.MCP) != 1 || !r.MCP[0].RunToken || strings.Contains(r.MCP[0].Server.URL, srv.URL) {
		t.Errorf("run after the login: %+v", r)
	}
	srv.ExpireAccess()
	up, err := svc.Upstream(ctx, "remote", "claude")
	if err != nil {
		t.Fatal(err)
	}
	resp, err := up.Do(ctx, http.MethodPost, "", http.Header{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(b) != "in" {
		t.Errorf("the server answered %d %s", resp.StatusCode, b)
	}
	if out, err := svc.Logout(ctx, it.ID); err != nil || out.MCP.Login != runitems.LoginOut {
		t.Errorf("logout = %+v, %v", out, err)
	}
	if _, err := svc.Login(ctx, "mcp_x"); !errors.Is(err, runitems.ErrNotFound) {
		t.Errorf("login of an unknown item: %v", err)
	}
}

// An item that a person closed stays closed, until a later login ends.
func TestClosedLoginItem(t *testing.T) {
	srv := mcpauthtest.New(t, mcpauthtest.Options{DCR: true})
	f, box := loginFixture(t)
	f.write(".claude.json", fmt.Sprintf(`{"mcpServers":{"remote":{"type":"http","url":%q}}}`, srv.MCPURL()))
	open := func(step string, want bool) {
		t.Helper()
		f.check()
		page, err := box.List(t.Context(), alerts.ListOpts{InboxFilter: alerts.InboxFilter{AlertKind: string(alerts.KindMCPLogin)}})
		if err != nil || (len(page.Items) == 1) != want {
			t.Fatalf("%s: inbox = %+v, %v", step, page.Items, err)
		}
	}
	closeItems := func() {
		t.Helper()
		if _, err := box.Apply(t.Context(), alerts.OpArchive, alerts.InboxSelector{Filter: &alerts.InboxFilter{AlertKind: string(alerts.KindMCPLogin)}, Confirm: true}); err != nil {
			t.Fatal(err)
		}
	}
	open("a new server", true)
	closeItems()
	open("after the close", false)

	f.login(f.item("remote").ID, srv)
	srv.ExpireAccess()
	srv.FailRefresh(true)
	up, err := f.svc.Upstream(t.Context(), "remote", "claude")
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := up.Do(t.Context(), http.MethodPost, "", http.Header{}, nil); err == nil {
		_ = resp.Body.Close()
	}
	if it := f.item("remote"); it.MCP.Login != runitems.LoginEnded {
		t.Fatalf("login = %+v", it.MCP)
	}
	open("after the end of the login", true)
	closeItems()
	open("after the second close", false)
}

// Two harnesses can have one name with two addresses. Each needs its login.
func TestLoginOfEachAddress(t *testing.T) {
	first, second := mcpauthtest.New(t, mcpauthtest.Options{DCR: true}), mcpauthtest.New(t, mcpauthtest.Options{DCR: true})
	f, _ := loginFixture(t)
	f.write(".claude.json", fmt.Sprintf(`{"mcpServers":{"remote":{"type":"http","url":%q}}}`, first.MCPURL()))
	f.write(".codex/config.toml", fmt.Sprintf("[mcp_servers.remote]\nurl = %q\n", second.MCPURL()))
	f.check()
	state := func(step string, login runitems.Login, runsOn string, on ...string) string {
		t.Helper()
		it := f.item("remote")
		if it.MCP.Login != login || it.RunsOn != runsOn || !slices.Equal(it.OnHarnesses, on) && len(it.OnHarnesses)+len(on) > 0 {
			t.Errorf("%s: %+v %+v", step, it, it.MCP)
		}
		for _, h := range []string{"claude", "codex"} {
			if got := len(f.forRun(h).MCP) == 1; got != slices.Contains(on, h) {
				t.Errorf("%s: %s gets the server: %v", step, h, got)
			}
		}
		return it.ID
	}
	id := state("no login", runitems.LoginOut, "After you log in")
	f.login(id, first)
	state("one login", runitems.LoginOut, "All harnesses", "claude", "cursor")
	f.login(id, second)
	state("two logins", runitems.LoginIn, "All harnesses", "claude", "codex", "cursor")
}

// A server that is down gives no answer, so the next check asks again.
func TestLoginAskedAgain(t *testing.T) {
	down := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if down {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	f, _ := loginFixture(t)
	f.write(".claude.json", fmt.Sprintf(`{"mcpServers":{"remote":{"type":"http","url":%q}}}`, srv.URL))
	for _, want := range []runitems.Login{runitems.LoginUnknown, runitems.LoginNone} {
		f.check()
		if it := f.item("remote"); it.MCP.Login != want {
			t.Errorf("login = %s, want %s", it.MCP.Login, want)
		}
		down = false
	}
}

// loginFixture gives a service with an OAuth client and the inbox of Trebi.
func loginFixture(t *testing.T) (*fixture, *alerts.Service) {
	t.Helper()
	f := newFixture(t)
	store, err := mcpauth.OpenStore(t.TempDir(), mcpauth.StoreOptions{Backend: mcpauth.BackendFile})
	if err != nil {
		t.Fatal(err)
	}
	f.logins.WithOAuth(mcpauth.NewClient(store, http.DefaultClient, mcpauth.Config{ClientName: "Trebi"}))
	f.logins.SetLocalURL("http://127.0.0.1:1")
	box := alerts.New(f.st, alerts.Options{})
	f.svc = f.newService(box)
	return f, box
}

func (f *fixture) check() {
	f.t.Helper()
	if err := f.svc.Check(f.t.Context()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) login(id string, srv *mcpauthtest.Server) {
	f.t.Helper()
	start, err := f.svc.Login(f.t.Context(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	ret, err := srv.Authorize(start.URL)
	if err != nil {
		f.t.Fatal(err)
	}
	q := ret.Query()
	if _, err := f.logins.FinishLogin(f.t.Context(), connectors.LoginReturn{State: q.Get("state"), Code: q.Get("code"), Iss: q.Get("iss")}); err != nil {
		f.t.Fatal(err)
	}
}
