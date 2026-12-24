package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
)

// scopeFixture starts a daemon API with two registered workspaces (alpha,
// beta) and returns the store plus a JSON GET helper.
func scopeFixture(t *testing.T) (*store.Store, string, string, string) {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	t.Cleanup(func() { home.SetBase("") })

	for _, name := range []string{"alpha", "beta"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s := api.New(st, api.Options{})
	addr, err := s.ListenAndServe("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stopOnCleanup(t, s)
	base := "http://" + addr

	post := func(path string, body any) map[string]any {
		t.Helper()
		b, _ := json.Marshal(body)
		resp, err := http.Post(base+path, "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		if resp.StatusCode != 201 {
			t.Fatalf("POST %s: %d %s", path, resp.StatusCode, raw)
		}
		return m
	}
	wsA := post("/v1/workspaces", map[string]any{"path": filepath.Join(dir, "alpha"), "name": "alpha", "people": adminPeople("ops@example.com")})["id"].(string)
	wsB := post("/v1/workspaces", map[string]any{"path": filepath.Join(dir, "beta"), "name": "beta", "people": adminPeople("ops@example.com")})["id"].(string)
	return st, base, wsA, wsB
}

// scopeGet GETs path and returns the decoded JSON object.
func scopeGet(t *testing.T, base, path string) map[string]any {
	t.Helper()
	resp, err := http.Get(base + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if resp.StatusCode != 200 {
		t.Fatalf("GET %s: %d %s", path, resp.StatusCode, raw)
	}
	return m
}

// scopeArr pulls the JSON array under key, tolerating a null.
func scopeArr(t *testing.T, m map[string]any, key string) []map[string]any {
	t.Helper()
	raw, ok := m[key].([]any)
	if !ok {
		if m[key] == nil {
			return nil
		}
		t.Fatalf("%s: %v", key, m[key])
	}
	out := make([]map[string]any, 0, len(raw))
	for _, v := range raw {
		out = append(out, v.(map[string]any))
	}
	return out
}

// scopeStr reads a string field that may be absent (omitempty).
func scopeStr(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func TestInboxWorkspaceScope(t *testing.T) {
	st, base, wsA, wsB := scopeFixture(t)
	svc := alerts.New(st, alerts.Options{})
	ctx := t.Context()
	for _, o := range []alerts.RaiseOpts{
		{Kind: alerts.KindUsageWarning, Subject: "inbox/alpha", Title: "alpha", WorkspaceID: wsA},
		{Kind: alerts.KindUsageWarning, Subject: "inbox/beta", Title: "beta", WorkspaceID: wsB},
		{Kind: alerts.KindUsageWarning, Subject: "inbox/global", Title: "global"},
	} {
		if _, err := svc.Raise(ctx, o); err != nil {
			t.Fatal(err)
		}
	}

	scoped := scopeArr(t, scopeGet(t, base, "/v1/inbox?workspace=alpha"), "items")
	if len(scoped) != 2 {
		t.Fatalf("workspace=alpha items %d, want 2 (alpha + global)", len(scoped))
	}
	for _, it := range scoped {
		if ws := scopeStr(it, "workspace"); ws != wsA && ws != "" {
			t.Fatalf("beta row leaked into alpha scope: %v", it["workspace"])
		}
	}
	all := scopeArr(t, scopeGet(t, base, "/v1/inbox"), "items")
	if len(all) != 3 {
		t.Fatalf("unscoped items %d, want 3", len(all))
	}

	// A read filter scoped to beta covers the beta item plus the global row only.
	apply := func(op string, filter map[string]any) []any {
		t.Helper()
		code, body, _ := doJSON(t, "POST", base+"/v1/inbox/apply", map[string]any{"op": op, "filter": filter})
		updated, ok := body["updated"].([]any)
		if code != 200 || !ok {
			t.Fatalf("apply %s: %d %v", op, code, body)
		}
		return updated
	}
	if n := len(apply("read", map[string]any{"workspace": "beta"})); n != 2 {
		t.Fatalf("scoped read %v, want 2", n)
	}
	// The alpha item stays unread; the global row is now read for everyone.
	if unread := scopeArr(t, scopeGet(t, base, "/v1/inbox?workspace=alpha&unread=1"), "items"); len(unread) != 1 || unread[0]["title"] != "alpha" {
		t.Fatalf("alpha unread after beta read %v, want only the alpha item", unread)
	}

	// An archive scoped to alpha closes alpha plus global; beta stays open.
	if n := len(apply("archive", map[string]any{"workspace": "alpha"})); n != 2 {
		t.Fatalf("scoped archive %v, want 2", n)
	}
	if open := scopeArr(t, scopeGet(t, base, "/v1/inbox?workspace=beta"), "items"); len(open) != 1 || open[0]["title"] != "beta" || open[0]["read"] != true {
		t.Fatalf("beta items after alpha archive %v, want the read beta item", open)
	}
	if done := scopeArr(t, scopeGet(t, base, "/v1/inbox?view=done"), "items"); len(done) != 2 {
		t.Fatalf("done items %v, want 2", done)
	}
}
