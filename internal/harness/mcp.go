package harness

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"strings"

	tbh "github.com/trebi-ai/agent-toolbed/harness"

	"github.com/trebi-ai/trebi/internal/config"
)

// MCPOrigin is one file+key a discovered MCP server was declared in.
type MCPOrigin struct {
	Kind string `json:"kind"` // user|toolbed
	Tool string `json:"tool"`
	Path string `json:"path"`
	Key  string `json:"key"`
}

// MCPServer is one logical MCP server after unioning duplicate declarations.
type MCPServer struct {
	Name        string      `json:"name"`
	Transport   string      `json:"transport"` // stdio|http
	Command     string      `json:"command,omitempty"`
	URL         string      `json:"url,omitempty"`
	Fingerprint string      `json:"-"`
	Origins     []MCPOrigin `json:"origins"`
	Harnesses   []string    `json:"harnesses"`
	Injected    bool        `json:"injected"`
}

type mcpDecl struct {
	tool, path, key, transport, command, rawURL string
	args                                        []string
	origin                                      string
}

// FromFoundMCP turns the entries that toolbed reads from the harness configs
// into the unioned MCP servers of Trebi.
func FromFoundMCP(found []tbh.FoundMCP, cfg *config.Config) []MCPServer {
	var decls []mcpDecl
	for _, f := range found {
		d := mcpDecl{tool: string(f.Harness), path: f.File, key: f.Name, origin: "user"}
		if f.Owned {
			d.origin = "toolbed"
		}
		if f.URL != "" {
			d.rawURL = f.URL
			d.transport, d.command = "http", f.URL
		} else {
			d.transport, d.command, d.args = "stdio", f.Command, f.Args
		}
		if d.command == "" && d.rawURL == "" {
			continue
		}
		decls = append(decls, d)
	}
	return unionMCPDecls(decls, cfg)
}

func unionMCPDecls(decls []mcpDecl, cfg *config.Config) []MCPServer {
	byFP := map[string]*MCPServer{}
	var order []string
	for _, d := range decls {
		fp := mcpFingerprint(d)
		srv, ok := byFP[fp]
		if !ok {
			srv = &MCPServer{
				Name:        d.key,
				Transport:   d.transport,
				Command:     displayCommand(d),
				URL:         d.rawURL,
				Fingerprint: fp,
			}
			byFP[fp] = srv
			order = append(order, fp)
		}
		kind := d.origin
		if kind == "" {
			kind = "user"
		}
		srv.Origins = append(srv.Origins, MCPOrigin{Kind: kind, Tool: d.tool, Path: d.path, Key: d.key})
		srv.Harnesses = appendUnique(srv.Harnesses, d.tool)
		if config.ResolveResourceInherit(d.tool, "mcp", cfg) {
			srv.Injected = true
		}
	}
	out := make([]MCPServer, 0, len(order))
	for _, fp := range order {
		out = append(out, *byFP[fp])
	}
	return out
}

func mcpFingerprint(d mcpDecl) string {
	return MCPFingerprint(d.transport, d.command, d.args, d.rawURL)
}

// MCPFingerprint identifies one MCP server by its transport and target. The
// connectors service reuses it so a managed server and a discovered one
// fingerprint the same way.
func MCPFingerprint(transport, command string, args []string, url string) string {
	if transport == "http" || url != "" {
		return "http:" + canonicalMCPURL(url)
	}
	parts := append([]string{command}, stripAgentArgs(args)...)
	return "stdio:" + strings.Join(parts, " ")
}

func displayCommand(d mcpDecl) string {
	if d.transport == "http" {
		return d.rawURL
	}
	parts := append([]string{d.command}, stripAgentArgs(d.args)...)
	return strings.Join(parts, " ")
}

func stripAgentArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--agent" {
			i++
			continue
		}
		if strings.HasPrefix(a, "--agent=") {
			continue
		}
		out = append(out, a)
	}
	return out
}

func canonicalMCPURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return strings.TrimRight(raw, "/")
	}
	u.Fragment = ""
	// Drop credentials; keep host+path. Query may hold tokens — strip it.
	u.User = nil
	u.RawQuery = ""
	s := u.String()
	return strings.TrimRight(s, "/")
}

// MCPFingerprintID is a stable inherited connector id suffix.
func MCPFingerprintID(fp string) string {
	sum := sha256.Sum256([]byte(fp))
	return hex.EncodeToString(sum[:4])
}

func asStringSlice(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, i := range x {
			if s := stringify(i); s != "" && s != "null" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func stringify(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

func appendUnique(in []string, v string) []string {
	for _, s := range in {
		if s == v {
			return in
		}
	}
	return append(in, v)
}
