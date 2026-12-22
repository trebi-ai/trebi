package apps

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/waittest"
)

const garageDue = `"/api/due":{"get":{"operationId":"service_due","summary":"Read what is due"}}`

// garageFiles is an app with records, a service route, and a tool.
func garageFiles(t *testing.T, level ChatTools, paths string) map[string]string {
	t.Helper()
	files := shopFiles()
	files["api.json"] = `{"openapi":"3.1.0","paths":{` + paths + `}}`
	files["trebi.json"] = withManifest(t, shopManifest, func(m map[string]any) {
		delete(m, "secrets")
		m["records"] = map[string]any{
			"car":     map[string]any{"fields": map[string]any{"name": map[string]any{"type": "text"}}},
			"service": map[string]any{"fields": map[string]any{"cost": map[string]any{"type": "number"}}},
		}
		m["tools"] = []any{map[string]any{"name": "report", "script": "shop", "description": "Make a report", "effect": "read"}}
		m["capabilities"] = map[string]any{"chat": map[string]any{"tools": level, "network": true,
			"options": []any{map[string]any{"harness": "claude"}}}}
	})
	return files
}

type garageRig struct {
	*chatRig
	thread, convID string
}

func newGarageRig(t *testing.T, level ChatTools) *garageRig {
	t.Helper()
	r := &garageRig{chatRig: newChatRig(t, map[string]any{}, ChatOptions{})}
	r.withRecords(t)
	r.apps.tc.UV = NewUV(newFakeUV(t).dir, home.UVCacheDir(), home.UVPythonDir()) // the service needs uv to install
	r.save(t, level, garageDue)
	r.thread = r.open(t, "")
	r.convID = r.conversationOf(t, chatOwner, r.thread).ID
	return r
}

func (r *garageRig) save(t *testing.T, level ChatTools, paths string) {
	t.Helper()
	v, err := saveAs(r.appServices, r.ws, "garage", garageFiles(t, level, paths), userOrigin)
	if err != nil {
		t.Fatal(err)
	}
	r.app = v.ArtifactID
}

// connect opens a client on the tool server of the thread for a viewer.
func (r *garageRig) connect(t *testing.T, viewer string) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	srv, err := r.chats.MCPServer(ctx, r.app, tools.Actor{Kind: tools.ActorAppChat, App: r.app, Conversation: r.convID, Viewer: viewer})
	if err != nil {
		t.Fatal(err)
	}
	st, ct := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	s, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func serverTools(t *testing.T, s *mcp.ClientSession) []string {
	t.Helper()
	list, err := s.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, tool := range list.Tools {
		out = append(out, tool.Name)
	}
	return out
}

// useTool gives the text of the result, and whether it is a tool error.
func useTool(t *testing.T, s *mcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text.WriteString(tc.Text)
		}
	}
	return text.String(), res.IsError
}

func TestAppChatMCPTools(t *testing.T) {
	r := newGarageRig(t, ChatToolsChange)
	s := r.connect(t, chatOwner)
	if got := serverTools(t, s); !slices.Equal(got, []string{"call", "change", "describe", "operations"}) {
		t.Fatal(got)
	}
	add := map[string]any{"id": "record.car.add", "input": map[string]any{"id": "c1", "fields": map[string]any{"name": "Golf"}}}
	for _, c := range []struct {
		tool string
		args map[string]any
		want string
		fail bool
	}{
		{"operations", map[string]any{"query": "service"}, "api.service_due", false},
		{"operations", map[string]any{"query": "service"}, "record.service.list", false},
		{"describe", map[string]any{"id": "record.car.add"}, `"input"`, false},
		{"call", add, "use change", true},
		{"change", add, "Golf", false},
		{"call", map[string]any{"id": "record.car.list"}, "Golf", false},
		{"change", map[string]any{"id": "record.car.list"}, "use call", true},
		{"call", map[string]any{"id": "record.car.get", "input": map[string]any{}}, "The input schema is", true},
		{"change", map[string]any{"id": "record.car.remove", "input": map[string]any{"id": "c1"}}, `"removed":true`, false},
	} {
		if got, fail := useTool(t, s, c.tool, c.args); fail != c.fail || !strings.Contains(got, c.want) {
			t.Errorf("%s %v: %v %s", c.tool, c.args, fail, got)
		}
	}

	network := r.connect(t, "tailnet:ana@home")
	if got := serverTools(t, network); !slices.Equal(got, []string{"call", "describe", "operations"}) {
		t.Fatal(got)
	}
	if got, _ := useTool(t, network, "operations", nil); strings.Contains(got, "record.car.add") || !strings.Contains(got, "record.car.list") {
		t.Fatal(got)
	}
	if got, fail := useTool(t, network, "call", add); !fail || !strings.Contains(got, "only read") {
		t.Fatal(got)
	}
	for _, viewer := range []string{"tailnet:ana@home", "person:ana", "guest:ana"} {
		_, err := r.apps.Operations().Call(context.Background(), r.app, "record.car.add", json.RawMessage(`{"fields":{}}`), Caller{Chat: true, Viewer: viewer})
		if !errors.Is(err, ErrNotAllowed) {
			t.Errorf("%s: %v", viewer, err)
		}
	}

	r.save(t, ChatToolsRead, garageDue)
	if got := serverTools(t, r.connect(t, chatOwner)); !slices.Equal(got, []string{"call", "describe", "operations"}) {
		t.Fatal(got)
	}
	r.save(t, ChatToolsNone, garageDue)
	_, err := r.chats.MCPServer(context.Background(), r.app, tools.Actor{Conversation: r.convID, Viewer: chatOwner})
	if !errors.Is(err, artifacts.ErrNotAllowed) {
		t.Fatalf("a closed chat: %v", err)
	}
}

func TestAppChatSurvivesSave(t *testing.T) {
	r := newGarageRig(t, ChatToolsRead)
	s := r.connect(t, chatOwner)
	r.save(t, ChatToolsRead, garageDue+`,"/api/fuel":{"get":{"operationId":"fuel_used","summary":"Read the fuel"}}`)
	if got, _ := useTool(t, s, "operations", map[string]any{"query": "fuel"}); !strings.Contains(got, "api.fuel_used") {
		t.Fatal(got)
	}
}

func TestAppChatPageCall(t *testing.T) {
	r := newGarageRig(t, ChatToolsRead)
	s := r.connect(t, chatOwner)
	filter := map[string]any{"id": "page.filter", "input": map[string]any{"q": "golf"}}
	if got, fail := useTool(t, s, "call", filter); !fail || !strings.Contains(got, "page_closed") {
		t.Fatal(got)
	}
	attach := core.ChatAttachArgs{Thread: r.thread, Actions: []core.PageAction{{Name: "filter", Title: "Filter the list"}}}
	if err := r.call(t, "", core.ChatAttach, attach, nil); err != nil {
		t.Fatal(err)
	}
	stream := openChatSSE(t, r.serveStream(t)+"?thread="+r.thread)
	done := make(chan string, 1)
	go func() {
		res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "call", Arguments: filter})
		if err != nil || res.IsError {
			done <- "failed"
			return
		}
		done <- res.Content[0].(*mcp.TextContent).Text
	}()
	f := stream.frame()
	if f.PageCall == nil || f.PageCall.Name != "filter" {
		t.Fatalf("frame %+v", f)
	}
	result := core.ChatPageResultArgs{Thread: r.thread, CallID: f.PageCall.CallID, OK: true, Output: json.RawMessage(`{"shown":1}`)}
	if err := r.call(t, "", core.ChatPageResult, result, nil); err != nil {
		t.Fatal(err)
	}
	if got := <-done; got != `{"shown":1}` {
		t.Fatal(got)
	}
}

// The harness asks before change, because the profile does not allow it. The frames name the action.
func TestAppChatWriteAsks(t *testing.T) {
	r := newGarageRig(t, ChatToolsChange)
	p, _, err := r.chats.Profile(context.Background(), r.conversationOf(t, chatOwner, r.thread), "tok")
	if err != nil || slices.Contains(p.AllowTools, "mcp__app__change") {
		t.Fatal(p.AllowTools, err)
	}
	if err := r.send(t, "", r.thread, "erase"); err != nil {
		t.Fatal(err)
	}
	var h core.ChatHistoryResult
	var asked *core.ChatFrame
	waittest.Until(t, "the question", func() bool {
		if err := r.call(t, "", core.ChatHistory, core.ChatHistoryArgs{Thread: r.thread}, &h); err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(h.Frames, func(f core.ChatFrame) bool { return f.Permission != nil })
		if i >= 0 {
			asked = &h.Frames[i]
		}
		return asked != nil
	})
	i := slices.IndexFunc(h.Frames, func(f core.ChatFrame) bool { return f.Tool != nil })
	if i < 0 || h.Frames[i].Tool.Label == "" || h.Frames[i].Tool.Kind != KindRecord || asked.Permission.Label != "" || h.Frames[i].Tool.Effect != EffectDestructive {
		t.Fatalf("tool frame %+v", h.Frames)
	}
	answer := core.ChatAnswerArgs{Thread: r.thread, PermissionID: asked.Permission.ID, Decision: "allow_once"}
	if err := r.call(t, "", core.ChatAnswer, answer, nil); err != nil {
		t.Fatal(err)
	}
	waittest.Until(t, "the turn ends", func() bool { return r.used(t) > 0 })
}
