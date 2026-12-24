package api_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/hometest"

	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/connectors/protocol/fakeadapter"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/stepexec"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/visor"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// TestMain lets the test binary run as the holder of a visor session, as the
// program of one try of a step, and as the fake adapter.
func TestMain(m *testing.M) {
	if code, ok := stepexec.Main(os.Args); ok {
		os.Exit(code)
	}
	if code, ok := visor.Hold(os.Args); ok {
		os.Exit(code)
	}
	if fakeadapter.Enabled() {
		os.Exit(fakeadapter.Main())
	}
	hometest.Main(m)
}

func TestHealth(t *testing.T) {
	_, base := startTestServer(t)

	resp, err := http.Get(base + "/v1/system/health")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status=%d", resp.StatusCode)
	}
	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	if body["api"] != "v1" || body["version"] == "" {
		t.Fatalf("%v", body)
	}
}

func TestRunsLifecycle(t *testing.T) {
	_, base := startTestServer(t)
	client := &http.Client{Timeout: waittest.D(waittest.Default)}
	wsDir := t.TempDir()
	writeJobFile(t, wsDir, "ops/demo")
	wsID := addWorkspace(t, base, wsDir, "life-ws")

	// create run
	payload := `{"workspace":` + mustQuote(wsID) + `,"harness":"claude","prompt_override":"hello TREBI_RUN_COMPLETE"}`
	req, _ := http.NewRequest("POST", base+"/v1/jobs/ops%2Fdemo/run", bytes.NewBufferString(payload))
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 201 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status=%d body=%s", resp.StatusCode, b)
	}
	var run map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&run)
	id, _ := run["id"].(string)
	if id == "" {
		t.Fatalf("%v", run)
	}
	// With TREBI_FAKE_HARNESS, CreateAndLaunch completes synchronously.
	if st, _ := run["status"].(string); st != "running" && st != "complete" {
		t.Fatalf("status=%v want running|complete: %v", st, run)
	}

	// get
	req, _ = http.NewRequest("GET", base+"/v1/runs/"+id, nil)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("get %d", resp.StatusCode)
	}

	// timeline
	req, _ = http.NewRequest("GET", base+"/v1/runs/"+id+"/timeline", nil)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var tl map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&tl)
	resp.Body.Close()
	segs, _ := tl["segments"].([]any)
	if len(segs) < 1 {
		t.Fatalf("timeline: %v", tl)
	}

	// kill
	req, _ = http.NewRequest("POST", base+"/v1/runs/"+id+"/kill", nil)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("kill %d", resp.StatusCode)
	}

	req, _ = http.NewRequest("GET", base+"/v1/runs/"+id, nil)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = json.NewDecoder(resp.Body).Decode(&run)
	resp.Body.Close()
	// Kill is idempotent: fake harness may already be complete/sentinel.
	st, _ := run["status"].(string)
	if st != "exited" && st != "complete" {
		t.Fatalf("%v", run)
	}
}

// TestRunMarkEndpoint covers POST /v1/runs/{id}/mark: success maps to
// complete, the machine status stays, and clear drops the override.
func TestRunMarkEndpoint(t *testing.T) {
	_, base := startTestServer(t)
	wsDir := t.TempDir()
	writeJobFile(t, wsDir, "ops/markable")
	wsID := addWorkspace(t, base, wsDir, "mark-ws")

	code, run, _ := doJSON(t, "POST", base+"/v1/jobs/ops%2Fmarkable/run", map[string]any{
		"workspace": wsID, "harness": "claude", "prompt_override": "hello TREBI_RUN_COMPLETE",
	})
	if code != 201 {
		t.Fatalf("launch=%d %v", code, run)
	}
	id, _ := run["id"].(string)
	if id == "" {
		t.Fatalf("no run id: %v", run)
	}
	// Kill guarantees a terminal row for the mark.
	if code, body, _ := doJSON(t, "POST", base+"/v1/runs/"+id+"/kill", nil); code != 200 {
		t.Fatalf("kill=%d %v", code, body)
	}
	code, machine, _ := doJSON(t, "GET", base+"/v1/runs/"+id, nil)
	if code != 200 {
		t.Fatalf("get=%d %v", code, machine)
	}
	if machine["outcome"] != nil {
		t.Fatalf("fresh run has outcome: %v", machine)
	}

	if code, _, _ := doJSON(t, "POST", base+"/v1/runs/"+id+"/mark", map[string]any{"status": "bogus"}); code != 400 {
		t.Fatalf("bogus status=%d want 400", code)
	}

	code, marked, _ := doJSON(t, "POST", base+"/v1/runs/"+id+"/mark", map[string]any{
		"status": "success", "note": "digest was sent",
	})
	if code != 200 {
		t.Fatalf("mark=%d %v", code, marked)
	}
	if marked["status"] != machine["status"] {
		t.Fatalf("mark changed machine status: %v -> %v", machine["status"], marked["status"])
	}
	outcome, _ := marked["outcome"].(map[string]any)
	if outcome["status"] != "complete" || outcome["note"] != "digest was sent" {
		t.Fatalf("outcome=%v", outcome)
	}

	code, cleared, _ := doJSON(t, "POST", base+"/v1/runs/"+id+"/mark", map[string]any{"clear": true})
	if code != 200 {
		t.Fatalf("clear=%d %v", code, cleared)
	}
	if cleared["outcome"] != nil {
		t.Fatalf("outcome after clear: %v", cleared["outcome"])
	}
}

func TestRulesTestAndQueueFire(t *testing.T) {
	_, base := startTestServer(t)
	client := &http.Client{Timeout: waittest.D(waittest.Default)}

	body := `{"match":"event.n===1","event":{"n":1}}`
	req, _ := http.NewRequest("POST", base+"/v1/rules/test", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var res map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&res)
	resp.Body.Close()
	if res["matched"] != true {
		t.Fatalf("%v", res)
	}

	fire := `{"connector":"test","workspace":"` + fireWorkspace(t, base) + `","job":"ops/j","match":"true","event":{"x":1}}`
	req, _ = http.NewRequest("POST", base+"/v1/rules/fire", bytes.NewBufferString(fire))
	req.Header.Set("Content-Type", "application/json")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = json.NewDecoder(resp.Body).Decode(&res)
	resp.Body.Close()
	if res["outcome"] != "queued" {
		t.Fatalf("%v", res)
	}

	req, _ = http.NewRequest("GET", base+"/v1/queue?status=pending", nil)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var q map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&q)
	resp.Body.Close()
	items, _ := q["items"].([]any)
	if len(items) < 1 {
		t.Fatalf("queue empty: %v", q)
	}
}

func TestWorkspaceAndJobs(t *testing.T) {
	_, base := startTestServer(t)
	client := &http.Client{Timeout: waittest.D(waittest.Default)}

	wsDir := t.TempDir()
	jobDir := filepath.Join(wsDir, "hello")
	if err := os.MkdirAll(jobDir, 0o755); err != nil {
		t.Fatal(err)
	}
	jobMD := "---\nworking_dir: .\nharness: claude\ntriggers:\n  - cron: \"0 * * * *\"\n---\nDo work.\n"
	if err := os.WriteFile(filepath.Join(jobDir, "JOB.md"), []byte(jobMD), 0o644); err != nil {
		t.Fatal(err)
	}

	payload := `{"path":` + mustQuote(wsDir) + `,"name":"testws","people":[{"name":"ops","ids":["ops@example.com"],"role":"admin"}]}`
	req, _ := http.NewRequest("POST", base+"/v1/workspaces", bytes.NewBufferString(payload))
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var ws map[string]any
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Fatalf("status=%d %s", resp.StatusCode, b)
	}
	_ = json.Unmarshal(b, &ws)
	if ws["id"] == "" {
		t.Fatalf("%v", ws)
	}
	// trebi.yaml minted
	if _, err := os.Stat(filepath.Join(wsDir, "trebi.yaml")); err != nil {
		t.Fatal(err)
	}

	req, _ = http.NewRequest("GET", base+"/v1/jobs", nil)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var jobs map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&jobs)
	resp.Body.Close()
	list, _ := jobs["jobs"].([]any)
	if len(list) < 1 {
		t.Fatalf("jobs: %v", jobs)
	}
}

func TestShadowAllowsManualBlocksTrigger(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s := api.New(st, api.Options{Shadow: true})
	addr, err := s.ListenAndServe("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stopOnCleanup(t, s)
	base := "http://" + addr
	wsDir := t.TempDir()
	writeJobFile(t, wsDir, "ops/j")
	wsID := addWorkspace(t, base, wsDir, "shadow-ws")

	// manual OK
	req, _ := http.NewRequest("POST", base+"/v1/jobs/ops%2Fj/run", bytes.NewBufferString(
		`{"workspace":`+mustQuote(wsID)+`,"reason":"manual","harness":"claude"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Fatalf("manual: %d", resp.StatusCode)
	}

	// trigger blocked
	req, _ = http.NewRequest("POST", base+"/v1/jobs/ops%2Fj/run", bytes.NewBufferString(`{"reason":"trigger"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 503 {
		t.Fatalf("trigger: %d", resp.StatusCode)
	}
}

func TestStreamStaysOpenAndDeliversLateEvent(t *testing.T) {
	_, base := startTestServer(t)

	ctx, cancel := context.WithTimeout(context.Background(), waittest.D(10*time.Second))
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", base+"/v1/stream", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status=%d", resp.StatusCode)
	}

	// Append a bus event after more than two poll intervals.
	go func() {
		time.Sleep(600 * time.Millisecond)
		req2, _ := http.NewRequest("POST", base+"/v1/system/drain", nil)
		if r2, err := http.DefaultClient.Do(req2); err == nil {
			r2.Body.Close()
		}
	}()

	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "data: ") && strings.Contains(line, "system.drain.entered") {
			return // stream stayed open and delivered the late event
		}
	}
	t.Fatalf("stream closed without late event: %v", sc.Err())
}

// TestStreamWakeBeforeRead: each append wakes the stream, so no event waits
// for the poll tick (2 s).
func TestStreamWakeBeforeRead(t *testing.T) {
	_, base := startTestServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), waittest.D(15*time.Second))
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", base+"/v1/stream?cursor=latest", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	const n = 20
	go func() {
		for i := 0; i < n/2; i++ {
			for _, path := range []string{"/v1/system/drain", "/v1/system/undrain"} {
				if r, err := http.Post(base+path, "application/json", nil); err == nil {
					r.Body.Close()
				}
			}
		}
	}()
	start := time.Now()
	got := 0
	sc := bufio.NewScanner(resp.Body)
	for got < n && sc.Scan() {
		if strings.HasPrefix(sc.Text(), "data: ") {
			got++
		}
	}
	if got < n {
		t.Fatalf("got %d of %d events: %v", got, n, sc.Err())
	}
	if d := time.Since(start); d >= waittest.D(1500*time.Millisecond) {
		t.Fatalf("events took %v; the poll tick delivered some", d)
	}
}

func TestStreamCursorLatestSkipsHistory(t *testing.T) {
	_, base := startTestServer(t)
	req, _ := http.NewRequest("POST", base+"/v1/system/drain", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	dump := func(cursor string) string {
		resp, err := http.Get(base + "/v1/stream?follow=0&cursor=" + cursor)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	if got := dump("0"); !strings.Contains(got, "system.drain.entered") {
		t.Fatalf("cursor=0 lost history: %q", got)
	}
	if got := dump("latest"); strings.Contains(got, "data:") {
		t.Fatalf("cursor=latest replayed history: %q", got)
	}
}

// TestStreamOldCursorSendsResetAfterHeaders: a cursor older than the retained
// log gets a system.reset frame with the oldest seq, after the ": ok" line.
func TestStreamOldCursorSendsResetAfterHeaders(t *testing.T) {
	var st *store.Store
	_, base := startTestServerSeeded(t, api.Options{}, func(s *store.Store) { st = s })
	for _, path := range []string{"/v1/system/drain", "/v1/system/undrain"} {
		resp, err := http.Post(base+path, "application/json", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	var oldest int64
	if err := st.DB().QueryRow(`SELECT MAX(seq) FROM event_log`).Scan(&oldest); err != nil || oldest < 2 {
		t.Fatalf("max seq = %d, %v", oldest, err)
	}
	if _, err := st.DB().Exec(`DELETE FROM event_log WHERE seq < ?`, oldest); err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get(base + "/v1/stream?follow=0&cursor=1")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	want := fmt.Sprintf(`: ok

data: {"seq":%d,"topic":"system.reset"}`, oldest)
	if !strings.HasPrefix(string(b), want) {
		t.Fatalf("stream = %q, want prefix %q", b, want)
	}
}

// TestOpenAPI pins the local-API contract: the daemon answers every route
// without a credential. A stray Authorization header or ?token= is ignored, so
// a client that still sends one is not refused. The bind address and the
// network around it are the whole protection.
func TestOpenAPI(t *testing.T) {
	s, base := startTestServer(t)

	// No credential at all.
	code, body, _ := doJSON(t, "GET", base+"/v1/system/health", nil)
	if code != 200 {
		t.Fatalf("health without a token: %d %v", code, body)
	}

	// A wrong bearer token is ignored, not refused.
	req, _ := http.NewRequest("GET", base+"/v1/system/health", nil)
	req.Header.Set("Authorization", "Bearer wrong-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("health with a stray bearer: status=%d", resp.StatusCode)
	}

	// A stray query token is ignored on a plain route and on the stream.
	resp, err = http.Get(base + "/v1/system/health?token=stale")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("health with a query token: status=%d", resp.StatusCode)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, _ = http.NewRequestWithContext(ctx, "GET", base+"/v1/stream?token=stale", nil)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	code = resp.StatusCode
	cancel()
	resp.Body.Close()
	if code != 200 {
		t.Fatalf("stream: status=%d", code)
	}
	s.Shutdown(context.Background())
}

func TestJobRunEndpointLaunchesFakeHarness(t *testing.T) {
	_, base := startTestServer(t)
	wsDir := t.TempDir()
	writeJobFile(t, wsDir, "ops/demo")
	addWorkspace(t, base, wsDir, "jobrun-ws")

	// Unknown job → 404 through the A4 resolver, never a launch.
	code, body, _ := doJSON(t, "POST", base+"/v1/jobs/nope/run", nil)
	if code != 404 || errCode(body) != "not_found" {
		t.Fatalf("unknown job: want 404 not_found got %d %v", code, body)
	}

	code, run, _ := doJSON(t, "POST", base+"/v1/jobs/ops%2Fdemo/run", nil)
	if code != 201 {
		t.Fatalf("status=%d %v", code, run)
	}
	if run["job_name"] != "ops/demo" {
		t.Fatalf("job_name=%v", run["job_name"])
	}
	if st, _ := run["status"].(string); st != "running" && st != "complete" {
		t.Fatalf("status=%v: %v", st, run)
	}
}

func startTestServer(t *testing.T) (*api.Server, string) {
	t.Helper()
	return startTestServerOpts(t, api.Options{})
}

// startTestServerOpts starts a server with caller-chosen options.
func startTestServerOpts(t *testing.T, opts api.Options) (*api.Server, string) {
	t.Helper()
	return startTestServerSeeded(t, opts, nil)
}

func mustQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// TestIdempotentLaunch covers A6.8: a repeated key returns the first run.
func TestIdempotentLaunch(t *testing.T) {
	_, base := startTestServer(t)
	wsDir := t.TempDir()
	writeJobFile(t, wsDir, "ops/idem")
	wsID := addWorkspace(t, base, wsDir, "idem-ws")

	launch := map[string]any{
		"workspace": wsID, "harness": "fake", "prompt_override": "hi",
		"idempotency_key": "k1",
	}
	code, first, _ := doJSON(t, "POST", base+"/v1/jobs/ops%2Fidem/run", launch)
	if code != 201 {
		t.Fatalf("first launch: %d %v", code, first)
	}
	code, second, _ := doJSON(t, "POST", base+"/v1/jobs/ops%2Fidem/run", launch)
	if code != 201 {
		t.Fatalf("repeat launch: %d %v", code, second)
	}
	if first["id"] != second["id"] {
		t.Fatalf("repeat launched a second run: %v vs %v", first["id"], second["id"])
	}

	code, third, _ := doJSON(t, "POST", base+"/v1/jobs/ops%2Fidem/run", map[string]any{
		"workspace": wsID, "harness": "fake", "prompt_override": "hi",
	})
	if code != 201 || third["id"] == first["id"] {
		t.Fatalf("keyless launch must start a new run: %d %v", code, third)
	}

	// The Idempotency-Key header is the same contract as the body field.
	req, _ := http.NewRequest("POST", base+"/v1/jobs/ops%2Fidem/run",
		strings.NewReader(`{"workspace":"`+wsID+`","harness":"fake","prompt_override":"hi"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "k1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var byHeader map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&byHeader)
	if byHeader["id"] != first["id"] {
		t.Fatalf("header key must reuse the first run: %v", byHeader["id"])
	}
}

func TestWriteAPIJSON_UnspecifiedHost(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s := api.New(st, api.Options{})
	if err := s.WriteAPIJSON("0.0.0.0:64119"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "api.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["url"] != "http://127.0.0.1:64119" {
		t.Fatalf("url=%v", doc["url"])
	}
	if int(doc["port"].(float64)) != 64119 {
		t.Fatalf("port=%v", doc["port"])
	}
	// A dual-stack wildcard reports [::] on macOS; the URL stays IPv4.
	if err := s.WriteAPIJSON("[::]:64120"); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(filepath.Join(dir, "api.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["url"] != "http://127.0.0.1:64120" {
		t.Fatalf("wildcard url=%v", doc["url"])
	}
}

// TestCreateRunQueuesBehindLiveRun proves a manual launch waits in the queue
// while a run of the job is live, and a full queue answers 429.
func TestCreateRunQueuesBehindLiveRun(t *testing.T) {
	_, base, dir := startAPI(t)
	wsDir := t.TempDir()
	writeAgentFile(t, wsDir, "ops")
	if err := os.MkdirAll(filepath.Join(wsDir, "agents", "ops", "busy"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, "agents", "ops", "busy", "JOB.md"), []byte("---\nharness: fake\n---\n\nGo.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wsID := addWorkspace(t, base, wsDir, "busy-ws")
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := st.DB().Exec(`INSERT INTO runs (id,workspace_id,job_id,kind,status,trace_id,started_at,updated_at)
		VALUES ('live',?,?,'job','running','trace',?,?)`, wsID, indexedJobID(t, st, wsID, "ops/busy"), now, now); err != nil {
		t.Fatal(err)
	}
	launch := map[string]any{"workspace": wsID, "job": "ops/busy", "kind": "job", "reason": "manual", "harness": "fake"}
	for i := 0; i < dispatch.LaneCap; i++ {
		code, body, _ := doJSON(t, "POST", base+"/v1/runs", launch)
		if code != http.StatusAccepted || body["queued"] != true || body["queue_id"] == "" {
			t.Fatalf("launch %d: %d %v, want 202 queued", i, code, body)
		}
	}
	code, body, _ := doJSON(t, "POST", base+"/v1/runs", launch)
	e, _ := body["error"].(map[string]any)
	if code != http.StatusTooManyRequests || e == nil || e["code"] != "queue_full" {
		t.Fatalf("launch at cap: %d %v, want 429 queue_full", code, body)
	}
}

// enableHarnesses turns on the harnesses that the tests launch. A fresh
// config has every harness off.
func enableHarnesses(t *testing.T, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("tools:\n  claude: {enabled: true}\n  codex: {enabled: true}\n  grok: {enabled: true}\n  opencode: {enabled: true}\n  cursor: {enabled: true}\n  pi: {enabled: true}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// startTestServerSeeded runs seed on the store before the server reads it.
func startTestServerSeeded(t *testing.T, opts api.Options, seed func(*store.Store)) (*api.Server, string) {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Setenv("TREBI_FAKE_HARNESS", "1")
	t.Cleanup(func() { home.SetBase("") })
	enableHarnesses(t, dir)

	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if seed != nil {
		seed(st)
	}

	if opts.LookupLatest == nil {
		opts.LookupLatest = func() (string, string, string, error) {
			return api.Version, "", "", nil
		}
	}
	s := api.New(st, opts)
	addr, err := s.ListenAndServe("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stopOnCleanup(t, s)
	return s, "http://" + addr
}

// TestStopOnCleanupEndsBackground checks that no doctor round of a test server
// runs after its test ends. A slow claude stub holds the first round in exec.
func TestStopOnCleanupEndsBackground(t *testing.T) {
	rounds := func() int {
		buf := make([]byte, 1<<20)
		for {
			n := runtime.Stack(buf, true)
			if n < len(buf) {
				return strings.Count(string(buf[:n]), "api.(*Server).refreshDoctor(")
			}
			buf = make([]byte, 2*len(buf))
		}
	}
	before := rounds()
	t.Run("server", func(t *testing.T) {
		bin := t.TempDir()
		mark := filepath.Join(bin, "started")
		// The trailing ":" stops sh from exec of sleep, so a kill of sh leaves
		// sleep with the output pipe and the probe waits for it.
		stub := "#!/bin/sh\ntouch " + mark + "\nsleep 2\n:\n"
		if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(stub), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		startTestServer(t)
		waittest.Until(t, "the doctor probe to start", func() bool {
			_, err := os.Stat(mark)
			return err == nil
		})
	})
	if after := rounds(); after > before {
		t.Fatalf("%d doctor rounds still run after the test, want at most %d", after, before)
	}
}

// stopOnCleanup stops s and waits for its background work before the earlier
// cleanups close the store and remove the temp home. t.Context() is cancelled
// before the cleanups run, so it cannot bound the wait.
func stopOnCleanup(t *testing.T, s *api.Server) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), waittest.D(waittest.Default))
		defer cancel()
		if err := s.Shutdown(ctx); err != nil {
			t.Errorf("server shutdown: %v", err)
		}
	})
}
