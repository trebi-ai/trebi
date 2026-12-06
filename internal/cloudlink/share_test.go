package cloudlink

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/trebi-ai/trebi/internal/waittest"
)

// shareSink answers share calls. A non-nil gate blocks each call until it closes.
type shareSink struct {
	gate chan struct{}
	res  ShareResult

	mu    sync.Mutex
	calls []ShareCall
}

func (s *shareSink) ServeShareCall(ctx context.Context, f ShareCall) ShareResult {
	s.mu.Lock()
	s.calls = append(s.calls, f)
	s.mu.Unlock()
	if s.gate != nil {
		select {
		case <-s.gate:
		case <-ctx.Done():
		}
	}
	return s.res
}

func (s *shareSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

// TestShareCallRoundTrip: the hello has the cap shares, a share_call gets
// one share_result with the same id, and heartbeats flow during a slow call.
func TestShareCallRoundTrip(t *testing.T) {
	testHome(t)
	st := openStore(t)
	sink := &shareSink{gate: make(chan struct{}), res: ShareResult{Status: ShareOK, Result: json.RawMessage(`{"v":1,"ok":true}`)}}
	caps := make(chan []string, 1)
	got := make(chan map[string]any, 1)
	fc := newFakeCloud(t, func(fc *fakeCloud, conn *websocket.Conn, _ int) {
		hello, ok := fc.recv(conn)
		if !ok {
			return
		}
		caps <- helloCaps(hello)
		fc.send(conn, HelloOK{V: ContractV, Type: "hello_ok", Plan: "pro_cloud", HeartbeatInterval: 1})
		fc.send(conn, ShareCall{
			V: ContractV, Type: "share_call", ID: "call-1", ShareID: "sh1", ArtifactID: "art1", Version: 3,
			Call: json.RawMessage(`{"v":1,"op":"dataset.query"}`),
		})
		released := false
		for {
			m, ok := fc.recv(conn)
			if !ok {
				return
			}
			if m["type"] == "heartbeat" && !released {
				close(sink.gate)
				released = true
			}
			if m["type"] == "share_result" {
				got <- m
				fc.drain(conn, time.Minute)
				return
			}
		}
	})
	svc := New(st).WithShares(sink)
	svc.Configure(Settings{APIURLs: []string{fc.srv.URL}, Enabled: true})
	defer svc.Stop()
	if _, err := svc.Link(context.Background(), "ABCD-EFGH", "mac-mini"); err != nil {
		t.Fatal(err)
	}
	select {
	case c := <-caps:
		if strings.Join(c, ",") != CapShares {
			t.Errorf("hello caps = %v, want [shares]", c)
		}
	case <-time.After(waittest.D(10 * time.Second)):
		t.Fatal("no hello")
	}
	select {
	case m := <-got:
		res, _ := m["result"].(map[string]any)
		if m["id"] != "call-1" || m["status"] != ShareOK || res["ok"] != true || m["v"] != float64(ContractV) {
			t.Fatalf("share_result = %v", m)
		}
	case <-time.After(waittest.D(10 * time.Second)):
		t.Fatal("no share_result")
	}
	if sink.count() != 1 || sink.calls[0].ShareID != "sh1" || string(sink.calls[0].Call) != `{"v":1,"op":"dataset.query"}` {
		t.Fatalf("sink calls = %+v", sink.calls)
	}
}

// TestShareCallLimits covers the replies that the daemon builds.
func TestShareCallLimits(t *testing.T) {
	call := ShareCall{ID: "c", ShareID: "sh1", Call: json.RawMessage(`{}`)}

	none := &socket{svc: &Service{}, shareSlots: make(chan struct{}, shareSlotCount)}
	if r := none.serveShare(context.Background(), call); r.Status != ShareRefused || r.Error == nil || r.Error.Code != "off" {
		t.Fatalf("no sink reply = %+v", r)
	}

	sink := &shareSink{gate: make(chan struct{}), res: ShareResult{Status: ShareOK, Result: json.RawMessage(strings.Repeat(" ", shareBodyCap+1))}}
	sk := &socket{svc: &Service{shares: sink}, shareSlots: make(chan struct{}, shareSlotCount)}

	big := call
	big.Call = json.RawMessage(strings.Repeat(" ", shareBodyCap+1))
	if r := sk.serveShare(context.Background(), big); r.Status != ShareFailed || r.Error.Code != "too_large" {
		t.Fatalf("big call reply = %+v", r)
	}

	var wg sync.WaitGroup
	results := make(chan ShareResult, shareSlotCount)
	for range shareSlotCount {
		wg.Add(1)
		go func() { defer wg.Done(); results <- sk.serveShare(context.Background(), call) }()
	}
	waittest.Until(t, "slots full", func() bool { return sink.count() == shareSlotCount })
	if r := sk.serveShare(context.Background(), call); r.Status != ShareBusy {
		t.Fatalf("ninth reply = %+v", r)
	}
	close(sink.gate)
	wg.Wait()
	close(results)
	for r := range results {
		if r.Status != ShareFailed || r.Error.Code != "too_large" {
			t.Fatalf("oversized result = %+v", r)
		}
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// TestShareClient pins the wire paths, the signature, and the error mapping of the share routes.
func TestShareClient(t *testing.T) {
	t.Parallel()
	var (
		mu    sync.Mutex
		calls []callRecord
		parts []int64
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		raw := ""
		if r.Header.Get("Content-Type") == "application/json" {
			raw = "json"
		}
		mu.Lock()
		calls = append(calls, callRecord{method: r.Method, path: r.URL.Path, body: raw, signed: r.Header.Get(headerSignature) != ""})
		mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/shares":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"sh1","url":"https://share.example.com/sh1","password_version":1}`))
		case r.Method == http.MethodPut && r.URL.Path == "/v1/shares/sh1":
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":{"code":"missing_blobs","message":"x","missing":["aa","bb"]}}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/shares/sh1":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/shares/blobs/check":
			_, _ = w.Write([]byte(`{"missing":["aa"]}`))
		case r.Method == http.MethodPut && r.URL.Path == "/v1/shares/blobs/aa":
			if n != 5 || r.ContentLength != 5 {
				http.Error(w, "bad size", http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/shares/blobs/big/uploads":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"upload_id":"u1"}`))
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v1/shares/blobs/big/uploads/u1/parts/"):
			mu.Lock()
			parts = append(parts, n)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"etag":"e` + r.URL.Path[len(r.URL.Path)-1:] + `"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/shares/blobs/big/uploads/u1/complete":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPut && r.URL.Path == "/v1/shares/runtime/elements@1":
			_, _ = w.Write([]byte(`{"version":"1.0.0","updated":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	c := NewClient(newEndpoints([]string{srv.URL}), Identity{deviceID: "dev-1", key: ed25519.NewKeyFromSeed(knownSeed)})
	ctx := context.Background()

	rec, err := c.CreateShare(ctx, ShareRequest{ArtifactID: "art1"})
	if err != nil || rec.ID != "sh1" || rec.PasswordVersion != 1 {
		t.Fatalf("CreateShare = (%+v, %v)", rec, err)
	}
	var missing *MissingBlobsError
	if _, err := c.UpdateShare(ctx, "sh1", ShareRequest{}); !errors.As(err, &missing) || len(missing.Missing) != 2 || missing.Missing[1] != "bb" {
		t.Fatalf("UpdateShare = %v", err)
	}
	if err := c.DeleteShare(ctx, "sh1"); err != nil {
		t.Fatalf("DeleteShare: %v", err)
	}
	if got, err := c.MissingBlobs(ctx, []string{"aa", "bb"}); err != nil || len(got) != 1 || got[0] != "aa" {
		t.Fatalf("MissingBlobs = (%v, %v)", got, err)
	}
	open := func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader([]byte("hello"))), nil }
	if err := c.PutBlob(ctx, "aa", 5, open); err != nil {
		t.Fatalf("PutBlob: %v", err)
	}
	size := int64(blobPutCap + 1)
	bigOpen := func() (io.ReadCloser, error) { return io.NopCloser(io.LimitReader(zeroReader{}, size)), nil }
	if err := c.PutBlob(ctx, "big", size, bigOpen); err != nil {
		t.Fatalf("PutBlob multipart: %v", err)
	}
	out, err := c.PublishRuntime(ctx, "elements@1", ShareRuntimeRequest{Version: "1.0.0"})
	if err != nil || !out.Updated || out.Version != "1.0.0" {
		t.Fatalf("PublishRuntime = (%+v, %v)", out, err)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, rc := range calls {
		if !rc.signed {
			t.Errorf("%s %s is not signed", rc.method, rc.path)
		}
	}
	if len(parts) != 3 || parts[0] != blobPartSize || parts[1] != blobPartSize || parts[2] != 1 {
		t.Errorf("part sizes = %v", parts)
	}
}

// TestSharePasswordClient checks the method, the path, and the body of the saved password calls.
func TestSharePasswordClient(t *testing.T) {
	t.Parallel()
	var (
		mu    sync.Mutex
		calls []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path+" "+string(raw)+" "+strconv.FormatBool(r.Header.Get(headerSignature) != ""))
		mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/shares/passwords":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"pw1","password_version":1,"shares":[]}`))
		case r.Method == http.MethodPut && r.URL.Path == "/v1/shares/passwords/pw1":
			_, _ = w.Write([]byte(`{"id":"pw1","password_version":2,"shares":[{"id":"sh1","password_version":4}]}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/shares/passwords/pw1":
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":{"code":"in_use","message":"a share uses the password"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	c := NewClient(newEndpoints([]string{srv.URL}), Identity{deviceID: "dev-1", key: ed25519.NewKeyFromSeed(knownSeed)})
	ctx := context.Background()

	rec, err := c.CreateSharePassword(ctx, SharePasswordRequest{Password: "plum-orbit-carpet-41"})
	if err != nil || rec.ID != "pw1" || rec.PasswordVersion != 1 || rec.Shares == nil || len(rec.Shares) != 0 {
		t.Fatalf("CreateSharePassword = (%+v, %v)", rec, err)
	}
	rec, err = c.ChangeSharePassword(ctx, "pw1", SharePasswordRequest{Password: "fig-lamp-river-hill-07"})
	if err != nil || rec.PasswordVersion != 2 || len(rec.Shares) != 1 || rec.Shares[0] != (SharePasswordShare{ID: "sh1", PasswordVersion: 4}) {
		t.Fatalf("ChangeSharePassword = (%+v, %v)", rec, err)
	}
	var api *APIError
	if err := c.DeleteSharePassword(ctx, "pw1"); !errors.As(err, &api) || api.Status != http.StatusConflict || api.Code != CodeInUse {
		t.Fatalf("DeleteSharePassword = %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{
		`POST /v1/shares/passwords {"password":"plum-orbit-carpet-41"} true`,
		`PUT /v1/shares/passwords/pw1 {"password":"fig-lamp-river-hill-07"} true`,
		`DELETE /v1/shares/passwords/pw1  true`,
	}
	if strings.Join(calls, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s", strings.Join(calls, "\n"))
	}
}

// TestShareClientCheckChunks sends no more than 500 hashes in one check.
func TestShareClientCheckChunks(t *testing.T) {
	t.Parallel()
	var sizes []int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req ShareBlobsRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		sizes = append(sizes, len(req.SHAs))
		_, _ = w.Write([]byte(`{"missing":[]}`))
	}))
	t.Cleanup(srv.Close)
	c := NewClient(newEndpoints([]string{srv.URL}), Identity{deviceID: "dev-1", key: ed25519.NewKeyFromSeed(knownSeed)})
	if _, err := c.MissingBlobs(context.Background(), make([]string, 1201)); err != nil {
		t.Fatal(err)
	}
	if len(sizes) != 3 || sizes[0] != 500 || sizes[1] != 500 || sizes[2] != 201 {
		t.Errorf("chunks = %v", sizes)
	}
}
