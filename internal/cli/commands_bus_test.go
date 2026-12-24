package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/store"
)

func TestBusStartCursor(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"bus"}, "cursor=latest"},
		{[]string{"bus", "--replay"}, ""},
		{[]string{"bus", "--limit", "1"}, ""},
		{[]string{"bus", "--cursor", "7"}, "cursor=7"},
	} {
		var gotPath string
		srv := fakeStreamHandler(t, func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.RequestURI()
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
		})
		_, _ = runCLI(t, streamClient(srv), tc.args...)
		if tc.want == "" && strings.Contains(gotPath, "cursor=") || !strings.Contains(gotPath, tc.want) {
			t.Fatalf("%v: path %s, want %q", tc.args, gotPath, tc.want)
		}
	}
}

func TestStreamEventsSSEFraming(t *testing.T) {
	t.Parallel()
	srv := fakeStreamHandler(t, func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher.Flush()
		fmt.Fprint(w, ": keepalive\n\n")
		fmt.Fprint(w, "\n")
		fmt.Fprintf(w, "data: %s\n\n", frameJSON(3, "run.created", "run", "01", "created"))
		flusher.Flush()
		<-r.Context().Done()
	})
	var n int
	err := streamClient(srv).StreamEvents(context.Background(), "/v1/stream", func(ev store.StreamEvent) error {
		n++
		if ev.Seq != 3 {
			t.Fatalf("seq %d", ev.Seq)
		}
		return errBusLimit
	})
	if !errors.Is(err, errBusLimit) {
		t.Fatalf("%v", err)
	}
	if n != 1 {
		t.Fatalf("keepalive/blank counted: n=%d", n)
	}
}

func TestStreamEventsSplitFrame(t *testing.T) {
	t.Parallel()
	srv := fakeStreamHandler(t, func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher.Flush()
		fmt.Fprint(w, "data: {\"seq\":1")
		flusher.Flush()
		fmt.Fprint(w, ",\"topic\":\"run.created\"}\n\n")
		flusher.Flush()
		<-r.Context().Done()
	})
	var n int
	err := streamClient(srv).StreamEvents(context.Background(), "/v1/stream", func(ev store.StreamEvent) error {
		n++
		if ev.Seq != 1 || ev.Topic != "run.created" {
			t.Fatalf("%+v", ev)
		}
		return errBusLimit
	})
	if !errors.Is(err, errBusLimit) || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
}

func TestStreamEventsOversizedFrame(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("x", 70*1024)
	payload := fmt.Sprintf(`{"seq":1,"topic":"run.created","attrs":{"n":"%s"}}`, big)
	srv := fakeStreamHandler(t, func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, "data: %s\n\n", payload)
		flusher.Flush()
		<-r.Context().Done()
	})
	var n int
	err := streamClient(srv).StreamEvents(context.Background(), "/v1/stream", func(ev store.StreamEvent) error {
		n++
		if ev.Seq != 1 {
			t.Fatalf("%+v", ev)
		}
		return errBusLimit
	})
	if !errors.Is(err, errBusLimit) || n != 1 {
		t.Fatalf("oversized frame truncated n=%d err=%v", n, err)
	}
}

func TestBusJSONL(t *testing.T) {
	srv := fakeStreamHandler(t, func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, "data: %s\n\n", frameJSON(1, "run.created", "run", "01", "created"))
		fmt.Fprintf(w, "data: %s\n\n", frameJSON(2, "run.updated", "run", "01", "updated"))
		flusher.Flush()
		<-r.Context().Done()
	})
	out, err := runCLI(t, streamClient(srv), "bus", "--replay", "--json", "--limit", "2")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 JSONL lines, got %d: %q", len(lines), out)
	}
	for i, line := range lines {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("line %d: %v %q", i, err, line)
		}
	}
	if strings.HasPrefix(strings.TrimSpace(out), "[") {
		t.Fatal("JSONL must not be a wrapping array")
	}
}

func TestBusDroppedConnectionNamesSeq(t *testing.T) {
	srv := fakeStreamHandler(t, func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, "data: %s\n\n", frameJSON(7, "run.created", "run", "01", "created"))
		flusher.Flush()
	})
	_, err := runCLI(t, streamClient(srv), "bus", "--replay")
	if err == nil {
		t.Fatal("expected drop error")
	}
	if !strings.Contains(err.Error(), "seq 7") || !strings.Contains(err.Error(), "--cursor 7") {
		t.Fatalf("%v", err)
	}
}

func TestStreamEventsTimeoutNotInherited(t *testing.T) {
	t.Parallel()
	srv := fakeStreamHandler(t, func(w http.ResponseWriter, r *http.Request) {
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher.Flush()
		time.Sleep(80 * time.Millisecond)
		fmt.Fprintf(w, "data: %s\n\n", frameJSON(1, "run.created", "run", "01", "created"))
		flusher.Flush()
		<-r.Context().Done()
	})
	client := &APIClient{base: srv.URL, httpClient: &http.Client{Timeout: 30 * time.Millisecond}}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var got store.StreamEvent
	err := client.StreamEvents(ctx, "/v1/stream", func(ev store.StreamEvent) error {
		got = ev
		return errBusLimit
	})
	if !errors.Is(err, errBusLimit) {
		t.Fatalf("%v", err)
	}
	if got.Seq != 1 {
		t.Fatalf("%+v", got)
	}
}

func fakeStreamHandler(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

func streamClient(srv *httptest.Server) *APIClient {
	return &APIClient{base: srv.URL, httpClient: srv.Client()}
}

func frameJSON(seq int64, topic, entity, id, action string) string {
	b, _ := json.Marshal(store.StreamEvent{
		Seq: seq, Topic: topic, Entity: entity, ID: id, Action: action, Revision: 1,
		TS: time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC),
	})
	return string(b)
}
