package api_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspacePatchAlerts(t *testing.T) {
	_, base := startTestServer(t)
	wsDir := t.TempDir()
	wsID := addWorkspace(t, base, wsDir, "alerts-ws")
	url := base + "/v1/workspaces/" + wsID

	code, body, _ := doJSON(t, "PATCH", url, map[string]any{"alerts": map[string]any{"on": []string{"health"}, "off": []string{"updates"}}})
	if code != http.StatusOK {
		t.Fatalf("patch %d %v", code, body)
	}
	got, _ := body["alerts"].(map[string]any)
	if off, _ := got["off"].([]any); len(off) != 1 || off[0] != "updates" {
		t.Fatalf("alerts %v", got)
	}
	code, body, _ = doJSON(t, "PATCH", url, map[string]any{"alerts": map[string]any{"inbox": []string{"usage"}, "off": []string{"pause_ended"}}})
	got, _ = body["alerts"].(map[string]any)
	if inbox, _ := got["inbox"].([]any); code != http.StatusOK || len(inbox) != 1 || inbox[0] != "usage" {
		t.Fatalf("levels %d %v", code, body)
	}
	if raw, _ := os.ReadFile(filepath.Join(wsDir, "trebi.yaml")); !strings.Contains(string(raw), "inbox:") || !strings.Contains(string(raw), "pause_ended") {
		t.Fatalf("trebi.yaml %s", raw)
	}
	raw, err := os.ReadFile(filepath.Join(wsDir, "trebi.yaml"))
	if err != nil || !strings.Contains(string(raw), "alerts:") {
		t.Fatalf("trebi.yaml %s %v", raw, err)
	}
	_, body, _ = doJSON(t, "GET", url, nil)
	if _, ok := body["alerts"].(map[string]any); !ok {
		t.Fatalf("get lost alerts: %v", body)
	}

	for name, bad := range map[string]any{
		"unknown name":  map[string]any{"off": []string{"nope"}},
		"locked kind":   map[string]any{"off": []string{"waiting"}},
		"unknown key":   map[string]any{"mute": []string{"usage"}},
		"recipients":    map[string]any{"to": []string{"ops@example.com"}},
		"both lists":    map[string]any{"off": []string{"usage"}, "on": []string{"usage"}},
		"not an object": []string{"usage"},
	} {
		code, body, _ = doJSON(t, "PATCH", url, map[string]any{"alerts": bad})
		if code != http.StatusBadRequest || errDetails(body)["field"] != "alerts" {
			t.Fatalf("%s: %d %v", name, code, body)
		}
	}
	code, body, _ = doJSON(t, "PATCH", url, map[string]any{"contact": []string{"a@b.co"}})
	if code != http.StatusBadRequest || errDetails(body)["field"] != "contact" || !strings.Contains(errMessage(body), "contact is removed") {
		t.Fatalf("old key %d %v", code, body)
	}
	code, body, _ = doJSON(t, "PATCH", url, map[string]any{"alerts": nil})
	if code != http.StatusOK {
		t.Fatalf("clear %d %v", code, body)
	}
	if _, ok := body["alerts"]; ok {
		t.Fatalf("alerts stays: %v", body)
	}
	if raw, _ = os.ReadFile(filepath.Join(wsDir, "trebi.yaml")); strings.Contains(string(raw), "alerts:") {
		t.Fatalf("trebi.yaml keeps alerts: %s", raw)
	}
}

func TestAgentAlertsPutAndProposal(t *testing.T) {
	_, base, dir := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFixture(t, wsDir)
	wsID := addWorkspace(t, base, wsDir, "agent-alerts")
	agentURL := base + "/v1/workspaces/" + wsID + "/agents/cmo"

	code, body, _ := doJSON(t, "PUT", base+"/v1/workspaces/"+wsID+"/agents/scout", map[string]any{
		"description": "News.", "prompt": "Watch.", "alerts": map[string]any{"off": []string{"updates"}},
	})
	if code != http.StatusCreated {
		t.Fatalf("create %d %v", code, body)
	}
	if raw, _ := os.ReadFile(filepath.Join(wsDir, "agents", "scout", "AGENT.md")); !strings.Contains(string(raw), "alerts:") {
		t.Fatalf("AGENT.md %s", raw)
	}
	code, body, _ = doJSON(t, "PUT", base+"/v1/workspaces/"+wsID+"/agents/scout", map[string]any{
		"description": "News.", "prompt": "Watch.", "alerts": map[string]any{"off": []string{"nope"}},
	})
	if code != http.StatusBadRequest || errDetails(body)["field"] != "alerts" {
		t.Fatalf("bad group %d %v", code, body)
	}
	code, body, _ = doJSON(t, "PUT", base+"/v1/workspaces/"+wsID+"/agents/scout", map[string]any{
		"description": "News.", "prompt": "Watch.", "contact": []string{"a@b.co"},
	})
	if code != http.StatusBadRequest || errDetails(body)["field"] != "contact" {
		t.Fatalf("old key %d %v", code, body)
	}

	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	live := "alerts-token-00000000000000000000"
	insertAgentCaller(t, st, wsID, "cmo", live, "running")
	code, body = doScoped(t, "PATCH", agentURL, live, map[string]any{"alerts": map[string]any{"off": []string{"failures"}}})
	if code != http.StatusAccepted || body["proposal_id"] == "" {
		t.Fatalf("self patch %d %v", code, body)
	}
	if keys, _ := body["protected_keys"].([]any); len(keys) != 1 || keys[0] != "alerts" {
		t.Fatalf("protected keys %v", body["protected_keys"])
	}
	if raw, _ := os.ReadFile(filepath.Join(wsDir, "agents", "cmo", "AGENT.md")); strings.Contains(string(raw), "alerts:") {
		t.Fatalf("self patch wrote directly: %s", raw)
	}
}
