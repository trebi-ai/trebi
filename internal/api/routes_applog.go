package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/artifacts"
)

// appLogPing is the time between two pings of a followed log.
const appLogPing = 15 * time.Second

func (s *Server) handleAppLogs(w http.ResponseWriter, r *http.Request) {
	a, ok := s.appFor(w, r)
	if !ok {
		return
	}
	q, ok := appLogQuery(w, r)
	if !ok {
		return
	}
	if v := r.URL.Query().Get("follow"); v == "1" || v == "true" {
		s.followAppLog(w, r, a.ID, q)
		return
	}
	items, next, err := s.apps.Logs(r.Context(), a.ID, q)
	if err != nil {
		writeAppErr(w, err)
		return
	}
	until, err := s.apps.AppLog().DetailUntil(r.Context(), a.ID)
	if err != nil {
		writeAppErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_cursor": next, "detail_until": timeOrNull(until)})
}

// logBridgeCall wraps w for one call of a page of an app. done writes the
// bridge.call line. A hello that passes writes none: its req is nil. A call of
// the log itself writes none: a loud page must not fill the lines of Trebi.
func (s *Server) logBridgeCall(w http.ResponseWriter, r *http.Request, p artifacts.AppPage, req *artifacts.Request) (http.ResponseWriter, func()) {
	sw := &statusWriter{ResponseWriter: w, code: http.StatusOK, capture: true}
	start := time.Now()
	return sw, func() {
		if s.apps == nil || req == nil && sw.code < http.StatusBadRequest || req != nil && req.Capability == artifacts.CapLog {
			return
		}
		capability, method := "", "hello"
		if req != nil {
			capability, method = string(req.Capability), req.Method
		}
		x := apps.LogLine{Level: apps.LogInfo, Event: "bridge.call", Msg: strings.TrimPrefix(capability+"."+method, "."),
			Trace: apps.TraceFrom(r.Context()), Viewer: p.Viewer.ID, Status: strconv.Itoa(sw.code), MS: time.Since(start).Milliseconds(),
			Fields: map[string]any{"capability": capability, "method": method}}
		if sw.code >= http.StatusBadRequest {
			x.Level, x.Err = apps.LogWarn, errorCodeOf(sw.errBody)
			if sw.code >= http.StatusInternalServerError {
				x.Level = apps.LogError
			}
		}
		if _, err := s.apps.AppLog().Write(context.WithoutCancel(r.Context()), p.ArtifactID, x); err != nil {
			slog.WarnContext(r.Context(), "app log", "artifact_id", p.ArtifactID, "err", err)
		}
	}
}

// errorCodeOf reads the code of an error reply. The capture can cut the end of
// the reply, and the code is its first field.
func errorCodeOf(body []byte) string {
	dec := json.NewDecoder(bytes.NewReader(body))
	for range 4 { // {, "error", {, "code"
		if _, err := dec.Token(); err != nil {
			return ""
		}
	}
	t, _ := dec.Token()
	code, _ := t.(string)
	return code
}

// followAppLog streams the log as `event: log`.
func (s *Server) followAppLog(w http.ResponseWriter, r *http.Request, id string, q apps.LogQuery) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	_ = rc.Flush() // a client that is gone ends the context
	ctx := r.Context()
	lines := make(chan apps.LogLine)
	done := make(chan error, 1)
	go func() { // ends with the request
		done <- s.apps.AppLog().Follow(ctx, id, q, func(x apps.LogLine) {
			select {
			case lines <- x:
			case <-ctx.Done():
			}
		})
	}()
	ping := time.NewTicker(appLogPing)
	defer ping.Stop()
	for {
		select {
		case err := <-done:
			if ctx.Err() == nil {
				s.log.WarnContext(ctx, "app log follow", "artifact_id", id, "err", err)
			}
			return
		case x := <-lines:
			b, err := json.Marshal(x)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "event: log\ndata: %s\n\n", b)
		case <-ping.C:
			_, _ = io.WriteString(w, ": ping\n\n")
		}
		_ = rc.Flush()
	}
}

func (s *Server) handleAppLogDetail(w http.ResponseWriter, r *http.Request) {
	if rejectAnyRunToken(w, r, "turn on detailed logs") {
		return
	}
	a, ok := s.appFor(w, r)
	if !ok {
		return
	}
	var body struct {
		Minutes *int `json:"minutes"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, artifactSmallBody)).Decode(&body); err != nil || body.Minutes == nil {
		writeErr(w, http.StatusBadRequest, "validation", "send minutes, a number from 0 to 120")
		return
	}
	// The minutes are bounded here too, so that the duration cannot overflow.
	m := max(min(*body.Minutes, int(apps.MaxLogDetail.Minutes())+1), -1)
	until, err := s.apps.AppLog().Detail(r.Context(), a.ID, time.Duration(m)*time.Minute)
	if err != nil {
		writeAppErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"detail_until": timeOrNull(until)})
}

// appLogQuery reads the filters of the log. It writes the error and answers
// false for a bad value.
func appLogQuery(w http.ResponseWriter, r *http.Request) (apps.LogQuery, bool) {
	v := r.URL.Query()
	q := apps.LogQuery{Level: v.Get("level"), Trace: v.Get("trace"), Thread: v.Get("thread"), Q: v.Get("q"), Cursor: v.Get("cursor")}
	bad := func(msg string) (apps.LogQuery, bool) {
		writeErr(w, http.StatusBadRequest, "validation", msg)
		return q, false
	}
	for _, list := range v["source"] {
		for _, src := range strings.Split(list, ",") {
			if !slices.Contains([]string{apps.SourceService, apps.SourcePage, apps.SourceTrebi}, src) {
				return bad("source must be service, page, or trebi")
			}
			q.Sources = append(q.Sources, src)
		}
	}
	if q.Level != "" && !slices.Contains([]string{apps.LogDebug, apps.LogInfo, apps.LogWarn, apps.LogError}, q.Level) {
		return bad("level must be debug, info, warn, or error")
	}
	for key, to := range map[string]*time.Time{"since": &q.Since, "until": &q.Until} {
		raw := v.Get(key)
		if raw == "" {
			continue
		}
		if d, err := time.ParseDuration(raw); err == nil && d >= 0 {
			*to = time.Now().Add(-d)
		} else if *to, err = time.Parse(time.RFC3339, raw); err != nil {
			return bad(key + " must be a time such as 2026-01-31T15:00:00Z, or a duration such as 1h")
		}
	}
	// lines is the old name of limit.
	for _, key := range []string{"lines", "limit"} {
		n, ok := numQuery(w, r, key, 1)
		if !ok {
			return q, false
		}
		if n > 0 {
			q.Limit = n
		}
	}
	return q, true
}

// timeOrNull is t on the wire, or null when t is zero.
func timeOrNull(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
