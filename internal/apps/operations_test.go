package apps

import (
	"context"
	"errors"
	"fmt"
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
	m := mustManifest(t, `{"schema":"trebi-app/1","kind":"app","title":"Car","entry":"web/index.html","runtime":{"deno":{}},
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

// apiDoc is an api.json with one path /x of the method and the operation.
func apiDoc(method, op string) string {
	return `{"openapi":"3.1.0","paths":{"/x":{"` + method + `":` + op + `}}}`
}
