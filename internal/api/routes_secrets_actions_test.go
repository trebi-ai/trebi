package api_test

import (
	"os"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/assistant"
	"github.com/trebi-ai/trebi/internal/home"
)

func errMessage(body map[string]any) string {
	e, _ := body["error"].(map[string]any)
	m, _ := e["message"].(string)
	return m
}

func TestSecretPutOff403(t *testing.T) {
	s := newRequestStack(t)
	_, token := s.launch(t)
	defer s.endTurn(t)

	code, body, _ := doJSONHeader(t, "DELETE", s.base+"/v1/secrets/OFF_KEY?confirm=1", nil, token)
	if code != 403 || errCode(body) != "secret_action_off" || !strings.Contains(errMessage(body), "does not let agents delete secrets") {
		t.Fatalf("delete: %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "PUT", s.base+"/v1/secrets/sources/trebi/actions/set", map[string]any{"state": "off"}); code != 200 {
		t.Fatalf("set off: %d %v", code, body)
	}
	code, body, _ = doJSONHeader(t, "PUT", s.base+"/v1/secrets/OFF_KEY", map[string]any{"value": "never-stored"}, token)
	if code != 403 || errCode(body) != "secret_action_off" || !strings.Contains(errMessage(body), "call secret request") {
		t.Fatalf("put: %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "GET", s.base+"/v1/secrets?query=OFF_KEY", nil); code != 200 || body["total"] != float64(0) {
		t.Fatalf("list: %d %v", code, body)
	}
}

func TestSecretPutAsk202(t *testing.T) {
	s := newRequestStack(t)
	_, token := s.launch(t)
	defer s.endTurn(t)
	const val = "ask-value-123"

	code, body, _ := doJSONHeader(t, "PUT", s.base+"/v1/secrets/ASK_KEY", map[string]any{"value": val}, token)
	id, _ := body["request_id"].(string)
	if code != 202 || body["state"] != "pending" || body["name"] != "ASK_KEY" || id == "" {
		t.Fatalf("put: %d %v", code, body)
	}
	fi, err := os.Stat(home.SecretsPendingDir() + "/" + id)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("pending file: %v %v", fi, err)
	}
	if code, body, _ = doJSON(t, "GET", s.base+"/v1/secrets?query=ASK_KEY", nil); body["total"] != float64(0) {
		t.Fatalf("saved before approval: %d %v", code, body)
	}
	// The run cannot answer its own approval.
	if code, _, _ = doJSONHeader(t, "POST", s.base+"/v1/requests/"+id+"/answer", answerAll(map[string]any{"decision": "approve"}, 0), token); code != 403 {
		t.Fatalf("run answer: %d", code)
	}
	code, body, _ = doJSON(t, "POST", s.base+"/v1/requests/"+id+"/answer", answerAll(map[string]any{"decision": "approve"}, 0))
	if code != 200 {
		t.Fatalf("approve: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "GET", s.base+"/v1/secrets?query=ASK_KEY", nil)
	if code != 200 || body["total"] != float64(1) {
		t.Fatalf("after approval: %d %v", code, body)
	}
	if _, err := os.Stat(home.SecretsPendingDir() + "/" + id); !os.IsNotExist(err) {
		t.Fatalf("pending file stays: %v", err)
	}
}

func TestSecretRequestFulfil(t *testing.T) {
	s := newRequestStack(t)
	_, token := s.launch(t)
	defer s.endTurn(t)

	code, body, _ := doJSONHeader(t, "POST", s.base+"/v1/secrets/requests", map[string]any{"name": "API_KEY", "reason": "to call the API"}, token)
	id, _ := body["request_id"].(string)
	if code != 201 || body["state"] != "waiting" || id == "" {
		t.Fatalf("request: %d %v", code, body)
	}
	// Answer refuses a submit on a secret form.
	code, body, _ = doJSON(t, "POST", s.base+"/v1/requests/"+id+"/answer", answerAll(map[string]any{"decision": "submit"}, 0))
	if code != 400 || errCode(body) != "validation" {
		t.Fatalf("submit via answer: %d %v", code, body)
	}
	// The agent cannot answer.
	if code, _, _ = doJSONHeader(t, "PUT", s.base+"/v1/secrets/API_KEY", map[string]any{"value": "x", "request_id": id}, token); code != 403 {
		t.Fatalf("agent fulfil: %d", code)
	}
	if code, body, _ = doJSON(t, "PUT", s.base+"/v1/secrets/API_KEY", map[string]any{"value": "typed-by-user", "request_id": id}); code != 200 {
		t.Fatalf("fulfil: %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "GET", s.base+"/v1/requests/"+id, nil); body["status"] != "answered" {
		t.Fatalf("status: %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "PUT", s.base+"/v1/secrets/API_KEY", map[string]any{"value": "again", "request_id": id}); code != 409 {
		t.Fatalf("closed: %d %v", code, body)
	}
}

func TestSecretActionStateUserOnly(t *testing.T) {
	s := newRequestStack(t)
	_, token := s.launch(t)
	defer s.endTurn(t)

	code, body, _ := doJSONHeader(t, "PUT", s.base+"/v1/secrets/sources/trebi/actions/delete", map[string]any{"state": "on"}, token)
	if code != 403 || errMessage(body) != "only the user can change what agents can do" {
		t.Fatalf("agent: %d %v", code, body)
	}
	if code, _, _ = doJSONHeader(t, "PUT", s.base+"/v1/secrets/sources/trebi/folders", map[string]any{"folders": []string{}}, token); code != 403 {
		t.Fatalf("agent folders: %d", code)
	}
	if code, body, _ = doJSON(t, "PUT", s.base+"/v1/secrets/sources/trebi/actions/delete", map[string]any{"state": "ask"}); code != 200 {
		t.Fatalf("user: %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "PUT", s.base+"/v1/secrets/sources/trebi/actions/reveal", map[string]any{"state": "on"}); code != 400 || errCode(body) != "validation" {
		t.Fatalf("fixed: %d %v", code, body)
	}
	code, body, _ = doJSONHeader(t, "GET", s.base+"/v1/secrets/sources/trebi/actions", nil, token)
	list, _ := body["actions"].([]any)
	if code != 200 || len(list) != 7 {
		t.Fatalf("actions: %d %v", code, body)
	}
	for _, a := range list {
		m := a.(map[string]any)
		if m["action"] == "delete" && m["state"] != "ask" {
			t.Fatalf("delete state: %v", m)
		}
	}
}

func assistantToken(t *testing.T, s *requestStack) string {
	t.Helper()
	code, conv, _ := doJSON(t, "POST", s.base+"/v1/conversations", map[string]any{"workspace": s.wsID, "origin_channel": "cli", "harness": "fake"})
	if code != 201 {
		t.Fatalf("conversation %d %v", code, conv)
	}
	convID, _ := conv["id"].(string)
	tok, hash, err := assistant.MintSessionToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.srv.AssistantStore().Update(t.Context(), convID, func(r *assistant.Record) {
		r.ActorTokenHash = hash
		r.Status = assistant.StatusRunning
	}); err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestSecretRequestAssistantLink(t *testing.T) {
	s := newRequestStack(t)
	tok := assistantToken(t, s)
	code, body, _ := doJSONHeader(t, "POST", s.base+"/v1/secrets/requests", map[string]any{"name": "API_KEY", "reason": "why"}, tok)
	if code != 403 || errDetails(body)["link"] != "/settings/secrets?add=API_KEY" || !strings.Contains(errMessage(body), "Settings › Secrets") {
		t.Fatalf("request: %d %v", code, body)
	}
	code, body, _ = doJSONHeader(t, "PUT", s.base+"/v1/secrets/NEW_KEY", map[string]any{"value": "v"}, tok)
	if code != 403 || errDetails(body)["link"] != "/settings/secrets?add=NEW_KEY" {
		t.Fatalf("put: %d %v", code, body)
	}
}

func TestSecretRequestFree402(t *testing.T) {
	s := newRequestStack(t, "backup")
	_, token := s.launch(t)
	defer s.endTurn(t)
	code, body, _ := doJSONHeader(t, "POST", s.base+"/v1/secrets/requests", map[string]any{"name": "API_KEY", "reason": "why"}, token)
	if code != 402 || errCode(body) != "plan_required" || !strings.Contains(errMessage(body), "Settings › Secrets") {
		t.Fatalf("request: %d %v", code, body)
	}
	code, body, _ = doJSONHeader(t, "PUT", s.base+"/v1/secrets/NEW_KEY", map[string]any{"value": "v"}, token)
	if code != 402 || errCode(body) != "plan_required" {
		t.Fatalf("ask put: %d %v", code, body)
	}
}
