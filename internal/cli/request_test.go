package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/request"
)

// TestDoHTTPRoundTrip drives shipped client against a fake HTTP server for key paths.
func TestDoHTTPRoundTrip(t *testing.T) {
	var gotMethod, gotPath, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.RequestURI()
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/run"):
			_, _ = w.Write([]byte(`{"id":"01TEST","status":"running"}`))
		case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/v1/jobs/"):
			_, _ = w.Write([]byte(`{"deleted":"demo"}`))
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/restart"):
			_, _ = w.Write([]byte(`{"status":"listening"}`))
		case r.Method == "PATCH" && r.URL.Path == "/v1/config":
			_, _ = w.Write([]byte(`{"config":{}}`))
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/ensure"):
			_, _ = w.Write([]byte(`{"name":"claude","ensured":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	// run dry_run + prompt
	req := request.RunSpec{Job: "demo", Workspace: "ws", Prompt: "hi", DryRun: true}.Build()
	var out map[string]any
	if err := client.DoHTTP(req, &out); err != nil {
		t.Fatal(err)
	}
	if gotMethod != "POST" || gotPath != "/v1/jobs/demo/run?workspace=ws" {
		t.Fatalf("got %s %s", gotMethod, gotPath)
	}
	if !strings.Contains(gotBody, `"dry_run":true`) || !strings.Contains(gotBody, `"prompt_override":"hi"`) {
		t.Fatalf("body %s", gotBody)
	}
	if out["id"] != "01TEST" {
		t.Fatalf("out %+v", out)
	}

	// job delete
	req = request.BuildJobDelete("demo", "ws1", "", false, true)
	if err := client.DoHTTP(req, nil); err != nil {
		t.Fatal(err)
	}
	if gotMethod != "DELETE" || !strings.Contains(gotPath, "/v1/jobs/demo") || !strings.Contains(gotPath, "workspace=ws1") {
		t.Fatalf("delete %s %s", gotMethod, gotPath)
	}

	// connector restart
	req = request.BuildConnectorRestart(request.ConnectorRef{Ref: "mail"})
	if err := client.DoHTTP(req, nil); err != nil {
		t.Fatal(err)
	}
	if gotMethod != "POST" || gotPath != "/v1/connectors/mail/restart" {
		t.Fatalf("restart %s %s", gotMethod, gotPath)
	}

	// config set
	req = request.BuildConfigSet("defaults.command", "grok")
	if err := client.DoHTTP(req, nil); err != nil {
		t.Fatal(err)
	}
	if gotMethod != "PATCH" || gotPath != "/v1/config" {
		t.Fatalf("config %s %s", gotMethod, gotPath)
	}
	if !strings.Contains(gotBody, `"defaults.command":"grok"`) {
		t.Fatalf("config body %s", gotBody)
	}

	// harness ensure
	req = request.BuildHarnessEnsure("claude")
	if err := client.DoHTTP(req, &out); err != nil {
		t.Fatal(err)
	}
	if gotMethod != "POST" || gotPath != "/v1/harnesses/claude/ensure" {
		t.Fatalf("ensure %s %s", gotMethod, gotPath)
	}
}

// TestDoHTTPRawRoundTrip covers the file-plane fields: Raw body, ContentType,
// and If-Match on PUT, plus If-Match on DELETE.
func TestDoHTTPRawRoundTrip(t *testing.T) {
	var gotBody, gotContentType, gotIfMatch string
	var gotMethod, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.RequestURI()
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		gotContentType = r.Header.Get("Content-Type")
		gotIfMatch = r.Header.Get("If-Match")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"path":"a.py"}`))
	}))
	defer srv.Close()

	client := &APIClient{base: srv.URL, httpClient: srv.Client()}

	req := request.HTTPRequest{
		Method:      "PUT",
		Path:        "/v1/workspaces/ws1/files/a.py",
		Raw:         []byte("print(1)\n"),
		ContentType: "text/x-python",
		IfMatch:     "etag-1",
	}
	var out map[string]any
	if err := client.DoHTTP(req, &out); err != nil {
		t.Fatal(err)
	}
	if gotMethod != "PUT" || gotPath != "/v1/workspaces/ws1/files/a.py" {
		t.Fatalf("got %s %s", gotMethod, gotPath)
	}
	if gotBody != "print(1)\n" || gotContentType != "text/x-python" || gotIfMatch != "etag-1" {
		t.Fatalf("body=%q ct=%q ifmatch=%q", gotBody, gotContentType, gotIfMatch)
	}
	if out["path"] != "a.py" {
		t.Fatalf("out %+v", out)
	}

	// Default content type for raw bodies.
	req = request.HTTPRequest{Method: "PUT", Path: "/v1/workspaces/ws1/files/b.py", Raw: []byte("x")}
	if err := client.DoHTTP(req, nil); err != nil {
		t.Fatal(err)
	}
	if gotContentType != "application/octet-stream" {
		t.Fatalf("default ct=%q", gotContentType)
	}

	// DELETE with If-Match.
	req = request.HTTPRequest{Method: "DELETE", Path: "/v1/workspaces/ws1/files/a.py", IfMatch: "etag-2"}
	if err := client.DoHTTP(req, nil); err != nil {
		t.Fatal(err)
	}
	if gotMethod != "DELETE" || gotIfMatch != "etag-2" || gotBody != "" {
		t.Fatalf("delete %s ifmatch=%q body=%q", gotMethod, gotIfMatch, gotBody)
	}

	// A JSON Body plus If-Match must still send the body. `trebi job schedule`
	// takes this path, and an empty body reaches the API as a 400.
	req = request.BuildJobPutMarkdown("report", "ws1", "---\ntitle: r\n---\n", "hash-1")
	if err := client.DoHTTP(req, nil); err != nil {
		t.Fatal(err)
	}
	if gotIfMatch != "hash-1" || gotContentType != "application/json" {
		t.Fatalf("ifmatch=%q ct=%q", gotIfMatch, gotContentType)
	}
	if !strings.Contains(gotBody, `"markdown"`) {
		t.Fatalf("body %q", gotBody)
	}
}
