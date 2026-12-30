package connectors_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
)

func TestCapabilitiesMCP(t *testing.T) {
	ctx := context.Background()
	_, _, svc := openStack(t)

	server := mcp.NewServer(&mcp.Implementation{Name: "demo-mcp", Version: "0.1.0"}, &mcp.ServerOptions{Instructions: "Use echo."})
	type echoIn struct {
		Text string `json:"text"`
	}
	reads := &mcp.ToolAnnotations{ReadOnlyHint: true}
	mcp.AddTool(server, &mcp.Tool{Name: "echo", Description: "Echo the text.", Annotations: reads}, func(_ context.Context, _ *mcp.CallToolRequest, in echoIn) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: in.Text}}}, nil, nil
	})
	srv := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
	t.Cleanup(srv.Close)

	e := inline("demo", func(m *manifest.Manifest) {
		m.Actions = &manifest.Actions{
			CLI: &manifest.CLIAction{Commands: []string{"sh", "no-such-demo-cli"}},
			MCP: &manifest.MCPAction{URL: srv.URL},
		}
	})
	if _, err := svc.Create(ctx, e); err != nil {
		t.Fatal(err)
	}
	c, err := svc.Capabilities(ctx, "demo", "")
	if err != nil {
		t.Fatal(err)
	}
	if c.Actions == nil || len(c.Actions.Commands) != 2 || c.Actions.Commands[0].Path == "" || c.Actions.Commands[1].Path != "" {
		t.Fatalf("commands = %+v", c.Actions)
	}
	in := c.Actions.MCP
	if in == nil || in.Error != "" || in.Server.Name != "demo-mcp" || in.Instructions != "Use echo." || len(in.Tools) != 1 || in.Tools[0].Name != "echo" {
		t.Fatalf("mcp = %+v", in)
	}
	ops := connectors.NewOperations(svc, nil, nil, nil, nil)
	list, err := ops.List(ctx, "", "demo", false)
	if err != nil || len(list) != 1 || !list[0].Tool || !list[0].ReadOnly || list[0].State != manifest.OpOn ||
		!slices.Equal(list[0].Input.Required, []string{"text"}) || list[0].Input.Properties["text"].Type != "string" {
		t.Fatalf("list = %+v %v", list, err)
	}

	// The second call comes from the cache: a closed server still answers.
	srv.Close()
	if c, err = svc.Capabilities(ctx, "demo", ""); err != nil || len(c.Actions.MCP.Tools) != 1 {
		t.Fatalf("cached = %+v %v", c.Actions.MCP, err)
	}
	// A server that does not answer hides no other action of the connection.
	for name, edit := range map[string]func(*manifest.Manifest){
		"gone": func(*manifest.Manifest) {},
		"chat": func(m *manifest.Manifest) {
			m.Events = &manifest.Events{Protocol: manifest.ProtocolConnector, Command: "chat-cli serve", Types: []manifest.EventType{{Type: manifest.EventMessage}}}
			m.Channel = &manifest.Channel{}
		},
	} {
		if _, err := svc.Create(ctx, inline(name, func(m *manifest.Manifest) {
			m.Actions = &manifest.Actions{MCP: &manifest.MCPAction{URL: srv.URL + "/gone"}}
			edit(m)
		})); err != nil {
			t.Fatal(err)
		}
		if _, err := ops.List(ctx, "", name, true); (err != nil) != (name == "gone") {
			t.Fatalf("list of %s: %v", name, err)
		}
	}
	if _, err := svc.Capabilities(ctx, "missing", ""); err == nil {
		t.Fatal("a missing connection must fail")
	}
}
