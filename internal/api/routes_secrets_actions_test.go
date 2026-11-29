package api_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/assistant"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/tools"
)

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

func errMessage(body map[string]any) string {
	e, _ := body["error"].(map[string]any)
	m, _ := e["message"].(string)
	return m
}

const execValue = "exec-value-12345"

func (s *requestStack) saveExecSecret(t *testing.T, name string) {
	t.Helper()
	if code, body, _ := doJSON(t, "PUT", s.base+"/v1/secrets/"+name, map[string]any{"value": execValue}); code != 200 {
		t.Fatalf("save: %d %v", code, body)
	}
}

func (s *requestStack) exec(t *testing.T, token string, names map[string]string) (int, map[string]any, http.Header) {
	t.Helper()
	body := map[string]any{"names": names, "reason": "deploy"}
	if token == "" {
		return doJSON(t, "POST", s.base+"/v1/secrets/exec", body)
	}
	return doJSONHeader(t, "POST", s.base+"/v1/secrets/exec", body, token)
}

func (s *requestStack) allowExec(t *testing.T, id, decision string) {
	t.Helper()
	if code, body, _ := doJSON(t, "POST", s.base+"/v1/requests/"+id+"/answer", answerAll(map[string]any{"decision": decision}, 0)); code != 200 {
		t.Fatalf("%s: %d %v", decision, code, body)
	}
}

func TestSecretExecAllowOnce(t *testing.T) {
	s := newRequestStack(t)
	runID, token := s.launch(t)
	defer s.endTurn(t)
	s.saveExecSecret(t, "EXEC_KEY")
	names := map[string]string{"TOK": "EXEC_KEY"}

	code, body, _ := s.exec(t, token, names)
	id, _ := body["request_id"].(string)
	if code != 202 || body["state"] != "pending" || id == "" || strings.Contains(fmt.Sprint(body), execValue) {
		t.Fatalf("pending: %d %v", code, body)
	}
	if code, body, _ = doJSONHeader(t, "GET", s.base+"/v1/secrets/exec/"+id, nil, token); code != 200 || body["state"] != "pending" {
		t.Fatalf("state: %d %v", code, body)
	}
	s.allowExec(t, id, "allow_once")
	if code, body, _ = doJSONHeader(t, "GET", s.base+"/v1/secrets/exec/"+id+"?wait_ms=2000", nil, token); code != 200 || body["state"] != "allowed" {
		t.Fatalf("state: %d %v", code, body)
	}
	if strings.Contains(fmt.Sprint(body), execValue) {
		t.Fatal("the state route returns a value")
	}
	code, body, h := s.exec(t, token, names)
	env, _ := body["env"].(map[string]any)
	if code != 200 || env["TOK"] != execValue || h.Get("Cache-Control") != "no-store" {
		t.Fatalf("exec: %d %v %v", code, body, h)
	}
	if got := s.srv.Runs().Redactor(runID).String("out " + execValue); strings.Contains(got, execValue) {
		t.Fatalf("not redacted: %q", got)
	}
	// The grant covered one command.
	if code, body, _ = s.exec(t, token, names); code != 202 || body["request_id"] == id {
		t.Fatalf("second exec: %d %v", code, body)
	}
	_, act, _ := doJSON(t, "GET", s.base+"/v1/secrets/activity?name=EXEC_KEY", nil)
	if raw := fmt.Sprint(act); !strings.Contains(raw, "kind:use") || !strings.Contains(raw, runID) || strings.Contains(raw, execValue) {
		t.Fatalf("activity: %v", act)
	}
}

func TestSecretExecAllowRunAndDecline(t *testing.T) {
	s := newRequestStack(t)
	_, token := s.launch(t)
	defer s.endTurn(t)
	s.saveExecSecret(t, "RUN_KEY")
	s.saveExecSecret(t, "NO_KEY")

	_, body, _ := s.exec(t, token, map[string]string{"A": "RUN_KEY"})
	s.allowExec(t, body["request_id"].(string), "allow_run")
	for range 2 {
		code, body, _ := s.exec(t, token, map[string]string{"A": "RUN_KEY"})
		if env, _ := body["env"].(map[string]any); code != 200 || env["A"] != execValue {
			t.Fatalf("run grant: %d %v", code, body)
		}
	}
	_, body, _ = s.exec(t, token, map[string]string{"A": "NO_KEY"})
	id := body["request_id"].(string)
	s.allowExec(t, id, "reject")
	if code, body, _ := doJSONHeader(t, "GET", s.base+"/v1/secrets/exec/"+id, nil, token); code != 200 || body["state"] != "declined" {
		t.Fatalf("declined: %d %v", code, body)
	}
}

func TestSecretExecRefusals(t *testing.T) {
	s := newRequestStack(t)
	_, token := s.launch(t)
	defer s.endTurn(t)
	s.saveExecSecret(t, "EXEC_KEY")
	names := map[string]string{"TOK": "EXEC_KEY"}

	// The user needs no request.
	if code, body, _ := s.exec(t, "", names); code != 200 || body["env"].(map[string]any)["TOK"] != execValue {
		t.Fatalf("user: %d %v", code, body)
	}
	// A forwarded call is not local.
	req, _ := http.NewRequest("POST", s.base+"/v1/secrets/exec", strings.NewReader(`{"names":{"TOK":"EXEC_KEY"}}`))
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 403 || !strings.Contains(string(raw), "secret exec works only on this machine") || strings.Contains(string(raw), execValue) {
		t.Fatalf("forwarded: %d %s", resp.StatusCode, raw)
	}
	// An in-process call (/mcp, the assistant) has no socket and is refused.
	status, out, err := s.srv.Dispatch(tools.WithActor(context.Background(), tools.Actor{Kind: "assistant"}), request.BuildSecretExec(names, ""))
	if err != nil || status != 403 || strings.Contains(string(out), execValue) {
		t.Fatalf("dispatch: %d %s %v", status, out, err)
	}
	if code, body, _ := s.exec(t, token, map[string]string{"1BAD": "EXEC_KEY"}); code != 400 || errCode(body) != "validation" {
		t.Fatalf("bad variable: %d %v", code, body)
	}
	if code, body, _ := s.exec(t, token, nil); code != 400 || errCode(body) != "validation" {
		t.Fatalf("no names: %d %v", code, body)
	}
	if code, _, _ := doJSONHeader(t, "GET", s.base+"/v1/secrets/exec/NOPE", nil, token); code != 404 {
		t.Fatalf("unknown request: %d", code)
	}
	if code, body, _ := doJSON(t, "PUT", s.base+"/v1/secrets/sources/trebi/actions/use", map[string]any{"state": "off"}); code != 200 {
		t.Fatalf("set off: %d %v", code, body)
	}
	if code, body, _ := s.exec(t, token, names); code != 403 || errCode(body) != "secret_action_off" {
		t.Fatalf("off: %d %v", code, body)
	}
	if code, body, _ := doJSON(t, "PUT", s.base+"/v1/secrets/sources/trebi/actions/use", map[string]any{"state": "on"}); code != 200 {
		t.Fatalf("set on: %d %v", code, body)
	}
	if code, body, _ := s.exec(t, token, names); code != 200 || body["env"].(map[string]any)["TOK"] != execValue {
		t.Fatalf("on: %d %v", code, body)
	}
	if code, body, _ := s.exec(t, token, map[string]string{"TOK": "MISSING_KEY"}); code != 404 || strings.Contains(fmt.Sprint(body), execValue) {
		t.Fatalf("missing: %d %v", code, body)
	}
}
