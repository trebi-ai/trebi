package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/artifacts/sharetest"
	"github.com/trebi-ai/trebi/internal/assistant"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/secrets"
)

const shareManifest = `{"entry":"index.html","capabilities":{"data":{},"ask":{}},"datasets":{"deals":{"write":true},"plain":{}}}`

func TestArtifactShareRoutes(t *testing.T) {
	e, cloud, wsID, id := shareAPI(t, shareManifest)
	path := "/v1/artifacts/" + id + "/share"

	if code, m := e.do(t, http.MethodGet, path, nil); code != 404 {
		t.Fatalf("get with no share: %d %v", code, m)
	}
	if code, m := e.do(t, http.MethodPut, path, map[string]any{"access": "password", "password": "short"}); code != 422 || errCode(m) != "invalid" {
		t.Fatalf("short password: %d %v", code, m)
	}
	if code, m := e.do(t, http.MethodPut, path, map[string]any{"password": "correct horse"}); code != 422 || !strings.Contains(fmt.Sprint(m), "access") {
		t.Fatalf("no access: %d %v", code, m)
	}
	if code, m := e.do(t, http.MethodPut, path, map[string]any{"access": "public", "actions": []string{"data:deals"}}); code != 422 ||
		!strings.Contains(fmt.Sprint(m), "actions") {
		t.Fatalf("public with actions: %d %v", code, m)
	}
	cloud.SetGrant(true, false)
	code, m := e.do(t, http.MethodPut, path, map[string]any{"access": "password", "password": "correct horse"})
	if code != 402 || errCode(m) != "plan_required" || errDetails(m)["feature"] != "hosted_shares" || errDetails(m)["link"] != "/settings/cloud" {
		t.Fatalf("no grant: %d %v", code, m)
	}
	cloud.SetGrant(false, false)
	if code, m = e.do(t, http.MethodPut, path, map[string]any{"access": "password", "password": "correct horse"}); code != 409 || errCode(m) != "not_linked" {
		t.Fatalf("not linked: %d %v", code, m)
	}
	cloud.SetGrant(true, true)
	e.api.BindShares(artifacts.NewShares(e.st, e.api.ArtifactService(), cloud).WithGate(blockedGate{}))
	code, m = e.do(t, http.MethodPut, path, map[string]any{"access": "public"})
	if d := errDetails(m); code != 409 || errCode(m) != "review_required" || d["version"] != float64(1) || d["state"] != "blocked" || d["reason"] != "" || d["high"] != float64(2) {
		t.Fatalf("a serious problem: %d %v", code, m)
	}
	e.api.BindShares(artifacts.NewShares(e.st, e.api.ArtifactService(), cloud))

	code, m = e.do(t, http.MethodPut, path, map[string]any{"access": "password", "password": "correct horse", "expires_at": "2099-01-01T00:00:00Z"})
	if code != 201 || m["state"] != "active" || m["url"] != "https://share.example/s/shr_1" || m["revision"] != float64(1) {
		t.Fatalf("share: %d %v", code, m)
	}
	if _, has := m["password"]; has || strings.Contains(fmt.Sprint(m), "correct horse") {
		t.Fatalf("the response has the password: %v", m)
	}
	if code, m = e.do(t, http.MethodPut, path, map[string]any{"access": "password", "password": "correct horse"}); code != 409 || errCode(m) != "exists" {
		t.Fatalf("share twice: %d %v", code, m)
	}

	req, _ := http.NewRequest(http.MethodPatch, e.base+path, strings.NewReader(`{"data":"live"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("If-Match", "9")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 412 {
		t.Fatalf("stale revision: %d", resp.StatusCode)
	}
	if code, m = e.do(t, http.MethodPatch, path, map[string]any{"data": "live", "actions": []string{"data:deals"}}); code != 200 ||
		m["data"] != "live" || fmt.Sprint(m["actions"]) != "[data:deals]" || m["revision"] != float64(2) {
		t.Fatalf("patch: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodPatch, path, map[string]any{"actions": []string{"data:nope"}}); code != 422 {
		t.Fatalf("patch with an unknown action: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodPost, path+"/sync", nil); code != 200 || m["state"] != "active" {
		t.Fatalf("sync: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodGet, path, nil); code != 200 || m["id"] != "shr_1" || m["access"] != "password" {
		t.Fatalf("get: %d %v", code, m)
	}

	token := "share-token-00000000000000000000000"
	insertAgentCaller(t, e.st, wsID, "research", token, "running")
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		if code, m = doScoped(t, method, e.base+path, token, map[string]any{}); code != 403 {
			t.Fatalf("%s from a run: %d %v", method, code, m)
		}
	}
	if code, m = doScoped(t, http.MethodPost, e.base+path+"/sync", token, nil); code != 403 {
		t.Fatalf("sync from a run: %d %v", code, m)
	}

	if code, m = e.do(t, http.MethodDelete, path, nil); code != 400 || errDetails(m)["confirm_required"] != true {
		t.Fatalf("stop with no confirm: %d %v", code, m)
	}
	cloud.SetDeleteErr(errors.New("offline"))
	if code, m = e.do(t, http.MethodDelete, path+"?confirm=1", nil); code != 202 || m["state"] != "stopping" || m["url"] != nil {
		t.Fatalf("stop while offline: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodDelete, "/v1/artifacts/"+id+"?confirm=1", nil); code != 409 || errCode(m) != "conflict" {
		t.Fatalf("delete the artifact while the share stops: %d %v", code, m)
	}
	cloud.SetDeleteErr(nil)
	if code, _ = e.do(t, http.MethodDelete, path+"?confirm=1", nil); code != 204 {
		t.Fatalf("stop: %d", code)
	}
	if code, m = e.do(t, http.MethodGet, path, nil); code != 404 {
		t.Fatalf("get after stop: %d %v", code, m)
	}
}

// TestArtifactShareAssistantConfirm checks that an assistant must repeat a
// change of a share with confirm=1, and that the MCP tool reaches the routes.
func TestArtifactShareAssistantConfirm(t *testing.T) {
	e, _, wsID, id := shareAPI(t, shareManifest)
	path := e.base + "/v1/artifacts/" + id + "/share"
	tok := shareAssistantToken(t, e, wsID)
	body := map[string]any{"access": "password", "password": "correct horse"}
	if code, m := doScoped(t, http.MethodPut, path, tok, body); code != 400 || errDetails(m)["confirm_required"] != true {
		t.Fatalf("assistant share with no confirm: %d %v", code, m)
	}
	if code, m := doScoped(t, http.MethodPut, path+"?confirm=1", tok, body); code != 201 || m["state"] != "active" {
		t.Fatalf("assistant share with confirm: %d %v", code, m)
	}
	if code, m := doScoped(t, http.MethodPatch, path, tok, map[string]any{"data": "live"}); code != 400 || errDetails(m)["confirm_required"] != true {
		t.Fatalf("assistant patch with no confirm: %d %v", code, m)
	}
	if code, m := doScoped(t, http.MethodGet, path, tok, nil); code != 200 || m["id"] != "shr_1" {
		t.Fatalf("assistant read: %d %v", code, m)
	}

	_, text := mcpCall(t, mcpSession(t, e.base), "artifact", "share_get", map[string]any{"artifact": id})
	if !strings.Contains(text, `"shr_1"`) || strings.Contains(text, "correct horse") {
		t.Fatalf("share_get: %s", text)
	}
}

func TestServeShareCall(t *testing.T) {
	e, _, _, id := shareAPI(t, shareManifest)
	ctx := t.Context()
	code, m := e.do(t, http.MethodPut, "/v1/artifacts/"+id+"/share",
		map[string]any{"access": "password", "password": "correct horse", "data": "live", "actions": []string{"data:deals"}, "expires_at": "2099-01-01T00:00:00Z"})
	if code != 201 {
		t.Fatalf("share: %d %v", code, m)
	}
	call := func(shareID string, version int, capability, method string, args map[string]any) cloudlink.ShareResult {
		raw, err := json.Marshal(map[string]any{"v": "trebi-artifact/1", "type": "request", "id": "r1", "capability": capability, "method": method, "args": args})
		if err != nil {
			t.Fatal(err)
		}
		return e.api.ServeShareCall(ctx, cloudlink.ShareCall{V: 1, Type: "share_call", ID: "c1", ShareID: shareID, ArtifactID: id, Version: version, Call: raw})
	}
	frame := func(res cloudlink.ShareResult) (typ, code string) {
		t.Helper()
		var f struct {
			Type  string `json:"type"`
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal(res.Result, &f); err != nil {
			t.Fatalf("result %s: %v", res.Result, err)
		}
		return f.Type, f.Error.Code
	}
	refused := func(res cloudlink.ShareResult, want string) {
		t.Helper()
		if res.Status != cloudlink.ShareRefused || res.Error == nil || res.Error.Code != want {
			t.Fatalf("want refused %s, got %+v", want, res)
		}
	}

	res := call("shr_1", 1, "data", "data.list", map[string]any{})
	if typ, _ := frame(res); res.Status != cloudlink.ShareOK || typ != "response" {
		t.Fatalf("live read: %+v %s", res, res.Result)
	}
	append := map[string]any{"dataset": "deals", "columns": []string{"id", "amount"}, "rows": [][]string{{"a", "1"}}}
	res = call("shr_1", 1, "data", "data.append", append)
	if typ, _ := frame(res); res.Status != cloudlink.ShareOK || typ != "response" {
		t.Fatalf("picked write: %+v %s", res, res.Result)
	}
	refused(call("shr_1", 1, "data", "data.append", map[string]any{"dataset": "plain", "columns": []string{"id"}, "rows": [][]string{{"a"}}}), "not_picked")
	res = call("shr_1", 1, "ask", "ask.ask", map[string]any{"text": "hi"})
	if typ, code := frame(res); res.Status != cloudlink.ShareOK || typ != "error" || code != "not_allowed" {
		t.Fatalf("ask: %+v %s", res, res.Result)
	}
	res = call("shr_1", 1, "db", "db.get", map[string]any{"collection": "notes", "key": "a"})
	if typ, code := frame(res); res.Status != cloudlink.ShareOK || typ != "error" || code != "not_declared" {
		t.Fatalf("not declared: %+v %s", res, res.Result)
	}
	refused(call("shr_other", 1, "data", "data.list", map[string]any{}), "gone")
	refused(call("shr_1", 7, "data", "data.list", map[string]any{}), "stale_version")

	if _, err := e.st.DB().Exec(`UPDATE artifact_shares SET expires_at='2000-01-01T00:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	refused(call("shr_1", 1, "data", "data.list", map[string]any{}), "expired")
}

// TestSharePasswordRoutes checks the saved password routes, and a share that uses one.
func TestSharePasswordRoutes(t *testing.T) {
	e, cloud, wsID, id := shareAPI(t, shareManifest)
	if code, m := e.do(t, http.MethodGet, "/v1/share-passwords", nil); code != 200 || fmt.Sprint(m["items"]) != "[]" {
		t.Fatalf("empty list: %d %v", code, m)
	}
	code, m := e.do(t, http.MethodPost, "/v1/share-passwords", map[string]any{"name": "Clients"})
	if code != 201 || m["name"] != "Clients" || m["used_by"] != float64(0) || m["revision"] != float64(1) {
		t.Fatalf("add: %d %v", code, m)
	}
	pwID, _ := m["id"].(string)
	if _, has := m["password"]; has {
		t.Fatalf("add answers the value: %v", m)
	}
	if code, m = e.do(t, http.MethodPost, "/v1/share-passwords", map[string]any{"name": "clients", "password": "plum-orbit-carpet-41"}); code != 409 || errCode(m) != "conflict" {
		t.Fatalf("name taken: %d %v", code, m)
	}
	req, _ := http.NewRequest(http.MethodPost, e.base+"/v1/share-passwords/Clients/reveal", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var revealed map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&revealed)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "no-store" || len(strings.Split(revealed["password"], "-")) != 5 {
		t.Fatalf("reveal: %d %q %v", resp.StatusCode, resp.Header.Get("Cache-Control"), revealed)
	}
	if code, m = e.do(t, http.MethodGet, "/v1/share-passwords/generate", nil); code != 200 || len(strings.Split(fmt.Sprint(m["password"]), "-")) != 5 {
		t.Fatalf("generate: %d %v", code, m)
	}

	path := "/v1/artifacts/" + id + "/share"
	code, m = e.do(t, http.MethodPut, path, map[string]any{"access": "saved", "saved_password": "clients"})
	if code != 201 || m["access"] != "saved" || m["password_id"] != pwID || m["password_name"] != "Clients" {
		t.Fatalf("share with a saved password: %d %v", code, m)
	}
	if got := cloud.Creates()[0].Auth; got.Kind != "saved" || got.PasswordID != "pw_1" {
		t.Fatalf("cloud auth %+v", got)
	}
	if code, m = e.do(t, http.MethodDelete, "/v1/share-passwords/Clients", nil); code != 400 || errDetails(m)["confirm_required"] != true {
		t.Fatalf("delete with no confirm: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodDelete, "/v1/share-passwords/Clients?confirm=1", nil); code != 409 || errCode(m) != "in_use" || errDetails(m)["used_by"] != float64(1) {
		t.Fatalf("delete while used: %d %v", code, m)
	}
	code, m = e.do(t, http.MethodPatch, "/v1/share-passwords/"+pwID, map[string]any{"password": "fig-lamp-river-hill-07"})
	if code != 200 || m["password_version"] != float64(2) || m["revision"] != float64(2) {
		t.Fatalf("change: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodGet, path, nil); code != 200 || m["password_version"] != float64(2) {
		t.Fatalf("the share after the change: %d %v", code, m)
	}

	token := "share-token-00000000000000000000001"
	insertAgentCaller(t, e.st, wsID, "research", token, "running")
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/v1/share-passwords"}, {http.MethodPost, "/v1/share-passwords"}, {http.MethodGet, "/v1/share-passwords/generate"},
		{http.MethodPatch, "/v1/share-passwords/Clients"}, {http.MethodPost, "/v1/share-passwords/Clients/reveal"},
	} {
		if code, m = doScoped(t, c.method, e.base+c.path, token, map[string]any{}); code != 403 {
			t.Fatalf("%s %s from a run: %d %v", c.method, c.path, code, m)
		}
	}

	tok := shareAssistantToken(t, e, wsID)
	if code, m = doScoped(t, http.MethodPatch, e.base+"/v1/share-passwords/Clients", tok, map[string]any{"password": "pear-moon-stone-wave-12"}); code != 400 ||
		errDetails(m)["confirm_required"] != true || !strings.Contains(fmt.Sprint(m), "1 shares") {
		t.Fatalf("assistant change with no confirm: %d %v", code, m)
	}
	if code, m = doScoped(t, http.MethodPatch, e.base+"/v1/share-passwords/Clients", tok, map[string]any{"name": "Customers"}); code != 200 || m["name"] != "Customers" {
		t.Fatalf("assistant rename: %d %v", code, m)
	}
	if code, m = doScoped(t, http.MethodPost, e.base+"/v1/share-passwords/Customers/reveal", tok, nil); code != 403 {
		t.Fatalf("assistant reveal: %d %v", code, m)
	}
	if code, m = doScoped(t, http.MethodDelete, e.base+"/v1/share-passwords/Customers", tok, nil); code != 400 || errDetails(m)["confirm_required"] != true {
		t.Fatalf("assistant delete with no confirm: %d %v", code, m)
	}

	if code, _ = e.do(t, http.MethodDelete, path+"?confirm=1", nil); code != 204 {
		t.Fatalf("stop: %d", code)
	}
	if code, m = e.do(t, http.MethodDelete, "/v1/share-passwords/Customers?confirm=1", nil); code != 204 {
		t.Fatalf("delete: %d %v", code, m)
	}
	if code, m = e.do(t, http.MethodGet, "/v1/share-passwords", nil); code != 200 || fmt.Sprint(m["items"]) != "[]" {
		t.Fatalf("list after delete: %d %v", code, m)
	}
}

// shareAssistantToken starts an assistant session in workspace wsID and returns its token.
func shareAssistantToken(t *testing.T, e *emailAPIServer, wsID string) string {
	t.Helper()
	code, conv := e.do(t, http.MethodPost, "/v1/conversations", map[string]any{"workspace": wsID, "origin_channel": "cli", "harness": "fake"})
	if code != 201 {
		t.Fatalf("conversation %d %v", code, conv)
	}
	tok, hash, err := assistant.MintSessionToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.api.AssistantStore().Update(t.Context(), conv["id"].(string), func(r *assistant.Record) {
		r.ActorTokenHash = hash
		r.Status = assistant.StatusRunning
	}); err != nil {
		t.Fatal(err)
	}
	return tok
}

// blockedGate finds two serious problems in each app.
type blockedGate struct{}

func (blockedGate) Cleared(context.Context, string, []artifacts.File) error {
	return &artifacts.NotReviewedError{State: artifacts.ReviewBlocked, High: 2}
}

// shareAPI starts the API with a share service on a fake cloud.
func shareAPI(t *testing.T, manifest string) (e *emailAPIServer, cloud *sharetest.Cloud, wsID, id string) {
	t.Helper()
	e = startEmailAPI(t)
	cloud = sharetest.New()
	shares := artifacts.NewShares(e.st, e.api.ArtifactService(), cloud)
	pws := artifacts.NewSharePasswords(shares, secrets.Dir(t.TempDir()))
	e.api.BindShares(shares.WithPasswords(pws))
	e.api.BindSharePasswords(pws)
	wsPath := filepath.Join(t.TempDir(), "ws")
	if err := os.MkdirAll(filepath.Join(wsPath, "agents", "research"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(wsPath, "agents", "research", "AGENT.md"), "---\ndescription: Test agent.\n---\n\nResearch.\n")
	code, m := e.do(t, http.MethodPost, "/v1/workspaces", map[string]any{"path": wsPath, "name": "shares", "people": adminPeople("ops@example.com")})
	if code != 201 {
		t.Fatalf("workspace %d %v", code, m)
	}
	wsID, _ = m["id"].(string)
	code, m = e.do(t, http.MethodPost, "/v1/artifacts", map[string]any{"workspace": wsID, "name": "board", "owner": "agent:research",
		"files": []any{map[string]any{"path": "index.html", "content": "<p>hi</p>"}, map[string]any{"path": "trebi.json", "content": manifest}}})
	if code != 201 {
		t.Fatalf("put: %d %v", code, m)
	}
	id, _ = m["artifact"].(map[string]any)["id"].(string)
	return e, cloud, wsID, id
}
