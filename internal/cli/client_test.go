package cli

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/request"
)

func TestStatusErrorText(t *testing.T) {
	t.Parallel()
	c, _ := statusServer(t)
	err := c.GetJSON("/missing", nil)
	var se *StatusError
	if !errors.As(err, &se) || se.Code != http.StatusNotFound {
		t.Fatalf("err %v", err)
	}
	if want := "GET /missing: 404 Not Found: {\"error\":\"no row\"}\n"; err.Error() != want {
		t.Fatalf("text %q, want %q", err.Error(), want)
	}
	if !isNotFound(err) {
		t.Fatal("404 is not found")
	}
	err = c.GetJSON("/boom", nil)
	if isNotFound(err) || !strings.Contains(err.Error(), "404") {
		t.Fatalf("a 500 with 404 in the body is not a 404: %v", err)
	}
	if isNotFound(errors.New("GET /x: 404")) {
		t.Fatal("a plain error is not a 404")
	}
	if err := c.DoHTTP(request.HTTPRequest{Method: "POST", Path: "/denied"}, nil); err == nil || !strings.HasPrefix(err.Error(), "POST /denied: 403 Forbidden: ") {
		t.Fatalf("post err %v", err)
	}
}

func TestStreamLinesStatusError(t *testing.T) {
	t.Parallel()
	c, _ := statusServer(t)
	err := c.StreamLines(context.Background(), "/denied", func([]byte) error { return nil })
	var se *StatusError
	if !errors.As(err, &se) || se.Code != http.StatusForbidden {
		t.Fatalf("err %v", err)
	}
	var got []string
	err = c.StreamLines(context.Background(), "/lines", func(b []byte) error {
		got = append(got, string(b))
		return nil
	})
	if err != nil || len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("lines %v err %v", got, err)
	}
}

func statusServer(t *testing.T) (*APIClient, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/missing":
			http.Error(w, `{"error":"no row"}`, http.StatusNotFound)
		case "/boom":
			http.Error(w, "path /v1/404/x failed", http.StatusInternalServerError)
		case "/denied":
			http.Error(w, "denied", http.StatusForbidden)
		case "/lines":
			_, _ = w.Write([]byte("a\n\nb\n"))
		case "/v1/connectors/missing":
			http.Error(w, "no row", http.StatusNotFound)
		case "/v1/connectors/boom":
			http.Error(w, "store failed", http.StatusInternalServerError)
		case "/v1/connectors/known":
			_, _ = w.Write([]byte(`{"id":"c1"}`))
		default:
			http.Error(w, "unknown", http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)
	return &APIClient{base: srv.URL, httpClient: srv.Client()}, srv
}

// deadlineTransport answers {} and keeps the time that a request may take.
type deadlineTransport struct{ left time.Duration }

func (d *deadlineTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	at, _ := r.Context().Deadline()
	d.left = time.Until(at)
	rec := httptest.NewRecorder()
	_, _ = rec.WriteString("{}")
	return rec.Result(), nil
}

// TestRequestTimeout proves a slow request gets the time that its answer can
// need, and any other request gets the default.
func TestRequestTimeout(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		req  request.HTTPRequest
		want time.Duration
	}{
		"job run":       {request.RunSpec{Job: "reply"}.Build(), 120 * time.Second},
		"agent wake":    {request.RunSpec{Job: "main", Workspace: "ws1"}.BuildAgentWake(), 120 * time.Second},
		"run list":      {get("/v1/runs"), defaultHTTPTimeout},
		"run read":      {get(request.BuildRunGetPath("01RUN", 60_000)), 90 * time.Second},
		"job run, wait": {request.RunSpec{Job: "reply", WaitMS: 300_000}.Build(), 330 * time.Second},
		"share":         {request.ArtifactRef{Ref: "art_1"}.SharePut(request.ArtifactShare{}, true), 15 * time.Minute},
		"connector add": {request.ConnectorInstall{Source: &request.ConnectorSource{URL: "acme/tools"}}.Build(), 12 * time.Minute},
		"app restore":   {request.AppRef{Ref: "app_1"}.Restore(2, false, true), 22 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := &deadlineTransport{}
			c := &APIClient{base: "http://daemon.test", httpClient: &http.Client{Timeout: defaultHTTPTimeout, Transport: d}}
			if err := c.DoHTTP(tc.req, nil); err != nil {
				t.Fatal(err)
			}
			if d.left > tc.want || d.left < tc.want-5*time.Second {
				t.Fatalf("the request may take %s, want %s", d.left, tc.want)
			}
		})
	}
}
