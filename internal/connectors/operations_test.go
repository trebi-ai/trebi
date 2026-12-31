package connectors_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/mcptest"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

type fakeKit map[string]runs.Access

func (k fakeKit) RunAccess(_ context.Context, runID string) runs.Access { return k[runID] }

type fakeAsker struct {
	approved map[string]bool
	asked    []string
	asks     []connectors.ApprovalAsk
}

// UseApproval approves each target once.
func (a *fakeAsker) UseApproval(_ context.Context, _, target string) (bool, error) {
	if !a.approved[target] {
		return false, nil
	}
	delete(a.approved, target)
	return true, nil
}

func (a *fakeAsker) Ask(_ context.Context, q connectors.ApprovalAsk) (string, error) {
	a.asked = append(a.asked, q.Target)
	a.asks = append(a.asks, q)
	return "req_1", nil
}

func TestGateTargetCoversStdin(t *testing.T) {
	svc, ops, ask := askStack(t, "noter")
	prefix := "operation:" + svc.IDOf("noter") + "/note/"
	for _, text := range []string{"first", "second", "first"} {
		needsApproval(t, ops, "noter", "note", map[string]any{"text": text})
	}
	if len(ask.asked) != 3 || ask.asked[0] == ask.asked[1] || ask.asked[0] != ask.asked[2] || ask.asked[0][:len(prefix)] != prefix || len(ask.asked[0]) != len(prefix)+32 {
		t.Fatalf("targets %v, want prefix %s and 32 hex characters", ask.asked, prefix)
	}
}

func TestGateApprovalUsedOnce(t *testing.T) {
	_, ops, ask := askStack(t, "noter")
	needsApproval(t, ops, "noter", "note", map[string]any{"text": "once"})
	ask.approved[ask.asked[0]] = true
	if _, err := ops.Call(context.Background(), connectors.CallOpts{
		Connection: "noter", Operation: "note", RunID: "run_1", Agent: true, Input: map[string]any{"text": "once"},
	}); err != nil {
		t.Fatalf("the approved call must run: %v", err)
	}
	needsApproval(t, ops, "noter", "note", map[string]any{"text": "once"})
	if len(ask.asked) != 2 || ask.asked[1] != ask.asked[0] {
		t.Fatalf("the second call must ask again for %s: %v", ask.asked[0], ask.asked)
	}
}

func TestGateAskCarriesCall(t *testing.T) {
	ctx := context.Background()
	_, _, svc := openStack(t)
	bin := filepath.Join(t.TempDir(), "fakeop")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf '{\"ok\":\"1\"}'\n"), 0o755); err != nil { //nolint:gosec // test program
		t.Fatal(err)
	}
	in := &manifest.InputSchema{Type: "object", Properties: map[string]manifest.InputField{
		"id": {Type: "string"}, "to": {Type: "array", Items: &manifest.InputField{Type: "string"}},
		"subject": {Type: "string"}, "text": {Type: "string"},
	}, Required: []string{"id", "to"}}
	e := inline("gmail-work", func(m *manifest.Manifest) {
		m.Title = "Gmail"
		m.Actions = &manifest.Actions{Operations: []manifest.Operation{
			{Name: "reply_send", Label: "Send a reply", Default: manifest.OpAsk, Command: []string{bin, "reply_send"}, Output: manifest.OutputJSON, Input: in,
				Recipient: &manifest.Recipient{Fields: []string{"to"}, Kind: manifest.RecipientAddress}},
			{Name: "search", Label: "Search mail", ReadOnly: true, Default: manifest.OpAsk, Command: []string{bin, "search"}, Output: manifest.OutputJSON},
		}}
	})
	if _, err := svc.Create(ctx, e); err != nil {
		t.Fatal(err)
	}
	ask := &fakeAsker{approved: map[string]bool{}}
	ops := connectors.NewOperations(svc, fakeKit{"run_1": {Connectors: []string{"gmail-work"}}}, ask, nil, nil)
	mail := map[string]any{"id": "INBOX:42", "to": []any{"a@x.com", "b@y.com"}, "subject": "Invoice", "text": " Hello,\n\nFind the invoice. "}
	needsApproval(t, ops, "gmail-work", "reply_send", mail)
	q := ask.asks[0]
	want := connectors.ApprovalCall{
		Connection: "gmail-work", ConnectionID: svc.IDOf("gmail-work"), ConnectionTitle: "Gmail",
		Operation: "reply_send", OperationLabel: "Send a reply",
		Recipients: []string{"a@x.com", "b@y.com"}, Subject: "Invoice", Text: "Hello,\n\nFind the invoice.", TextFormat: "text",
		Sends: true, RecipientKind: "address", Input: mail,
	}
	if q.Title != "Send a reply from Gmail?" || q.Target != ask.asked[0] || !reflect.DeepEqual(q.Call, want) {
		t.Fatalf("ask = %+v, want call %+v", q, want)
	}
	if q.Summary != "To: a@x.com, b@y.com\nHello,\n\nFind the invoice." || strings.Contains(q.Summary, bin) || strings.Contains(q.Summary, "reply_send") {
		t.Fatalf("summary = %q", q.Summary)
	}
	// A read operation sends nothing and has no recipient kind.
	needsApproval(t, ops, "gmail-work", "search", nil)
	if q := ask.asks[1]; q.Title != "Search mail from Gmail?" || q.Summary != "" || q.Call.Sends || q.Call.RecipientKind != "" ||
		q.Call.Recipients != nil || q.Call.Operation != "search" {
		t.Fatalf("read ask = %+v", q)
	}
	// The summary cuts a long text; the form keeps all of it.
	long := map[string]any{"id": "INBOX:43", "to": []any{"a@x.com"}, "text": strings.Repeat("é", 300)}
	needsApproval(t, ops, "gmail-work", "reply_send", long)
	if q := ask.asks[2]; q.Summary != "To: a@x.com\n"+strings.Repeat("é", 150)+"..." || q.Call.Text != strings.Repeat("é", 300) {
		t.Fatalf("long text: summary %q", q.Summary)
	}
	// A call for one item of a list names the item.
	if _, err := ops.Call(ctx, connectors.CallOpts{Connection: "gmail-work", Operation: "search", RunID: "run_1", Agent: true, Item: "Acme"}); err == nil {
		t.Fatal("a call for an item needs no approval")
	}
	if q := ask.asks[3]; q.Title != "Search mail from Gmail for Acme?" {
		t.Fatalf("title = %q", q.Title)
	}
}

func TestOperations(t *testing.T) {
	ctx := context.Background()
	_, _, svc := openStack(t)
	bin := filepath.Join(t.TempDir(), "fakeop")
	script := "#!/bin/sh\ncase \"$1\" in\n" +
		"csv) printf 'region,total\\nnorth,3\\n' ;;\n" +
		"json) printf '{\"n\":\"%s\",\"token\":\"%s\"}' \"$2\" \"$TOKEN\" ;;\n" +
		"fail) echo boom >&2; exit 3 ;;\n" +
		"esac\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil { //nolint:gosec // test program
		t.Fatal(err)
	}
	str := &manifest.InputSchema{Type: "object", Properties: map[string]manifest.InputField{"n": {Type: "string"}}, Required: []string{"n"}}
	e := inline("warehouse", func(m *manifest.Manifest) {
		m.Actions = &manifest.Actions{Operations: []manifest.Operation{
			{Name: "rows", Label: "Rows", ReadOnly: true, Default: manifest.OpOn, Command: []string{bin, "csv"}, Output: manifest.OutputCSV},
			{Name: "echo", Label: "Echo", ReadOnly: true, Default: manifest.OpOn, Command: []string{bin, "json", "{input.n}"},
				Output: manifest.OutputJSON, Input: str, Env: map[string]string{"TOKEN": "tok"}},
			{Name: "fail", Label: "Fail", ReadOnly: true, Default: manifest.OpOn, Command: []string{bin, "fail"}},
			{Name: "send", Label: "Send", Default: manifest.OpAsk, Command: []string{bin, "json", "x"}, Output: manifest.OutputJSON},
		}}
	})
	if _, err := svc.Create(ctx, e); err != nil {
		t.Fatal(err)
	}
	g, err := svc.GrantActions(ctx, "", "warehouse")
	if err != nil || g == nil || !g.ReadOnly || g.MCP != nil || g.Env != nil || g.BinDir != "" {
		t.Fatalf("grant: %+v %v", g, err)
	}
	if !strings.Contains(g.Hint, "started this run") || !strings.Contains(g.Hint, "- rows: Rows") || strings.Contains(g.Hint, "send") {
		t.Fatalf("grant hint = %q", g.Hint)
	}
	w := inline("writer", func(m *manifest.Manifest) {
		m.Actions = &manifest.Actions{Operations: []manifest.Operation{{Name: "send", Label: "Send", Command: []string{bin, "json", "x"}}}}
	})
	if _, err := svc.Create(ctx, w); err != nil {
		t.Fatal(err)
	}
	if g, err := svc.GrantActions(ctx, "", "writer"); err != nil || g != nil {
		t.Fatalf("no read-only operation: %+v %v", g, err)
	}
	ask := &fakeAsker{approved: map[string]bool{}}
	ops := connectors.NewOperations(svc, fakeKit{"run_in": {Connectors: []string{"warehouse"}}, "run_ev": {Trigger: "warehouse"}}, ask, nil, nil)
	call := func(c connectors.CallOpts) (connectors.CallResult, error) {
		c.Connection = "warehouse"
		return ops.Call(ctx, c)
	}

	res, err := call(connectors.CallOpts{Operation: "rows"})
	if err != nil || res.Rows == nil || len(res.Rows.Columns) != 2 || len(res.Rows.Values) != 1 || res.Rows.Values[0][0] != "north" {
		t.Fatalf("csv: %+v %v", res, err)
	}
	res, err = call(connectors.CallOpts{Operation: "echo", Input: map[string]any{"n": "7"}})
	if err != nil || string(res.Output) != `{"n":"7","token":"tok"}` {
		t.Fatalf("json: %s %v", res.Output, err)
	}
	var in *manifest.InputError
	if _, err = call(connectors.CallOpts{Operation: "echo"}); !errors.As(err, &in) {
		t.Fatalf("missing input: %v", err)
	}
	var ce *connectors.CallError
	if _, err = call(connectors.CallOpts{Operation: "fail"}); !errors.As(err, &ce) || ce.ExitCode != 3 || ce.Stderr != "boom" {
		t.Fatalf("fail: %v", err)
	}
	if _, err = call(connectors.CallOpts{Operation: "nope"}); !errors.Is(err, connectors.ErrNoOperation) {
		t.Fatalf("unknown: %v", err)
	}
	if _, err = call(connectors.CallOpts{Operation: "send", RequireReadOnly: true}); !errors.Is(err, connectors.ErrNotReadOnly) {
		t.Fatalf("read-only: %v", err)
	}

	// The kit of the run limits the connections.
	var nk *connectors.NotKitError
	if _, err = call(connectors.CallOpts{Operation: "rows", RunID: "run_other"}); !errors.Is(err, connectors.ErrConnectorNotKit) ||
		!errors.As(err, &nk) || nk.Slug != "warehouse" || nk.Title != "warehouse" || nk.ID == "" {
		t.Fatalf("kit: %v", err)
	}

	// The trigger connection of an event run reads only.
	if _, err = call(connectors.CallOpts{Operation: "rows", RunID: "run_ev"}); err != nil {
		t.Fatalf("grant read: %v", err)
	}
	var ge *connectors.GrantError
	_, err = call(connectors.CallOpts{Operation: "send", RunID: "run_ev", Agent: true})
	if !errors.As(err, &ge) || !errors.Is(err, connectors.ErrConnectorNotKit) {
		t.Fatalf("grant write: %v", err)
	}
	if want := `warehouse started this run, so the run can only read it. "Send" changes it. To allow changes, add warehouse to the connectors of the job or agent.`; err.Error() != want {
		t.Fatalf("grant text = %q", err.Error())
	}

	// State ask: a person passes, an assistant waits, a run opens a request until it is approved.
	if _, err = call(connectors.CallOpts{Operation: "send"}); err != nil {
		t.Fatalf("person: %v", err)
	}
	var ae *connectors.ApprovalError
	if _, err = call(connectors.CallOpts{Operation: "send", Agent: true}); !errors.As(err, &ae) || ae.RequestID != "" {
		t.Fatalf("assistant: %v", err)
	}
	if _, err = call(connectors.CallOpts{Operation: "send", RunID: "run_in", Agent: true}); !errors.As(err, &ae) || ae.RequestID != "req_1" || len(ask.asked) != 1 {
		t.Fatalf("run ask: %v", err)
	}
	ask.approved[ask.asked[0]] = true
	if _, err = call(connectors.CallOpts{Operation: "send", RunID: "run_in", Agent: true}); err != nil {
		t.Fatalf("approved: %v", err)
	}

	// SetState writes an override; the default clears it.
	if err := ops.SetState(ctx, "warehouse", "send", manifest.OpOff); err != nil {
		t.Fatal(err)
	}
	if _, err = call(connectors.CallOpts{Operation: "send"}); !errors.Is(err, connectors.ErrOperationOff) {
		t.Fatalf("off: %v", err)
	}
	if err := ops.SetState(ctx, "warehouse", "rows", manifest.OpOff); err != nil {
		t.Fatal(err)
	}
	if _, err = call(connectors.CallOpts{Operation: "rows", RunID: "run_ev"}); !errors.Is(err, connectors.ErrOperationOff) {
		t.Fatalf("grant off: %v", err)
	}
	if err := ops.SetState(ctx, "warehouse", "rows", manifest.OpOn); err != nil {
		t.Fatal(err)
	}
	list, err := ops.List(ctx, "", "warehouse", false)
	if err != nil || len(list) != 4 || list[3].State != manifest.OpOff || list[3].Default != manifest.OpAsk {
		t.Fatalf("list: %+v %v", list, err)
	}
	if err := ops.SetState(ctx, "warehouse", "send", manifest.OpAsk); err != nil {
		t.Fatal(err)
	}
	if c, err := svc.Lookup("warehouse"); err != nil || c.Operations != nil {
		t.Fatalf("override kept: %+v %v", c.Operations, err)
	}
	if err := ops.SetState(ctx, "warehouse", "send", "maybe"); err == nil {
		t.Fatal("a bad state must fail")
	}
	if err := ops.SetState(ctx, "warehouse", "nope", manifest.OpOn); !errors.Is(err, connectors.ErrNoOperation) {
		t.Fatalf("unknown op: %v", err)
	}
}

const mcpToken = "token-of-the-warehouse"

func TestOperationsCallTool(t *testing.T) {
	ctx := context.Background()
	srv, _, ops, ask := mcpStack(t)
	callErr := func(code int, timedOut bool, text string) func(error) bool {
		return func(err error) bool {
			var ce *connectors.CallError
			return errors.As(err, &ce) && ce.ExitCode == code && ce.TimedOut == timedOut && strings.Contains(ce.Stderr, text)
		}
	}
	is := func(want error) func(error) bool { return func(err error) bool { return errors.Is(err, want) } }
	input := func(want string) func(error) bool {
		return func(err error) bool {
			var ie *manifest.InputError
			return errors.As(err, &ie) && strings.Contains(err.Error(), want)
		}
	}
	const hidden = "‹secret:WAREHOUSE_TOKEN›"
	for _, tc := range []struct {
		name, tool, run string
		in              map[string]any
		state           manifest.OpState
		max             int
		json, text      string
		err             func(error) bool
		calls           int64
	}{
		{name: "structure", tool: "database", in: map[string]any{"action": "query", "limit": "5", "tags": "a", "input": map[string]any{"query": "select 1"}}, calls: 1,
			json: `{"got":{"action":"query","input":{"query":"select 1"},"limit":5,"tags":["a"]},"rows":[1,2]}`},
		{name: "texts", tool: "text", text: "one\ntwo", calls: 1},
		{name: "a text with a list", tool: "list", json: "[1, 2, 3]", calls: 1},
		{name: "a secret in the result", tool: "whoami", text: "I am Bearer " + hidden, calls: 1},
		{name: "an error of the tool", tool: "fail", err: callErr(1, false, "no such org for Bearer "+hidden), calls: 1},
		{name: "an error of the server", tool: "refuse", err: callErr(1, false, "not today"), calls: 1},
		{name: "a server that stops in the middle", tool: "drop", err: callErr(-1, true, ""), calls: 1},
		{name: "too long", tool: "database", in: map[string]any{"action": "query"}, max: 5, err: is(connectors.ErrOperationTooLong), calls: 1},
		{name: "off", tool: "text", state: manifest.OpOff, err: is(connectors.ErrOperationOff)},
		{name: "no access", tool: "text", run: "run_ev", err: is(connectors.ErrConnectorNotKit)},
		{name: "only checked messages", tool: "text", run: "run_send", err: func(err error) bool {
			var ce *connectors.CheckedError
			return errors.As(err, &ce)
		}},
		{name: "an unknown tool", tool: "fly", err: is(connectors.ErrNoOperation)},
		{name: "a missing field", tool: "database", err: input("input.action: required")},
		{name: "an unknown field", tool: "database", in: map[string]any{"action": "query", "size": 1}, err: input("input.size: unknown field")},
		{name: "a wrong number", tool: "database", in: map[string]any{"action": "query", "limit": 900}, err: input("input.limit: maximum")},
		{name: "a wrong nested value", tool: "database", in: map[string]any{"action": "query", "input": map[string]any{"query": 1}}, err: input("input.input: type")},
		{name: "a wrong value of a shared type", tool: "database", in: map[string]any{"action": "query", "mode": "slow"}, err: input("input.mode: enum")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.state != "" {
				if err := ops.SetState(ctx, "warehouse", tc.tool, tc.state); err != nil {
					t.Fatal(err)
				}
				defer ops.SetState(ctx, "warehouse", tc.tool, manifest.OpOn) //nolint:errcheck // the next row fails
			}
			srv.Calls.Store(0)
			res, err := ops.CallTool(ctx, connectors.CallOpts{Connection: "warehouse", Operation: tc.tool, Input: tc.in, RunID: cmp.Or(tc.run, "run_in"), Agent: true, MaxOutput: tc.max})
			if tc.err == nil && err != nil || tc.err != nil && !tc.err(err) {
				t.Fatalf("error = %v", err)
			}
			if string(res.Output) != tc.json || res.Text != tc.text || srv.Calls.Load() != tc.calls {
				t.Fatalf("result = %s %q, %d calls", res.Output, res.Text, srv.Calls.Load())
			}
		})
	}

	if err := ops.SetState(ctx, "warehouse", "echo", manifest.OpAsk); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("x", 1000)
	call := connectors.CallOpts{Connection: "warehouse", Operation: "echo", RunID: "run_in", Agent: true, Input: map[string]any{"text": long, "auth": mcpToken, "n": map[string]any{"sql": "a > 1"}}}
	srv.Calls.Store(0)
	var ae *connectors.ApprovalError
	if _, err := ops.CallTool(ctx, call); !errors.As(err, &ae) || srv.Calls.Load() != 0 {
		t.Fatalf("ask with no approval: %v, %d calls", err, srv.Calls.Load())
	}
	want := "auth: " + hidden + "\nn: {\"sql\":\"a > 1\"}\ntext: " + long
	if q := ask.asks[0]; q.Summary != want || q.Call.Text != want || q.Call.Input["auth"] != hidden || q.Title != "echo from Warehouse?" {
		t.Fatalf("ask = %+v", q)
	}
	ask.approved[ask.asked[0]] = true
	if res, err := ops.CallTool(ctx, call); err != nil || srv.Calls.Load() != 1 || !strings.Contains(string(res.Output), hidden) {
		t.Fatalf("ask with an approval: %s %v, %d calls", res.Output, err, srv.Calls.Load())
	}
	call.Input = map[string]any{"text": strings.Repeat("x", 300<<10)}
	if _, err := ops.CallTool(ctx, call); !errors.Is(err, connectors.ErrApprovalTooLong) || len(ask.asks) != 1 {
		t.Fatalf("long inputs: %v", err)
	}

	srv.Close()
	if _, err := ops.CallTool(ctx, connectors.CallOpts{Connection: "warehouse", Operation: "text", RunID: "run_in"}); !errors.Is(err, connectors.ErrNotSent) {
		t.Fatalf("a server that is off: %v", err)
	}
}

// mcpProgram is an MCP server that is a program. The tool stop ends it.
const mcpProgram = `#!/bin/sh
while read -r line; do
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  answer() { printf '{"jsonrpc":"2.0","id":%s,%s}\n' "$id" "$1"; }
  case "$line" in
  *'"method":"initialize"'*) answer '"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"p","version":"1"}}' ;;
  *'"method":"tools/list"'*) answer '"result":{"tools":[{"name":"hello","inputSchema":{"type":"object"}},{"name":"stop","inputSchema":{"type":"object"}}]}' ;;
  *'"name":"hello"'*) sleep 0.2; answer '"result":{"content":[{"type":"text","text":"hi"}]}' ;;
  *'"name":"stop"'*) exit 0 ;;
  *) [ -z "$id" ] || answer '"error":{"code":-32601,"message":"no such method"}' ;;
  esac
done
`

func TestOperationsCallToolProgram(t *testing.T) {
	ctx := context.Background()
	_, _, svc := openStack(t)
	bin := filepath.Join(t.TempDir(), "server")
	if err := os.WriteFile(bin, []byte(mcpProgram), 0o755); err != nil { //nolint:gosec // test program
		t.Fatal(err)
	}
	if _, err := svc.Create(ctx, inline("local", func(m *manifest.Manifest) {
		m.Actions = &manifest.Actions{MCP: &manifest.MCPAction{Command: bin}}
	})); err != nil {
		t.Fatal(err)
	}
	ops := connectors.NewOperations(svc, nil, nil, nil, nil)
	if res, err := ops.CallTool(ctx, connectors.CallOpts{Connection: "local", Operation: "hello"}); err != nil || res.Text != "hi" {
		t.Fatalf("result = %+v %v", res, err)
	}
	var ce *connectors.CallError
	if _, err := ops.CallTool(ctx, connectors.CallOpts{Connection: "local", Operation: "stop"}); !errors.As(err, &ce) || !ce.TimedOut {
		t.Fatalf("a program that stops in the middle: %v", err)
	}
}

func TestGateArtifactCaller(t *testing.T) {
	ctx := context.Background()
	_, _, svc := openStack(t)
	bin := filepath.Join(t.TempDir(), "fakeop")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf '{\"ok\":\"1\"}'\n"), 0o755); err != nil { //nolint:gosec // test program
		t.Fatal(err)
	}
	op := func(name string, ro bool, st manifest.OpState) manifest.Operation {
		return manifest.Operation{Name: name, Label: strings.ToUpper(name), ReadOnly: ro, Default: st, Command: []string{bin, "x"}, Output: manifest.OutputJSON}
	}
	e := inline("crm", func(m *manifest.Manifest) {
		m.Actions = &manifest.Actions{Operations: []manifest.Operation{
			op("get", true, manifest.OpOn), op("update", false, manifest.OpOn),
			op("wipe", false, manifest.OpOff), op("send", false, manifest.OpAsk),
		}}
	})
	if _, err := svc.Create(ctx, e); err != nil {
		t.Fatal(err)
	}
	ops := connectors.NewOperations(svc, nil, nil, nil, nil)
	page := func(confirmed bool) *connectors.ArtifactCaller {
		return &connectors.ArtifactCaller{ID: "art_1", Version: 2, Viewer: "owner", Confirmed: confirmed}
	}
	target := "operation:" + svc.IDOf("crm") + "/send/"
	cases := []struct {
		name string
		opts connectors.CallOpts
		want func(error) bool
	}{
		{"on runs", connectors.CallOpts{Operation: "update", Artifact: page(false)}, func(err error) bool { return err == nil }},
		{"off refuses", connectors.CallOpts{Operation: "wipe", Artifact: page(true)}, func(err error) bool { return errors.Is(err, connectors.ErrOperationOff) }},
		{"ask without confirm", connectors.CallOpts{Operation: "send", Artifact: page(false)}, func(err error) bool {
			var ce *connectors.ConfirmError
			return errors.As(err, &ce) && ce.Operation == "send" && ce.Title == "SEND from crm?" && ce.Summary == "" &&
				len(ce.Target) == len(target)+32 && ce.Target[:len(target)] == target
		}},
		{"ask with confirm runs", connectors.CallOpts{Operation: "send", Artifact: page(true)}, func(err error) bool { return err == nil }},
		{"read list on a write", connectors.CallOpts{Operation: "update", RequireReadOnly: true, Artifact: page(true)}, func(err error) bool { return errors.Is(err, connectors.ErrNotReadOnly) }},
		{"person passes ask", connectors.CallOpts{Operation: "send"}, func(err error) bool { return err == nil }},
	}
	for _, c := range cases {
		c.opts.Connection = "crm"
		if _, err := ops.Call(ctx, c.opts); !c.want(err) {
			t.Errorf("%s: got %v", c.name, err)
		}
	}
}

func TestHeldOperationJournal(t *testing.T) {
	ctx := context.Background()
	st, _, svc := openStack(t)
	bin := filepath.Join(t.TempDir(), "fakeop")
	script := "#!/bin/sh\ncase \"$1\" in\nok) printf '{}' ;;\nfail) exit 3 ;;\nesac\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil { //nolint:gosec // test program
		t.Fatal(err)
	}
	in := &manifest.InputSchema{Type: "object", Properties: map[string]manifest.InputField{"text": {Type: "string"}}}
	e := inline("mailer", func(m *manifest.Manifest) {
		m.Actions = &manifest.Actions{Operations: []manifest.Operation{
			{Name: "send", Label: "Send", Default: manifest.OpAsk, Command: []string{bin, "ok"}, Output: manifest.OutputJSON, Input: in},
			{Name: "broken", Label: "Broken", Default: manifest.OpAsk, Command: []string{bin, "fail"}, Input: in},
		}}
	})
	if _, err := svc.Create(ctx, e); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO job_index (id, workspace_id, name, path, kind, updated_at) VALUES ('agt_ellis', 'ws1', 'ellis', 'p', 'agent', 't')`,
		`INSERT INTO job_index (id, workspace_id, name, path, owner_id, updated_at) VALUES ('jb_a', 'ws1', 'ellis/a', 'p', 'agt_ellis', 't')`,
		`INSERT INTO runs (id, workspace_id, job_id, status, trace_id, started_at, updated_at) VALUES ('run_1', 'ws1', 'jb_a', 'running', 't', 't', 't')`,
	} {
		if _, err := st.DB().Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	ops := connectors.NewOperations(svc, nil, nil, nil, nil).WithJournal(journal.New(st))
	held := func(id, op string) outbox.Row {
		return outbox.Row{ID: id, Kind: outbox.KindOperation, Purpose: outbox.PurposeSend, WorkspaceID: "ws1", RunID: "run_1",
			Instance: "mailer", Recipients: "ana@example.com", Subject: op,
			Parts: []byte(`{"connection":"mailer","operation":"` + op + `","input":{"text":"See you at 9."}}`)}
	}
	if err := ops.Sender().Deliver(ctx, held("ob_1", "send")); err != nil {
		t.Fatal(err)
	}
	if err := ops.Sender().Deliver(ctx, held("ob_2", "broken")); err == nil {
		t.Fatal("a failed call must fail")
	}
	var n int
	var dir, run, family, ref, text string
	if err := st.DB().QueryRow(`SELECT count(*), max(dir), max(run_id), max(family_id), max(ref), max(text) FROM journal`).Scan(&n, &dir, &run, &family, &ref, &text); err != nil {
		t.Fatal(err)
	}
	if n != 1 || dir != "out" || run != "run_1" || family != "agt_ellis" || ref != "ob_1" || text != "send to ana@example.com: See you at 9." {
		t.Fatalf("rows = %d %s %s %s %s %q", n, dir, run, family, ref, text)
	}
}

// personGate is a contact gate that gives one verdict to each send, and
// refuses each send to the address refuse.
type personGate struct {
	decision contacts.Decision
	refuse   string
	senders  []workspaces.Sender
}

func (g *personGate) CheckSend(_ context.Context, _ string, who workspaces.Sender, targets []contacts.Target) (contacts.Policy, contacts.Verdict, error) {
	g.senders = append(g.senders, who)
	decision := g.decision
	for _, tg := range targets {
		if tg.To == g.refuse {
			decision = contacts.DecisionRefuse
		}
	}
	return contacts.Policy{Agent: "scout"}, contacts.Verdict{Decision: decision, Outside: targets}, nil
}

func (*personGate) RaiseHeld(context.Context, connectors.HeldSend) (string, error) {
	return "in_1", nil
}

// settler keeps each person call that the operations settle.
type settler struct{ calls []connectors.SettledCall }

func (s *settler) CallSettled(_ context.Context, c connectors.SettledCall) {
	s.calls = append(s.calls, c)
}

// TestCheckPerson proves what a person call checks: the operation, the
// state, the access of the run, the input, and the contacts of the sender.
// The ask state passes, and a recipient outside the contacts is only shown.
func TestCheckPerson(t *testing.T) {
	ctx := context.Background()
	_, _, svc := openStack(t)
	bin := filepath.Join(t.TempDir(), "fakeop")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf '{}'\n"), 0o755); err != nil { //nolint:gosec // test program
		t.Fatal(err)
	}
	in := &manifest.InputSchema{Type: "object", Properties: map[string]manifest.InputField{
		"to": {Type: "array", Items: &manifest.InputField{Type: "string"}}, "text": {Type: "string"},
	}, Required: []string{"to"}}
	e := inline("mailer", func(m *manifest.Manifest) {
		m.Title = "Mail"
		m.Actions = &manifest.Actions{Operations: []manifest.Operation{
			{Name: "send", Label: "Send", Default: manifest.OpAsk, Command: []string{bin, "send"}, Output: manifest.OutputJSON, Input: in,
				Recipient: &manifest.Recipient{Fields: []string{"to"}, Kind: manifest.RecipientAddress}},
			{Name: "search", Label: "Search", ReadOnly: true, Default: manifest.OpOn, Command: []string{bin, "search"}, Output: manifest.OutputJSON},
		}}
	})
	if _, err := svc.Create(ctx, e); err != nil {
		t.Fatal(err)
	}
	kit := fakeKit{"run_in": {Connectors: []string{"mailer"}}, "run_grant": {Trigger: "mailer"}}
	mail := map[string]any{"to": []any{"ana@example.com"}, "text": "See you at 9."}
	call := func(run string) connectors.PersonCall {
		return connectors.PersonCall{Workspace: "w", RunID: run, Sender: workspaces.Sender{Kind: workspaces.SenderJob, Agent: "scout", Job: "scout/out"},
			Connection: "mailer", Operation: "send", Input: mail, Key: "k1", Ref: json.RawMessage(`{"request":"r1"}`)}
	}
	for _, c := range []struct {
		name    string
		verdict contacts.Decision
		change  func(*connectors.PersonCall)
		check   func(*testing.T, connectors.PersonCheck, error)
	}{
		{"unknown op", contacts.DecisionSend, func(c *connectors.PersonCall) { c.Operation = "nope" },
			func(t *testing.T, _ connectors.PersonCheck, err error) {
				if !errors.Is(err, connectors.ErrNoOperation) {
					t.Fatalf("err %v", err)
				}
			}},
		{"state off", contacts.DecisionSend, func(c *connectors.PersonCall) { c.Operation = "search" },
			func(t *testing.T, _ connectors.PersonCheck, err error) {
				if !errors.Is(err, connectors.ErrOperationOff) || !strings.Contains(err.Error(), "the user can turn it on") {
					t.Fatalf("err %v", err)
				}
			}},
		{"state ask passes", contacts.DecisionSend, func(c *connectors.PersonCall) { c.RunID = "run_in" },
			func(t *testing.T, got connectors.PersonCheck, err error) {
				if err != nil {
					t.Fatal(err)
				}
				if got.ConnectionID != svc.IDOf("mailer") || got.ConnectionTitle != "Mail" || got.OperationLabel != "Send" ||
					!reflect.DeepEqual(got.Recipients, []string{"ana@example.com"}) || !got.Sends || got.RecipientKind != manifest.RecipientAddress ||
					got.Outside != nil || got.Subject != "" {
					t.Fatalf("check %+v", got)
				}
			}},
		{"a read grant on a write", contacts.DecisionSend, func(c *connectors.PersonCall) { c.RunID = "run_grant" },
			func(t *testing.T, _ connectors.PersonCheck, err error) {
				var ge *connectors.GrantError
				if !errors.As(err, &ge) || !errors.Is(err, connectors.ErrConnectorNotKit) || ge.Operation != "Send" {
					t.Fatalf("err %v", err)
				}
			}},
		{"the kit of the run", contacts.DecisionSend, func(c *connectors.PersonCall) { c.RunID = "run_in" },
			func(t *testing.T, _ connectors.PersonCheck, err error) {
				if err != nil {
					t.Fatal(err)
				}
			}},
		{"a run out of the kit", contacts.DecisionSend, func(c *connectors.PersonCall) { c.RunID = "run_other" },
			func(t *testing.T, _ connectors.PersonCheck, err error) {
				if !errors.Is(err, connectors.ErrConnectorNotKit) {
					t.Fatalf("err %v", err)
				}
			}},
		{"a bad input", contacts.DecisionSend, func(c *connectors.PersonCall) { c.Input = map[string]any{"text": "Hi"} },
			func(t *testing.T, _ connectors.PersonCheck, err error) {
				var ie *manifest.InputError
				if !errors.As(err, &ie) {
					t.Fatalf("err %v", err)
				}
			}},
		{"a contacts refuse", contacts.DecisionRefuse, func(*connectors.PersonCall) {},
			func(t *testing.T, _ connectors.PersonCheck, err error) {
				var re *connectors.RecipientError
				if !errors.As(err, &re) || re.WorkspaceID != "w" || re.Caller.RunID != "" {
					t.Fatalf("err %v", err)
				}
			}},
		{"a contacts hold", contacts.DecisionHold, func(*connectors.PersonCall) {},
			func(t *testing.T, got connectors.PersonCheck, err error) {
				if err != nil || !reflect.DeepEqual(got.Outside, []string{"ana@example.com"}) || !got.Sends {
					t.Fatalf("check %+v err %v", got, err)
				}
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			gate := &personGate{decision: c.verdict}
			ops := connectors.NewOperations(svc, kit, nil, gate, nil)
			if c.name == "state off" {
				if err := ops.SetState(ctx, "mailer", "search", manifest.OpOff); err != nil {
					t.Fatal(err)
				}
			}
			pc := call("")
			c.change(&pc)
			got, err := ops.CheckPerson(ctx, pc)
			c.check(t, got, err)
			// The gate checks the contacts of the sender of the call.
			if gate.senders != nil && (len(gate.senders) != 1 || gate.senders[0] != pc.Sender) {
				t.Errorf("the gate got the senders %+v, want %+v", gate.senders, pc.Sender)
			}
		})
	}
}

// TestQueuePersonRunsOnce proves that a person call is one outbox row that
// the worker runs once with no approval: the settler gets the output, the
// journal of the run records the call, and a repeat key gives the same row.
func TestQueuePersonRunsOnce(t *testing.T) {
	ctx := context.Background()
	ops, ob, st, ask, runsFile := personStack(t, "")
	sep := &settler{}
	ops.WithJournal(journal.New(st)).WithSettler(sep)
	call := personNote("k1")
	row, err := ops.QueuePerson(ctx, call)
	if err != nil {
		t.Fatal(err)
	}
	if row.Kind != outbox.KindOperation || row.Purpose != outbox.PurposeSend || row.Status != outbox.StatusPending ||
		row.HoldReason != "" || row.MaxAttempts != 1 || row.DedupeKey != "k1" || !strings.HasPrefix(row.Instance, "con_") ||
		row.Subject != "note" || row.RunID != "run_1" || row.WorkspaceID != "ws1" {
		t.Fatalf("row %+v", row)
	}
	again, err := ops.QueuePerson(ctx, call)
	if err != nil || again.ID != row.ID {
		t.Fatalf("a repeat key gave %+v, %v; want row %s", again, err, row.ID)
	}
	if n := busTopics(t, st, "outbox.queued"); n != 1 {
		t.Fatalf("queued frames = %d, want 1", n)
	}
	for _, at := range []time.Time{t0, t0.Add(time.Minute)} {
		if err := ob.SendDue(ctx, at); err != nil {
			t.Fatal(err)
		}
	}
	if got := getOutbox(t, ob, row.ID); got.Status != outbox.StatusSent || got.Attempts != 1 {
		t.Fatalf("row %+v", got)
	}
	if runs := countLines(t, runsFile); runs != 1 {
		t.Fatalf("the program ran %d times, want 1", runs)
	}
	// The ask state needed no approval: the run of the row is the person.
	if len(ask.asks) != 0 {
		t.Fatalf("the row asked for an approval: %v", ask.asks)
	}
	if len(sep.calls) != 1 {
		t.Fatalf("the settler got %+v", sep.calls)
	}
	if s := sep.calls[0]; s.OutboxID != row.ID || string(s.Ref) != `{"request":"req_1","form":0,"action":"send"}` ||
		string(s.Output) != `{"text":"See you at 9."}` || s.Failure != "" || s.Canceled {
		t.Fatalf("settled %+v", s)
	}
	var dir, run, ref, text string
	if err := st.DB().QueryRow(`SELECT max(dir), max(run_id), max(ref), max(text) FROM journal`).
		Scan(&dir, &run, &ref, &text); err != nil {
		t.Fatal(err)
	}
	if dir != "out" || run != "run_1" || ref != row.ID || text != "note: See you at 9." {
		t.Fatalf("journal %s %s %s %q", dir, run, ref, text)
	}
}

// TestQueuePersonFailureSettles proves that a person call whose program
// fails ends its row as failed and gives the settler the error.
func TestQueuePersonFailureSettles(t *testing.T) {
	ctx := context.Background()
	ops, ob, _, _, _ := personStack(t, "echo boom >&2; exit 1")
	sep := &settler{}
	ops.WithSettler(sep)
	row, err := ops.QueuePerson(ctx, personNote("k1"))
	if err != nil {
		t.Fatal(err)
	}
	if err := ob.SendDue(ctx, t0); err != nil {
		t.Fatal(err)
	}
	if got := getOutbox(t, ob, row.ID); got.Status != outbox.StatusFailed || got.Attempts != 1 {
		t.Fatalf("row %+v", got)
	}
	if len(sep.calls) != 1 {
		t.Fatalf("the settler got %+v", sep.calls)
	}
	if s := sep.calls[0]; s.OutboxID != row.ID || s.Output != nil || s.Canceled || !strings.Contains(s.Failure, "exit 1") || !strings.Contains(s.Failure, "boom") {
		t.Fatalf("settled %+v", s)
	}
}

// TestQueuePersonCancelSettles proves that a person who cancels the row of
// a person call settles it as canceled.
func TestQueuePersonCancelSettles(t *testing.T) {
	ctx := context.Background()
	ops, ob, _, _, _ := personStack(t, "")
	sep := &settler{}
	ops.WithSettler(sep)
	row, err := ops.QueuePerson(ctx, personNote("k1"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ob.Cancel(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	if len(sep.calls) != 1 {
		t.Fatalf("the settler got %+v", sep.calls)
	}
	if s := sep.calls[0]; s.OutboxID != row.ID || !s.Canceled || s.Output != nil || s.Failure != "" || len(s.Ref) == 0 {
		t.Fatalf("settled %+v", s)
	}
	// A send after the cancel is a new outcome of the same call.
	if _, err := ob.Retry(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	if err := ob.SendDue(ctx, t0); err != nil {
		t.Fatal(err)
	}
	if len(sep.calls) != 2 || sep.calls[1].Canceled || string(sep.calls[1].Output) != `{"text":"See you at 9."}` {
		t.Fatalf("after the retry the settler got %+v", sep.calls)
	}
}

// TestQueuePersonBatch proves that the person calls that pass the checks go
// into one outbox batch, in the order of the calls, and that a call the
// contacts policy refuses has its error and no row. When no call passes,
// there is no batch. A store error is the error of each call that passed.
func TestQueuePersonBatch(t *testing.T) {
	ctx := context.Background()
	st, _, svc := openStack(t)
	bin := filepath.Join(t.TempDir(), "fakeop")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf '{}'\n"), 0o755); err != nil { //nolint:gosec // test program
		t.Fatal(err)
	}
	in := &manifest.InputSchema{Type: "object", Properties: map[string]manifest.InputField{
		"to": {Type: "array", Items: &manifest.InputField{Type: "string"}}, "text": {Type: "string"},
	}, Required: []string{"to"}}
	e := inline("mailer", func(m *manifest.Manifest) {
		m.Actions = &manifest.Actions{Operations: []manifest.Operation{
			{Name: "send", Label: "Send", Default: manifest.OpAsk, Command: []string{bin, "send"}, Output: manifest.OutputJSON, Input: in,
				Recipient: &manifest.Recipient{Fields: []string{"to"}, Kind: manifest.RecipientAddress}},
		}}
	})
	if _, err := svc.Create(ctx, e); err != nil {
		t.Fatal(err)
	}
	gate := &personGate{decision: contacts.DecisionSend, refuse: "bruno@example.com"}
	// The random source gives the middle of the gap: 60 s for 30 s to 90 s.
	ob := outbox.New(st).WithClock(func() time.Time { return t0 }).WithRand(func(n int64) int64 { return n / 2 })
	ops := connectors.NewOperations(svc, nil, nil, gate, ob)
	pace, err := (outbox.PaceSpec{GapMin: "30s", GapMax: "90s"}).Parse("")
	if err != nil {
		t.Fatal(err)
	}
	call := func(key, to string) connectors.PersonCall {
		return connectors.PersonCall{Workspace: "ws1", RunID: "run_1", Sender: workspaces.Sender{Kind: workspaces.SenderPerson},
			Connection: "mailer", Operation: "send", Input: map[string]any{"to": []any{to}, "text": "See you at 9."}, Key: key,
			Ref: json.RawMessage(`{"request":"r1","option":"` + to + `"}`)}
	}
	ana, bruno, carla := call("k1", "ana@example.com"), call("k2", "bruno@example.com"), call("k3", "carla@example.com")

	batch, rows, errs := ops.QueuePersonBatch(ctx, pace, []connectors.PersonCall{ana, bruno, carla})
	if batch == "" || len(rows) != 2 {
		t.Fatalf("batch %q and %d rows; want one batch with 2 rows", batch, len(rows))
	}
	var re *connectors.RecipientError
	if errs[0] != nil || !errors.As(errs[1], &re) || errs[2] != nil {
		t.Fatalf("errors %v; want only the call to bruno refused by the contacts policy", errs)
	}
	for i, want := range []struct{ to, key string }{{"ana@example.com", "k1"}, {"carla@example.com", "k3"}} {
		if r := rows[i]; r.BatchID != batch || r.Recipients != want.to || r.DedupeKey != want.key || r.Subject != "send" ||
			r.Status != outbox.StatusPending || r.MaxAttempts != 1 || r.HoldReason != "" ||
			!strings.Contains(string(r.Parts), `"option":"`+want.to+`"`) {
			t.Fatalf("row %d = %+v, want the call to %s in batch %s", i, r, want.to, batch)
		}
	}
	if rows[0].GapMS != 0 || rows[1].GapMS != 60_000 {
		t.Fatalf("the gaps of the rows: %d and %d ms; want 0 and the middle of 30 s to 90 s", rows[0].GapMS, rows[1].GapMS)
	}
	if busTopics(t, st, "outbox.queued") != 2 {
		t.Fatalf("the batch queued %d frames", busTopics(t, st, "outbox.queued"))
	}

	// No call passes: no batch, and each call has its own error.
	if batch, rows, errs = ops.QueuePersonBatch(ctx, pace, []connectors.PersonCall{bruno, bruno, bruno}); batch != "" || rows != nil ||
		errs[0] == nil || errs[1] == nil || errs[2] == nil {
		t.Fatalf("no call passes: batch %q rows %+v errors %v", batch, rows, errs)
	}
	if batch, rows, errs = ops.QueuePersonBatch(ctx, pace, nil); batch != "" || rows != nil || len(errs) != 0 {
		t.Fatalf("no call: batch %q rows %+v errors %v", batch, rows, errs)
	}
	var n, gapMin, gapMax int
	if err := st.DB().QueryRow(`SELECT count(*), max(gap_min_ms), max(gap_max_ms) FROM outbox_batches`).Scan(&n, &gapMin, &gapMax); err != nil ||
		n != 1 || gapMin != 30_000 || gapMax != 90_000 {
		t.Fatalf("batches in the store: %d with gaps %d to %d ms (err %v), want 1 with the pace", n, gapMin, gapMax, err)
	}

	// The store fails: each call that passed the check gets the store error, and no row is there.
	if _, err := st.DB().Exec(`DROP TABLE outbox_batches`); err != nil {
		t.Fatal(err)
	}
	if batch, rows, errs = ops.QueuePersonBatch(ctx, pace, []connectors.PersonCall{ana, bruno, carla}); batch != "" || rows != nil ||
		errs[0] == nil || !errors.As(errs[1], &re) || errs[2] == nil || !strings.Contains(errs[0].Error(), "outbox_batches") {
		t.Fatalf("a store error: batch %q rows %+v errors %v", batch, rows, errs)
	}
	// No queue at all: the calls that passed the check say so.
	noQueue := connectors.NewOperations(svc, nil, nil, gate, nil)
	if _, rows, errs = noQueue.QueuePersonBatch(ctx, pace, []connectors.PersonCall{ana, bruno}); rows != nil ||
		errs[0] == nil || !strings.Contains(errs[0].Error(), "no queue is available") || !errors.As(errs[1], &re) {
		t.Fatalf("no queue: rows %+v errors %v", rows, errs)
	}
}

// personNote is one person call of the operation note, with the key k.
func personNote(k string) connectors.PersonCall {
	return connectors.PersonCall{Workspace: "ws1", RunID: "run_1", Sender: workspaces.Sender{Kind: workspaces.SenderAgent, Agent: "ellis"},
		Connection: "noter", Operation: "note", Input: map[string]any{"text": "See you at 9."}, Key: k,
		Ref: json.RawMessage(`{"request":"req_1","form":0,"action":"send"}`)}
}

// t0 is a fixed time for the worker of the outbox.
var t0 = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC) //nolint:gochecknoglobals // test constant

// personStack is a connection with one operation note in state ask that
// takes a text on stdin, with its outbox. The program runs script, then
// prints its stdin. It adds a line to the runs file at each run.
func personStack(t *testing.T, script string) (*connectors.Operations, *outbox.Service, *store.Store, *fakeAsker, string) {
	t.Helper()
	st, _, svc := openStack(t)
	runsFile := filepath.Join(t.TempDir(), "runs")
	bin := filepath.Join(t.TempDir(), "fakeop")
	prog := "#!/bin/sh\nprintf 'x\\n' >> '" + runsFile + "'\n" + script + "\ncat\n"
	if err := os.WriteFile(bin, []byte(prog), 0o755); err != nil { //nolint:gosec // test program
		t.Fatal(err)
	}
	in := &manifest.InputSchema{Type: "object", Properties: map[string]manifest.InputField{"text": {Type: "string"}}}
	e := inline("noter", func(m *manifest.Manifest) {
		m.Actions = &manifest.Actions{Operations: []manifest.Operation{
			{Name: "note", Label: "Note", Default: manifest.OpAsk, Command: []string{bin, "note"}, Output: manifest.OutputJSON, Input: in},
		}}
	})
	if _, err := svc.Create(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO job_index (id, workspace_id, name, path, kind, updated_at) VALUES ('agt_ellis', 'ws1', 'ellis', 'p', 'agent', 't')`,
		`INSERT INTO job_index (id, workspace_id, name, path, owner_id, updated_at) VALUES ('jb_a', 'ws1', 'ellis/a', 'p', 'agt_ellis', 't')`,
		`INSERT INTO runs (id, workspace_id, job_id, status, trace_id, started_at, updated_at) VALUES ('run_1', 'ws1', 'jb_a', 'running', 't', 't', 't')`,
	} {
		if _, err := st.DB().Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	ask := &fakeAsker{approved: map[string]bool{}}
	ob := outbox.New(st).WithClock(func() time.Time { return t0 })
	ops := connectors.NewOperations(svc, fakeKit{"run_1": {Connectors: []string{"noter"}}}, ask, nil, ob)
	ops.Register(ob)
	return ops, ob, st, ask, runsFile
}

func getOutbox(t *testing.T, ob *outbox.Service, id string) outbox.Row {
	t.Helper()
	r, err := ob.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// countLines is the number of lines of a file; 0 when the file is not there.
func countLines(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), "\n")
}

// busTopics counts the frames of one topic family in the event log.
func busTopics(t *testing.T, st *store.Store, topic string) int {
	t.Helper()
	got, err := st.ListBusWith(context.Background(), store.ListBusOpts{Topics: []string{topic}, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return len(got)
}

// askStack is a connection with one operation in state ask that takes the
// text of a note on stdin.
func askStack(t *testing.T, name string) (*connectors.Service, *connectors.Operations, *fakeAsker) {
	t.Helper()
	_, _, svc := openStack(t)
	in := &manifest.InputSchema{Type: "object", Properties: map[string]manifest.InputField{"text": {Type: "string"}}}
	e := inline(name, func(m *manifest.Manifest) {
		m.Actions = &manifest.Actions{Operations: []manifest.Operation{
			{Name: "note", Label: "Note", Default: manifest.OpAsk, Command: []string{"/bin/sh", "-c", "printf '{}'"}, Input: in},
		}}
	})
	if _, err := svc.Create(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	ask := &fakeAsker{approved: map[string]bool{}}
	return svc, connectors.NewOperations(svc, fakeKit{"run_1": {Connectors: []string{name}}}, ask, nil, nil), ask
}

// needsApproval calls an operation of a run and fails unless the call asks
// for an approval.
func needsApproval(t *testing.T, ops *connectors.Operations, name, op string, input map[string]any) {
	t.Helper()
	_, err := ops.Call(context.Background(), connectors.CallOpts{
		Connection: name, Operation: op, RunID: "run_1", Agent: true, Input: input,
	})
	var ae *connectors.ApprovalError
	if !errors.As(err, &ae) || ae.RequestID != "req_1" {
		t.Fatalf("call %s: %v", op, err)
	}
}

// mcpStack is the connection warehouse with an MCP server and a secret. The run
// run_in can use it, and run_send can use it only for checked messages.
func mcpStack(t *testing.T) (*mcptest.Server, *connectors.Service, *connectors.Operations, *fakeAsker) {
	t.Helper()
	srv := mcptest.Start(t)
	_, _, svc := openStack(t)
	if err := secrets.Set("WAREHOUSE_TOKEN", mcpToken); err != nil {
		t.Fatal(err)
	}
	e := inline("warehouse", func(m *manifest.Manifest) {
		m.Title = "Warehouse"
		m.Setup = &manifest.Setup{Inputs: []manifest.Input{{Name: "TOKEN", Label: "Token", Secret: true}}}
		m.Actions = &manifest.Actions{MCP: &manifest.MCPAction{URL: srv.URL, Headers: map[string]string{"Authorization": "Bearer ${TOKEN}"}}}
		m.Events = &manifest.Events{Protocol: manifest.ProtocolConnector, Command: "chat-cli serve", Types: []manifest.EventType{{Type: manifest.EventMessage}}}
		m.Channel = &manifest.Channel{}
	})
	e.Inputs = map[string]string{"TOKEN": "secret:WAREHOUSE_TOKEN"}
	if _, err := svc.Create(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	ask := &fakeAsker{approved: map[string]bool{}}
	kit := fakeKit{"run_in": {Connectors: []string{"warehouse"}}, "run_send": {Connectors: []string{"warehouse"}, Send: map[string]job.SendMode{svc.IDOf("warehouse"): job.SendTrebi}}, "run_ev": {Trigger: "warehouse"}}
	return srv, svc, connectors.NewOperations(svc, kit, ask, nil, nil), ask
}
