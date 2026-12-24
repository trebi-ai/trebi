package runitems

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"

	mcpauth "github.com/trebi-ai/agent-toolbed/mcpauth"
	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/trebi-ai/trebi/internal/harness"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/runs"
)

// PreviewSection is one section of the text of a run.
type PreviewSection struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Origin string `json:"origin"`
}

// Preview is what a run of one harness gets, next to the file that the
// harness reads on this machine.
type Preview struct {
	Harness     string           `json:"harness"`
	Text        string           `json:"text"`
	Sections    []PreviewSection `json:"sections"`
	MachineText string           `json:"machine_text"`
	MachinePath string           `json:"machine_path,omitempty"`
	Skills      []string         `json:"skills"`
	MCP         []string         `json:"mcp"`
	LeftOut     []runs.LeftOut   `json:"left_out"`
}

// ForRun gives the items that a run of the harness gets. A server that can
// hold a key goes through Trebi, so the result never holds the key.
func (s *Service) ForRun(ctx context.Context, harnessName string) (runs.RunItems, error) {
	items, _, err := s.forRun(ctx, harnessName)
	return items, err
}

// Preview gives the result of ForRun for people.
func (s *Service) Preview(ctx context.Context, harnessName string) (Preview, error) {
	cfg := s.o.Config()
	if !slices.Contains(harness.AllNames(cfg), harnessName) {
		return Preview{}, fmt.Errorf("%w: harness %s", ErrNotFound, harnessName)
	}
	items, sections, err := s.forRun(ctx, harnessName)
	if err != nil {
		return Preview{}, err
	}
	p := Preview{Harness: harnessName, Text: items.Instructions, Sections: sections, Skills: []string{}, MCP: []string{}, LeftOut: items.LeftOut}
	for _, sk := range items.Skills {
		p.Skills = append(p.Skills, sk.Name)
	}
	for _, m := range items.MCP {
		p.MCP = append(p.MCP, m.Server.Name)
	}
	if path, state := s.machine.instructionFile(cfg.HarnessBase(harnessName)); state == "found" {
		b, err := os.ReadFile(path)
		if err != nil {
			s.log.Warn("harness file is not readable", "path", path)
		}
		p.MachinePath, p.MachineText = path, string(b)
	}
	return p, nil
}

func (s *Service) forRun(ctx context.Context, harnessName string) (runs.RunItems, []PreviewSection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, err := s.load(ctx, false)
	if err != nil {
		return runs.RunItems{}, nil, err
	}
	base := v.cfg.HarnessBase(harnessName)
	out := runs.RunItems{LeftOut: []runs.LeftOut{}}
	sections := []PreviewSection{}
	var text []string
	texts := map[string]bool{}
	for _, e := range v.entries {
		on := e.runsFor(harnessName)
		if !on && e.kind != KindSkill {
			continue
		}
		switch e.kind {
		case KindSkill:
			sk := runs.ToolSkill{Name: e.name}
			if e.own != nil {
				sk.Dir = e.own.dir
			} else {
				sk.Dir = e.found.pick(base, v.def()).dir
			}
			if on {
				out.Skills = append(out.Skills, sk)
			} else {
				out.OffSkills = append(out.OffSkills, sk)
			}
		case KindMCP:
			if s.login(v, e.server(base, v.def())).waits() {
				out.LeftOut = append(out.LeftOut, runs.LeftOut{ID: e.id(), Kind: string(e.kind), Name: e.name, Reason: runs.LeftOutLogin})
				continue
			}
			out.MCP = append(out.MCP, s.runServer(v, e, base))
		case KindInstruction:
			body, full, origin := "", "", OriginMachine
			if e.own != nil {
				body, full, origin = e.own.text, "## "+e.name+"\n\n"+e.own.text, OriginTrebi
			} else {
				p := e.found.pick(base, v.def())
				body, full = p.section.Text, p.section.full()
			}
			if texts[body] {
				continue
			}
			texts[body] = true
			text = append(text, full)
			sections = append(sections, PreviewSection{ID: e.id(), Name: e.name, Origin: origin})
		}
	}
	out.Instructions = strings.Join(text, "\n\n")
	return out, sections, nil
}

// runServer gives the way of a run to a server. A program of a harness file
// starts through `trebi tool mcp-start`, which reads the file. A remote
// server with a key, a query, or a login goes through the proxy.
func (s *Service) runServer(v *view, e *entry, base string) runs.ToolMCP {
	name := v.runName(e, base)
	m := runs.ToolMCP{Tool: e.name, ItemID: e.id(), Server: agentwire.MCPServer{Name: name}}
	srv := e.server(base, v.def())
	switch {
	case srv.remote && (srv.url == "" || strings.Contains(srv.url, "?") || s.login(v, srv) == LoginIn):
		m.RunToken, m.Server.URL = true, s.o.Bed.ToolMCPURL(name)
	case srv.remote:
		m.Server.URL = srv.url
	case e.own != nil:
		m.Server.Command, m.Server.Args = e.own.mcp.Command, e.own.mcp.Args
	default:
		p := e.found.pick(base, v.def())
		m.Server.Command = home.SelfExe()
		m.Server.Args = []string{"tool", "mcp-start", "--name", e.name, "--harness", p.harnesses[0], "--file", p.path}
	}
	return m
}

// serverName is a name that each harness accepts.
var serverName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// runName gives the name of a server in a run. Codex puts the name into a
// TOML path and refuses the session when the name has another character.
func (v *view) runName(e *entry, base string) string {
	if base != string(agentwire.Codex) || serverName.MatchString(e.name) {
		return e.name
	}
	clean := notServerName.ReplaceAllString(e.name, "_")
	for _, o := range v.entries {
		if o != e && o.kind == KindMCP && notServerName.ReplaceAllString(o.name, "_") == clean {
			return clean + "_" + hashOf(e.name)[:6]
		}
	}
	return clean
}

var notServerName = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// Upstream is a remote server with its key. Only Do uses the key.
type Upstream struct {
	url     string
	headers map[string]string
	login   *mcpauth.Transport
}

// String gives only the origin, so a log never gets the key.
func (u *Upstream) String() string {
	p, err := url.Parse(u.url)
	if err != nil {
		return hidden
	}
	return p.Scheme + "://" + p.Host
}

// LogValue gives only the origin.
func (u *Upstream) LogValue() slog.Value { return slog.StringValue(u.String()) }

// Do sends one request to the server with its key or login. A target that is
// not empty must be on the origin of the server. An error never holds the
// address.
func (u *Upstream) Do(ctx context.Context, method, target string, hdr http.Header, body []byte) (*http.Response, error) {
	resp, err := u.do(ctx, method, target, hdr, body)
	var ue *url.Error
	if errors.As(err, &ue) {
		return nil, ue.Err
	}
	return resp, err
}

func (u *Upstream) do(ctx context.Context, method, target string, hdr http.Header, body []byte) (*http.Response, error) {
	if u.login != nil {
		return u.login.Do(ctx, method, target, hdr, body)
	}
	target, err := mcpauth.SameOrigin(u.url, cmp.Or(target, u.url))
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header = hdr.Clone()
	for k, v := range u.headers {
		req.Header.Set(k, v)
	}
	// A redirect would take the key to another host.
	c := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return c.Do(req)
}

// Upstream reads the server of an item now, for one request of a run. name
// is the name of the server in the run.
func (s *Service) Upstream(ctx context.Context, name, harnessName string) (*Upstream, error) {
	s.mu.Lock()
	v, err := s.load(ctx, false)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	base := v.cfg.HarnessBase(harnessName)
	i := slices.IndexFunc(v.entries, func(e *entry) bool {
		return e.kind == KindMCP && e.runsFor(harnessName) && v.runName(e, base) == name
	})
	if i < 0 {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	e := v.entries[i]
	srv := e.server(base, v.def())
	switch {
	case !srv.remote:
		return nil, fmt.Errorf("%w: %s has no address", ErrNotFound, name)
	case s.login(v, srv) == LoginIn:
		key, err := mcpauth.KeyFor(srv.url)
		if err != nil {
			return nil, err
		}
		return &Upstream{url: srv.url, login: s.o.Logins.OAuthClient().Transport(key, mcpauth.TransportOptions{URL: srv.url})}, nil
	case e.own != nil:
		return &Upstream{url: srv.url}, nil
	}
	p := e.found.pick(base, v.def())
	m, err := readServer(p.harnesses[0], p.path, e.name)
	if err != nil {
		return nil, err
	}
	return &Upstream{url: m.URL, headers: m.Headers}, nil
}

// Program gives the program of a server in a harness file. Its env can hold
// a key, so only the process that becomes the program reads it.
func Program(harnessName, file, name string) (*exec.Cmd, error) {
	m, err := readServer(harnessName, file, name)
	if err != nil {
		return nil, err
	}
	if m.Command == "" {
		return nil, fmt.Errorf("%w: %s is not a program", ErrNotFound, name)
	}
	cmd := exec.Command(m.Command, m.Args...) //nolint:gosec // the user keeps this command in the harness file
	cmd.Env = os.Environ()
	for k, v := range m.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	return cmd, nil
}

// readServer reads one server of a harness file, with the env variables in
// its values. An error never quotes the file.
func readServer(harnessName, file, name string) (agentwire.MCPServer, error) {
	f, ok := agentwire.UserMCPFile(agentwire.Harness(harnessName))
	if !ok {
		return agentwire.MCPServer{}, fmt.Errorf("%w: harness %s", ErrNotFound, harnessName)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return agentwire.MCPServer{}, err
	}
	list, _ := userServers(f, data) // a server that parses still works
	for _, m := range list {
		if m.Name != name || m.Disabled {
			continue
		}
		m.URL, m.Command = expand(m.URL), expand(m.Command)
		for i := range m.Args {
			m.Args[i] = expand(m.Args[i])
		}
		for k, v := range m.Env {
			m.Env[k] = expand(v)
		}
		for k, v := range m.Headers {
			// A variable that is not set gives no header.
			if m.Headers[k] = expand(v); strings.TrimSpace(strings.TrimPrefix(m.Headers[k], "Bearer")) == "" {
				delete(m.Headers, k)
			}
		}
		return m, nil
	}
	return agentwire.MCPServer{}, fmt.Errorf("%w: %s is not in %s", ErrNotFound, name, file)
}

// envRef is ${NAME}, ${NAME:-default}, ${env:NAME}, or {env:NAME}.
var envRef = regexp.MustCompile(`\$\{(?:env:)?([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}|\{env:([A-Za-z_][A-Za-z0-9_]*)\}`)

func expand(s string) string {
	return envRef.ReplaceAllStringFunc(s, func(ref string) string {
		m := envRef.FindStringSubmatch(ref)
		if v := os.Getenv(m[1] + m[3]); v != "" {
			return v
		}
		return m[2]
	})
}
