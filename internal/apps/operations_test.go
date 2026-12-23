package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/home"
)

func TestParseAPI(t *testing.T) {
	t.Parallel()
	const good = `{"operationId":"add_x","summary":"Add","requestBody":{"content":{"application/json":{"schema":{"type":"object"}}}}}`
	many := make([]string, maxAPIOperations+1)
	for i := range many {
		many[i] = fmt.Sprintf(`"/p%d":{"get":{"operationId":"op%d","summary":"S"}}`, i, i)
	}
	for _, tc := range []struct{ name, doc, field string }{
		{"a good file", apiDoc("post", good), ""},
		{"a ref", apiDoc("post", `{"operationId":"a","summary":"S","responses":{"200":{"content":{"application/json":{"schema":{"$ref":"#/x"}}}}}}`), "api.json:/x.post.$ref"},
		{"a form body", apiDoc("post", `{"operationId":"a","summary":"S","requestBody":{"content":{"multipart/form-data":{}}}}`), "api.json:/x.post.requestBody"},
		{"a header parameter", apiDoc("get", `{"operationId":"a","summary":"S","parameters":[{"name":"h","in":"header"}]}`), "api.json:/x.get.parameters"},
		{"a bad id", apiDoc("get", `{"operationId":"Add-X","summary":"S"}`), "api.json:/x.get.operationId"},
		{"201 operations", `{"openapi":"3.1.0","paths":{` + strings.Join(many, ",") + `}}`, "api.json:paths"},
		{"257 KiB", strings.Repeat(" ", 257<<10), "api.json"},
	} {
		_, errs := ParseAPI([]byte(tc.doc))
		got := ""
		if len(errs) > 0 {
			got = errs[0].Field
		}
		if len(errs) > 1 || got != tc.field {
			t.Errorf("%s: %v, want the field %q", tc.name, errs, tc.field)
		}
	}
}

// oneApp is an appReader of one app.
type oneApp struct{ a App }

func (o oneApp) Get(context.Context, string) (App, error)              { return o.a, nil }
func (o oneApp) List(context.Context, ListOpts) ([]App, string, error) { return []App{o.a}, "", nil }

func TestOperationsList(t *testing.T) {
	m := mustManifest(t, `{"schema":"trebi-app/1","kind":"app","title":"Car","entry":"web/index.html","runtime":{"bun":{}},
		"tools":[{"name":"wipe","script":"src/cli.ts","description":"Wipe all","effect":"destructive"}],
		"records":{"visit":{"fields":{"cost":{"type":"number"}}},"car":{"fields":{"name":{"type":"text","required":true}}}}}`)
	dir := home.AppVersionDir("art_ops", 2)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	api := `{"openapi":"3.1.0","paths":{
		"/a/{id}":{"delete":{"operationId":"drop_a","summary":"Drop","parameters":[{"name":"id","in":"path","required":true,"schema":{"type":"string"}}]},
			"get":{"operationId":"read_a","summary":"Read"}},
		"/b":{"post":{"operationId":"make_b","summary":"Make"},"put":{"operationId":"peek_b","summary":"Peek","x-trebi-effect":"read"}},
		"/ws":{"get":{"operationId":"socket","summary":"Socket","x-trebi-hidden":"a WebSocket"}}}}`
	if err := os.WriteFile(filepath.Join(dir, apiFile), []byte(api), 0o600); err != nil {
		t.Fatal(err)
	}
	ops := NewOperations(oneApp{App{ArtifactID: "art_ops", InstalledVersion: 2, Manifest: m}})
	list, err := ops.List(context.Background(), "art_ops", []core.PageAction{{Name: "open_view", Title: "Open a view"}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, op := range list {
		got = append(got, op.ID+" "+op.Kind+" "+op.Effect)
	}
	var want []string
	for _, typ := range []string{"car", "visit"} {
		for _, v := range []string{"add record write", "aggregate record read", "change record write", "get record read", "list record read", "remove record destructive"} {
			want = append(want, "record."+typ+"."+v)
		}
	}
	want = append(want, "api.drop_a api destructive", "api.make_b api write", "api.peek_b api read", "api.read_a api read",
		"tool.wipe tool destructive", "page.open_view page view")
	if !slices.Equal(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
	drop, err := ops.Get(context.Background(), "art_ops", "api.drop_a")
	if err != nil || drop.Method != "DELETE" || drop.Path != "/a/{id}" || string(drop.Input) != `{"properties":{"id":{"type":"string"}},"required":["id"],"type":"object"}` {
		t.Fatalf("%+v %v", drop, err)
	}
	if _, err := ops.Get(context.Background(), "art_ops", "api.drop"); !errors.Is(err, ErrNoOperation) || !strings.Contains(err.Error(), "api.drop_a") {
		t.Fatal(err)
	}
}

func TestOperationsCallRecords(t *testing.T) {
	r := newApprovalRig(t, false, nil)
	r.withRecords(t)
	v, err := saveAs(r.appServices, "ws1", "notes", noteFiles(t, false), userOrigin)
	if err != nil {
		t.Fatal(err)
	}
	ops, ctx, person := r.apps.Operations(), context.Background(), Caller{Person: true}
	for _, c := range []struct{ op, input, want string }{
		{"record.note.add", `{"id":"n1","fields":{"text":"milk","done":true}}`, `"text":"milk"`},
		{"record.note.change", `{"id":"n1","fields":{"done":null,"text":"eggs"}}`, `"text":"eggs"`},
		{"record.note.get", `{"id":"n1"}`, `"id":"n1"`},
		{"record.note.list", `{"where":["text:eq:eggs"],"count":true,"limit":5}`, `"total":1`},
		{"record.note.aggregate", `{"measure":["count"]}`, `"groups"`},
		{"record.note.remove", `{"id":"n1"}`, `"removed":true`},
	} {
		out, err := ops.Call(ctx, v.ArtifactID, c.op, json.RawMessage(c.input), person)
		if err != nil || !strings.Contains(string(out), c.want) {
			t.Errorf("%s: %s %v, want %s", c.op, out, err, c.want)
		}
	}
	var bad *InputError
	if _, err := ops.Call(ctx, v.ArtifactID, "record.note.get", nil, person); !errors.As(err, &bad) || len(bad.Schema) == 0 {
		t.Errorf("a get with no id: %v", err)
	}
}

func TestOperationsCallAPI(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		h := r.Header
		seen = []string{r.Method + " " + r.URL.RequestURI(), string(body), h.Get("X-Forwarded-Prefix"),
			h.Get("X-Trebi-Trace"), h.Get("X-Trebi-Caller"), h.Get("X-Trebi-Viewer")}
		if strings.Contains(r.URL.Path, "refuse") {
			http.Error(w, "no", http.StatusUnprocessableEntity)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(srv.Close)
	r := newApprovalRig(t, false, nil)
	dir := home.AppVersionDir("art_api", 1)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	str := `{"type":"string"}`
	api := `{"openapi":"3.1.0","paths":{
		"/items/{id}":{"get":{"operationId":"read","summary":"Read","parameters":[{"name":"id","in":"path","required":true,"schema":` + str + `}]}},
		"/items":{"post":{"operationId":"add","summary":"Add"}},
		"/refuse":{"post":{"operationId":"refuse","summary":"Refuse"}}}}`
	if err := os.WriteFile(filepath.Join(dir, apiFile), []byte(api), 0o600); err != nil {
		t.Fatal(err)
	}
	back := &fakeBackends{addr: strings.TrimPrefix(srv.URL, "http://")}
	app := App{ArtifactID: "art_api", Name: "shop", Workspace: "ws1", InstalledVersion: 1}
	app.Manifest.Capabilities.Chat = &ChatSpec{Tools: ChatToolsRead}
	r.apps.WithPeople(viewerPeople)
	ops := &Operations{apps: oneApp{app}, svc: r.apps, back: back}
	ctx := context.Background()
	for _, c := range []struct {
		op, input string
		caller    Caller
		want      []string
	}{
		{"api.read", `{"id":"a b","tag":["x","y"]}`, Caller{Person: true, Trace: "tr_1"},
			[]string{"GET /apps/shop/items/a%20b?tag=x&tag=y", "", "/apps/shop", "tr_1", "person", "owner"}},
		{"api.add", `{"name":"milk"}`, Caller{Assistant: true, Trace: "tr_2", Viewer: "owner"},
			[]string{"POST /apps/shop/items", `{"name":"milk"}`, "/apps/shop", "tr_2", "assistant", "owner"}},
		// A chat names its viewer as the page proxy does.
		{"api.read", `{"id":"1"}`, Caller{Chat: true, Viewer: "owner", Trace: "tr_3"},
			[]string{"GET /apps/shop/items/1", "", "/apps/shop", "tr_3", "chat", "person:Ana"}},
		{"api.read", `{"id":"1"}`, Caller{Chat: true, Viewer: "tailnet:emma@example.com", Trace: "tr_4"},
			[]string{"GET /apps/shop/items/1", "", "/apps/shop", "tr_4", "chat", "person:Emma"}},
		{"api.read", `{"id":"1"}`, Caller{Chat: true, Viewer: "tailnet:sam@example.com", Trace: "tr_5"},
			[]string{"GET /apps/shop/items/1", "", "/apps/shop", "tr_5", "chat", "guest:sam@example.com"}},
		{"api.read", `{"id":"1"}`, Caller{Chat: true, Viewer: "person:Emma", Trace: "tr_6"},
			[]string{"GET /apps/shop/items/1", "", "/apps/shop", "tr_6", "chat", "person:Emma"}},
		// A phone names its person.
		{"api.add", `{}`, Caller{Person: true, Name: "Emma", Trace: "tr_7"},
			[]string{"POST /apps/shop/items", `{}`, "/apps/shop", "tr_7", "person", "person:Emma"}},
	} {
		out, err := ops.Call(ctx, "art_api", c.op, json.RawMessage(c.input), c.caller)
		if err != nil || string(out) != `{"ok":true}` || !slices.Equal(seen, c.want) {
			t.Errorf("%s: %s %v, sent %q, want %q", c.op, out, err, seen, c.want)
		}
	}
	var failed *OperationError
	if _, err := ops.Call(ctx, "art_api", "api.refuse", nil, Caller{Person: true}); !errors.As(err, &failed) || failed.Status != 422 || failed.Body != "no\n" {
		t.Errorf("a 422: %v", err)
	}
	if acquired, released := back.counts(); acquired != 8 || released != 8 {
		t.Errorf("Acquire ran %d times and release %d times", acquired, released)
	}
	var bad *InputError
	if _, err := ops.Call(ctx, "art_api", "api.read", json.RawMessage(`{"id":".."}`), Caller{Person: true}); !errors.As(err, &bad) {
		t.Errorf("a path value of dots: %v", err)
	}
	back.err = ErrAppStopped
	if _, err := ops.Call(ctx, "art_api", "api.add", nil, Caller{Person: true}); !errors.Is(err, ErrServiceDown) || !errors.Is(err, ErrAppStopped) {
		t.Errorf("a stopped service: %v", err)
	}
}

// TestOperationsCallTool runs a Bun tool, and checks who can run what.
func TestOperationsCallTool(t *testing.T) {
	r, id := newRunsRig(t)
	ctx := context.Background()
	uvRead := withManifest(t, designsManifest, func(m map[string]any) { m["tools"].([]any)[0].(map[string]any)["effect"] = "read" })
	nextVersion(t, r.appServices, id, withFile(designsFiles(), "trebi.json", uvRead), ellisOrigin)
	viewer := Caller{Person: true, Viewer: "tailnet:bob"}
	if _, err := r.apps.Operations().Call(ctx, id, "tool.designs", nil, viewer); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("a uv tool for a viewer: %v", err)
	}
	if _, err := r.apps.Operations().Call(ctx, id, "tool.designs", nil, Caller{Person: true, Name: "Emma"}); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("a uv tool for a phone: %v", err)
	}

	f := newFakeBun(t)
	if err := os.WriteFile(filepath.Join(f.dir, "echo"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	b := NewBun(f, home.BunDir())
	r.apps.tc.Bun, r.sup.tc.Bun = b, b
	manifest := withManifest(t, designsManifest, func(m map[string]any) {
		m["runtime"] = map[string]any{"bun": map[string]any{}}
		tool := m["tools"].([]any)[0].(map[string]any)
		tool["script"], tool["effect"] = "src/cli.ts", "destructive"
	})
	files := map[string]string{
		"trebi.json": manifest, "web/index.html": designsFiles()["web/index.html"], "skill/SKILL.md": designsFiles()["skill/SKILL.md"],
		"package.json": "{}\n", "bun.lock": `{"packages":{}}`, "src/cli.ts": "export {};\n",
	}
	ops := r.apps.Operations()
	// A person on the private network can run a Bun tool.
	nextVersion(t, r.appServices, id, withFile(files, "trebi.json", strings.Replace(manifest, "destructive", "read", 1)), ellisOrigin)
	for _, c := range []Caller{viewer, {Person: true, Name: "Emma"}} {
		if _, err := ops.Call(ctx, id, "tool.designs", nil, c); err != nil {
			t.Errorf("a Bun tool for %+v: %v", c, err)
		}
	}
	nextVersion(t, r.appServices, id, files, ellisOrigin)
	out, err := ops.Call(ctx, id, "tool.designs", json.RawMessage(`{"n":1}`), Caller{Assistant: true})
	if err != nil || string(out) != `{"n":1}` {
		t.Fatalf("the tool: %s %v", out, err)
	}
	var rows []string
	for _, a := range r.activityRows(t, id) {
		if a.Kind == ActivityOperation || a.Kind == ActivityNote {
			rows = append(rows, string(a.Kind)+" "+a.Text)
		}
	}
	slices.Sort(rows)
	if want := []string{"app.activity Drew one", "app.operation_called Called designs"}; !slices.Equal(slices.Compact(rows), want) {
		t.Errorf("the activity: %q, want %q", rows, want)
	}

	r.apps.WithApprovals(NewApprovals(r.st, nil, nil, r.apps))
	for _, c := range []struct {
		name   string
		caller Caller
		want   error
	}{
		{"a run of another agent", Caller{RunID: "run-2", JobID: "agt_ops", WorkspaceID: "ws1"}, ErrNotAllowed},
		{"a viewer who writes", viewer, ErrNotAllowed},
		{"a chat of an app with no chat", Caller{Chat: true}, ErrNotAllowed},
		{"a run with no grant for a delete", ownerRun(), ErrNeedsApproval},
	} {
		if _, err := ops.Call(ctx, id, "tool.designs", nil, c.caller); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
	// The launch of the CLI asks for the same grant. A schedule is the app itself.
	for _, c := range []struct {
		name   string
		caller Caller
		want   error
	}{
		{"a run", ownerRun(), ErrNeedsApproval},
		{"a chat", Caller{Chat: true}, ErrNeedsApproval},
		{"a person", Caller{Person: true}, nil},
		{"the assistant", Caller{Assistant: true}, nil},
		{"a schedule", Caller{Schedule: "morning"}, nil},
	} {
		if _, _, err := r.apps.ToolLaunch(ctx, id, "designs", c.caller); !errors.Is(err, c.want) {
			t.Errorf("the launch of %s: %v, want %v", c.name, err, c.want)
		}
	}
}

// apiDoc is an api.json with one path /x of the method and the operation.
func apiDoc(method, op string) string {
	return `{"openapi":"3.1.0","paths":{"/x":{"` + method + `":` + op + `}}}`
}
