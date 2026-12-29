package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/relay"
	"github.com/trebi-ai/trebi/internal/secrets"
)

// fakeCloud is the hosted worker under test: register plus the hosted
// object mint/revoke calls, scripted. It never checks signatures.
type fakeCloud struct {
	mu         sync.Mutex
	srv        *httptest.Server
	registered string // last enrollment_token seen at register
	nextAddr   string
	nextHook   string
	hookCalls  int
	full       []byte // register answers 403 with this body when set
}

// TestSystemVersionFields pins the release contract: version is always
// present, ui_version only when a UI is embedded (Part C of the release
// versioning plan).
func TestSystemVersionFields(t *testing.T) {
	oldVersion, oldUI := api.Version, api.UIVersion
	t.Cleanup(func() { api.Version, api.UIVersion = oldVersion, oldUI })
	api.Version, api.UIVersion = "0.2.1", ""

	_, base := startTestServer(t)

	code, body, _ := doJSON(t, "GET", base+"/v1/system/health", nil)
	if code != 200 {
		t.Fatalf("health %d %v", code, body)
	}
	if body["version"] != "0.2.1" {
		t.Fatalf("health version=%v", body["version"])
	}
	if body["edition"] != "free" {
		t.Fatalf("health edition=%v", body["edition"])
	}
	if _, ok := body["edition_version"]; ok {
		t.Fatalf("free build must omit edition_version: %v", body)
	}
	if _, ok := body["ui_version"]; ok {
		t.Fatalf("plain build must omit ui_version: %v", body)
	}

	api.UIVersion = "0.5.3"
	code, body, _ = doJSON(t, "GET", base+"/v1/system/health", nil)
	if code != 200 || body["ui_version"] != "0.5.3" {
		t.Fatalf("health with ui %d %v", code, body)
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/system/overview", nil)
	if code != 200 || body["ui_version"] != "0.5.3" {
		t.Fatalf("overview with ui %d %v", code, body)
	}
}

// TestHealthMinAppVersionAndFeatures pins the two fields that the app reads
// before it connects.
func TestHealthMinAppVersionAndFeatures(t *testing.T) {
	_, base := startTestServer(t)
	code, body, _ := doJSON(t, "GET", base+"/v1/system/health", nil)
	if code != 200 {
		t.Fatalf("health %d %v", code, body)
	}
	if body["min_app_version"] != relay.MinAppVersion {
		t.Fatalf("health min_app_version=%v", body["min_app_version"])
	}
	features, _ := body["features"].([]any)
	for _, want := range []string{"discovery", "direct.free", "files.any", "chat.read_now"} {
		if !slices.Contains(features, any(want)) {
			t.Fatalf("health features=%v lack %s", body["features"], want)
		}
	}
}

func TestSystemLogsFilters(t *testing.T) {
	_, base := startTestServer(t)
	logDir := filepath.Join(home.Base(), "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for i := 0; i < 10; i++ {
		b.WriteString(`{"level":"INFO","msg":"keep"}` + "\n")
	}
	b.WriteString(`{"level":"WARN","msg":"careful"}` + "\n")
	b.WriteString(`{"level":"ERROR","msg":"boom hello"}` + "\n")
	b.WriteString("plain hello line\n")
	if err := os.WriteFile(filepath.Join(logDir, "trebid.log"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	code, body, _ := doJSON(t, "GET", base+"/v1/system/logs?lines=3", nil)
	if code != 200 {
		t.Fatalf("lines %d %v", code, body)
	}
	got := logLines(t, body)
	if len(got) != 3 {
		t.Fatalf("lines=3 got %d %v", len(got), got)
	}

	code, body, _ = doJSON(t, "GET", base+"/v1/system/logs?grep=hello", nil)
	if code != 200 {
		t.Fatalf("grep %d %v", code, body)
	}
	got = logLines(t, body)
	if len(got) != 2 {
		t.Fatalf("grep hello got %d %v", len(got), got)
	}

	code, body, _ = doJSON(t, "GET", base+"/v1/system/logs?level=warn", nil)
	if code != 200 {
		t.Fatalf("level %d %v", code, body)
	}
	got = logLines(t, body)
	if len(got) != 1 || !strings.Contains(got[0], "WARN") {
		t.Fatalf("level warn got %v", got)
	}

	var many strings.Builder
	for i := 0; i < 250; i++ {
		many.WriteString("line\n")
	}
	if err := os.WriteFile(filepath.Join(logDir, "trebid.log"), []byte(many.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/system/logs?lines=500", nil)
	if code != 200 {
		t.Fatalf("cap %d %v", code, body)
	}
	got = logLines(t, body)
	if len(got) != 200 {
		t.Fatalf("cap 200 got %d", len(got))
	}
}

// TestCloudStatusUnlinkedAnswers pins Part G: unlinked is 200 with
// linked:false and the whole shape present, never a 404.
func TestCloudStatusUnlinkedAnswers(t *testing.T) {
	_, base := startTestServer(t)
	code, body, _ := doJSON(t, "GET", base+"/v1/cloud/status", nil)
	if code != http.StatusOK {
		t.Fatalf("status %d %v", code, body)
	}
	if body["linked"] != false || body["status"] != "not_linked" {
		t.Fatalf("unlinked shape: %v", body)
	}
	for _, k := range []string{"account_email", "device_name", "plan", "features", "connected", "refreshed_at"} {
		if _, ok := body[k]; !ok {
			t.Errorf("status is missing %q: %v", k, body)
		}
	}
}

// TestCloudLinkAddressesUnlink walks the link flow end to end against the
// fake worker: the account page's grouped code registers, the cached
// state serves the UI, addresses mask, and unlink clears the key.
func TestCloudLinkAddressesUnlink(t *testing.T) {
	s, base, _ := startAPI(t)
	f := newFakeCloud(t)
	s.Cloud().Configure(cloudlink.Settings{APIURLs: []string{f.srv.URL}, Enabled: false})

	code, body, _ := doJSON(t, "POST", base+"/v1/cloud/link",
		map[string]string{"enrollment_token": "ABCD-EFGH-0123", "name": "mbp"})
	if code != http.StatusOK {
		t.Fatalf("link %d %v", code, body)
	}
	if f.registered != "abcdefgh0123" {
		t.Fatalf("register token = %q; display grouping must normalize", f.registered)
	}
	if body["linked"] != true || body["status"] != "linked" || body["device_name"] != "mbp" {
		t.Fatalf("link shape: %v", body)
	}

	// A second link is a conflict; the caller unlinks first.
	code, body, _ = doJSON(t, "POST", base+"/v1/cloud/link",
		map[string]string{"enrollment_token": "ABCD-EFGH-0123"})
	if code != http.StatusConflict || errCode(body) != "conflict" {
		t.Fatalf("second link: %d %v", code, body)
	}

	// The minted hosted address serves masked, and reveal returns it full.
	if _, err := s.Cloud().MintAddress(t.Context(), "ws_1", "acme"); err != nil {
		t.Fatal(err)
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/cloud/addresses", nil)
	if code != http.StatusOK {
		t.Fatalf("addresses %d %v", code, body)
	}
	rows, _ := body["addresses"].([]any)
	if len(rows) != 1 {
		t.Fatalf("addresses: %v", body)
	}
	row, _ := rows[0].(map[string]any)
	if row["masked"] != true || row["address"] == "a-abc123@mail.example.com" {
		t.Fatalf("masked row: %v", row)
	}
	if row["workspace_id"] != "ws_1" || row["local_part"] == "" {
		t.Fatalf("row shape: %v", row)
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/cloud/addresses?reveal=1", nil)
	if code != http.StatusOK {
		t.Fatalf("reveal %d %v", code, body)
	}
	rows, _ = body["addresses"].([]any)
	row, _ = rows[0].(map[string]any)
	if row["masked"] != false || row["address"] != "a-abc123@mail.example.com" {
		t.Fatalf("revealed row: %v", row)
	}

	// Unlink is confirm-gated (confirm_test covers the gate), drops the
	// row, and deletes the device key from the secrets directory.
	code, body, _ = doJSON(t, "DELETE", base+"/v1/cloud/link?confirm=1", nil)
	if code != http.StatusOK || body["linked"] != false {
		t.Fatalf("unlink %d %v", code, body)
	}
	if _, err := secrets.Get("cloud_device_key"); err == nil {
		t.Fatal("device key survived unlink")
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/cloud/status", nil)
	if code != http.StatusOK || body["linked"] != false || body["status"] != "not_linked" {
		t.Fatalf("status after unlink: %d %v", code, body)
	}
}

func logLines(t *testing.T, body map[string]any) []string {
	t.Helper()
	raw, ok := body["lines"].([]any)
	if !ok {
		t.Fatalf("lines missing: %v", body)
	}
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		s, _ := v.(string)
		out = append(out, s)
	}
	return out
}

func newFakeCloud(t *testing.T) *fakeCloud {
	t.Helper()
	f := &fakeCloud{nextAddr: "a-abc123", nextHook: "tok-1"}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/devices":
			var body struct {
				EnrollmentToken string `json:"enrollment_token"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.registered = body.EnrollmentToken
			if f.full != nil {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write(f.full)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"device_id": "01DEVICE0000000000000000AA"})
		case r.Method == "POST" && r.URL.Path == "/v1/addresses":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"id": "01ADDR000000000000000000AA", "local_part": f.nextAddr,
				"address": f.nextAddr + "@mail.example.com",
			})
		case r.Method == "POST" && r.URL.Path == "/v1/hooks":
			f.hookCalls++
			_ = json.NewEncoder(w).Encode(map[string]string{
				"id": "01HOOK00000000000000000AA", "token": f.nextHook,
				"url": "https://in.example.com/hook/" + f.nextHook,
			})
		case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/v1/hooks/"):
			w.WriteHeader(http.StatusNoContent)
		case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/v1/addresses/"):
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// TestCloudLinkRequestRoutes covers the link by email routes against a
// fake worker: 202, 400, 409, 412, 429, resend, and cancel.
func TestCloudLinkRequestRoutes(t *testing.T) {
	s, base, _ := startAPI(t)
	var (
		mu     sync.Mutex
		limit  bool
		resend int
		name   string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/devices/requests":
			if limit {
				w.Header().Set("Retry-After-Ms", "90000")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			var body struct{ Name string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			name = body.Name
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"request_id":"req1","poll_secret":"sec","poll_after_ms":60000,"expires_at":"` +
				time.Now().Add(30*time.Minute).UTC().Format(time.RFC3339) + `"}`))
		case r.Method == "GET" && r.URL.Path == "/v1/devices/requests/req1":
			_, _ = w.Write([]byte(`{"status":"pending"}`))
		case r.Method == "POST" && r.URL.Path == "/v1/devices/requests/req1/resend":
			resend++
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	s.Cloud().Configure(cloudlink.Settings{APIURLs: []string{srv.URL}, Enabled: false})
	t.Cleanup(s.Cloud().Stop)

	// Resend and cancel with nothing open.
	code, body, _ := doJSON(t, "POST", base+"/v1/cloud/link-request/resend", nil)
	if code != http.StatusPreconditionFailed || errCode(body) != "precondition_failed" {
		t.Fatalf("resend with nothing open: %d %v", code, body)
	}
	if code, _, _ := doJSON(t, "DELETE", base+"/v1/cloud/link-request", nil); code != http.StatusNoContent {
		t.Fatalf("cancel with nothing open: %d", code)
	}

	// 400 for a bad email.
	for _, email := range []string{"", "not-an-email", "Ellis <ellis@example.com>"} {
		code, body, _ = doJSON(t, "POST", base+"/v1/cloud/link-request", map[string]string{"email": email})
		if code != http.StatusBadRequest || errCode(body) != "validation" {
			t.Fatalf("email %q: %d %v", email, code, body)
		}
	}

	// 429 carries the backoff.
	mu.Lock()
	limit = true
	mu.Unlock()
	code, body, hdr := doJSON(t, "POST", base+"/v1/cloud/link-request", map[string]string{"email": "ellis@example.com"})
	if code != http.StatusTooManyRequests || errCode(body) != "rate_limited" || hdr.Get("Retry-After") != "90" {
		t.Fatalf("rate limit: %d %v %v", code, body, hdr)
	}
	mu.Lock()
	limit = false
	mu.Unlock()

	// 202 with the pending status; the name defaults.
	code, body, _ = doJSON(t, "POST", base+"/v1/cloud/link-request", map[string]string{"email": "ellis@example.com"})
	if code != http.StatusAccepted {
		t.Fatalf("request: %d %v", code, body)
	}
	pending, _ := body["pending"].(map[string]any)
	if body["linked"] != false || pending["email"] != "ellis@example.com" || pending["status"] != "pending" || pending["request_id"] != "req1" {
		t.Fatalf("request shape: %v", body)
	}
	mu.Lock()
	if name == "" {
		t.Error("the machine name did not default")
	}
	mu.Unlock()
	code, body, _ = doJSON(t, "GET", base+"/v1/cloud/status", nil)
	if p, _ := body["pending"].(map[string]any); code != http.StatusOK || p["status"] != "pending" {
		t.Fatalf("status: %d %v", code, body)
	}

	code, body, _ = doJSON(t, "POST", base+"/v1/cloud/link-request/resend", nil)
	if code != http.StatusOK || body["pending"] == nil {
		t.Fatalf("resend: %d %v", code, body)
	}
	mu.Lock()
	if resend != 1 {
		t.Errorf("resend calls = %d", resend)
	}
	mu.Unlock()

	if code, _, _ := doJSON(t, "DELETE", base+"/v1/cloud/link-request", nil); code != http.StatusNoContent {
		t.Fatalf("cancel: %d", code)
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/cloud/status", nil)
	if code != http.StatusOK || body["pending"] != nil {
		t.Fatalf("status after cancel: %d %v", code, body)
	}

	// 409 when the machine is linked.
	f := newFakeCloud(t)
	s.Cloud().Configure(cloudlink.Settings{APIURLs: []string{f.srv.URL}, Enabled: false})
	if code, body, _ := doJSON(t, "POST", base+"/v1/cloud/link", map[string]string{"enrollment_token": "ABCD-EFGH"}); code != http.StatusOK {
		t.Fatalf("link: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "POST", base+"/v1/cloud/link-request", map[string]string{"email": "ellis@example.com"})
	if code != http.StatusConflict || errCode(body) != "conflict" {
		t.Fatalf("request while linked: %d %v", code, body)
	}
}

type fakeRestarter struct{ calls chan struct{} }

func (f *fakeRestarter) RestartDaemon() error {
	f.calls <- struct{}{}
	return nil
}

// TestSystemRestartRoute uses a fake restarter, so no real service restarts.
func TestSystemRestartRoute(t *testing.T) {
	fake := &fakeRestarter{calls: make(chan struct{}, 1)}
	_, base := startTestServerOpts(t, api.Options{Restarter: fake})
	if code, body, _ := doJSON(t, "POST", base+"/v1/system/restart", nil); code != 400 || errCode(body) != "validation" {
		t.Fatalf("restart without confirm %d %v", code, body)
	}
	code, body, _ := doJSON(t, "POST", base+"/v1/system/restart?confirm=1", nil)
	if code != 202 || body["ok"] != true {
		t.Fatalf("restart %d %v", code, body)
	}
	select {
	case <-fake.calls:
	case <-time.After(5 * time.Second):
		t.Fatal("RestartDaemon not called")
	}

	_, plain := startTestServer(t)
	if code, body, _ := doJSON(t, "POST", plain+"/v1/system/restart?confirm=1", nil); code != 501 || errCode(body) != "unavailable" {
		t.Fatalf("restart with no service %d %v", code, body)
	}
}
