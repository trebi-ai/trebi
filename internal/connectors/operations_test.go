package connectors_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/runs"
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
	if _, err = call(connectors.CallOpts{Operation: "rows", RunID: "run_other"}); !errors.Is(err, connectors.ErrConnectorNotKit) {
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
	list, err := ops.List(ctx, "", "warehouse")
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

func TestCallOptsCallerKind(t *testing.T) {
	t.Parallel()
	cases := []struct {
		opts connectors.CallOpts
		want string
	}{
		{connectors.CallOpts{Artifact: &connectors.ArtifactCaller{ID: "art_1"}, RunID: "run_1"}, "artifact"},
		{connectors.CallOpts{RunID: "run_1", Agent: true}, "run"},
		{connectors.CallOpts{Agent: true}, "agent"},
		{connectors.CallOpts{}, "person"},
	}
	for _, c := range cases {
		if got := c.opts.CallerKind(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.opts, got, c.want)
		}
	}
}

// TestOperationEnv proves the operation env sets TREBI_LOGIN_DIR only for
// an own login.
func TestOperationEnv(t *testing.T) {
	ctx := context.Background()
	_, _, svc := openStack(t)
	script := `printf '%s|%s|%s' "$TREBI_STATE_DIR" "$TREBI_CACHE_DIR" "$TREBI_LOGIN_DIR"`
	e := inline("tool", func(m *manifest.Manifest) {
		m.Actions = &manifest.Actions{Operations: []manifest.Operation{{
			Name: "env", Label: "Env", ReadOnly: true, Default: manifest.OpOn,
			Command: []string{"/bin/sh", "-c", script}, Output: manifest.OutputText,
		}}}
	})
	c, err := svc.Create(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	ops := connectors.NewOperations(svc, nil, nil, nil, nil)
	envCall := func() (string, string, string) {
		t.Helper()
		res, err := ops.Call(ctx, connectors.CallOpts{Connection: "tool", Operation: "env"})
		if err != nil {
			t.Fatal(err)
		}
		parts := strings.Split(res.Text, "|")
		if len(parts) != 3 {
			t.Fatalf("output = %q", res.Text)
		}
		return parts[0], parts[1], parts[2]
	}
	f := connectors.NewFolder(c.ID)
	state, cache, login := envCall()
	if state != f.StateDir() || cache != f.CacheDir() || login != "" {
		t.Fatalf("machine env = %q %q %q", state, cache, login)
	}
	own := connectors.LoginOwn
	if _, err := svc.Patch(ctx, "tool", connectors.ConnectionPatch{Login: &own}); err != nil {
		t.Fatal(err)
	}
	state, cache, login = envCall()
	if state != f.StateDir() || cache != f.CacheDir() || login != f.StateDir() {
		t.Fatalf("own env = %q %q %q", state, cache, login)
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
