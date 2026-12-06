package api_test

import (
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
)

const shareManifest = `{"entry":"index.html","capabilities":{"data":{},"ask":{}},"datasets":{"deals":{"write":true},"plain":{}}}`

func TestArtifactShareRoutes(t *testing.T) {
	e, cloud, wsID, id := shareAPI(t, shareManifest)
	path := "/v1/artifacts/" + id + "/share"

	if code, m := e.do(t, http.MethodGet, path, nil); code != 404 {
		t.Fatalf("get with no share: %d %v", code, m)
	}
	if code, m := e.do(t, http.MethodPut, path, map[string]any{"password": "short"}); code != 422 || errCode(m) != "invalid" {
		t.Fatalf("short password: %d %v", code, m)
	}
	cloud.SetGrant(true, false)
	code, m := e.do(t, http.MethodPut, path, map[string]any{"password": "correct horse"})
	if code != 402 || errCode(m) != "plan_required" || errDetails(m)["feature"] != "hosted_shares" || errDetails(m)["link"] != "/settings/cloud" {
		t.Fatalf("no grant: %d %v", code, m)
	}
	cloud.SetGrant(false, false)
	if code, m = e.do(t, http.MethodPut, path, map[string]any{"password": "correct horse"}); code != 409 || errCode(m) != "not_linked" {
		t.Fatalf("not linked: %d %v", code, m)
	}
	cloud.SetGrant(true, true)

	code, m = e.do(t, http.MethodPut, path, map[string]any{"password": "correct horse", "expires_at": "2099-01-01T00:00:00Z"})
	if code != 201 || m["state"] != "active" || m["url"] != "https://share.example/s/shr_1" || m["revision"] != float64(1) {
		t.Fatalf("share: %d %v", code, m)
	}
	if _, has := m["password"]; has || strings.Contains(fmt.Sprint(m), "correct horse") {
		t.Fatalf("the response has the password: %v", m)
	}
	if code, m = e.do(t, http.MethodPut, path, map[string]any{"password": "correct horse"}); code != 409 || errCode(m) != "exists" {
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
	if code, m = e.do(t, http.MethodGet, path, nil); code != 200 || m["id"] != "shr_1" {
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
	body := map[string]any{"password": "correct horse"}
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
		map[string]any{"password": "correct horse", "data": "live", "actions": []string{"data:deals"}, "expires_at": "2099-01-01T00:00:00Z"})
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

// shareAPI starts the API with a share service on a fake cloud.
func shareAPI(t *testing.T, manifest string) (e *emailAPIServer, cloud *sharetest.Cloud, wsID, id string) {
	t.Helper()
	e = startEmailAPI(t)
	cloud = sharetest.New()
	e.api.BindShares(artifacts.NewShares(e.st, e.api.ArtifactService(), cloud))
	wsPath := filepath.Join(t.TempDir(), "ws")
	if err := os.MkdirAll(filepath.Join(wsPath, "agents", "research"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(wsPath, "agents", "research", "AGENT.md"), "---\ndescription: Test agent.\n---\n\nResearch.\n")
	code, m := e.do(t, http.MethodPost, "/v1/workspaces", map[string]any{"path": wsPath, "name": "shares", "admins": []string{"ops@example.com"}})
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
