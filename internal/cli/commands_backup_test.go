package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestBackupCommands(t *testing.T) {
	const (
		status = `{"enabled":true,"linked":true,"allowed":true,"key":{"present":true,"saved_at":"2026-12-26T06:00:00Z","also_on":[]},"state":"idle",
			"usage":{"bytes":1073741824,"quota_bytes":10737418240},
			"sets":[{"set":"ws_1","kind":"workspace","name":"Acme","on":true,"bytes":2097152},{"set":"machine-dev_1","kind":"machine","name":"Mini","on":true}]}`
		op      = `{"id":"01ABC","kind":"backup","state":"running","phase":"send","items":[{"set":"ws_1","name":"Acme","state":"running"}]}`
		storage = `{"folders":[{"workspace":"Acme","path":"videos","bytes":1024,"out":true}],"rest":{}}`
	)
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, strings.TrimSpace(r.Method+" "+r.URL.RequestURI()+" "+string(b)))
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/workspaces"):
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodDelete, strings.HasPrefix(r.URL.Path, "/v1/backups/reset"):
			w.WriteHeader(http.StatusNoContent)
		case strings.Contains(r.URL.Path, "/ops/"), r.URL.Path == "/v1/backups/run", r.URL.Path == "/v1/backups/files":
			_, _ = io.WriteString(w, op)
		case r.URL.Path == "/v1/backups/storage", r.URL.Path == "/v1/backups/left-out":
			_, _ = io.WriteString(w, storage)
		case r.URL.Path == "/v1/backups/sets":
			_, _ = io.WriteString(w, `{"key_ok":false,"sets":[{"set":"ws_9","kind":"workspace","name":"Old"}]}`)
		case strings.HasSuffix(r.URL.Path, "/days"):
			_, _ = io.WriteString(w, `{"days":[{"id":"01DAY","taken_at":"2026-12-26T06:00:00Z","new_bytes":4096,"group":"day"}]}`)
		default:
			_, _ = io.WriteString(w, status)
		}
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	file := filepath.Join(t.TempDir(), "acme.trebi-backup")
	for _, c := range []struct{ args, call, out string }{
		{"status", "GET /v1/backups", "1.0 GB of 10.0 GB"},
		{"on", `PATCH /v1/backups {"enabled":true}`, "Backups: idle"},
		{"off acme", `PATCH /v1/backups {"sets":{"ws_1":false}}`, "Acme"},
		{"off machine", `PATCH /v1/backups {"sets":{"machine-dev_1":false}}`, "Mini"},
		{"now", `POST /v1/backups/run {"set":""}`, "Acme: running"},
		{"storage", "GET /v1/backups/storage", "videos"},
		{"leave-out videos -w ws_1", `PUT /v1/backups/left-out {"out":true,"path":"videos","workspace_id":"ws_1"}`, "videos"},
		{"leave-out videos --put-back -w ws_1", `PUT /v1/backups/left-out {"out":false,"path":"videos","workspace_id":"ws_1"}`, "videos"},
		{"sets", "GET /v1/backups/sets", "does not have the recovery key"},
		{"days ws_1", "GET /v1/backups/sets/ws_1/days", "01DAY"},
		{"delete-set ws_1 --force", "DELETE /v1/backups/sets/ws_1?confirm=1", "Deleted."},
		{"reset --force", "POST /v1/backups/reset?confirm=1", "Deleted."},
		{"op 01ABC", "GET /v1/backups/ops/01ABC", "01ABC"},
		{"cancel 01ABC", "POST /v1/backups/ops/01ABC/cancel", "01ABC"},
		{"save-file " + file + " -w ws_1", `POST /v1/backups/files {"path":"` + file + `","workspace_id":"ws_1"}`, "01ABC"},
	} {
		calls = nil
		out, err := runCLI(t, client, append([]string{"backup"}, strings.Fields(c.args)...)...)
		if err != nil || len(calls) == 0 || calls[len(calls)-1] != c.call || !strings.Contains(out, c.out) {
			t.Errorf("backup %s: %v\ncalls %q\nwant %q\n%s", c.args, err, calls, c.call, out)
		}
	}
	// A delete asks first, and the key commands need a terminal, which a test does not have.
	for _, args := range []string{"delete-set ws_1", "reset", "key show", "key enter", "key enter 0123", "key fetch self"} {
		calls = nil
		if out, err := runCLI(t, client, append([]string{"backup"}, strings.Fields(args)...)...); err == nil || len(calls) != 0 {
			t.Errorf("backup %s: %v, calls %q\n%s", args, err, calls, out)
		}
	}
}
