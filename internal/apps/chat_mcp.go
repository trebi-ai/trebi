package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/assistant"
	"github.com/trebi-ai/trebi/internal/tools"
)

// The tools of the server of an app chat. The names stay the same in each version of an app, so a live session keeps working.
const (
	chatToolPrefix = "mcp__app__"
	toolOperations = "operations"
	toolDescribe   = "describe"
	toolCall       = "call"
	toolChange     = "change"

	titleOperations = "List what this app can do"
	titleDescribe   = "Read how to use one action"
)

// chatSession is the tool server of one session of a thread.
type chatSession struct {
	c                  *Chats
	ops                *Operations
	artifactID, convID string
	viewer, thread     string
	canChange          bool // the owner, in a chat that may change data
}

type searchArgs struct {
	Query  string `json:"query,omitempty" jsonschema:"words that the id, the title, or the description holds"`
	Kind   string `json:"kind,omitempty" jsonschema:"record, api, tool, or page"`
	Cursor string `json:"cursor,omitempty" jsonschema:"next_cursor of the page before"`
}

type searchItem struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Effect string `json:"effect"`
}

type describeArgs struct {
	ID string `json:"id" jsonschema:"the id of the action, from operations"`
}

type callArgs struct {
	ID    string `json:"id" jsonschema:"the id of the action, from operations"`
	Input any    `json:"input,omitempty" jsonschema:"the input of the action, as describe says"`
}

// MCPServer is the tool server of the chat of an app for the actor of one session. It gives only what the viewer of the actor may do in this app. Errors: artifacts.ErrNotFound, artifacts.ErrNotAllowed for a chat with no tools or another thread, artifacts.ErrPendingAccess.
func (c *Chats) MCPServer(ctx context.Context, artifactID string, a tools.Actor) (*mcp.Server, error) {
	app, err := c.apps.Get(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	spec := app.Manifest.Capabilities.Chat
	if spec == nil || spec.Tools == "" || spec.Tools == ChatToolsNone {
		return nil, notAllowed("the chat of this app has no tools")
	}
	conv, err := c.conv.Get(ctx, a.Conversation)
	if err != nil {
		return nil, err
	}
	id, _, thread, ok := ParseThreadKey(conv.Key)
	if !ok || id != artifactID {
		return nil, notAllowed(msgThreadNotOfViewer)
	}
	owner := a.Viewer == chatOwner
	if err := c.allowed(ctx, chatCall{app: app, spec: *spec, viewer: a.Viewer, network: !owner}); err != nil {
		return nil, err
	}
	s := &chatSession{c: c, ops: c.apps.Operations(), artifactID: artifactID, convID: conv.ID, viewer: a.Viewer, thread: thread,
		canChange: owner && spec.Tools == ChatToolsChange}
	srv := mcp.NewServer(&mcp.Implementation{Name: "app", Version: "1"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: toolOperations, Title: titleOperations,
		Description: "Find the actions of this app: its data, its service, its tools, and the actions of the open page."}, s.operations)
	mcp.AddTool(srv, &mcp.Tool{Name: toolDescribe, Title: titleDescribe,
		Description: "Get the input and the output of one action."}, s.describe)
	mcp.AddTool(srv, &mcp.Tool{Name: toolCall, Title: "Use one action of this app",
		Description: "Run an action that reads, or an action of the open page."}, s.call)
	if s.canChange {
		mcp.AddTool(srv, &mcp.Tool{Name: toolChange, Title: "Change data of this app",
			Description: "Run an action that changes or deletes data. The person is asked each time."}, s.change)
	}
	return srv, nil
}

func (s *chatSession) operations(ctx context.Context, _ *mcp.CallToolRequest, in searchArgs) (*mcp.CallToolResult, any, error) {
	page, _ := s.c.PageActions(s.convID)
	found, next, err := s.ops.Search(ctx, s.artifactID, in.Query, in.Kind, in.Cursor, page)
	if err != nil {
		return nil, nil, err
	}
	items := []searchItem{}
	for _, op := range found {
		if s.canChange || op.Effect == EffectRead || op.Effect == EffectView {
			items = append(items, searchItem{op.ID, op.Title, op.Effect})
		}
	}
	return nil, map[string]any{"items": items, "next_cursor": next}, nil
}

// operation gives one operation of the app, or a page action of the open page.
func (s *chatSession) operation(ctx context.Context, id string) (Operation, error) {
	page, _ := s.c.PageActions(s.convID)
	all, err := s.ops.List(ctx, s.artifactID, page)
	if err != nil {
		return Operation{}, err
	}
	if i := slices.IndexFunc(all, func(op Operation) bool { return op.ID == id }); i >= 0 {
		return all[i], nil
	}
	if strings.HasPrefix(id, KindPage+".") && len(page) == 0 {
		return Operation{}, pageError(ErrPageClosed)
	}
	return s.ops.Get(ctx, s.artifactID, id) // the error names the closest ids
}

func (s *chatSession) describe(ctx context.Context, _ *mcp.CallToolRequest, in describeArgs) (*mcp.CallToolResult, any, error) {
	op, err := s.operation(ctx, in.ID)
	if err != nil {
		return nil, nil, err
	}
	op.Method, op.Path = "", ""
	return nil, op, nil
}

func (s *chatSession) call(ctx context.Context, _ *mcp.CallToolRequest, in callArgs) (*mcp.CallToolResult, any, error) {
	return s.run(ctx, in, false)
}

func (s *chatSession) change(ctx context.Context, _ *mcp.CallToolRequest, in callArgs) (*mcp.CallToolResult, any, error) {
	return s.run(ctx, in, true)
}

// run runs one action. change is the tool that asks the person.
func (s *chatSession) run(ctx context.Context, in callArgs, change bool) (*mcp.CallToolResult, any, error) {
	op, err := s.operation(ctx, in.ID)
	if err != nil {
		return nil, nil, err
	}
	writes := op.Effect == EffectWrite || op.Effect == EffectDestructive
	switch {
	case change && !writes:
		return nil, nil, fmt.Errorf("%s does not change data; use call", op.ID)
	case !change && writes && s.canChange:
		return nil, nil, fmt.Errorf("%s changes data; use change", op.ID)
	case !change && writes:
		return nil, nil, fmt.Errorf("%w: this chat can only read the data of this app", ErrNotAllowed)
	}
	var input json.RawMessage
	if in.Input != nil {
		if input, err = json.Marshal(in.Input); err != nil {
			return nil, nil, err
		}
	}
	var out json.RawMessage
	if op.Kind == KindPage {
		out, err = s.pageCall(ctx, op, input)
	} else {
		out, err = s.ops.Call(ctx, s.artifactID, op.ID, input, Caller{Chat: true, Viewer: s.viewer, Thread: s.thread})
	}
	var bad *InputError
	switch {
	case errors.As(err, &bad):
		return nil, nil, fmt.Errorf("%w. The input schema is %s", err, bad.Schema)
	case err != nil:
		return nil, nil, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(out)}}}, nil, nil
}

func (s *chatSession) pageCall(ctx context.Context, op Operation, input json.RawMessage) (json.RawMessage, error) {
	if input == nil {
		input = json.RawMessage("{}")
	}
	if isSet(op.Input) {
		if err := op.checkInput(input); err != nil {
			return nil, err
		}
	}
	res, err := s.c.PageCall(ctx, s.convID, strings.TrimPrefix(op.ID, KindPage+"."), input)
	switch {
	case errors.Is(err, ErrPageClosed), errors.Is(err, ErrPageTimeout):
		return nil, pageError(err)
	case err != nil:
		return nil, err
	case !res.OK:
		return nil, fmt.Errorf("the page refused the action: %s", res.Error)
	}
	return res.Output, nil
}

// pageError puts the code of a page error before its text.
func pageError(err error) error {
	code := "page_closed"
	if errors.Is(err, ErrPageTimeout) {
		code = "page_timeout"
	}
	return fmt.Errorf("%s: %w", code, err)
}

// label names a tool frame or a question of a thread after its action. The events of a harness carry only the tool and its input.
func (c *Chats) label(ctx context.Context, artifactID, convID string, e assistant.Event, f *core.ChatFrame) {
	var name, input string
	switch {
	case f.Tool != nil:
		name, input = e.Tool.Name, e.Tool.Input
	case f.Permission != nil:
		name, input = e.Perm.Tool, e.Perm.Input
	default:
		return
	}
	var label, kind, effect string
	switch tool, ok := strings.CutPrefix(name, chatToolPrefix); {
	case !ok:
		return
	case tool == toolOperations:
		label = titleOperations
	case tool == toolDescribe:
		label = titleDescribe
	default:
		var in callArgs
		if json.Unmarshal([]byte(input), &in) != nil || in.ID == "" {
			return
		}
		s := &chatSession{c: c, ops: c.apps.Operations(), artifactID: artifactID, convID: convID}
		op, err := s.operation(ctx, in.ID)
		switch {
		case err == nil:
			label, kind, effect = op.Title, op.Kind, op.Effect
		case strings.HasPrefix(in.ID, KindPage+"."): // the page is closed now
			kind, effect = KindPage, EffectView
		default:
			return
		}
	}
	if f.Tool != nil {
		f.Tool.Label, f.Tool.Kind, f.Tool.Effect = label, kind, effect
	} else {
		f.Permission.Label = label
	}
}
