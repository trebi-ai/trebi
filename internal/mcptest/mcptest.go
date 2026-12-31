// Package mcptest is an MCP server on this machine for the tests.
package mcptest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Server is a running server. Calls counts the calls of its tools, and
// Requests counts all requests.
type Server struct {
	*httptest.Server
	Calls, Requests atomic.Int64
}

// querySchema has each kind of field: a text with fixed values, a number, a
// field that can be null, a list, and an object with a nested value.
const querySchema = `{"type": "object", "required": ["action"], "additionalProperties": false, "$defs": {"Mode": {"type": "string", "enum": ["fast", "full"]}}, "properties": {
	"action": {"type": "string", "description": "What to do", "enum": ["query", "tables"]},
	"limit": {"type": "integer", "minimum": 1, "maximum": 500},
	"dryRun": {"anyOf": [{"type": "boolean"}, {"type": "null"}], "description": "Change nothing"},
	"mode": {"$ref": "#/$defs/Mode"},
	"tags": {"type": "array", "items": {"type": "string"}},
	"ids": {"type": "array"},
	"input": {"type": "object", "properties": {"query": {"type": "string"}}}
}}`

// Start runs a server with these tools. "database" gives a structured result
// and only reads. "text", "list" and "echo" give a text, a JSON list and their
// input. "whoami" gives the Authorization header. "fail" gives an error.
// "drop" and "dropread" end the connection in the middle of the call.
func Start(t testing.TB) *Server {
	t.Helper()
	s := &Server{}
	server := mcp.NewServer(&mcp.Implementation{Name: "test-mcp", Version: "0.1.0"}, nil)
	text := func(v string) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: v}}}
	}
	add := func(name, schema string, reads bool, do func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error)) {
		tool := &mcp.Tool{Name: name, Description: "Test " + name, InputSchema: json.RawMessage(schema)}
		if reads {
			tool.Annotations = &mcp.ToolAnnotations{ReadOnlyHint: true, Title: "Read with " + name}
		}
		server.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			s.Calls.Add(1)
			return do(ctx, req)
		})
	}
	const empty = `{"type": "object"}`
	drop := func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		s.CloseClientConnections()
		return text("too late"), nil
	}
	add("database", querySchema, true, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{StructuredContent: map[string]any{"rows": []any{1, 2}, "got": req.Params.Arguments}}, nil
	})
	add("text", empty, false, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "one"}, &mcp.TextContent{Text: "two"}}}, nil
	})
	add("list", empty, false, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return text(" [1, 2, 3]\n"), nil
	})
	add("echo", empty, false, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return text(string(req.Params.Arguments)), nil
	})
	add("whoami", empty, false, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return text("I am " + req.Extra.Header.Get("Authorization")), nil
	})
	add("fail", empty, false, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		out := text("no such org for " + req.Extra.Header.Get("Authorization"))
		out.IsError = true
		return out, nil
	})
	add("refuse", empty, false, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return nil, errors.New("not today")
	})
	add("drop", empty, false, drop)
	add("dropread", empty, true, drop)
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.Requests.Add(1)
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}
