package api_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/routing"
	"github.com/trebi-ai/trebi/internal/routing/routingtest"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/waittest"
)

func TestRulesTestStages(t *testing.T) {
	_, base, dir := startAPI(t)
	seedGateEvents(t, dir)
	cases := []struct {
		name  string
		body  map[string]any
		match bool
		stage string
	}{
		{"event_id match", map[string]any{"event_id": "e1", "match": "event.data.text === 'hi 0'"}, true, ""},
		{"room miss", map[string]any{"event_id": "e1", "match": "true", "rooms": []string{"r2"}}, false, "room"},
		{"sender miss", map[string]any{"event_id": "e1", "match": "true", "allowlist": []string{"u2"}}, false, "sender"},
		{"extract error", map[string]any{"event_id": "e1", "match": "true", "extract": "nope("}, false, "extract"},
		{"match false", map[string]any{"event_id": "e1", "match": "false"}, false, "match"},
		{"draft protocol shape", map[string]any{"match": "true", "rooms": []string{"r9"},
			"event": map[string]any{"type": "message", "room": map[string]any{"id": "r9"}, "sender": map[string]any{"id": "u9"}}}, true, ""},
		{"draft plain fails room", map[string]any{"match": "true", "rooms": []string{"r9"}, "event": map[string]any{"x": 1}}, false, "room"},
		{"no match takes all", map[string]any{"event": draft("deploy now", false)}, true, ""},
		{"contains hit", map[string]any{"contains": []string{"Deploy"}, "event": draft("deploy now", false)}, true, ""},
		{"contains miss", map[string]any{"contains": []string{"rollback"}, "event": draft("deploy now", false)}, false, "contains"},
		{"bot by default", map[string]any{"event": draft("deploy now", true)}, true, ""},
		{"people only", map[string]any{"from": "people", "event": draft("deploy now", true)}, false, "from"},
		{"bots only", map[string]any{"from": "bots", "event": draft("deploy now", false)}, false, "from"},
		{"anyone", map[string]any{"from": "anyone", "event": draft("deploy now", true)}, true, ""},
	}
	for _, c := range cases {
		code, out, _ := doJSON(t, "POST", base+"/v1/rules/test", c.body)
		if code != 200 || out["matched"] != c.match || out["stage"] != c.stage {
			t.Errorf("%s: %d %v", c.name, code, out)
		}
	}
	code, out, _ := doJSON(t, "POST", base+"/v1/rules/test", map[string]any{
		"event_id": "e1", "match": "event.who === 'Ana'", "extract": "({who: event.sender.name})",
	})
	ex, _ := out["extracted"].(map[string]any)
	if code != 200 || out["room"] != "r1" || out["identity"] != "u1" || ex["who"] != "Ana" || out["matched"] != true {
		t.Fatalf("extracted: %d %v", code, out)
	}
	code, out, _ = doJSON(t, "POST", base+"/v1/rules/test", map[string]any{"replies": "continue", "event": draft("deploy now", false)})
	vars, _ := out["vars"].(map[string]any)
	if code != 200 || out["conversation_key"] != "r9/m9" || out["continues"] != false || vars["text"] != "deploy now" {
		t.Fatalf("conversation key: %d %v", code, out)
	}
	if code, out, _ := doJSON(t, "POST", base+"/v1/rules/test", map[string]any{"batch": "15m", "event": draft("deploy now", false)}); code != 200 || out["batch"] != "15m" {
		t.Fatalf("batch: %d %v", code, out)
	}
	if code, out, _ := doJSON(t, "POST", base+"/v1/rules/test", map[string]any{"batch": "30s", "event": draft("deploy now", false)}); code != 400 || errCode(out) != "validation" {
		t.Fatalf("short batch: %d %v", code, out)
	}
	if code, out, _ := doJSON(t, "POST", base+"/v1/rules/test", map[string]any{"event_id": "nope", "match": "true"}); code != 404 {
		t.Fatalf("missing event: %d %v", code, out)
	}
	if code, out, _ := doJSON(t, "POST", base+"/v1/rules/test", map[string]any{"event_id": "e1", "event": map[string]any{}, "match": "true"}); code != 400 {
		t.Fatalf("both event and event_id: %d %v", code, out)
	}
}

// TestRulesFireEmitsEvent proves a test event stores one row and announces
// it on the bus, and that a job gets one queued outcome.
func TestRulesFireEmitsEvent(t *testing.T) {
	_, base, _ := startAPI(t)
	wsID := fireWorkspace(t, base)
	for i, tc := range []struct {
		job, answer string
		outcome     any
	}{{"", "recorded", nil}, {"ops/j", "queued", "queued"}} {
		code, res, _ := doJSON(t, "POST", base+"/v1/rules/fire", map[string]any{
			"connector": "qtest", "workspace": wsID, "job": tc.job, "match": "true", "event": map[string]any{"x": 1},
		})
		id, _ := res["event_id"].(string)
		if code != http.StatusOK || res["outcome"] != tc.answer || id == "" {
			t.Fatalf("fire %q: %d %v", tc.job, code, res)
		}
		_, list, _ := doJSON(t, "GET", base+"/v1/events?connector=qtest", nil)
		rows, _ := list["events"].([]any)
		if len(rows) != i+1 {
			t.Fatalf("fire %q: events %v", tc.job, rows)
		}
		row, _ := rows[0].(map[string]any)
		if row["id"] != id || row["outcome"] != tc.outcome {
			t.Fatalf("fire %q: event row %v", tc.job, row)
		}
		resp, err := http.Get(base + "/v1/stream?follow=0&cursor=0&topics=event.created")
		if err != nil {
			t.Fatal(err)
		}
		frames, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if n := strings.Count(string(frames), id); n != 1 {
			t.Fatalf("fire %q: %d event.created frames\n%s", tc.job, n, frames)
		}
	}
}

// seedGateEvents stores two protocol-shaped events: e1 in room r1 from u1,
// e2 in room r2 from u2.
func seedGateEvents(t *testing.T, dir string) {
	t.Helper()
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	defer st.Close()
	now := time.Now().UTC()
	for i, ev := range []struct{ id, room, identity, name string }{
		{"e1", "r1", "u1", "Ana"}, {"e2", "r2", "u2", "Bo"},
	} {
		raw := fmt.Sprintf(`{"id":%q,"type":"message","room":{"id":%q},"sender":{"id":%q,"name":%q},"data":{"text":"hi %d"}}`,
			ev.id, ev.room, ev.identity, ev.name, i)
		at := now.Add(time.Duration(i) * time.Second).Format(time.RFC3339Nano)
		if _, err := st.DB().Exec(`INSERT INTO events (id, connector, instance, received_at, raw_json, trace_id, room, identity, sender)
			VALUES (?,?,?,?,?,?,?,?,?)`, ev.id, "whatsapp", "con_wa", at, raw, ev.id, ev.room, ev.identity, ev.name); err != nil {
			t.Fatal(err)
		}
	}
}

// draft is a trebi-connector/1 message event for a rules test.
func draft(text string, bot bool) map[string]any {
	return map[string]any{
		"id": "m9", "type": "message", "ts": "2026-10-01T10:00:00Z", "text": text,
		"room": map[string]any{"id": "r9"}, "sender": map[string]any{"id": "u9", "bot": bot},
	}
}

func TestEventsFollow(t *testing.T) {
	st, base, _, _ := scopeFixture(t)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	start := seedEvent(t, st, "feed", "before", now, 0)

	follow := func(after string) (<-chan string, context.CancelFunc) {
		ctx, cancel := context.WithCancel(t.Context())
		req, _ := http.NewRequestWithContext(ctx, "GET", base+"/v1/events?follow=1&after="+after, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/x-ndjson" {
			t.Fatalf("follow: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
		}
		ids := make(chan string, 16)
		go func() {
			defer resp.Body.Close()
			defer close(ids)
			sc := bufio.NewScanner(resp.Body)
			for sc.Scan() {
				var row map[string]any
				if json.Unmarshal(sc.Bytes(), &row) != nil {
					return
				}
				if id, _ := row["id"].(string); id != "" {
					ids <- id
				}
			}
		}()
		return ids, cancel
	}
	next := func(ids <-chan string) string {
		t.Helper()
		select {
		case id := <-ids:
			return id
		case <-time.After(waittest.D(5 * time.Second)):
			t.Fatal("no event line")
			return ""
		}
	}

	ids, cancel := follow(start)
	var want []string
	for _, s := range []string{"a", "b", "c"} {
		want = append(want, seedEvent(t, st, "feed", s, now, 0))
	}
	var got []string
	for range want {
		got = append(got, next(ids))
	}
	cancel()
	if !slices.Equal(got, want) {
		t.Fatalf("follow ids %v, want %v", got, want)
	}

	// A reconnect from the last id sees only rows written after it.
	ids, cancel = follow(got[len(got)-1])
	defer cancel()
	fresh := seedEvent(t, st, "feed", "d", now, 0)
	if id := next(ids); id != fresh {
		t.Fatalf("reconnect first id %s, want %s (no duplicates)", id, fresh)
	}
}

// seedEvent writes one events row and wakes the bus, as the pipeline does.
func seedEvent(t *testing.T, st *store.Store, connector, summary, at string, catchUp int) string {
	t.Helper()
	id := ulid.Make().String()
	if _, err := st.DB().Exec(`INSERT INTO events (id, connector, instance, received_at, summary, raw_json, trace_id, catch_up)
		VALUES (?,?,?,?,?,?,?,?)`, id, connector, connector, at, summary, `{"s":"`+summary+`"}`, "t", catchUp); err != nil {
		t.Fatal(err)
	}
	st.NotifyBus()
	return id
}

// eventIDs returns the ids of the rows under "events".
func eventIDs(t *testing.T, m map[string]any) []string {
	t.Helper()
	var ids []string
	for _, row := range scopeArr(t, m, "events") {
		ids = append(ids, row["id"].(string))
	}
	return ids
}

// TestRunFromEvent proves the hand run path: the event jobs route, a dry run
// with input sources, the 422 shapes, and the stored outcome of a hand run.
func TestRunFromEvent(t *testing.T) {
	s, base, dir := startAPI(t)
	wsDir := t.TempDir()
	wsID := addWorkspace(t, base, wsDir, "event-run-ws")
	ensureAgent(t, base, wsID, "ops")
	md := "---\nharness: fake\ninputs:\n  body: {type: string, label: Email text, required: true}\n" +
		"  tone: {type: string, default: short}\n" +
		"---\n\nReply to {{body}} in a {{tone}} tone.\n"
	if code, body, _ := doJSON(t, "POST", base+"/v1/jobs", map[string]any{"workspace": wsID, "name": "ops/reply", "markdown": md}); code != 201 {
		t.Fatalf("create %d %v", code, body)
	}
	for name, md := range map[string]string{
		"ops/other": "---\nharness: fake\n---\n\nDo work.\n",
		"ops/picky": "---\nharness: fake\n---\n\nDo work.\n",
		"ops/typed": "---\nharness: fake\n---\n\nDo work.\n",
	} {
		if code, body, _ := doJSON(t, "POST", base+"/v1/jobs", map[string]any{"workspace": wsID, "name": name, "markdown": md}); code != 201 {
			t.Fatalf("create %s %d %v", name, code, body)
		}
	}
	routingtest.Write(t, wsDir, "email", routing.File{Mode: routing.ModeOff, Routes: []routing.Route{
		{ID: "rt_00000000a1", Job: "ops/reply", Gets: routing.GetsByHand, Inputs: job.InputMap{{Name: "body", Value: "{{data.text}}"}}},
		{ID: "rt_00000000a2", Job: "ops/picky", Gets: routing.GetsByHand, Filter: job.TriggerYAML{Match: "false"}},
	}})
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	t.Cleanup(func() { _ = st.Close() })
	conn := connectors.New(st, s.Workspaces(), nil)
	ctx := context.Background()
	empty, err := conn.InjectNative(ctx, "email", map[string]any{"subject": "hi"}, connectors.NativeMeta{SourceID: "m0"})
	if err != nil {
		t.Fatal(err)
	}
	evID, err := conn.InjectNative(ctx, "email", map[string]any{"subject": "hi", "text": "Can we meet?"},
		connectors.NativeMeta{SourceID: "m1", Type: "mail.received"})
	if err != nil {
		t.Fatal(err)
	}

	code, jobs, _ := doJSON(t, "GET", base+"/v1/events/"+evID+"/jobs", nil)
	if code != 200 {
		t.Fatalf("event jobs %d %v", code, jobs)
	}
	byJob := map[string]map[string]any{}
	for _, row := range scopeArr(t, jobs, "jobs") {
		byJob[row["job"].(string)] = row
	}
	if r := byJob["ops/reply"]; len(byJob) != 2 || r["manual"] != true || r["matched"] != true || r["ready"] != true {
		t.Fatalf("event jobs = %v", byJob)
	}
	if p := byJob["ops/picky"]; p["matched"] != false || p["stage"] != "match" {
		t.Fatalf("picky = %v", p)
	}

	run := func(extra map[string]any) (int, map[string]any) {
		t.Helper()
		body := map[string]any{"job": "ops/reply", "workspace": wsID, "event": map[string]any{"id": evID}}
		maps.Copy(body, extra)
		code, out, _ := doJSON(t, "POST", base+"/v1/runs", body)
		return code, out
	}
	if code, out := run(map[string]any{"job": "ops/picky"}); code != 422 || errCode(out) != "event_not_accepted" {
		t.Fatalf("match gate: %d %v", code, out)
	}
	if code, out := run(map[string]any{"job": "ops/picky", "force": true, "dry_run": true}); code != 200 {
		t.Fatalf("force skips match: %d %v", code, out)
	}
	code, dry := run(map[string]any{"dry_run": true})
	if code != 200 {
		t.Fatalf("dry run %d %v", code, dry)
	}
	in, _ := dry["inputs"].(map[string]any)
	body, _ := in["body"].(map[string]any)
	tone, _ := in["tone"].(map[string]any)
	if body["value"] != "Can we meet?" || body["source"] != "map" || tone["value"] != "short" || tone["source"] != "default" {
		t.Fatalf("dry run inputs = %v", in)
	}
	if !strings.Contains(fmt.Sprint(dry["prompt_preview"]), "Can we meet? in a short tone.") {
		t.Fatalf("dry run prompt = %v", dry["prompt_preview"])
	}
	// One of the two bodies has a character across the limit of the preview.
	for _, text := range []string{strings.Repeat("é", 500), "x" + strings.Repeat("é", 500)} {
		_, dry := run(map[string]any{"dry_run": true, "inputs": map[string]any{"body": text}})
		if p := fmt.Sprint(dry["prompt_preview"]); len(p) < 499 || len(p) > 500 || strings.Contains(p, "\uFFFD") {
			t.Fatalf("cut prompt = %d bytes: %q", len(p), p)
		}
	}

	code, sim, _ := doJSON(t, "POST", base+"/v1/jobs/simulate", map[string]any{"workspace": wsID, "job": "ops/reply", "preview": true})
	if code != 200 {
		t.Fatalf("simulate %d %v", code, sim)
	}
	sum, _ := sim["summary"].(map[string]any)
	if sum["events"] != float64(2) || sum["matched"] != float64(2) || sum["ready"] != float64(1) || fmt.Sprint(sum["missing"]) != "map[body:1]" {
		t.Fatalf("simulate summary = %v", sum)
	}
	for _, row := range scopeArr(t, sim, "results") {
		ready := row["event_id"] == evID
		if row["ready"] != ready || row["manual"] != true || (ready && !strings.Contains(fmt.Sprint(row["prompt_preview"]), "Can we meet?")) {
			t.Fatalf("simulate row = %v", row)
		}
	}
	code, sim, _ = doJSON(t, "POST", base+"/v1/jobs/simulate", map[string]any{"workspace": wsID, "job": "ops/reply",
		"event_ids": []string{empty}, "inputs": map[string]any{"body": "typed"}})
	if code != 200 || scopeArr(t, sim, "results")[0]["ready"] != true || fmt.Sprint(scopeArr(t, sim, "results")[0]["asks"]) != "[body]" {
		t.Fatalf("simulate with inputs: %d %v", code, sim)
	}
	routingtest.Write(t, wsDir, "email", routing.File{Mode: routing.ModeOff, Routes: []routing.Route{
		{ID: "rt_00000000a1", Job: "ops/reply", Gets: routing.GetsByHand, Inputs: job.InputMap{{Name: "body", Value: "{{data.text}}"}}},
		{ID: "rt_00000000a2", Job: "ops/picky", Gets: routing.GetsByHand, Filter: job.TriggerYAML{Match: "false"}},
		{ID: "rt_00000000a3", Job: "ops/typed", Gets: routing.GetsEveryMessage, Filter: job.TriggerYAML{Types: []string{"mail.nope"}}},
	}})
	draft := "---\ninputs:\n  n: {type: integer}\n---\n\n{{n}}\n"
	code, sim, _ = doJSON(t, "POST", base+"/v1/jobs/simulate", map[string]any{"workspace": wsID, "job": "ops/typed", "content": draft, "event_ids": []string{evID}})
	if code != 200 || !strings.Contains(mustJSONString(t, sim), `"stage":"type"`) {
		t.Fatalf("simulate draft: %d %v", code, sim)
	}
	if code, out, _ := doJSON(t, "POST", base+"/v1/jobs/simulate", map[string]any{"workspace": wsID}); code != 400 {
		t.Fatalf("simulate no job and no content: %d %v", code, out)
	}

	code, rt, _ := doJSON(t, "POST", base+"/v1/rules/test", map[string]any{"event_id": evID, "workspace": wsID, "job": "ops/reply"})
	rtIn, _ := rt["inputs"].(map[string]any)
	if code != 200 || rt["matched"] != true || fmt.Sprint(rtIn["body"]) != "map[source:map value:Can we meet?]" {
		t.Fatalf("rules test fill: %d %v", code, rt)
	}

	code, out, _ := doJSON(t, "POST", base+"/v1/runs", map[string]any{"job": "ops/reply", "workspace": wsID,
		"event": map[string]any{"id": empty}})
	if code != 422 || errCode(out) != "invalid" {
		t.Fatalf("empty input: %d %v", code, out)
	}
	if code, out = run(map[string]any{"job": "ops/other"}); code != 422 || errCode(out) != "event_not_accepted" {
		t.Fatalf("other job: %d %v", code, out)
	}

	code, list, _ := doJSON(t, "GET", base+"/v1/events?outcome=manual", nil)
	if code != 200 || !slices.Contains(eventIDs(t, list), evID) {
		t.Fatalf("outcome=manual before run: %d %v", code, list)
	}
	code, list, _ = doJSON(t, "GET", base+"/v1/events?accepts="+wsID+"/ops/reply", nil)
	if code != 200 || !slices.Contains(eventIDs(t, list), evID) {
		t.Fatalf("accepts: %d %v", code, list)
	}

	code, created := run(map[string]any{"inputs": map[string]any{"tone": "warm"}})
	if code != 201 {
		t.Fatalf("hand run %d %v", code, created)
	}
	trig, _ := created["trigger"].(map[string]any)
	if trig["event_id"] != evID || trig["source"] != "manual" || trig["route_id"] != "rt_00000000a1" {
		t.Fatalf("run trigger = %v", trig)
	}
	if inputs, _ := created["inputs"].(map[string]any); inputs["tone"] != "warm" || inputs["body"] != "Can we meet?" {
		t.Fatalf("run inputs = %v", created["inputs"])
	}
	if !strings.Contains(fmt.Sprint(created["prompt_preview"]), "in a warm tone.") {
		t.Fatalf("run prompt = %v", created["prompt_preview"])
	}

	code, list, _ = doJSON(t, "GET", base+"/v1/events?outcome=manual", nil)
	if code != 200 || slices.Contains(eventIDs(t, list), evID) {
		t.Fatalf("outcome=manual after run: %d %v", code, list)
	}
	code, ev, _ := doJSON(t, "GET", base+"/v1/events/"+evID, nil)
	if code != 200 || !strings.Contains(mustJSONString(t, ev), `"by":"manual"`) {
		t.Fatalf("event after run: %d %v", code, ev)
	}
}

const (
	rerouteAgentRoute = "rt_00000000c1"
	rerouteJobRoute   = "rt_00000000c2"
)

func TestEventRerouteResolvesInbox(t *testing.T) {
	s, base, wsID, evID, inboxID := rerouteFixture(t)
	code, res, _ := doJSON(t, "POST", base+"/v1/events/"+evID+"/reroute", map[string]any{"workspace": wsID, "to": "ops/reply"})
	if code != http.StatusOK || res["route_id"] != rerouteJobRoute || res["wrong"] != true || res["feedback"] != "disagree" {
		t.Fatalf("reroute = %d %v", code, res)
	}
	it, err := s.Alerts().Get(context.Background(), inboxID)
	if err != nil || !it.Done {
		t.Fatalf("inbox item = %+v, %v", it, err)
	}
	code, dec, _ := doJSON(t, "GET", base+"/v1/decisions/dec_route1", nil)
	if code != http.StatusOK || dec["feedback"] != "disagree" {
		t.Fatalf("decision = %d %v", code, dec)
	}
}

func TestEventRerouteAssistantScope(t *testing.T) {
	s, base, wsID, evID, _ := rerouteFixture(t)
	h := s.Handler()
	do := func(actor tools.Actor, ws string) int {
		t.Helper()
		body := `{"workspace":"` + ws + `","to":"ops"}`
		req := httptest.NewRequest(http.MethodPost, "/v1/events/"+evID+"/reroute", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req.WithContext(tools.WithActor(req.Context(), actor)))
		return rec.Code
	}
	other := addWorkspace(t, base, t.TempDir(), "other-ws")
	if code := do(tools.Actor{Kind: "assistant", Name: "assistant", WorkspaceID: other}, wsID); code != http.StatusForbidden {
		t.Fatalf("other workspace = %d", code)
	}
	if code := do(tools.Actor{Kind: "assistant", Name: "assistant", WorkspaceID: wsID}, ""); code != http.StatusOK {
		t.Fatalf("own workspace = %d", code)
	}
}

// rerouteFixture is a workspace with routing on, an agent route and a job
// route, a chosen conversation (the router picked the agent), a decision,
// and an open Inbox item.
func rerouteFixture(t *testing.T) (s *api.Server, base, wsID, evID, inboxID string) {
	t.Helper()
	s, base, dir := startAPI(t)
	wsDir := t.TempDir()
	wsID = addWorkspace(t, base, wsDir, "reroute-ws")
	ensureAgent(t, base, wsID, "ops")
	md := "---\nharness: fake\ninputs:\n  body: {type: string, required: true}\n---\n\nReply to {{body}}.\n"
	if code, body, _ := doJSON(t, "POST", base+"/v1/jobs", map[string]any{"workspace": wsID, "name": "ops/reply", "markdown": md}); code != 201 {
		t.Fatalf("create %d %v", code, body)
	}
	routingtest.Write(t, wsDir, "email", routing.File{Mode: routing.ModeOn, Routes: []routing.Route{
		{ID: rerouteAgentRoute, Agent: "ops", Gets: routing.GetsChosen},
		{ID: rerouteJobRoute, Job: "ops/reply", Gets: routing.GetsChosen, Inputs: job.InputMap{{Name: "body", Value: "{{data.text}}"}}},
	}})
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	t.Cleanup(func() { _ = st.Close() })
	evID, err := connectors.New(st, s.Workspaces(), nil).InjectNative(context.Background(), "email",
		map[string]any{"subject": "hi", "text": "Can we meet?"},
		connectors.NativeMeta{SourceID: "m1", Type: "mail.received", Room: "INBOX", Thread: "t1"})
	if err != nil {
		t.Fatal(err)
	}
	inboxID, err = s.Alerts().Raise(context.Background(), alerts.RaiseOpts{
		Kind: alerts.KindRouteWait, Subject: alerts.RouteWaitSubject("dec_route1", evID), WorkspaceID: wsID, Connector: "email",
	})
	if err != nil {
		t.Fatal(err)
	}
	db := st.DB()
	if _, err := db.Exec(`INSERT INTO decisions (id, workspace_id, kind, kind_version, subject_kind, subject_id, decider,
		method, status, outcome, questions_json, took_ms, created_at) VALUES ('dec_route1', ?, 'event.route', 1, 'event', ?, 'fake',
		'verbal', 'ok', 'ask', '[]', 5, '2099-01-01T00:00:00Z')`, wsID, evID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT OR REPLACE INTO route_choices (workspace_id, connection, conversation_key, status, route_id, target, method,
		decision_id, pick_route_id, first_event_id, inbox_id, created_at, updated_at) VALUES (?, 'email', 'INBOX/t1', 'waiting', NULL, NULL,
		'router', 'dec_route1', ?, ?, ?, '2099-01-01T00:00:00Z', '2099-01-01T00:00:00Z')`, wsID, rerouteAgentRoute, evID, inboxID); err != nil {
		t.Fatal(err)
	}
	return s, base, wsID, evID, inboxID
}
