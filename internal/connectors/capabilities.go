package connectors

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/redact"
	"github.com/trebi-ai/trebi/internal/secrets"
	"gopkg.in/yaml.v3"
)

// inspectWait bounds one MCP inspection; inspectTTL keeps its result, and
// inspectErrTTL a result with an error. closeWait bounds the end of a session.
const (
	inspectWait   = 20 * time.Second
	inspectTTL    = 10 * time.Minute
	inspectErrTTL = 30 * time.Second
	closeWait     = 5 * time.Second
)

// Capabilities is what one connection offers (Part E.9): the manifest
// blocks, the live session, the skill, and for MCP the live lists.
type Capabilities struct {
	ID           string                     `json:"id"`
	Type         string                     `json:"type"`
	Slug         string                     `json:"slug"`
	Version      string                     `json:"version"`
	Capabilities []string                   `json:"capabilities"`
	Actions      *ActionCapabilities        `json:"actions,omitempty"`
	Events       *manifest.Events           `json:"events,omitempty"`
	Channel      *manifest.Channel          `json:"channel,omitempty"`
	Session      *protocol.InitializeResult `json:"session,omitempty"`
	Skill        *SkillInfo                 `json:"skill,omitempty"`
}

// ActionCapabilities lists the CLI programs and the MCP server of a run.
type ActionCapabilities struct {
	Commands []CommandInfo  `json:"commands"`
	MCP      *MCPInspection `json:"mcp,omitempty"`
}

// CommandInfo is one CLI program and where it is found; Path is "" when it
// is missing.
type CommandInfo struct {
	Command string `json:"command"`
	Path    string `json:"path"`
}

// SkillInfo is the skill of the connector.
type SkillInfo struct {
	Path        string `json:"path"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Compat      string `json:"compat,omitempty"`
}

// MCPInspection is the live answer of the MCP server. Error is set when the
// server did not start or answer.
type MCPInspection struct {
	Server       *mcp.Implementation `json:"server,omitempty"`
	Instructions string              `json:"instructions,omitempty"`
	Tools        []*mcp.Tool         `json:"tools"`
	Prompts      []*mcp.Prompt       `json:"prompts"`
	Resources    []*mcp.Resource     `json:"resources"`
	InspectedAt  string              `json:"inspected_at"`
	Error        string              `json:"error,omitempty"`
}

// MCPError is an MCP server that did not start or answer.
type MCPError struct{ Title, Text string }

func (e *MCPError) Error() string { return e.Title + " does not answer: " + e.Text }

type inspected struct {
	at  time.Time
	res *MCPInspection
}

func (i inspected) ttl() time.Duration {
	if i.res.Error != "" {
		return inspectErrTTL
	}
	return inspectTTL
}

// Capabilities inspects one connection with the workspace layer applied.
func (s *Service) Capabilities(ctx context.Context, ref, workspaceID string) (Capabilities, error) {
	r, err := s.Resolve(ref, workspaceID)
	if err != nil {
		return Capabilities{}, err
	}
	m := r.Manifest
	out := Capabilities{ID: r.ID, Type: r.Type, Slug: r.Slug, Version: r.Version, Capabilities: m.Capabilities(), Events: m.Events, Channel: m.Channel}
	if m.Actions != nil {
		ac := &ActionCapabilities{Commands: []CommandInfo{}}
		if m.Actions.CLI != nil {
			path := r.PathEnv(os.Getenv("PATH"))
			for _, c := range m.Actions.CLI.Commands {
				ac.Commands = append(ac.Commands, CommandInfo{Command: c, Path: lookPath(c, path)})
			}
		}
		if m.Actions.MCP != nil {
			ac.MCP = s.inspectMCP(ctx, r)
		}
		out.Actions = ac
	}
	if p := s.procByName(r.ID); p != nil {
		out.Session = p.snapshot().init
	}
	if dir := r.SkillDir(); dir != "" {
		out.Skill = readSkillInfo(dir)
		if m.Skill != nil {
			out.Skill.Compat = m.Skill.Compat
		}
	}
	return out, nil
}

// readSkillInfo reads the name and description of SKILL.md.
func readSkillInfo(dir string) *SkillInfo {
	info := &SkillInfo{Path: dir, Name: filepath.Base(dir)}
	b, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		return info
	}
	rest, ok := bytes.CutPrefix(b, []byte("---\n"))
	if !ok {
		return info
	}
	front, _, ok := bytes.Cut(rest, []byte("\n---"))
	if !ok {
		return info
	}
	var fm struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
	}
	if yaml.Unmarshal(front, &fm) == nil {
		if fm.Name != "" {
			info.Name = fm.Name
		}
		info.Description = fm.Description
	}
	return info
}

// inspectMCP starts the MCP server with the resolved env, reads its lists,
// and closes it. The result is kept for inspectTTL per fingerprint.
func (s *Service) inspectMCP(ctx context.Context, r Resolved) *MCPInspection {
	key := s.fingerprint(r)
	s.mu.Lock()
	c, ok := s.inspected[key]
	s.mu.Unlock()
	if ok && s.now().Sub(c.at) < c.ttl() {
		return c.res
	}
	res := s.runInspect(ctx, r)
	s.keepInspection(key, res)
	return res
}

// askMCP reads the tools of the MCP server when the last answer is old. A
// server that does not answer is an *MCPError.
func (s *Service) askMCP(ctx context.Context, r Resolved) error {
	if res := s.inspectMCP(ctx, r); res.Error != "" && len(res.Tools) == 0 {
		return &MCPError{Title: r.Title, Text: res.Error}
	}
	return nil
}

// readTools reads the lists of an open session into the cache.
func (s *Service) readTools(ctx context.Context, r Resolved, cs *mcp.ClientSession) error {
	ctx, cancel := context.WithTimeout(ctx, inspectWait)
	defer cancel()
	res := s.readMCP(ctx, cs)
	if res.Error != "" && len(res.Tools) == 0 {
		return errors.New(res.Error)
	}
	s.keepInspection(s.fingerprint(r), res)
	return nil
}

func (s *Service) keepInspection(key string, res *MCPInspection) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, v := range s.inspected {
		if s.now().Sub(v.at) >= inspectTTL {
			delete(s.inspected, k)
		}
	}
	s.inspected[key] = inspected{at: s.now(), res: res}
}

func (s *Service) runInspect(ctx context.Context, r Resolved) *MCPInspection {
	ctx, cancel := context.WithTimeout(ctx, inspectWait)
	defer cancel()
	cs, mask, err := s.openMCP(ctx, r)
	if err != nil {
		out := s.newInspection()
		out.Error = err.Error()
		return out
	}
	defer cs.Close() //nolint:errcheck // the inspection is done
	out := s.readMCP(ctx, cs)
	out.Error = mask.String(out.Error)
	return out
}

func (s *Service) newInspection() *MCPInspection {
	return &MCPInspection{Tools: []*mcp.Tool{}, Prompts: []*mcp.Prompt{}, Resources: []*mcp.Resource{}, InspectedAt: s.now().UTC().Format(time.RFC3339)}
}

// openMCP connects to the MCP server of a connection, with its login. A
// program lives as long as ctx. The set hides the secrets of the connection;
// an error has them hidden.
func (s *Service) openMCP(ctx context.Context, r Resolved) (*mcp.ClientSession, *redact.Set, error) {
	wait, cancel := context.WithTimeout(ctx, inspectWait)
	defer cancel()
	srv, mask, err := s.loginMCP(wait, r)
	if err != nil {
		return nil, nil, err
	}
	var t mcp.Transport
	if srv.Command != "" {
		cmd := exec.CommandContext(ctx, srv.Command, srv.Args...)
		cmd.Env = os.Environ()
		for k, v := range srv.Env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		t = &mcp.CommandTransport{Command: cmd}
	} else {
		t = &mcp.StreamableClientTransport{Endpoint: srv.URL, HTTPClient: &http.Client{Transport: headerTransport{headers: srv.Headers}}}
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "trebi", Version: cmp.Or(s.version, "dev")}, nil).Connect(wait, t, nil)
	if err != nil {
		return nil, nil, errors.New(mask.String(err.Error()))
	}
	return cs, mask, nil
}

// loginMCP gives the MCP server of a connection with the token of its login,
// and the set that hides its secrets.
func (s *Service) loginMCP(ctx context.Context, r Resolved) (*agentwire.MCPServer, *redact.Set, error) {
	vals, missing, err := s.Env(ctx, r)
	if err != nil {
		return nil, nil, err
	}
	used := map[string]secrets.Secret{}
	for k, name := range r.secretEnv() {
		used[name] = secrets.Secret(vals[k])
	}
	srv, missing, err := s.mcpServerWith(r, vals, missing, func(env map[string]string) (map[string]string, []string, error) {
		out, miss, err := s.expandRefs(ctx, r, env)
		for k, v := range env {
			if name, ok := secrets.RefName(v); ok {
				used[name] = secrets.Secret(out[k])
			}
		}
		return out, miss, err
	})
	switch {
	case err != nil:
		return nil, nil, err
	case srv == nil:
		return nil, nil, fmt.Errorf("%s has no MCP server", r.Title)
	case len(missing) > 0:
		return nil, nil, errors.New("missing secrets: " + strings.Join(missing, ", "))
	}
	if _, _, oerr := s.oauthConn(r); oerr == nil {
		tok, err := s.oauthToken(ctx, r, false)
		if err != nil {
			return nil, nil, errors.New("log in to " + r.Title + " first")
		}
		if srv.Headers == nil {
			srv.Headers = map[string]string{}
		}
		srv.Headers["Authorization"] = "Bearer " + tok
		used[r.Slug+"/login"] = secrets.Secret(tok)
	}
	return srv, redact.New(used), nil
}

// readMCP reads the lists of an open session.
func (s *Service) readMCP(ctx context.Context, cs *mcp.ClientSession) *MCPInspection {
	out := s.newInspection()
	init := cs.InitializeResult()
	out.Server, out.Instructions = init.ServerInfo, init.Instructions
	caps := init.Capabilities
	if caps == nil {
		return out
	}
	var errs []string
	if caps.Tools != nil {
		errs = append(errs, readPages("tools/list", &out.Tools, func(cur string) ([]*mcp.Tool, string, error) {
			res, err := cs.ListTools(ctx, &mcp.ListToolsParams{Cursor: cur})
			if err != nil {
				return nil, "", err
			}
			return res.Tools, res.NextCursor, nil
		})...)
	}
	if caps.Prompts != nil {
		errs = append(errs, readPages("prompts/list", &out.Prompts, func(cur string) ([]*mcp.Prompt, string, error) {
			res, err := cs.ListPrompts(ctx, &mcp.ListPromptsParams{Cursor: cur})
			if err != nil {
				return nil, "", err
			}
			return res.Prompts, res.NextCursor, nil
		})...)
	}
	if caps.Resources != nil {
		errs = append(errs, readPages("resources/list", &out.Resources, func(cur string) ([]*mcp.Resource, string, error) {
			res, err := cs.ListResources(ctx, &mcp.ListResourcesParams{Cursor: cur})
			if err != nil {
				return nil, "", err
			}
			return res.Resources, res.NextCursor, nil
		})...)
	}
	out.Error = strings.Join(errs, "; ")
	return out
}

// readPages adds the pages of one list to out, at most 20. It gives the error
// that ended the list.
func readPages[T any](method string, out *[]T, page func(cursor string) ([]T, string, error)) []string {
	for cur, n := "", 0; n < 20; n++ {
		items, next, err := page(cur)
		if err != nil {
			return []string{method + ": " + err.Error()}
		}
		*out = append(*out, items...)
		if cur = next; cur == "" {
			break
		}
	}
	return nil
}

// hasMCP reports whether the connection has an MCP server.
func (r Resolved) hasMCP() bool {
	return r.Manifest.Actions != nil && r.Manifest.Actions.MCP != nil
}

// inspectedTools returns the MCP tools of the last inspection of r, with
// no new call. It is empty before the first inspection.
func (s *Service) inspectedTools(r Resolved) []*mcp.Tool {
	if !r.hasMCP() {
		return nil
	}
	fp := s.fingerprint(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.inspected[fp]; ok && c.res != nil {
		return c.res.Tools
	}
	return nil
}

// mcpTool reports whether name can be a tool of the MCP server of r: a tool of
// the last inspection, or any name when there is none or it is old.
func (s *Service) mcpTool(r Resolved, name string) bool {
	if !r.hasMCP() || name == "" {
		return false
	}
	if s.inspectedTool(r, name) != nil {
		return true
	}
	fp := s.fingerprint(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.inspected[fp]
	return !ok || len(c.res.Tools) == 0 || s.now().Sub(c.at) >= c.ttl()
}

// inspectedTool is a tool of the last inspection, or nil.
func (s *Service) inspectedTool(r Resolved, name string) *mcp.Tool {
	tools := s.inspectedTools(r)
	if i := slices.IndexFunc(tools, func(t *mcp.Tool) bool { return t.Name == name }); i >= 0 {
		return tools[i]
	}
	return nil
}

// toolOperation is a tool in the shape of an operation.
func toolOperation(t *mcp.Tool) manifest.Operation {
	op := manifest.Operation{Name: t.Name, Label: t.Title, Description: t.Description, Default: manifest.OpOn, Input: toolInput(t)}
	if t.Annotations != nil {
		op.Label, op.ReadOnly = cmp.Or(op.Label, t.Annotations.Title), t.Annotations.ReadOnlyHint
	}
	op.Label = cmp.Or(op.Label, op.Name)
	return op
}

// toolInput makes the form fields of a tool from its schema.
func toolInput(t *mcp.Tool) *manifest.InputSchema {
	out := &manifest.InputSchema{Type: "object", Properties: map[string]manifest.InputField{}}
	root, _ := t.InputSchema.(map[string]any)
	props, _ := root["properties"].(map[string]any)
	for name, v := range props {
		out.Properties[name] = toolField(root, v)
	}
	required, _ := root["required"].([]any)
	for _, v := range required {
		if name, ok := v.(string); ok && props[name] != nil {
			out.Required = append(out.Required, name)
		}
	}
	return out
}

// toolField is the form field of one property. A type that a form cannot show
// becomes an object. A field that can be null has its other type.
func toolField(root map[string]any, v any) manifest.InputField {
	def, _ := v.(map[string]any)
	text := func(k string) string { t, _ := def[k].(string); return t }
	about := cmp.Or(text("description"), text("title"))
	for _, k := range []string{"anyOf", "oneOf"} {
		list, _ := def[k].([]any)
		list = slices.DeleteFunc(slices.Clone(list), func(e any) bool {
			m, _ := e.(map[string]any)
			return m["type"] == "null"
		})
		if len(list) == 1 {
			def, _ = list[0].(map[string]any)
		}
	}
	if ref := strings.Split(text("$ref"), "/"); len(ref) == 3 && ref[0] == "#" {
		defs, _ := root[ref[1]].(map[string]any)
		def, _ = defs[ref[2]].(map[string]any)
	}
	types, _ := def["type"].([]any)
	types = slices.DeleteFunc(slices.Clone(types), func(t any) bool { return t == "null" })
	if len(types) == 1 {
		def = maps.Clone(def)
		def["type"] = types[0]
	}
	out := manifest.InputField{Type: text("type"), Description: cmp.Or(about, text("description"))}
	number := func(k string) *float64 {
		if n, ok := def[k].(float64); ok {
			return &n
		}
		return nil
	}
	switch out.Type {
	case "boolean":
	case "string":
		enum, _ := def["enum"].([]any)
		for _, e := range enum {
			if t, ok := e.(string); ok {
				out.Enum = append(out.Enum, t)
			}
		}
	case "integer", "number":
		out.Minimum, out.Maximum = number("minimum"), number("maximum")
	case "array":
		item := manifest.InputField{Type: manifest.TypeAny}
		if items, _ := def["items"].(map[string]any); len(items) > 0 {
			item = toolField(root, items)
		}
		out.Items = &item
	default:
		out.Type = "object"
	}
	return out
}

// toolArgs fits the values of a step to the fields of a tool: a text becomes
// the number or the boolean that it shows, and TextFields does the rest.
func toolArgs(op manifest.Operation, in map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range op.TextFields(in) {
		out[k] = v
		t, ok := v.(string)
		if !ok || op.Input == nil {
			continue
		}
		var n any
		var err error
		switch op.Input.Properties[k].Type {
		case "integer":
			n, err = strconv.ParseInt(t, 10, 64)
		case "number":
			n, err = strconv.ParseFloat(t, 64)
		case "boolean":
			n, err = strconv.ParseBool(t)
		default:
			continue
		}
		if err == nil {
			out[k] = n
		}
	}
	return out
}

// checkToolInput gives the missing, unknown, and wrong fields of a call of a
// tool. A field in open has a value that only the run knows: it gets no type
// check. A schema that Trebi cannot read gets no check, because the server
// checks the call too.
func checkToolInput(t *mcp.Tool, in map[string]any, open map[string]bool) []manifest.FieldError {
	raw, err := json.Marshal(t.InputSchema)
	if err != nil {
		return nil
	}
	var s jsonschema.Schema
	if json.Unmarshal(raw, &s) != nil {
		return nil
	}
	var out []manifest.FieldError
	add := func(name, msg string) { out = append(out, manifest.FieldError{Field: "input." + name, Message: msg}) }
	for _, name := range s.Required {
		if _, ok := in[name]; !ok {
			add(name, "required")
		}
	}
	root, _ := t.InputSchema.(map[string]any)
	closed := root["additionalProperties"] == false && len(s.PatternProperties) == 0
	for _, name := range slices.Sorted(maps.Keys(in)) {
		switch prop := s.Properties[name]; {
		case prop == nil && closed:
			add(name, "unknown field")
		case prop != nil && !open[name]:
			if msg := checkToolField(&s, name, in[name]); msg != "" {
				add(name, msg)
			}
		}
	}
	return out
}

// checkToolField checks one value against its property in the schema s.
func checkToolField(s *jsonschema.Schema, name string, v any) string {
	one := &jsonschema.Schema{Defs: s.Defs, Definitions: s.Definitions, Properties: map[string]*jsonschema.Schema{name: s.Properties[name]}}
	if strings.Contains(s.Schema, "draft-07") {
		one.Schema = s.Schema
	}
	rs, err := one.Resolve(nil)
	if err != nil {
		return ""
	}
	raw, err := json.Marshal(map[string]any{name: v})
	if err != nil {
		return err.Error()
	}
	var plain map[string]any
	if err := json.Unmarshal(raw, &plain); err != nil {
		return err.Error()
	}
	if err := rs.Validate(plain); err != nil {
		return validatePathRE.ReplaceAllString(err.Error(), "")
	}
	return ""
}

// validatePathRE matches the schema paths in front of a validation error.
var validatePathRE = regexp.MustCompile(`^(validating [^:]*: )+`)

// headerTransport adds the MCP headers of the manifest to each request.
type headerTransport struct{ headers map[string]string }

func (h headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	if req.Method == http.MethodDelete {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, closeWait)
		defer cancel()
	}
	req = req.Clone(ctx)
	for k, v := range h.headers {
		req.Header.Set(k, v)
	}
	return http.DefaultTransport.RoundTrip(req)
}
