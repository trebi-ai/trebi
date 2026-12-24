package harness

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strings"
)

// MCPServer is an MCP server in the config files of the harnesses. Command
// and URL are safe to show: they hold no key.
type MCPServer struct {
	Name          string
	Transport     string // stdio|http
	Command       string
	URL           string
	FingerprintID string // see MCPFingerprintID
	Origins       []Origin
	Harnesses     []string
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

// MCPFingerprintID is a short hash of a fingerprint.
func MCPFingerprintID(fp string) string {
	sum := sha256.Sum256([]byte(fp))
	return hex.EncodeToString(sum[:4])
}
