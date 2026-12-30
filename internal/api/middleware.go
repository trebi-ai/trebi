package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/tools"
)

// statusWriter records the response code for the audit log.
type statusWriter struct {
	http.ResponseWriter
	code    int
	capture bool
	errBody []byte
}

// mcpCaptureCap limits the request and error bytes that the audit log reads.
const mcpCaptureCap = 1024

func (w *statusWriter) WriteHeader(code int) {
	w.code = code
	w.ResponseWriter.WriteHeader(code)
}

// Write keeps the start of an error reply when capture is on.
func (w *statusWriter) Write(p []byte) (int, error) {
	if w.capture && w.code >= 400 && len(w.errBody) < mcpCaptureCap {
		w.errBody = append(w.errBody, p[:min(len(p), mcpCaptureCap-len(w.errBody))]...)
	}
	return w.ResponseWriter.Write(p)
}

// Flush lets SSE handlers stream through the audit wrapper.
func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap supports http.ResponseController passthrough.
func (w *statusWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// Hijack lets WebSocket upgrades pass through the audit wrapper.
func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("underlying writer does not implement http.Hijacker")
	}
	return h.Hijack()
}

// bodyPrefix keeps the first bytes of a request body that the handler reads.
// It passes read errors through unchanged.
type bodyPrefix struct {
	io.ReadCloser
	buf []byte
}

func (b *bodyPrefix) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if room := mcpCaptureCap - len(b.buf); room > 0 && n > 0 {
		b.buf = append(b.buf, p[:min(n, room)]...)
	}
	return n, err
}

// noTraversalMiddleware rejects a request path containing a "." or ".."
// segment. http.ServeMux would otherwise clean the path and answer 307 before
// any handler runs, which silently drops a PUT body and reports success to the
// caller. The jail check in the file handlers never sees such a request.
func noTraversalMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if seg, bad := dotSegment(r.URL.EscapedPath()); bad {
			writeErr(w, http.StatusBadRequest, "validation",
				"path segment "+strconv.Quote(seg)+" is not allowed; use a path relative to the resource root")
			return
		}
		// A resource path that itself starts with "/" produces a doubled
		// slash. ServeMux would clean it and answer 307, so the caller sees a
		// redirect instead of the real mistake: an absolute path.
		if strings.Contains(r.URL.EscapedPath(), "//") {
			writeErr(w, http.StatusBadRequest, "validation",
				"path must be relative to the resource root; absolute paths are not allowed")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func dotSegment(p string) (string, bool) {
	for _, seg := range strings.Split(p, "/") {
		// Catch percent-encoded forms (%2e%2e) as well as literal dots.
		if unescaped, err := url.PathUnescape(seg); err == nil {
			seg = unescaped
		}
		if seg == "." || seg == ".." {
			return seg, true
		}
	}
	return "", false
}

func (s *Server) auditMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rw := &statusWriter{ResponseWriter: w, code: 200}
		isMCP := r.Method == http.MethodPost && r.URL.Path == "/mcp"
		var prefix *bodyPrefix
		if isMCP {
			rw.capture = true
			prefix = &bodyPrefix{ReadCloser: r.Body}
			r.Body = prefix
		}
		next.ServeHTTP(rw, r)
		level := slog.LevelInfo
		if isPollRoute(r) && rw.code < 400 {
			// The tray polls these every 2s. At INFO they bury real activity.
			level = slog.LevelDebug
		}
		attrs := []any{
			"method", r.Method,
			"route", r.URL.Path,
			"status", rw.code,
			"duration_ms", time.Since(start).Milliseconds(),
			"actor", r.Header.Get(tools.HeaderActor),
			"run_id", r.Header.Get(tools.HeaderRunID),
			"actor_kind", func() string {
				if a, ok := tools.ActorFrom(r.Context()); ok {
					return a.Kind
				}
				return "human"
			}(),
			"actor_job", func() string {
				if a, ok := tools.ActorFrom(r.Context()); ok {
					return a.Job
				}
				return ""
			}(),
			"actor_run_id", func() string {
				if a, ok := tools.ActorFrom(r.Context()); ok {
					return a.RunID
				}
				return ""
			}(),
		}
		if isMCP && rw.code >= 400 {
			method, code, msg := mcpFailure(r, prefix.buf, rw)
			attrs = append(attrs, "mcp_method", method, "mcp_code", code, "mcp_error", msg)
		}
		s.log.Log(r.Context(), level, "api.request", attrs...)
	})
}

// mcpFailure reads the JSON-RPC method, error code, and error message of a
// failed /mcp request.
func mcpFailure(r *http.Request, reqPrefix []byte, rw *statusWriter) (method string, code int, msg string) {
	method = r.Header.Get("Mcp-Method")
	if method == "" && len(reqPrefix) < mcpCaptureCap {
		var req struct {
			Method string `json:"method"`
		}
		if json.Unmarshal(reqPrefix, &req) == nil {
			method = req.Method
		}
	}
	ct := rw.Header().Get("Content-Type")
	if strings.HasPrefix(strings.ToLower(ct), "text/plain") {
		line, _, _ := strings.Cut(strings.TrimSpace(string(rw.errBody)), "\n")
		line = strings.TrimSpace(line)
		if rs := []rune(line); len(rs) > 200 {
			line = string(rs[:200])
		}
		return method, 0, line
	}
	if c, m, ok := cloudlink.RPCErrorOf(ct, string(rw.errBody)); ok {
		return method, c, m
	}
	return method, 0, ""
}

// isPollRoute reports whether r is a routine background read. Only successful
// ones are demoted: a failing poll still says so at INFO.
func isPollRoute(r *http.Request) bool {
	if r.Method == http.MethodPut && r.URL.Path == "/v1/presence" {
		return true
	}
	if r.Method != http.MethodGet {
		// A successful /mcp call logs at DEBUG: the inner /v1 request it
		// dispatched already logged at INFO.
		return r.Method == http.MethodPost && r.URL.Path == "/mcp"
	}
	switch r.URL.Path {
	case "/v1/system/health", "/v1/runs/session-state", "/v1/linked-folders/resolve":
		return true
	}
	return false
}

const (
	defaultListLimit = 50
	maxListLimit     = 200
)

// parseLimit reads ?limit= with default 50 and a hard cap of 200.
func parseLimit(r *http.Request) int {
	n, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if n <= 0 {
		return defaultListLimit
	}
	if n > maxListLimit {
		return maxListLimit
	}
	return n
}

// parseTimeFilter reads a since/until value. It takes RFC3339, or a duration
// such as 24h meaning "that long ago". An empty value returns "".
func parseTimeFilter(v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", nil
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t.UTC().Format(time.RFC3339), nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return "", fmt.Errorf("want RFC3339 or a duration such as 24h, got %q", v)
	}
	return time.Now().UTC().Add(-d).Format(time.RFC3339), nil
}

// parseWait reads ?wait_ms= as a long-poll duration, capped at runs.MaxWait.
func parseWait(r *http.Request) time.Duration {
	n, _ := strconv.Atoi(r.URL.Query().Get("wait_ms"))
	if n <= 0 {
		return 0
	}
	d := time.Duration(n) * time.Millisecond
	if d > runs.MaxWait {
		return runs.MaxWait
	}
	return d
}

// parseULIDCursor reads ?cursor=. Empty is ok; a malformed ULID is a 400.
func parseULIDCursor(w http.ResponseWriter, r *http.Request, kind string) (string, bool) {
	cursor := r.URL.Query().Get("cursor")
	if cursor == "" {
		return "", true
	}
	if _, err := ulid.Parse(cursor); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", "malformed cursor: not a "+kind+" id")
		return "", false
	}
	return cursor, true
}

// Idempotency scopes keep run and job keys apart in one table.
const (
	idempotencyRuns = "runs"
	idempotencyJobs = "jobs"
)

// idempotencyKey reads the Idempotency-Key header, falling back to the body field.
func idempotencyKey(r *http.Request, bodyKey string) string {
	if h := strings.TrimSpace(r.Header.Get("Idempotency-Key")); h != "" {
		return h
	}
	return strings.TrimSpace(bodyKey)
}

// bulkIDs reads the {"ids": [...]} body of a bulk verb. An empty list is a 400,
// because a silent no-op would read as success.
func bulkIDs(w http.ResponseWriter, r *http.Request) ([]string, bool) {
	var body struct {
		IDs []string `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return nil, false
	}
	if len(body.IDs) == 0 {
		writeErr(w, http.StatusBadRequest, "validation", "ids must hold at least one id")
		return nil, false
	}
	return body.IDs, true
}

// applyBulk runs verb over ids and returns the per-id outcome. One failure does
// not stop the rest: the caller sees which id failed and why.
func applyBulk(ctx context.Context, ids []string, verb func(context.Context, string) error) map[string]any {
	done := make([]string, 0, len(ids))
	failed := map[string]string{}
	for _, id := range ids {
		if err := verb(ctx, id); err != nil {
			failed[id] = err.Error()
			continue
		}
		done = append(done, id)
	}
	out := map[string]any{"ok": done, "count": len(done)}
	if len(failed) > 0 {
		out["failed"] = failed
	}
	return out
}
