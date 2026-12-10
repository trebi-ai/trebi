package api_test

// Routes of plan 2026-09-26 Part F: assistant settings, sessions, SSE
// follow, and the workspace scope of an assistant session token.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/assistant"
	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// writeFakeHarness pins the fake harness in trebi.yaml, so sessions start
// without machine probes.
func writeFakeHarness(t *testing.T, wsDir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(wsDir, "trebi.yaml"), []byte("assistant:\n  harness: fake\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestAssistantDefaultsRoutes(t *testing.T) {
	_, base := startTestServer(t)

	code, body, _ := doJSON(t, "GET", base+"/v1/assistant", nil)
	if code != 200 {
		t.Fatalf("get defaults %d %v", code, body)
	}
	settings, _ := body["settings"].(map[string]any)
	if settings == nil || settings["mode"] == "" {
		t.Fatalf("settings missing: %v", body)
	}
	harnesses, _ := body["harnesses"].([]any)
	if len(harnesses) == 0 {
		t.Fatalf("harnesses missing: %v", body)
	}
	names := map[string]bool{}
	for _, h := range harnesses {
		names[fmt.Sprint(h.(map[string]any)["name"])] = true
	}
	if !names["native"] || !names["fake"] {
		t.Fatalf("harness list must carry native and fake: %v", names)
	}

	// PUT writes the defaults; an unknown skill is a 400.
	code, body, _ = doJSON(t, "PUT", base+"/v1/assistant", map[string]any{
		"harness": "fake", "mode": "ask", "skills": []string{"nope"},
	})
	if code != 400 || errCode(body) != "validation" {
		t.Fatalf("unknown skill %d %v", code, body)
	}
	// The unchanged default list passes, even with no trebi skill installed.
	code, body, _ = doJSON(t, "PUT", base+"/v1/assistant", map[string]any{
		"harness": "fake", "mode": "ask", "skills": []string{"trebi"},
	})
	if code != 200 {
		t.Fatalf("default skills %d %v", code, body)
	}
	code, body, _ = doJSON(t, "PUT", base+"/v1/assistant", map[string]any{
		"harness": "fake", "mode": "ask", "effort": "low", "context": "Be brief.",
	})
	if code != 200 {
		t.Fatalf("put defaults %d %v", code, body)
	}
	if got := settings2(t, body)["mode"]; got != "ask" {
		t.Fatalf("mode %v", got)
	}
}

func settings2(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	s, _ := body["settings"].(map[string]any)
	if s == nil {
		t.Fatalf("no settings in %v", body)
	}
	return s
}

func TestWorkspaceAssistantSettingsRoutes(t *testing.T) {
	_, base := startTestServer(t)
	wsDir := t.TempDir()
	wsID := addWorkspace(t, base, wsDir, "set-ws")

	// GET answers 200 with effective, override, and hash.
	code, body, _ := doJSON(t, "GET", base+"/v1/workspaces/"+wsID+"/assistant", nil)
	if code != 200 {
		t.Fatalf("get %d %v", code, body)
	}
	hash, _ := body["hash"].(string)
	if hash == "" {
		t.Fatalf("hash missing: %v", body)
	}
	eff, _ := body["effective"].(map[string]any)
	if eff == nil || eff["resolved"] == "" {
		t.Fatalf("effective missing: %v", body)
	}

	// A stale If-Match is 412.
	code, body, _ = doJSONHeaders(t, "PUT", base+"/v1/workspaces/"+wsID+"/assistant",
		map[string]any{"override": map[string]any{"harness": strPtr("fake")}},
		map[string]string{"If-Match": "deadbeef"})
	if code != 412 {
		t.Fatalf("stale if-match %d %v", code, body)
	}

	// The current hash writes the override and returns the new hash.
	code, body, _ = doJSONHeaders(t, "PUT", base+"/v1/workspaces/"+wsID+"/assistant",
		map[string]any{"override": map[string]any{"harness": strPtr("fake"), "name": strPtr("ellis")}},
		map[string]string{"If-Match": hash})
	if code != 200 {
		t.Fatalf("put %d %v", code, body)
	}
	nextHash, _ := body["hash"].(string)
	if nextHash == "" || nextHash == hash {
		t.Fatalf("hash %q did not advance", nextHash)
	}
	if eff = body["effective"].(map[string]any); eff["name"] != "ellis" {
		t.Fatalf("override not applied: %v", eff["name"])
	}

	// The preview returns composed instructions with the context section.
	code, body, _ = doJSON(t, "GET", base+"/v1/workspaces/"+wsID+"/assistant/preview", nil)
	if code != 200 {
		t.Fatalf("preview %d %v", code, body)
	}
	if ins, _ := body["instructions"].(string); ins == "" {
		t.Fatalf("instructions empty: %v", body)
	}
}

func strPtr(s string) *string { return &s }

// doJSONHeaders is doJSON with caller-chosen request headers.
func doJSONHeaders(t *testing.T, method, url string, body any, headers map[string]string) (int, map[string]any, http.Header) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, merr := json.Marshal(body)
		if merr != nil {
			t.Fatal(merr)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, r)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out, resp.Header
}

func TestSessionRoutesLifecycle(t *testing.T) {
	_, base := startTestServer(t)
	wsDir := t.TempDir()
	wsID := addWorkspace(t, base, wsDir, "sess-ws")
	writeFakeHarness(t, wsDir)

	// Create with a pinned mode; the pin lands on the session row.
	code, conv, _ := doJSON(t, "POST", base+"/v1/conversations", map[string]any{
		"workspace": wsID, "origin_channel": "ui", "mode": "ask",
	})
	if code != 201 {
		t.Fatalf("create %d %v", code, conv)
	}
	id, _ := conv["id"].(string)

	// Interrupt before any process: 409.
	code, body, _ := doJSON(t, "POST", base+"/v1/conversations/"+id+"/interrupt", nil)
	if code != 409 {
		t.Fatalf("interrupt idle %d %v", code, body)
	}

	// Send one turn.
	code, sent, _ := doJSON(t, "POST", base+"/v1/conversations/"+id+"/messages", map[string]any{
		"text": "hello", "channel_type": "ui", "channel_ref": "ui-1",
	})
	if code != 201 || sent["delivery"] != "prompted" {
		t.Fatalf("send %d %v", code, sent)
	}
	waittest.Until(t, "finished session", func() bool {
		code, c, _ := doJSON(t, "GET", base+"/v1/conversations/"+id, nil)
		if code != 200 {
			return false
		}
		sess, _ := c["session"].(map[string]any)
		return sess != nil && (sess["status"] == assistant.StatusIdle || sess["status"] == assistant.StatusClosed)
	})

	// The stored transcript holds the user event and the assistant reply.
	code, body, _ = doJSON(t, "GET", base+"/v1/conversations/"+id+"/events", nil)
	if code != 200 {
		t.Fatalf("events %d %v", code, body)
	}
	events, _ := body["events"].([]any)
	if len(events) < 2 {
		t.Fatalf("events %v", body)
	}

	// Mode applies to the next session and says so.
	req, _ := http.NewRequest("POST", base+"/v1/conversations/"+id+"/mode",
		strings.NewReader(`{"mode":"auto"}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 204 || resp.Header.Get("X-Trebi-Applies") != "next_session" {
		t.Fatalf("mode %d %v", resp.StatusCode, resp.Header)
	}

	// Close ends the process; the conversation stays.
	code, body, _ = doJSON(t, "POST", base+"/v1/conversations/"+id+"/close", nil)
	if code != 204 {
		t.Fatalf("close %d %v", code, body)
	}
	code, c, _ := doJSON(t, "GET", base+"/v1/conversations/"+id, nil)
	sess, _ := c["session"].(map[string]any)
	if code != 200 || sess == nil || sess["status"] != assistant.StatusClosed {
		t.Fatalf("closed session %d %v", code, c)
	}

	// Revert with no snapshot is 404.
	code, body, _ = doJSON(t, "POST", base+"/v1/conversations/"+id+"/revert",
		map[string]any{"turn": 1, "path": "jobs/x/JOB.md"})
	if code != 404 {
		t.Fatalf("revert no snapshot %d %v", code, body)
	}

	// DELETE removes the conversation, its events, and its session.
	code, body, _ = doJSON(t, "DELETE", base+"/v1/conversations/"+id, nil)
	if code != 204 {
		t.Fatalf("delete %d %v", code, body)
	}
	code, _, _ = doJSON(t, "GET", base+"/v1/conversations/"+id, nil)
	if code != 404 {
		t.Fatalf("deleted conversation %d", code)
	}
}

func TestConversationEventsFollowReplaysAndStreamsLive(t *testing.T) {
	s, base := startTestServer(t)
	wsDir := t.TempDir()
	wsID := addWorkspace(t, base, wsDir, "sse-ws")
	writeFakeHarness(t, wsDir)

	code, conv, _ := doJSON(t, "POST", base+"/v1/conversations", map[string]any{
		"workspace": wsID, "origin_channel": "ui",
	})
	if code != 201 {
		t.Fatalf("create %d %v", code, conv)
	}
	id, _ := conv["id"].(string)
	if _, err := s.Assistant().Prompt(context.Background(), id, assistant.PromptInput{
		Text: "one", Connector: "ui", Room: "ui-1",
	}); err != nil {
		t.Fatal(err)
	}
	waittest.Until(t, "first turn", func() bool {
		rec, err := s.Assistant().Session(context.Background(), id)
		return err == nil && (rec.Status == assistant.StatusIdle || rec.Status == assistant.StatusClosed)
	})

	// Follow from before the stored events: the replay carries them.
	req, _ := http.NewRequest("GET", base+"/v1/conversations/"+id+"/events?follow=1&after=0", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("follow headers %d %v", resp.StatusCode, resp.Header)
	}

	// A second prompt streams live while the follower reads.
	done := make(chan struct{})
	promptErr := make(chan error, 1)
	go func() {
		defer close(done)
		_, err := s.Assistant().Prompt(context.Background(), id, assistant.PromptInput{
			Text: "two", Connector: "ui", Room: "ui-1",
		})
		promptErr <- err
	}()

	// One read covers both halves: the replay of turn one (stored seq) and
	// turn two arriving live on the same follower.
	body := readSSE(t, resp, waittest.D(15*time.Second), 2)
	<-done
	if err := <-promptErr; err != nil {
		t.Fatalf("second prompt: %v", err)
	}
	if !strings.Contains(body, "event: assistant") {
		t.Fatalf("no assistant frames:\n%.400s", body)
	}
	if !strings.Contains(body, `"seq":1,`) {
		t.Fatalf("replay missed the first turn:\n%.400s", body)
	}
	if strings.Count(body, `"type":"result"`) < 2 {
		t.Fatalf("live stream missed the second turn:\n%.400s", body)
	}
}

// readSSE drains one SSE response until resultCount result frames appear or
// the deadline passes, then reports the accumulated body.
func readSSE(t *testing.T, resp *http.Response, d time.Duration, resultCount int) string {
	t.Helper()
	deadline := time.Now().Add(d)
	var buf bytes.Buffer
	one := make([]byte, 4096)
	for time.Now().Before(deadline) {
		n, err := resp.Body.Read(one)
		if n > 0 {
			buf.Write(one[:n])
			if strings.Count(buf.String(), `"type":"result"`) >= resultCount {
				return buf.String()
			}
		}
		if err != nil {
			return buf.String()
		}
	}
	return buf.String()
}

// doJSONHeader is doJSON with an X-Trebi-Run-Token header.
func doJSONHeader(t *testing.T, method, url string, body any, token string) (int, map[string]any, http.Header) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, merr := json.Marshal(body)
		if merr != nil {
			t.Fatal(merr)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, r)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(tools.HeaderRunToken, token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out, resp.Header
}

func TestAssistantTokenScopeOnWorkspaceRoutes(t *testing.T) {
	s, base := startTestServer(t)
	wsDir := t.TempDir()
	wsID := addWorkspace(t, base, wsDir, "tok-ws")
	writeFakeHarness(t, wsDir)
	otherDir := t.TempDir()
	otherID := addWorkspace(t, base, otherDir, "other-ws")

	// The pinned harness pre-creates the session row the token belongs to.
	code, conv, _ := doJSON(t, "POST", base+"/v1/conversations", map[string]any{
		"workspace": wsID, "origin_channel": "cli", "harness": "fake",
	})
	if code != 201 {
		t.Fatalf("create %d %v", code, conv)
	}
	id, _ := conv["id"].(string)
	// A create with no mode keeps the effective setting for the first prompt.
	if rec, err := s.AssistantStore().Get(context.Background(), id); err != nil || rec.Mode != "" {
		t.Fatalf("pinned mode %q err %v, want empty", rec.Mode, err)
	}

	// Mint a session token the way the manager does and store its hash.
	token, hash, err := assistant.MintSessionToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AssistantStore().Update(context.Background(), id, func(r *assistant.Record) {
		r.ActorTokenHash = hash
		r.Status = assistant.StatusRunning
	}); err != nil {
		t.Fatal(err)
	}
	tokenHdr := map[string]string{tools.HeaderRunToken: token}
	otherHdr := map[string]string{tools.HeaderRunToken: token}

	// The token reaches its own workspace assistant.
	code, _, _ = doJSONHeaders(t, "GET", base+"/v1/workspaces/"+wsID+"/assistant", nil, tokenHdr)
	if code != 200 {
		t.Fatalf("own workspace %d", code)
	}

	// A foreign workspace is forbidden.
	code, body, _ := doJSONHeaders(t, "PUT", base+"/v1/workspaces/"+otherID+"/assistant",
		map[string]any{"override": map[string]any{"harness": strPtr("fake")}}, otherHdr)
	if code != 403 {
		t.Fatalf("foreign put %d %v", code, body)
	}
	code, body, _ = doJSONHeaders(t, "GET", base+"/v1/workspaces/"+otherID+"/assistant", nil, otherHdr)
	if code != 403 {
		t.Fatalf("foreign get %d %v", code, body)
	}

	// Its own conversation answers a prompt.
	code, sent, _ := doJSONHeaders(t, "POST", base+"/v1/workspaces/"+wsID+"/assistant/messages",
		map[string]any{"text": "hi"}, tokenHdr)
	if code != 201 {
		t.Fatalf("own send %d %v", code, sent)
	}

	// A garbage token is 401 everywhere.
	badHdr := map[string]string{tools.HeaderRunToken: "not-a-real-token-value-0000"}
	code, _, _ = doJSONHeaders(t, "GET", base+"/v1/workspaces/"+wsID+"/assistant", nil, badHdr)
	if code != 401 {
		t.Fatalf("bad token %d", code)
	}
}

// TestRunsListRejectsAssistantKind pins F.3: the assistant is not a run.
func TestRunsListRejectsAssistantKind(t *testing.T) {
	_, base := startTestServer(t)
	code, body, _ := doJSON(t, "GET", base+"/v1/runs?kind=assistant", nil)
	if code != 400 || errCode(body) != "validation" {
		t.Fatalf("runs kind=assistant %d %v", code, body)
	}
}

// TestAssistantNativeProviderRoundTrip covers plan 2026-09-26 G: a PUT with
// a native block is stored, a GET returns it with the key masked and the
// source named, and the picker flips to ready without a restart.
func TestAssistantNativeProviderRoundTrip(t *testing.T) {
	t.Setenv("TREBI_TEST_NATIVE_KEY", "sk-live-123")
	_, base := startTestServer(t)

	code, body, _ := doJSON(t, "PUT", base+"/v1/assistant", map[string]any{
		"harness": "native",
		"model":   "claude-sonnet-5",
		"native": map[string]any{
			"api_format":  "anthropic",
			"base_url":    "http://127.0.0.1:9",
			"api_key":     "sk-live-123",
			"api_key_env": "TREBI_TEST_NATIVE_KEY",
			"max_tokens":  2048,
		},
	})
	if code != 200 {
		t.Fatalf("put defaults %d %v", code, body)
	}

	code, body, _ = doJSON(t, "GET", base+"/v1/assistant", nil)
	if code != 200 {
		t.Fatalf("get defaults %d %v", code, body)
	}
	native, _ := settings2(t, body)["native"].(map[string]any)
	if native == nil {
		t.Fatalf("no native block in %v", body)
	}
	if native["api_format"] != "anthropic" || native["base_url"] != "http://127.0.0.1:9" {
		t.Fatalf("native block lost fields: %v", native)
	}
	if native["api_key_present"] != true {
		t.Fatalf("api_key_present = %v", native["api_key_present"])
	}
	if native["api_key_source"] == "" || native["api_key_source"] == "none" {
		t.Fatalf("api_key_source = %v", native["api_key_source"])
	}
	if v, leaks := native["api_key"]; leaks && v != nil && v != "" {
		t.Fatalf("api_key must be absent or empty, got %v", v)
	}

	// The picker reads the live config: native is ready now.
	harnesses, _ := body["harnesses"].([]any)
	status := ""
	for _, h := range harnesses {
		m := h.(map[string]any)
		if m["name"] == "native" {
			status = fmt.Sprint(m["status"])
		}
	}
	if status != "ready" {
		t.Fatalf("native status = %q, want ready", status)
	}
}

// TestAssistantNativeModelSurvivesHarnessSwitch pins the 2026-09-26
// annotation: the model lives in the native block, so a save under another
// harness with a blanked model keeps native configured and ready.
func TestAssistantNativeModelSurvivesHarnessSwitch(t *testing.T) {
	t.Setenv("TREBI_TEST_NATIVE_KEY", "sk-live-123")
	_, base := startTestServer(t)

	put := func(harness, model string) {
		code, body, _ := doJSON(t, "PUT", base+"/v1/assistant", map[string]any{
			"harness": harness,
			"model":   model,
			"native": map[string]any{
				"model":       "claude-sonnet-5",
				"api_format":  "anthropic",
				"base_url":    "http://127.0.0.1:9",
				"api_key":     "sk-live-123",
				"api_key_env": "TREBI_TEST_NATIVE_KEY",
				"max_tokens":  100,
			},
		})
		if code != 200 {
			t.Fatalf("put %s %d %v", harness, code, body)
		}
	}
	put("native", "claude-sonnet-5")

	// The user switches to a CLI harness and blanks the shared model.
	put("claude", "")

	code, body, _ := doJSON(t, "GET", base+"/v1/assistant", nil)
	if code != 200 {
		t.Fatalf("get defaults %d %v", code, body)
	}
	native, _ := settings2(t, body)["native"].(map[string]any)
	if native["model"] != "claude-sonnet-5" {
		t.Fatalf("native model = %v, want it kept", native["model"])
	}
	harnesses, _ := body["harnesses"].([]any)
	status := ""
	for _, h := range harnesses {
		m := h.(map[string]any)
		if m["name"] == "native" {
			status = fmt.Sprint(m["status"])
		}
	}
	if status != "ready" {
		t.Fatalf("native status = %q, want ready", status)
	}

	// An empty native model falls back to assistant.model: clearing the
	// block's model keeps native usable while the shared model is set.
	code, _, _ = doJSON(t, "PUT", base+"/v1/assistant", map[string]any{
		"harness": "claude",
		"model":   "claude-3-5",
		"native": map[string]any{
			"model":      "",
			"api_format": "anthropic",
		},
	})
	if code != 200 {
		t.Fatalf("put fallback %d", code)
	}
	_, body, _ = doJSON(t, "GET", base+"/v1/assistant", nil)
	harnesses, _ = body["harnesses"].([]any)
	for _, h := range harnesses {
		m := h.(map[string]any)
		if m["name"] == "native" {
			status = fmt.Sprint(m["status"])
		}
	}
	if status != "ready" {
		t.Fatalf("native status = %q with inherited model, want ready", status)
	}
}

// TestAssistantDefaultsPutKeepsAPIKeyEnv pins plan 2026-09-26 A: the PUT no
// longer writes api_key_env, so a UI save never clears the YAML value.
func TestAssistantDefaultsPutKeepsAPIKeyEnv(t *testing.T) {
	_, base := startTestServer(t)
	cfgYAML := "assistant:\n  native:\n    api_key_env: MY_KEY\n"
	if err := os.WriteFile(config.ConfigPath(), []byte(cfgYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	// A PUT without the field keeps the config value.
	code, body, _ := doJSON(t, "PUT", base+"/v1/assistant", map[string]any{
		"harness": "native",
		"model":   "claude-sonnet-5",
		"native":  map[string]any{"api_format": "anthropic"},
	})
	if code != 200 {
		t.Fatalf("put defaults %d %v", code, body)
	}
	if env := nativeOfSettings(t, body)["api_key_env"]; env != "MY_KEY" {
		t.Fatalf("api_key_env cleared by PUT: %v", env)
	}

	// A PUT that sends the field does not change the value either.
	code, body, _ = doJSON(t, "PUT", base+"/v1/assistant", map[string]any{
		"harness": "native",
		"model":   "claude-sonnet-5",
		"native":  map[string]any{"api_format": "anthropic", "api_key_env": "OTHER"},
	})
	if code != 200 {
		t.Fatalf("second put %d %v", code, body)
	}
	if env := nativeOfSettings(t, body)["api_key_env"]; env != "MY_KEY" {
		t.Fatalf("api_key_env changed by PUT: %v", env)
	}
}

// nativeOfSettings digs the native block out of a defaults response.
func nativeOfSettings(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	settings, _ := body["settings"].(map[string]any)
	native, _ := settings["native"].(map[string]any)
	if native == nil {
		t.Fatalf("no native block in %v", body)
	}
	return native
}

// sseTestServer serves one OpenAI SSE body for the native test route.
func sseTestServer(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestAssistantNativeTestRoute pins plan 2026-09-26 B: the probe answers
// 200 with the result, 400 for a bad api_format, 403 for a session token,
// and the typed key never appears in the response.
func TestAssistantNativeTestRoute(t *testing.T) {
	s, base := startTestServer(t)
	srv := sseTestServer(t, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"test-model\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":null}]}\n\n"+
		"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"test-model\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"+
		"data: [DONE]\n\n")

	const typedKey = "sk-typed-secret-9"
	payload := func(native map[string]any) map[string]any {
		return map[string]any{"model": "test-model", "native": native}
	}
	nativeBlock := func(extra map[string]any) map[string]any {
		block := map[string]any{"api_format": "openai", "base_url": srv.URL, "api_key": typedKey}
		for k, v := range extra {
			block[k] = v
		}
		return block
	}

	// A valid request runs one call and reports the typed key source.
	req, _ := http.NewRequest("POST", base+"/v1/assistant/native/test",
		bytes.NewBufferString(mustJSONAny(payload(nativeBlock(nil)))))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("test route %d %s", resp.StatusCode, raw)
	}
	if bytes.Contains(raw, []byte(typedKey)) {
		t.Fatal("response leaks the typed key")
	}
	var res struct {
		OK        bool   `json:"ok"`
		Model     string `json:"model"`
		Reply     string `json:"reply"`
		KeySource string `json:"key_source"`
		Code      string `json:"code"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.Model != "test-model" || res.Reply != "ok" || res.KeySource != "typed" || res.Code != "" {
		t.Fatalf("result = %+v", res)
	}

	// A bad api_format is a 400, like the PUT.
	code, body, _ := doJSON(t, "POST", base+"/v1/assistant/native/test",
		payload(nativeBlock(map[string]any{"api_format": "x", "base_url": ""})))
	if code != 400 || !strings.Contains(fmt.Sprint(body["error"]), "api_format") {
		t.Fatalf("bad format %d %v", code, body)
	}

	// A session token is forbidden, like the PUT.
	wsDir := t.TempDir()
	wsID := addWorkspace(t, base, wsDir, "probe-ws")
	code, conv, _ := doJSON(t, "POST", base+"/v1/conversations", map[string]any{
		"workspace": wsID, "origin_channel": "cli", "harness": "fake",
	})
	if code != 201 {
		t.Fatalf("create %d %v", code, conv)
	}
	id, _ := conv["id"].(string)
	token, hash, err := assistant.MintSessionToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AssistantStore().Update(context.Background(), id, func(r *assistant.Record) {
		r.ActorTokenHash = hash
		r.Status = assistant.StatusRunning
	}); err != nil {
		t.Fatal(err)
	}
	code, _, _ = doJSONHeader(t, "POST", base+"/v1/assistant/native/test",
		payload(nativeBlock(nil)), token)
	if code != 403 {
		t.Fatalf("session token %d", code)
	}
}

func mustJSONAny(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// TestWorkspaceAssistantPutRejectsNative pins the Defaults-only rule.
func TestWorkspaceAssistantPutRejectsNative(t *testing.T) {
	_, base := startTestServer(t)
	wsDir := t.TempDir()
	wsID := addWorkspace(t, base, wsDir, "native-ws")

	code, body, _ := doJSON(t, "PUT", base+"/v1/workspaces/"+wsID+"/assistant", map[string]any{
		"override": map[string]any{"harness": "fake"},
		"native":   map[string]any{"api_format": "anthropic"},
	})
	if code != 400 || !strings.Contains(fmt.Sprint(body["error"]), "Defaults only") {
		t.Fatalf("native in workspace scope = %d %v", code, body)
	}
}

// TestAssistantActorReadsAll: the workspace assistant reads each room; the
// agent and job tokens of the workspace stay filtered.
func TestAssistantActorReadsAll(t *testing.T) {
	a := newAudienceFixture(t)
	asst := shareAssistantToken(t, a.e, a.ws)
	ws := "?workspace=" + a.ws
	if ids := a.listIDs(t, asst, "/v1/runs"+ws); !slices.Contains(ids, a.emmaRun) || !slices.Contains(ids, a.larcoRun) {
		t.Fatalf("assistant runs %v", ids)
	}
	for _, run := range []string{a.emmaRun, a.larcoRun} {
		if code, m := a.get(t, asst, "/v1/runs/"+run); code != http.StatusOK {
			t.Fatalf("assistant reads %s: %d %v", run, code, m)
		}
	}
	if ids := a.listIDs(t, asst, "/v1/conversations/cdm/messages"); !slices.Equal(ids, []string{"m1"}) {
		t.Fatalf("assistant messages %v", ids)
	}
	if ids := a.listIDs(t, asst, "/v1/events"); !slices.Contains(ids, "e1") || !slices.Contains(ids, "e3") {
		t.Fatalf("assistant events %v", ids)
	}
	if code, m := a.get(t, a.emma, "/v1/runs/"+a.larcoRun); code != http.StatusNotFound {
		t.Fatalf("a job token reads the group run: %d %v", code, m)
	}
	if code, m := a.get(t, a.larco, "/v1/runs/"+a.emmaRun); code != http.StatusNotFound {
		t.Fatalf("an agent token reads Emma's run: %d %v", code, m)
	}
}
