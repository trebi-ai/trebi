package api_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/notify"
)

// layerAlerts answers the workspace layer with one alerts value.
type layerAlerts struct {
	globalRoute
	alerts notify.Alerts
}

func (l layerAlerts) WorkspaceLayer(context.Context, string) notify.LayerValues {
	return notify.LayerValues{Alerts: l.alerts, AlertsSet: !l.alerts.Empty(), Admins: []string{"ops@example.com"}}
}

func TestNotifyGroups(t *testing.T) {
	_, base := startTestServer(t)
	code, body, _ := doJSON(t, http.MethodGet, base+"/v1/notify/groups", nil)
	groups, _ := body["groups"].([]any)
	if code != http.StatusOK || len(groups) != 6 {
		t.Fatalf("groups %d %v", code, body)
	}
	first, _ := groups[0].(map[string]any)
	kinds, _ := first["kinds"].([]any)
	if first["group"] != "failures" || first["label"] != "Failures" || first["description"] == "" || len(kinds) == 0 {
		t.Fatalf("first group %v", first)
	}
}

func TestNotifyRouteAlerts(t *testing.T) {
	s, base := startTestServer(t)
	s.BindRouter(notify.NewResolver(layerAlerts{
		globalRoute: globalRoute{{Via: "email"}},
		alerts:      notify.Alerts{Off: []notify.Group{notify.GroupUsage}},
	}, noChannels{}, func() bool { return true }))

	wsID := addWorkspace(t, base, t.TempDir(), "route-ws")
	code, body, _ := doJSON(t, http.MethodGet, base+"/v1/notify/route?workspace="+wsID+"&kind=usage_warning", nil)
	if code != http.StatusOK || body["muted"] != true || body["muted_group"] != "usage" {
		t.Fatalf("muted route %d %v", code, body)
	}
	if rows, _ := body["alerts"].([]any); len(rows) != 6 {
		t.Fatalf("alerts %v", body["alerts"])
	}
	if _, ok := body["recipients"]; !ok {
		t.Fatalf("recipients missing: %v", body)
	}
	_, body, _ = doJSON(t, http.MethodGet, base+"/v1/notify/route?workspace="+wsID+"&kind=run_failed", nil)
	if _, ok := body["muted"]; ok {
		t.Fatalf("run_failed is muted: %v", body)
	}
	code, body, _ = doJSON(t, http.MethodGet, base+"/v1/notify/route?workspace="+wsID+"&kind=nope", nil)
	if code != http.StatusBadRequest || errDetails(body)["field"] != "kind" {
		t.Fatalf("bad kind %d %v", code, body)
	}
}

func TestWorkspacePatchAlerts(t *testing.T) {
	_, base := startTestServer(t)
	wsDir := t.TempDir()
	wsID := addWorkspace(t, base, wsDir, "alerts-ws")
	url := base + "/v1/workspaces/" + wsID

	code, body, _ := doJSON(t, "PATCH", url, map[string]any{"alerts": map[string]any{"to": []string{"Ops@Example.com"}, "off": []string{"updates"}}})
	if code != http.StatusOK {
		t.Fatalf("patch %d %v", code, body)
	}
	got, _ := body["alerts"].(map[string]any)
	if to, _ := got["to"].([]any); len(to) != 1 || to[0] != "ops@example.com" {
		t.Fatalf("alerts %v", got)
	}
	if off, _ := got["off"].([]any); len(off) != 1 || off[0] != "updates" {
		t.Fatalf("alerts %v", got)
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
		"unknown group": map[string]any{"off": []string{"nope"}},
		"unknown key":   map[string]any{"mute": []string{"usage"}},
		"both lists":    map[string]any{"off": []string{"usage"}, "on": []string{"usage"}},
		"not an object": []string{"usage"},
	} {
		code, body, _ = doJSON(t, "PATCH", url, map[string]any{"alerts": bad})
		if code != http.StatusBadRequest || errDetails(body)["field"] != "alerts" {
			t.Fatalf("%s: %d %v", name, code, body)
		}
	}
	code, body, _ = doJSON(t, "PATCH", url, map[string]any{"contact": []string{"a@b.co"}})
	if code != http.StatusBadRequest || errDetails(body)["field"] != "contact" || !strings.Contains(errMessage(body), "moved to alerts.to") {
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

func TestJobPatchAlerts(t *testing.T) {
	_, base, _ := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFile(t, wsDir, "ops")
	wsID := addWorkspace(t, base, wsDir, "job-alerts")
	code, body, _ := doJSON(t, "POST", base+"/v1/jobs", map[string]any{
		"workspace": wsID, "name": "ops/sweep", "markdown": "---\nharness: claude\n---\n\nDo work.\n",
	})
	if code != http.StatusCreated {
		t.Fatalf("create %d %v", code, body)
	}
	url := base + "/v1/jobs/ops%2Fsweep?workspace=" + wsID
	code, body, _ = doJSON(t, "PATCH", url, map[string]any{"alerts": map[string]any{"off": []string{"usage"}}})
	if code != http.StatusOK {
		t.Fatalf("patch %d %v", code, body)
	}
	var files []string
	_ = filepath.WalkDir(wsDir, func(p string, d os.DirEntry, _ error) error {
		if d != nil && d.Name() == "JOB.md" {
			files = append(files, p)
		}
		return nil
	})
	if len(files) != 1 {
		t.Fatalf("job files %v", files)
	}
	if raw, _ := os.ReadFile(files[0]); !strings.Contains(string(raw), "alerts:") || !strings.Contains(string(raw), "usage") {
		t.Fatalf("JOB.md %s", raw)
	}
	code, body, _ = doJSON(t, "PATCH", url, map[string]any{"alerts": map[string]any{"off": []string{"nope"}}})
	if code != http.StatusBadRequest {
		t.Fatalf("bad group %d %v", code, body)
	}
	code, body, _ = doJSON(t, "PATCH", url, map[string]any{"contact": "a@b.co"})
	if code != http.StatusBadRequest {
		t.Fatalf("old key %d %v", code, body)
	}
	code, _, _ = doJSON(t, "PATCH", url, map[string]any{"alerts": nil})
	if raw, _ := os.ReadFile(files[0]); code != http.StatusOK || strings.Contains(string(raw), "alerts:") {
		t.Fatalf("clear %d %s", code, raw)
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
