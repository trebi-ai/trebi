package artifacts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi-artifacts/contract"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

func TestHeadCheck(t *testing.T) {
	t.Parallel()
	mustNoErr(t, Head{V: Protocol}.Check())
	for _, v := range []string{"", "trebi-artifact/2", "trebi-artifact"} {
		expectTrue(t, errors.Is(Head{V: v}.Check(), ErrUnknownProtocol), "version %q", v)
	}
}

func TestProtocolNames(t *testing.T) {
	t.Parallel()
	codes := ErrorCodes()
	expectEqual(t, len(codes), len(slices.Compact(slices.Sorted(slices.Values(codes)))), "duplicate error code")
	expectTrue(t, slices.Contains(codes, CodeNotPicked), "not_picked in ErrorCodes")
	expectEqual(t, 64<<20, MaxDownloadBytes)
}

// TestTwinTypes checks that each trebi type that has a twin in
// trebi-artifacts decodes the same fixture into the same JSON.
func TestTwinTypes(t *testing.T) {
	t.Parallel()
	fixture := func(name string) []byte {
		t.Helper()
		raw, err := fs.ReadFile(contract.FS(), name+".json")
		mustNoErr(t, err)
		return raw
	}
	sameJSON := func(name string, trebi, twin any) {
		t.Helper()
		back, err := json.Marshal(trebi)
		mustNoErr(t, err)
		other, err := json.Marshal(twin)
		mustNoErr(t, err)
		expectEqual(t, string(back), string(other), name)
	}

	var req Request
	mustNoErr(t, json.Unmarshal(fixture("request.ask"), &req))
	var ask AskArgs
	mustNoErr(t, json.Unmarshal(req.Args, &ask))
	var coreAsk core.AskArgs
	mustNoErr(t, json.Unmarshal(req.Args, &coreAsk))
	sameJSON("ask", ask, coreAsk)

	raw := fixture("dataset-index.v1")
	var idx DatasetIndex
	mustNoErr(t, json.Unmarshal(raw, &idx))
	var coreIdx core.DatasetIndex
	mustNoErr(t, json.Unmarshal(raw, &coreIdx))
	sameJSON("dataset-index.v1", idx, coreIdx)

	schema, err := json.Marshal(idx.Schema)
	mustNoErr(t, err)
	var coreSchema core.Schema
	mustNoErr(t, json.Unmarshal(schema, &coreSchema))
	sameJSON("schema", idx.Schema, coreSchema)
	for _, c := range idx.Schema {
		col, err := json.Marshal(c)
		mustNoErr(t, err)
		var coreCol core.Column
		mustNoErr(t, json.Unmarshal(col, &coreCol))
		sameJSON("column "+c.Name, c, coreCol)
		ct, err := json.Marshal(c.Type)
		mustNoErr(t, err)
		var coreType core.ColumnType
		mustNoErr(t, json.Unmarshal(ct, &coreType))
		sameJSON("column type "+c.Name, c.Type, coreType)
	}
}

func TestBridgeNotDeclared(t *testing.T) {
	t.Parallel()
	var nd *NotDeclaredError

	r := newBridgeRig(t, nil, user, `{"entry":"index.html","capabilities":{"downloads":{}}}`)
	_, err := r.request(CapConnectors, "list", nil)
	mustErrorAs(t, err, &nd)
	expectEqual(t, "connectors", nd.Capability)
	ready, err := r.b.Hello(context.Background(), r.id, BridgeCall{Cap: r.token(r.id, time.Now().Add(time.Hour)),
		Hello: &Hello{V: Protocol, Type: FrameHello, Runtime: "trebi.js/1"}})
	mustNoErr(t, err)
	expectEqual(t, []Capability{CapDownloads}, ready.Capabilities)
	expectEqual(t, Viewer{Kind: "owner", ID: "owner"}, ready.Viewer)

	r = newBridgeRig(t, nil, user, `{"entry":"index.html","capabilities":{"connectors":{"read":["db.query"],"write":["db.send"]}}}`)
	_, err = r.call(t, "broken", nil)
	mustErrorAs(t, err, &nd)
	expectEqual(t, "db.broken", nd.Name)
	_, err = r.request(CapDB, "get", nil)
	mustErrorAs(t, err, &nd)
	expectEqual(t, 0, r.ops.count(), "a refused call must not reach the operation")
	ready, err = r.b.Hello(context.Background(), r.id, BridgeCall{Cap: r.token(r.id, time.Now().Add(time.Hour)),
		Hello: &Hello{V: Protocol, Type: FrameHello, Runtime: "trebi.js/1"}})
	mustNoErr(t, err)
	expectEqual(t, []Capability{CapConnectors}, ready.Capabilities)
	expectEqual(t, ReadyArtifact{ID: r.id, Version: 1, Title: "Pipeline review", Type: "app"}, ready.Artifact)

	res, err := r.request(CapConnectors, "list", nil)
	mustNoErr(t, err)
	var list ConnectorsListResult
	mustNoErr(t, json.Unmarshal(res.Result, &list))
	expectEqual(t, []DeclaredOp{
		{Connection: "db", Operation: "query", Label: "Run query", Access: AccessAllowed, Gate: "on"},
		{Connection: "db", Operation: "send", Label: "Send message", Write: true, Access: AccessAllowed, Gate: "ask"},
	}, list.Operations)

	// The records of an app answer on the app address only, so a content link lists no db.
	r = newBridgeRig(t, nil, user, `{"schema":"trebi-app/1","kind":"app","title":"Notes","entry":"index.html","records":{"note":{"fields":{"text":{"type":"text"}}}}}`)
	ready, err = r.b.Hello(context.Background(), r.id, BridgeCall{Cap: r.token(r.id, time.Now().Add(time.Hour)),
		Hello: &Hello{V: Protocol, Type: FrameHello, Runtime: "trebi.js/1"}})
	mustNoErr(t, err)
	expectEqual(t, []Capability{CapUser, CapLog}, ready.Capabilities)
}

func TestBridgeFrameChecks(t *testing.T) {
	t.Parallel()
	r := newBridgeRig(t, nil, user, accessManifest)
	tok := r.token(r.id, time.Now().Add(time.Hour))
	var inv *InvalidError
	_, err := r.b.Call(context.Background(), r.id, BridgeCall{Cap: tok, Request: &Request{V: "trebi-artifact/9", Type: FrameRequest, ID: "c1", Capability: CapConnectors, Method: "list"}})
	mustErrorAs(t, err, &inv)
	_, err = r.b.Call(context.Background(), r.id, BridgeCall{Cap: tok})
	mustErrorAs(t, err, &inv)
	_, err = r.request(CapConnectors, "nope", nil)
	mustErrorAs(t, err, &inv)
	_, err = r.request(CapConnectors, "call", json.RawMessage(`{"connection":"db","operation":"query","extra":1}`))
	mustErrorAs(t, err, &inv)
	r = newBridgeRig(t, nil, user, `{"entry":"index.html","capabilities":{"data":{}}}`)
	_, err = r.request(CapData, "nope", nil)
	mustErrorAs(t, err, &inv)
}

func TestBridgeCapMismatch(t *testing.T) {
	t.Parallel()
	r := newBridgeRig(t, nil, user, accessManifest)
	other, err := r.s.Put(context.Background(), PutOpts{Workspace: "ws1", Name: "other", Origin: user,
		Files: []FileInput{{Path: "index.html", Data: []byte("<p>o</p>")}}})
	mustNoErr(t, err)
	req := &Request{V: Protocol, Type: FrameRequest, ID: "c1", Capability: CapConnectors, Method: "list"}
	hello := &Hello{V: Protocol, Type: FrameHello}
	for name, token := range map[string]string{
		"other artifact": r.token(other.ArtifactID, time.Now().Add(time.Hour)),
		"expired":        r.token(r.id, time.Now().Add(-time.Minute)),
		"garbage":        "not.a.token",
		"empty":          "",
	} {
		_, err := r.b.Call(context.Background(), r.id, BridgeCall{Cap: token, Request: req})
		mustErrorIs(t, err, ErrUnauthorized, name)
		_, err = r.b.Hello(context.Background(), r.id, BridgeCall{Cap: token, Hello: hello})
		mustErrorIs(t, err, ErrUnauthorized, name)
		_, err = r.b.Confirm(context.Background(), r.id, ConfirmCall{Cap: token, ConfirmID: "cf_x", Decision: DecisionOnce})
		mustErrorIs(t, err, ErrUnauthorized, name)
	}
	expectEqual(t, 0, r.ops.count())
}

// fakeTokens is the resolver of app tokens of a test.
type fakeTokens struct {
	mu     sync.Mutex
	grants map[string]AppGrant
}

func (f *fakeTokens) Resolve(token string) (AppGrant, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	g, ok := f.grants[token]
	return g, ok
}

func (f *fakeTokens) put(token string, g AppGrant) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.grants == nil {
		f.grants = map[string]AppGrant{}
	}
	f.grants[token] = g
}

func (f *fakeTokens) drop(token string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.grants, token)
}

func TestBridgeAppToken(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newBridgeRig(t, nil, user, `{"entry":"index.html","capabilities":{"connectors":{"read":[{"connection":"db","operation":"query"}]},"ask":{}}}`)
	token := AppTokenPrefix + strings.Repeat("a", 43)
	hello := &Hello{V: Protocol, Type: FrameHello}
	req := &Request{V: Protocol, Type: FrameRequest, ID: "c1", Capability: CapConnectors, Method: "list"}
	helloCall := func(b *Bridge, id, tok string) (Ready, error) {
		return b.Hello(ctx, id, BridgeCall{Cap: tok, Hello: hello})
	}

	// With no resolver of app tokens, an app token opens nothing.
	if _, err := helloCall(r.b, r.id, token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("no resolver: %v, want ErrUnauthorized", err)
	}
	tokens := &fakeTokens{}
	r.s.WithAppTokens(tokens)
	for name, tok := range map[string]string{"unknown": token, "no text after the prefix": AppTokenPrefix} {
		if _, err := helloCall(r.b, r.id, tok); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("%s: %v, want ErrUnauthorized", name, err)
		}
	}
	other, err := r.s.Put(ctx, PutOpts{Workspace: "ws1", Name: "other", Origin: user,
		Files: []FileInput{{Path: "index.html", Data: []byte("<p>o</p>")}}})
	mustNoErr(t, err)
	tokens.put(token, AppGrant{ArtifactID: other.ArtifactID, N: 1, Name: "other"})
	if _, err := helloCall(r.b, r.id, token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("a token of another artifact: %v, want ErrUnauthorized", err)
	}
	if _, err := r.b.Call(ctx, r.id, BridgeCall{Cap: token, Request: req}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("a call with a token of another artifact: %v, want ErrUnauthorized", err)
	}

	// A token of this artifact opens hello with the declared capabilities only, and its calls run.
	tokens.put(token, AppGrant{ArtifactID: r.id, N: 1, Name: "pulse"})
	ready, err := helloCall(r.b, r.id, token)
	mustNoErr(t, err)
	expectEqual(t, []Capability{CapConnectors, CapAsk}, ready.Capabilities)
	expectEqual(t, ReadyArtifact{ID: r.id, Version: 1, Title: "Pipeline review", Type: "app"}, ready.Artifact)
	args, err := json.Marshal(ConnectorsCallArgs{Connection: "db", Operation: "query"})
	mustNoErr(t, err)
	call := &Request{V: Protocol, Type: FrameRequest, ID: "c1", Capability: CapConnectors, Method: "call", Args: args}
	res, err := r.b.Call(ctx, r.id, BridgeCall{Cap: token, Request: call})
	mustNoErr(t, err)
	expectEqual(t, "c1", res.ID)
	expectEqual(t, 1, r.ops.count())
	expectEqual(t, &connectors.ArtifactCaller{ID: r.id, Version: 1, Viewer: "owner"}, r.ops.last().Artifact)

	// The token becomes a cap of five minutes for the version of the grant and the viewer app:<name>.
	cap, err := r.b.appCap(r.id, token)
	mustNoErr(t, err)
	c, err := r.s.linker.Verify(cap)
	mustNoErr(t, err)
	expectEqual(t, Cap{ArtifactID: r.id, N: 1, Viewer: "app:pulse", Expires: c.Expires}, c)
	if left := time.Until(c.Expires); left <= 4*time.Minute || left > appCapTTL {
		t.Errorf("the cap ends in %s, want about %s", left, appCapTTL)
	}
	for _, tok := range []string{"", "not.a.token", r.token(r.id, time.Now().Add(time.Hour))} {
		if got, err := r.b.appCap(r.id, tok); err != nil || got != tok {
			t.Errorf("appCap(%q) = %q, %v; want the token as it is", tok, got, err)
		}
	}

	// A service cannot confirm a write: a person does that.
	_, err = r.b.Confirm(ctx, r.id, ConfirmCall{Cap: token, ConfirmID: "cf_x", Decision: DecisionOnce})
	mustErrorIs(t, err, ErrForbidden)

	// A revoked token opens nothing again.
	tokens.drop(token)
	if _, err := helloCall(r.b, r.id, token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("a revoked token: %v, want ErrUnauthorized", err)
	}

	// With no link key, no cap can be minted, so an app token opens nothing.
	tokens.put(token, AppGrant{ArtifactID: r.id, N: 1, Name: "pulse"})
	s := NewService(openStore(t), NewBlobs(t.TempDir(), 1<<20), nil, nil, Config{}).WithAppTokens(tokens)
	if _, err := helloCall(s.Bridge(bridgeOps{r.ops}, nil), r.id, token); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("no link key: %v, want ErrUnauthorized", err)
	}
}

// appManifest is an app description with the three capabilities of an app: a
// read and a write operation of a connection, ask, and two db collections.
const appManifest = `{"schema":"trebi-app/1","kind":"app","title":"Shopping list","entry":"index.html","capabilities":{
  "connectors":{"read":[{"connection":"db","operation":"query"}],"write":["db.send"]},"ask":true,
  "db":{"collections":{"notes":{"scope":"viewer"},"list":{"scope":"shared"}}}}}`

// fakeRecords is the records of an app: it keeps the calls and gives one record.
type fakeRecords struct {
	rec   DBRecord
	calls []string
}

func (f *fakeRecords) DBGet(_ context.Context, _ string, v *AppViewer, typ, id string) (*DBRecord, error) {
	f.call("get", v, typ, id)
	return &f.rec, nil
}

func (f *fakeRecords) DBPut(_ context.Context, _ string, v *AppViewer, typ, id string, _ json.RawMessage, rev int64) (DBRecord, error) {
	f.call("put", v, typ, fmt.Sprint(id, " ", rev))
	return f.rec, nil
}

func (f *fakeRecords) DBList(_ context.Context, _ string, v *AppViewer, typ, after string, _ int) (DBListResult, error) {
	f.call("list", v, typ, after)
	return DBListResult{Items: []DBRecord{f.rec}}, nil
}

func (f *fakeRecords) DBDelete(_ context.Context, _ string, v *AppViewer, typ, id string) (bool, error) {
	f.call("delete", v, typ, id)
	return true, nil
}

func (f *fakeRecords) call(method string, v *AppViewer, typ, arg string) {
	f.calls = append(f.calls, strings.TrimSpace(strings.Join([]string{method, v.ID(), typ, arg}, " ")))
}

func TestAppBridgeDBOnRecords(t *testing.T) {
	t.Parallel()
	raw, err := fs.ReadFile(contract.FS(), "response.db.get.records.json")
	mustNoErr(t, err)
	var fixture Response
	mustNoErr(t, json.Unmarshal(raw, &fixture))
	var want DBGetResult
	mustNoErr(t, json.Unmarshal(fixture.Result, &want))

	r := newBridgeRig(t, nil, user, `{"schema":"trebi-app/1","kind":"app","title":"Car log","entry":"index.html",
  "records":{"service":{"fields":{"kind":{"type":"text"}}}}}`)
	recs := &fakeRecords{rec: *want.Record}
	r.s.WithAppRecords(recs)

	ready, err := r.appHello(AppViewer{})
	mustNoErr(t, err)
	expectEqual(t, []Capability{CapDB, CapUser, CapLog}, ready.Capabilities)

	emma := AppViewer{Login: "emma@example.com"}
	res, err := r.appRequest(t, emma, CapDB, "get", DBGetArgs{Collection: "service", Key: want.Record.Key})
	mustNoErr(t, err)
	got, err := json.Marshal(resultOf[DBGetResult](t, res))
	mustNoErr(t, err)
	wantJSON, err := json.Marshal(want)
	mustNoErr(t, err)
	expectEqual(t, string(wantJSON), string(got))
	for method, args := range map[string]any{
		"put":    DBPutArgs{Collection: "service", Key: "a", Doc: json.RawMessage(`{}`)},
		"list":   DBListArgs{Collection: "service", After: "a"},
		"delete": DBDeleteArgs{Collection: "service", Key: "a"},
	} {
		_, err := r.appRequest(t, AppViewer{}, CapDB, method, args)
		mustNoErr(t, err, method)
	}
	slices.Sort(recs.calls)
	expectEqual(t, []string{"delete  service a", "get " + emma.ID() + " service " + want.Record.Key, "list  service a", "put  service a -1"}, recs.calls)
	expectEqual(t, []string{"service:ok", "service:ok"}, r.calledOutcomes(t))

	_, err = r.appRequest(t, AppViewer{}, CapDB, "get", DBGetArgs{Collection: "notes", Key: "a"})
	var nd *NotDeclaredError
	mustErrorAs(t, err, &nd)
	expectEqual(t, 4, len(recs.calls))
}

func TestPlainArtifactDBUnchanged(t *testing.T) {
	t.Parallel()
	r := newBridgeRig(t, nil, user, appManifest)
	recs := &fakeRecords{}
	r.s.WithAppRecords(recs)
	_, err := r.appRequest(t, AppViewer{}, CapDB, "put", DBPutArgs{Collection: "list", Key: "a", Doc: json.RawMessage(`{"n":1}`)})
	mustNoErr(t, err)
	got, err := r.s.RecordGet(context.Background(), r.id, "list", "", "a")
	mustNoErr(t, err)
	expectEqual(t, `{"n":1}`, string(got.Doc))
	expectEqual(t, 0, len(recs.calls))
}

func TestAppBridgeOwnerLocal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newBridgeRig(t, nil, user, appManifest)

	// A page of an app has user with no declaration, and the owner on this machine is the viewer owner.
	ready, err := r.appHello(AppViewer{})
	mustNoErr(t, err)
	expectEqual(t, Viewer{Kind: "owner", ID: "owner"}, ready.Viewer)
	expectEqual(t, ReadyArtifact{ID: r.id, Version: 1, Title: "Pipeline review", Type: "app"}, ready.Artifact)
	expectEqual(t, []Capability{CapConnectors, CapDB, CapAsk, CapUser, CapLog}, ready.Capabilities)
	res, err := r.appRequest(t, AppViewer{}, CapUser, "get", nil)
	mustNoErr(t, err)
	expectEqual(t, UserGetResult{Name: "owner", Role: "owner"}, resultOf[UserGetResult](t, res))

	// A record of a collection with the scope viewer is kept for the viewer owner.
	_, err = r.appRequest(t, AppViewer{}, CapDB, "put", DBPutArgs{Collection: "notes", Key: "bread", Doc: json.RawMessage(`2`)})
	mustNoErr(t, err)
	rec, err := r.s.RecordGet(ctx, r.id, "notes", "owner", "bread")
	mustNoErr(t, err)
	expectJSONEq(t, `2`, string(rec.Doc))
}

func TestAppBridgeNetworkViewer(t *testing.T) {
	t.Parallel()
	r := newBridgeRig(t, nil, user, appManifest)
	emma, sam, owner := AppViewer{Login: "emma@x", Name: "Emma"}, AppViewer{Login: "sam@x"}, AppViewer{}
	put := func(t *testing.T, v AppViewer, coll, key, doc string) {
		t.Helper()
		_, err := r.appRequest(t, v, CapDB, "put", DBPutArgs{Collection: coll, Key: key, Doc: json.RawMessage(doc)})
		mustNoErr(t, err)
	}
	list := func(t *testing.T, v AppViewer, coll string) []DBRecord {
		t.Helper()
		res, err := r.appRequest(t, v, CapDB, "list", DBListArgs{Collection: coll})
		mustNoErr(t, err)
		return resultOf[DBListResult](t, res).Items
	}

	ready, err := r.appHello(emma)
	mustNoErr(t, err)
	expectEqual(t, Viewer{Kind: "network", ID: "tailnet:emma@x"}, ready.Viewer)
	// A network viewer is a guest: no ask.
	expectEqual(t, []Capability{CapConnectors, CapDB, CapUser, CapLog}, ready.Capabilities)

	// user.get gives the name of the network, or the login with no name.
	for v, want := range map[AppViewer]UserGetResult{emma: {Name: "Emma", Role: "viewer"}, sam: {Name: "sam@x", Role: "viewer"}} {
		res, err := r.appRequest(t, v, CapUser, "get", nil)
		mustNoErr(t, err)
		expectEqual(t, want, resultOf[UserGetResult](t, res))
	}

	// The scope viewer keeps the records of each network viewer apart, and apart from the owner.
	for _, v := range []AppViewer{emma, sam, owner} {
		put(t, v, "notes", "mine", fmt.Sprintf("%q", v.Login))
	}
	for v, want := range map[AppViewer]string{emma: `"emma@x"`, sam: `"sam@x"`, owner: `""`} {
		items := list(t, v, "notes")
		if len(items) != 1 || string(items[0].Doc) != want {
			t.Fatalf("%+v lists the notes %+v, want one record with the doc %s", v, items, want)
		}
	}
	// The record is kept under the viewer of the network.
	_, err = r.s.RecordGet(context.Background(), r.id, "notes", "tailnet:emma@x", "mine")
	mustNoErr(t, err)

	// The scope shared has one set of records for each viewer.
	put(t, emma, "list", "milk", `"emma"`)
	put(t, sam, "list", "bread", `"sam"`)
	for _, v := range []AppViewer{emma, sam, owner} {
		if items := list(t, v, "list"); len(items) != 2 {
			t.Fatalf("%+v lists %d records of the shared collection, want 2", v, len(items))
		}
	}
}

func TestUserGetPerson(t *testing.T) {
	t.Parallel()
	r := newBridgeRig(t, nil, user, appManifest)
	for _, c := range []struct {
		v    AppViewer
		want string
		id   string
		kind string
	}{
		{AppViewer{Person: "Ana", Role: "admin"}, `{"name":"Ana","role":"admin","person":"Ana","guest":false}`, "person:Ana", "owner"},
		{AppViewer{Login: "emma@x", Person: "Emma", Role: "member"}, `{"name":"Emma","role":"member","person":"Emma","guest":false}`, "person:Emma", "network"},
		{AppViewer{Login: "sam@x", Role: "guest", Guest: true, ReadOnly: true}, `{"name":"sam@x","role":"guest","person":"","guest":true}`, "tailnet:sam@x", "network"},
	} {
		ready, err := r.appHello(c.v)
		mustNoErr(t, err)
		expectEqual(t, Viewer{Kind: c.kind, ID: c.id}, ready.Viewer)
		res, err := r.appRequest(t, c.v, CapUser, "get", nil)
		mustNoErr(t, err)
		got, err := json.Marshal(res.Result)
		mustNoErr(t, err)
		expectJSONEq(t, c.want, string(got))
	}
}

func TestReadOnlyViewerNoDBWrite(t *testing.T) {
	t.Parallel()
	r := newBridgeRig(t, nil, user, appManifest)
	v := AppViewer{Login: "sam@x", Role: "guest", Guest: true, ReadOnly: true}
	for method, args := range map[string]any{
		"put":    DBPutArgs{Collection: "list", Key: "a", Doc: json.RawMessage(`1`)},
		"delete": DBDeleteArgs{Collection: "list", Key: "a"},
	} {
		_, err := r.appRequest(t, v, CapDB, method, args)
		mustErrorIs(t, err, ErrNotAllowed)
	}
	_, err := r.appRequest(t, v, CapDB, "list", DBListArgs{Collection: "list"})
	mustNoErr(t, err)
}

func TestAppBridgeNetworkGates(t *testing.T) {
	t.Parallel()
	m := &fakeModel{answer: ModelAnswer{Text: "ok"}}
	r := newBridgeRig(t, nil, user, appManifest)
	r.b = r.s.Bridge(bridgeOps{r.ops}, m)
	emma, owner := AppViewer{Login: "emma@x", Name: "Emma"}, AppViewer{}
	ask := func(t *testing.T, v AppViewer) error {
		t.Helper()
		_, err := r.appRequest(t, v, CapAsk, "ask", AskArgs{Prompt: "Which?"})
		return err
	}
	call := func(t *testing.T, v AppViewer, op string) error {
		t.Helper()
		_, err := r.appRequest(t, v, CapConnectors, "call", ConnectorsCallArgs{Connection: "db", Operation: op})
		return err
	}

	mustErrorIs(t, ask(t, emma), ErrNotAllowed)
	var refused *ShareRefusedError
	mustErrorAs(t, call(t, emma, "send"), &refused)
	expectEqual(t, "not_picked", refused.Code)
	expectEqual(t, "The owner of this app does not allow changes from the private network.", refused.Error())
	expectEqual(t, 0, r.ops.count(), "a refused call must not reach the operation")
	expectEqual(t, 0, len(m.asks), "a refused ask must not reach the model")

	// A read of a connection passes, and it names the viewer of the network.
	mustNoErr(t, call(t, emma, "query"))
	expectEqual(t, &connectors.ArtifactCaller{ID: r.id, Version: 1, Viewer: "tailnet:emma@x"}, r.ops.last().Artifact)

	// The owner on this machine is no guest.
	mustNoErr(t, ask(t, owner))
	expectEqual(t, 1, len(m.asks))
	mustNoErr(t, call(t, owner, "query"))
	expectEqual(t, &connectors.ArtifactCaller{ID: r.id, Version: 1, Viewer: "owner"}, r.ops.last().Artifact)
}

func TestAppBridgeUndeclared(t *testing.T) {
	t.Parallel()
	r := newBridgeRig(t, nil, user, appManifest)
	// trebi-app/1 admits connectors, ask and db only, so a page of an app has no data.
	for _, v := range []AppViewer{{}, {Login: "emma@x"}} {
		_, err := r.appRequest(t, v, CapData, "list", nil)
		var nd *NotDeclaredError
		mustErrorAs(t, err, &nd)
		expectEqual(t, "data", nd.Capability)
	}
}

func TestAppBridgeConfirmRequired(t *testing.T) {
	t.Parallel()
	r := newBridgeRig(t, nil, user, appManifest)
	// A page of an app has no host that shows the confirm dialog. A write in the mode ask waits for the person
	// on the page of the connection, where the owner sets the operation to allow.
	_, err := r.appRequest(t, AppViewer{}, CapConnectors, "call", ConnectorsCallArgs{Connection: "db", Operation: "send"})
	var need *ConfirmRequiredError
	mustErrorAs(t, err, &need)
	expectEqual(t, "db", need.Confirm.Connection)
	expectEqual(t, "send", need.Confirm.Operation)
	expectTrue(t, !r.ops.last().Artifact.Confirmed, "the call that waits is not confirmed")
}

func TestAppBridgeCap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newBridgeRig(t, nil, user, appManifest)

	// Each call gets a cap in memory: the version of the page, the viewer of the person, and five minutes.
	token, err := r.appBridge().appPageCap(AppPage{ArtifactID: r.id, N: 3, Viewer: AppViewer{Login: "emma@x", Name: "Emma"}})
	mustNoErr(t, err)
	c, err := r.s.linker.Verify(token)
	mustNoErr(t, err)
	expectEqual(t, Cap{ArtifactID: r.id, N: 3, Viewer: "tailnet:emma@x", Expires: c.Expires}, c)
	if left := time.Until(c.Expires); left <= 4*time.Minute || left > appCapTTL {
		t.Errorf("the cap ends in %s, want about %s", left, appCapTTL)
	}
	token, err = r.appBridge().appPageCap(r.appPage(AppViewer{}))
	mustNoErr(t, err)
	c, err = r.s.linker.Verify(token)
	mustNoErr(t, err)
	expectEqual(t, Cap{ArtifactID: r.id, N: 1, Viewer: "", Expires: c.Expires}, c)

	// With no link key, no cap can be minted, so a page of an app opens nothing.
	s := NewService(openStore(t), NewBlobs(t.TempDir(), 1<<20), nil, nil, Config{})
	p := AppPage{ArtifactID: r.id, N: 1}
	_, err = s.Bridge(bridgeOps{r.ops}, nil).AppHello(ctx, p, BridgeCall{Hello: &Hello{V: Protocol, Type: FrameHello}})
	mustErrorIs(t, err, ErrUnavailable)
	req := &Request{V: Protocol, Type: FrameRequest, ID: "c1", Capability: CapUser, Method: "get"}
	_, err = s.Bridge(bridgeOps{r.ops}, nil).AppCall(ctx, p, BridgeCall{Request: req})
	mustErrorIs(t, err, ErrUnavailable)
}

func TestBridgeAccessStates(t *testing.T) {
	t.Parallel()
	agent := Origin{Kind: OriginRun, RunID: "r1", OwnerKind: OwnerJob, OwnerID: "job1"}
	r := newBridgeRig(t, nil, agent, accessManifest)
	_, err := r.call(t, "query", nil)
	mustErrorIs(t, err, ErrPendingAccess)
	_, err = r.s.DecideAccess(context.Background(), r.id, DecideAccessOpts{Allow: false})
	mustNoErr(t, err)
	_, err = r.call(t, "query", nil)
	mustErrorIs(t, err, ErrNotAllowed)
	expectEqual(t, 0, r.ops.count())
}

func TestBridgeConfirm(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newBridgeRig(t, nil, user, accessManifest)
	input := map[string]any{"to": "a@example.com"}

	_, err := r.call(t, "query", nil)
	mustNoErr(t, err, "a read runs with no confirm")
	expectTrue(t, !r.ops.last().Artifact.Confirmed, "a read is not confirmed")
	expectTrue(t, r.ops.last().RequireReadOnly, "a read requires read only")

	cf := r.needConfirm(t, "send", input)
	expectEqual(t, "db", cf.Connection)
	expectEqual(t, "DB", cf.ConnectionLabel)
	expectEqual(t, "Send message", cf.OperationLabel)
	expectEqual(t, "Allow DB: Send message?", cf.Title)
	expectEqual(t, input, cf.Input)
	expectEqual(t, &Display{Subject: "Acme"}, cf.Display)
	expectTrue(t, strings.HasPrefix(cf.ConfirmID, "cf_"), "confirm id %q", cf.ConfirmID)
	expectEqual(t, r.now.Add(confirmTTL), cf.ExpiresAt)

	before := r.ops.count()
	res, err := r.confirm(cf.ConfirmID, DecisionOnce)
	mustNoErr(t, err)
	expectEqual(t, "c1", res.ID, "the answer carries the id of the original request")
	expectEqual(t, before+1, r.ops.count())
	got := r.ops.last()
	expectTrue(t, got.Artifact.Confirmed, "the stored call is confirmed")
	expectEqual(t, input, got.Input, "the stored input runs")
	expectTrue(t, !got.RequireReadOnly, "the confirmed call is not read only")
	_, err = r.confirm(cf.ConfirmID, DecisionOnce)
	mustErrorIs(t, err, ErrNotFound, "a confirm answers once")

	cf = r.needConfirm(t, "send", input)
	_, err = r.confirm(cf.ConfirmID, "maybe")
	var inv *InvalidError
	mustErrorAs(t, err, &inv)
	_, err = r.confirm(cf.ConfirmID, DecisionAlways)
	mustNoErr(t, err)
	grants, err := r.s.Access(ctx, r.id)
	mustNoErr(t, err)
	for _, g := range grants {
		expectEqual(t, g.Write, g.Mode == ModeAllow, "only the write operation gets mode allow: %+v", g)
		if g.Write {
			expectEqual(t, "ask", string(g.Gate), "the gate of the operation never changes")
		}
	}
	_, err = r.call(t, "send", input)
	mustNoErr(t, err, "after always the next call needs no confirm")
	expectTrue(t, r.ops.last().Artifact.Confirmed, "the call is confirmed")

	_, err = r.s.SetAccess(ctx, r.id, SetAccessOpts{Connection: "db", Operation: "send", Mode: ModeAsk})
	mustNoErr(t, err)
	cf = r.needConfirm(t, "send", input)
	before = r.ops.count()
	_, err = r.confirm(cf.ConfirmID, DecisionDeny)
	mustErrorIs(t, err, ErrDenied)
	expectEqual(t, before, r.ops.count(), "a denial runs nothing")
	expectEqual(t, []string{"send:confirm", "send:ok", "send:confirm", "send:ok", "send:ok", "send:confirm", "send:denied"}, r.calledOutcomes(t))

	cf = r.needConfirm(t, "send", input)
	r.now = r.now.Add(confirmTTL + time.Second)
	_, err = r.confirm(cf.ConfirmID, DecisionOnce)
	mustErrorIs(t, err, ErrNotFound, "a confirm after the TTL")

	cf = r.needConfirm(t, "send", input)
	_, err = r.s.SetAccess(ctx, r.id, SetAccessOpts{Connection: "db", Operation: "send", State: AccessDenied})
	mustNoErr(t, err)
	_, err = r.confirm(cf.ConfirmID, DecisionOnce)
	mustErrorIs(t, err, ErrNotAllowed, "a denial of the access between the call and the answer")
}

func TestBridgeConfirmLimit(t *testing.T) {
	t.Parallel()
	r := newBridgeRig(t, nil, user, accessManifest)
	first := r.needConfirm(t, "send", nil)
	for i := range maxConfirms {
		r.now = r.now.Add(time.Millisecond)
		r.s.lim = limiter{} // the rate limit is not under test
		r.needConfirm(t, "send", map[string]any{"i": i})
	}
	_, err := r.confirm(first.ConfirmID, DecisionOnce)
	mustErrorIs(t, err, ErrNotFound, "the oldest confirm goes when an artifact holds more than %d", maxConfirms)
}

func TestBridgeWriteRateLimit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("per minute", func(t *testing.T) {
		t.Parallel()
		r := newBridgeRig(t, nil, user, accessManifest)
		_, err := r.s.SetAccess(ctx, r.id, SetAccessOpts{Connection: "db", Operation: "send", Mode: ModeAllow})
		mustNoErr(t, err)
		for range writesPerMinute {
			_, err := r.call(t, "send", nil)
			mustNoErr(t, err)
		}
		_, err = r.call(t, "send", nil)
		var rl *RateLimitError
		mustErrorAs(t, err, &rl)
		expectTrue(t, rl.RetryAfter > 0, "retry after %s", rl.RetryAfter)
		_, err = r.call(t, "query", nil)
		mustNoErr(t, err, "reads have their own limit")
		r.now = r.now.Add(time.Minute + time.Second)
		_, err = r.call(t, "send", nil)
		mustNoErr(t, err)
	})

	t.Run("denials", func(t *testing.T) {
		t.Parallel()
		r := newBridgeRig(t, nil, user, accessManifest)
		for range denyLimit {
			cf := r.needConfirm(t, "send", nil)
			_, err := r.confirm(cf.ConfirmID, DecisionDeny)
			mustErrorIs(t, err, ErrDenied)
		}
		_, err := r.call(t, "send", nil)
		var rl *RateLimitError
		mustErrorAs(t, err, &rl)
		expectTrue(t, math.Abs(denyOff.Seconds()-rl.RetryAfter.Seconds()) <= 1, "retry after %s, want about %s", rl.RetryAfter, denyOff)
		_, err = r.call(t, "query", nil)
		mustNoErr(t, err, "reads still pass")
		r.now = r.now.Add(denyOff + time.Second)
		r.needConfirm(t, "send", nil)
	})
}

func TestLimiterWindows(t *testing.T) {
	t.Parallel()
	var l limiter
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	rules := []rate{{2, time.Minute}, {3, time.Hour}}
	mustNoErr(t, l.allow("k", now, rules...))
	mustNoErr(t, l.allow("k", now.Add(time.Second), rules...))
	var rl *RateLimitError
	mustErrorAs(t, l.allow("k", now.Add(2*time.Second), rules...), &rl)
	expectEqual(t, 58*time.Second, rl.RetryAfter)
	mustNoErr(t, l.allow("k", now.Add(61*time.Second), rules...))
	mustErrorAs(t, l.allow("k", now.Add(2*time.Minute), rules...), &rl, "the hour rule")
	mustNoErr(t, l.allow("other", now, rules...), "keys are separate")
}

func TestBridgeCallerIsOwner(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		origin Origin
		jobs   Jobs
		want   workspaces.Sender
	}{
		{"agent", Origin{Kind: OriginUser, OwnerKind: OwnerAgent, OwnerID: "agent1"}, fakeJobs{row: workspaces.JobRow{Name: "research"}},
			workspaces.Sender{Kind: workspaces.SenderAgent, Agent: "research"}},
		{"job", Origin{Kind: OriginUser, OwnerKind: OwnerJob, OwnerID: "job1"}, fakeJobs{row: workspaces.JobRow{Name: "research/daily", OwnerName: "research"}},
			workspaces.Sender{Kind: workspaces.SenderJob, Agent: "research", Job: "research/daily"}},
		{"assistant", user, nil, workspaces.Sender{Kind: workspaces.SenderAssistant}},
		{"owner gone", Origin{Kind: OriginUser, OwnerKind: OwnerAgent, OwnerID: "agent1"}, nil, workspaces.Sender{Kind: workspaces.SenderAgent}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newBridgeRig(t, c.jobs, c.origin, accessManifest)
			_, err := r.call(t, "query", nil)
			mustNoErr(t, err)
			got := r.ops.last()
			expectEqual(t, &connectors.ArtifactCaller{ID: r.id, Version: 1, Viewer: "owner"}, got.Artifact)
			expectEqual(t, c.want, got.Caller.Sender)
			expectEqual(t, "ws1", got.Workspace)
			expectEqual(t, "db", got.Connection)
		})
	}
}

type fakeModel struct {
	mu     sync.Mutex
	asks   []ModelAsk
	answer ModelAnswer
	err    error
}

func (f *fakeModel) Ask(_ context.Context, o ModelAsk) (ModelAnswer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asks = append(f.asks, o)
	return f.answer, f.err
}

func TestBridgeAsk(t *testing.T) {
	t.Parallel()
	const askManifest = `{"entry":"index.html","capabilities":{"ask":{}}}`
	agent := Origin{Kind: OriginUser, OwnerKind: OwnerAgent, OwnerID: "agent1"}
	newRig := func(t *testing.T, m *fakeModel) *bridgeRig {
		r := newBridgeRig(t, fakeJobs{row: workspaces.JobRow{Name: "research"}}, agent, askManifest)
		r.b = r.s.Bridge(bridgeOps{r.ops}, m)
		r.s.cfg.AskDailyTokens = 100
		return r
	}
	ask := func(r *bridgeRig, args AskArgs) (Response, error) {
		raw, err := json.Marshal(args)
		mustNoErr(t, err)
		return r.request(CapAsk, "ask", raw)
	}

	t.Run("text", func(t *testing.T) {
		t.Parallel()
		m := &fakeModel{answer: ModelAnswer{Text: "Deal 7 is at risk.", Tokens: 10, TookMS: 120}}
		r := newRig(t, m)
		res, err := ask(r, AskArgs{Prompt: "Which deal?", Data: json.RawMessage(`{"deals":[7]}`)})
		mustNoErr(t, err)
		expectEqual(t, AskReply{Text: "Deal 7 is at risk.", TookMS: 120}, resultOf[AskReply](t, res))
		expectEqual(t, ModelAsk{Workspace: "ws1", Owner: "research", Prompt: "Which deal?", Data: json.RawMessage(`{"deals":[7]}`), Format: AskText}, m.asks[0])
	})

	t.Run("json", func(t *testing.T) {
		t.Parallel()
		for name, ans := range map[string]ModelAnswer{
			"json field": {JSON: json.RawMessage(`["5521"]`)},
			"text":       {Text: `["5521"]`},
			"fence":      {Text: "```json\n[\"5521\"]\n```"},
		} {
			r := newRig(t, &fakeModel{answer: ans})
			res, err := ask(r, AskArgs{Prompt: "Which?", Format: AskJSON})
			mustNoErr(t, err, name)
			reply := resultOf[AskReply](t, res)
			expectJSONEq(t, `["5521"]`, string(reply.JSON), name)
			expectTrue(t, reply.Text == "", "%s: text %q", name, reply.Text)
		}
	})

	t.Run("answer is not json", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, &fakeModel{answer: ModelAnswer{Text: "I think deal 7."}})
		_, err := ask(r, AskArgs{Prompt: "Which?", Format: AskJSON})
		var me *ModelError
		mustErrorAs(t, err, &me)
	})

	t.Run("model fails", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, &fakeModel{err: errors.New("exit status 1")})
		_, err := ask(r, AskArgs{Prompt: "Which?"})
		var me *ModelError
		mustErrorAs(t, err, &me)
		r = newRig(t, &fakeModel{err: fmt.Errorf("%w: harness x is not installed", ErrUnavailable)})
		_, err = ask(r, AskArgs{Prompt: "Which?"})
		mustErrorIs(t, err, ErrUnavailable)
		r = newRig(t, nil)
		r.b = r.s.Bridge(bridgeOps{r.ops}, nil)
		_, err = ask(r, AskArgs{Prompt: "Which?"})
		mustErrorIs(t, err, ErrUnavailable, "no model is bound")
	})

	t.Run("invalid", func(t *testing.T) {
		t.Parallel()
		m := &fakeModel{}
		r := newRig(t, m)
		var inv *InvalidError
		_, err := ask(r, AskArgs{Prompt: "  "})
		mustErrorAs(t, err, &inv)
		_, err = ask(r, AskArgs{Prompt: "x", Format: "xml"})
		mustErrorAs(t, err, &inv)
		_, err = r.request(CapAsk, "other", nil)
		mustErrorAs(t, err, &inv)
		var lim *LimitError
		_, err = ask(r, AskArgs{Prompt: strings.Repeat("x", MaxAskBytes+1)})
		mustErrorAs(t, err, &lim)
		expectTrue(t, len(m.asks) == 0, "the model got %d asks", len(m.asks))
	})

	t.Run("per minute", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, &fakeModel{answer: ModelAnswer{Text: "ok"}})
		for range askPerMinute {
			_, err := ask(r, AskArgs{Prompt: "x"})
			mustNoErr(t, err)
		}
		var rl *RateLimitError
		_, err := ask(r, AskArgs{Prompt: "x"})
		mustErrorAs(t, err, &rl)
		r.now = r.now.Add(time.Minute + time.Second)
		_, err = ask(r, AskArgs{Prompt: "x"})
		mustNoErr(t, err)
	})

	t.Run("daily cap", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, &fakeModel{answer: ModelAnswer{Text: "ok", Tokens: 60}})
		for range 2 {
			_, err := ask(r, AskArgs{Prompt: "x"})
			mustNoErr(t, err)
		}
		var rl *RateLimitError
		_, err := ask(r, AskArgs{Prompt: "x"})
		mustErrorAs(t, err, &rl)
		expectEqual(t, 12*time.Hour, rl.RetryAfter)
		r.now = r.now.Add(12*time.Hour + time.Second)
		_, err = ask(r, AskArgs{Prompt: "x"})
		mustNoErr(t, err, "a new day starts with no usage")
	})
}

// bridgeOps is fakeSources with the gate of an operation in state ask: the
// send operation needs the confirmation of the person.
type bridgeOps struct{ *fakeSources }

func (f bridgeOps) Call(ctx context.Context, c connectors.CallOpts) (connectors.CallResult, error) {
	if c.Operation == "send" && c.Artifact != nil && !c.Artifact.Confirmed {
		f.record(c)
		return connectors.CallResult{}, &connectors.ConfirmError{Operation: "send", Title: "Allow DB: Send message?", Summary: "A page wants to send", Target: "t"}
	}
	return f.fakeSources.Call(ctx, c)
}

func (f *fakeSources) record(c connectors.CallOpts) {
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
}

func (f *fakeSources) last() connectors.CallOpts {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[len(f.calls)-1]
}

func (f *fakeSources) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// bridgeRig is a service with one allowed app and a bridge over bridgeOps.
type bridgeRig struct {
	s   *Service
	b   *Bridge
	ops *fakeSources
	id  string
	now time.Time
}

func TestBridgeSaveAs(t *testing.T) {
	t.Parallel()
	const manifest = `{"entry":"index.html","capabilities":{"data":{},"connectors":{"read":[{"connection":"db","operation":"query"}]}},
"datasets":{"notes":{"write":true},"plain":{}}}`
	r := newBridgeRig(t, nil, user, manifest)
	save := func(as string) error {
		raw, err := json.Marshal(ConnectorsCallArgs{Connection: "db", Operation: "query", SaveAs: as})
		mustNoErr(t, err)
		_, err = r.request(CapConnectors, "call", raw)
		return err
	}

	mustNoErr(t, save("notes"))
	dv, err := r.s.DatasetVersions(context.Background(), r.id, "notes", 10)
	mustNoErr(t, err)
	expectEqual(t, 1, len(dv))
	expectEqual(t, int64(1), dv[0].Rows)
	expectEqual(t, "page", dv[0].Actor)

	// The check runs before the operation: a bad name makes no call.
	calls := len(r.ops.calls)
	var nd *NotDeclaredError
	mustErrorAs(t, save("plain"), &nd)
	mustErrorAs(t, save("nope"), &nd)
	expectEqual(t, calls, len(r.ops.calls))
}

func newBridgeRig(t *testing.T, jobs Jobs, o Origin, manifest string) *bridgeRig {
	t.Helper()
	src := &fakeSources{}
	r := &bridgeRig{ops: src, now: time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)}
	r.s = newTestService(t, nil, jobs).WithOperations(src).WithAlerts(&fakeAlerts{})
	r.s.now = func() time.Time { return r.now }
	v, err := putApp(t, r.s, o, manifest)
	mustNoErr(t, err)
	r.id = v.ArtifactID
	r.b = r.s.Bridge(bridgeOps{src}, nil)
	return r
}

var user = Origin{Kind: OriginUser, OwnerKind: OwnerAssistant} //nolint:gochecknoglobals // test value

func (r *bridgeRig) token(id string, expires time.Time) string {
	return r.s.linker.Mint(Cap{ArtifactID: id, N: 1, Viewer: "owner", Expires: expires})
}

func (r *bridgeRig) call(t *testing.T, op string, input map[string]any) (Response, error) {
	t.Helper()
	args, err := json.Marshal(ConnectorsCallArgs{Connection: "db", Operation: op, Input: input, Display: &Display{Subject: "Acme"}})
	mustNoErr(t, err)
	return r.request(CapConnectors, "call", args)
}

// appBridge makes a bridge for one request of a page of the app on the app
// address, as the listener makes one. It shares the operations and the model
// of the rig.
func (r *bridgeRig) appBridge() *Bridge { return r.s.Bridge(r.b.ops, r.b.model) }

// appPage is the page of the app on the app address for v.
func (r *bridgeRig) appPage(v AppViewer) AppPage {
	return AppPage{ArtifactID: r.id, N: 1, Viewer: v}
}

// appHello sends the hello of the page of the app for v.
func (r *bridgeRig) appHello(v AppViewer) (Ready, error) {
	return r.appBridge().AppHello(context.Background(), r.appPage(v),
		BridgeCall{Hello: &Hello{V: Protocol, Type: FrameHello, Runtime: "trebi.js/1"}})
}

// appRequest sends one request of the page of the app for v.
func (r *bridgeRig) appRequest(t *testing.T, v AppViewer, c Capability, method string, args any) (Response, error) {
	t.Helper()
	var raw json.RawMessage
	if args != nil {
		var err error
		if raw, err = json.Marshal(args); err != nil {
			t.Fatal(err)
		}
	}
	return r.appBridge().AppCall(context.Background(), r.appPage(v), BridgeCall{
		Request: &Request{V: Protocol, Type: FrameRequest, ID: "c1", Capability: c, Method: method, Args: raw}})
}

func (r *bridgeRig) request(c Capability, method string, args json.RawMessage) (Response, error) {
	return r.b.Call(context.Background(), r.id, BridgeCall{Cap: r.token(r.id, time.Now().Add(time.Hour)),
		Request: &Request{V: Protocol, Type: FrameRequest, ID: "c1", Capability: c, Method: method, Args: args}})
}

func (r *bridgeRig) confirm(id, decision string) (Response, error) {
	return r.b.Confirm(context.Background(), r.id, ConfirmCall{Cap: r.token(r.id, time.Now().Add(time.Hour)), ConfirmID: id, Decision: decision})
}

// needConfirm calls op and returns the confirm that the daemon keeps.
func (r *bridgeRig) needConfirm(t *testing.T, op string, input map[string]any) Confirm {
	t.Helper()
	_, err := r.call(t, op, input)
	var need *ConfirmRequiredError
	mustErrorAs(t, err, &need)
	return need.Confirm
}

func (r *bridgeRig) calledOutcomes(t *testing.T) []string {
	t.Helper()
	evs, err := r.s.st.ListBus(context.Background(), 0, []string{"artifact.called"}, 100)
	mustNoErr(t, err)
	var out []string
	for _, ev := range evs {
		var a struct {
			Outcome   string `json:"outcome"`
			Operation string `json:"operation"`
		}
		mustNoErr(t, json.Unmarshal(ev.Attrs, &a))
		out = append(out, a.Operation+":"+a.Outcome)
	}
	return out
}

func note(msg []any) string {
	switch len(msg) {
	case 0:
		return ""
	case 1:
		return ": " + fmt.Sprint(msg[0])
	}
	return ": " + fmt.Sprintf(fmt.Sprint(msg[0]), msg[1:]...)
}

func mustNoErr(t *testing.T, err error, msg ...any) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error%s: %v", note(msg), err)
	}
}

func mustErrorAs(t *testing.T, err error, target any, msg ...any) {
	t.Helper()
	if !errors.As(err, target) {
		t.Fatalf("error %v is not %T%s", err, target, note(msg))
	}
}

func mustErrorIs(t *testing.T, err, target error, msg ...any) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("error %v is not %v%s", err, target, note(msg))
	}
}

func expectEqual(t *testing.T, want, got any, msg ...any) {
	t.Helper()
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("got %+v, want %+v%s", got, want, note(msg))
	}
}

func expectTrue(t *testing.T, ok bool, msg ...any) {
	t.Helper()
	if !ok {
		t.Fatalf("condition is false%s", note(msg))
	}
}

func expectJSONEq(t *testing.T, want, got string, msg ...any) {
	t.Helper()
	var w, g any
	mustNoErr(t, json.Unmarshal([]byte(want), &w), msg...)
	mustNoErr(t, json.Unmarshal([]byte(got), &g), msg...)
	expectEqual(t, w, g, msg...)
}

// fakeChats is the chats of the apps: it keeps the viewer of the last call.
type fakeChats struct{ viewer string }

func (f *fakeChats) Call(_ context.Context, p AppPage, _ string, _ json.RawMessage) (any, error) {
	f.viewer = p.Viewer.ID()
	return struct{}{}, nil
}

func TestBridgeChatCapability(t *testing.T) {
	t.Parallel()
	const manifest = `{"schema":"trebi-app/1","kind":"app","title":"Talk","entry":"index.html","capabilities":{"chat":{"options":[{"harness":"claude"}]}}}`
	r := newBridgeRig(t, nil, user, manifest)
	var nd *NotDeclaredError
	_, err := r.request(CapChat, core.ChatThreads, nil)
	mustErrorAs(t, err, &nd)
	_, err = r.appRequest(t, AppViewer{}, CapChat, core.ChatThreads, nil)
	mustErrorIs(t, err, ErrUnavailable)

	chats := &fakeChats{}
	_, err = r.appBridge().WithChat(chats).AppCall(context.Background(), r.appPage(AppViewer{Login: "emma@x"}), BridgeCall{
		Request: &Request{V: Protocol, Type: FrameRequest, ID: "c1", Capability: CapChat, Method: core.ChatThreads}})
	mustNoErr(t, err)
	expectEqual(t, "tailnet:emma@x", chats.viewer)
}
