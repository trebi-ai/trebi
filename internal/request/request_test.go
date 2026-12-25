package request

import (
	"encoding/json"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestRunFromEventBuilders(t *testing.T) {
	t.Parallel()
	spec := RunSpec{Job: "reply", Workspace: "ws1", Event: "01EV", RouteID: "rt_0123456789", Force: true, Inputs: map[string]any{"tone": "warm"}}
	b, _ := json.Marshal(spec.BuildRunsCreate().Body)
	if string(b) != `{"inputs":{"tone":"warm"},"force":true,"reason":"manual","job":"reply","workspace":"ws1","event":{"id":"01EV","route_id":"rt_0123456789"}}` {
		t.Fatalf("runs create %s", b)
	}
	if b, _ := json.Marshal(spec.BuildAgentWake().Body); strings.Contains(string(b), "event") || strings.Contains(string(b), "force") {
		t.Fatalf("wake carries the event: %s", b)
	}
	if r := BuildEventJobs("01EV"); r.Method != "GET" || r.Path != "/v1/events/01EV/jobs" {
		t.Fatalf("event jobs %+v", r)
	}
	if p := (EventsQuery{Outcome: "manual", Accepts: "ws1/reply"}).Path(); p != "/v1/events?accepts=ws1%2Freply&outcome=manual" {
		t.Fatalf("events query %s", p)
	}
	sim := JobSimulate{Workspace: "ws1", Job: "reply", RouteID: "rt_0123456789", EventIDs: []string{"01EV"}, Limit: 5, Preview: true}.Build()
	b, _ = json.Marshal(sim.Body)
	if sim.Path != "/v1/jobs/simulate" || string(b) != `{"workspace":"ws1","job":"reply","route_id":"rt_0123456789","event_ids":["01EV"],"limit":5,"preview":true}` {
		t.Fatalf("simulate %s %s", sim.Path, b)
	}
	if b, _ := json.Marshal((RuleTest{Job: "reply", RouteID: "rt_0123456789"}).body()); !strings.Contains(string(b), `"route_id":"rt_0123456789"`) {
		t.Fatalf("rules test %s", b)
	}
}

func TestBuildJobDelete(t *testing.T) {
	t.Parallel()
	req := BuildJobDelete("demo", "ws1", "", false, false)
	if req.Method != "DELETE" {
		t.Fatalf("method %s", req.Method)
	}
	if !strings.HasPrefix(req.Path, "/v1/jobs/demo") || !strings.Contains(req.Path, "workspace=ws1") {
		t.Fatalf("path %s", req.Path)
	}
	if strings.Contains(req.Path, "confirm=") {
		t.Fatalf("unconfirmed delete must not send confirm: %s", req.Path)
	}
	req = BuildJobDelete("demo", "ws1", "abc123", true, true)
	if !strings.Contains(req.Path, "purge=1") || !strings.Contains(req.Path, "confirm=1") {
		t.Fatalf("purge path %s", req.Path)
	}
	if req.IfMatch != "abc123" {
		t.Fatalf("if-match %q", req.IfMatch)
	}
}

func TestApplyScheduleMarkdown(t *testing.T) {
	t.Parallel()
	src := "---\nharness: claude\ntriggers:\n  - cron: \"0 9 * * *\"\n---\n\nBody.\n"
	out, err := ApplyScheduleMarkdown(src, "@every 30m")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "every: 30m") && !strings.Contains(out, "every: \"30m\"") {
		// yaml may quote or not
		if !strings.Contains(out, "30m") {
			t.Fatalf("missing every: %s", out)
		}
	}
	if strings.Contains(out, "0 9 * * *") {
		t.Fatalf("old cron should be gone: %s", out)
	}
	if !strings.Contains(out, "Body.") {
		t.Fatalf("body lost: %s", out)
	}
	// multi cron (comma+space separator)
	out2, err := ApplyScheduleMarkdown(src, "0 8 * * 1, 50 * * * *")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out2, "0 8 * * 1") || !strings.Contains(out2, "50 * * * *") {
		t.Fatalf("crons: %s", out2)
	}
	// DOW list commas must not split a single cron
	out3, err := ApplyScheduleMarkdown(src, "0 9 * * 1,3,5")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out3, "1,3,5") {
		t.Fatalf("dow list broken: %s", out3)
	}
}

func TestBuildRequestActions(t *testing.T) {
	t.Parallel()
	const forms = `[
		{"type":"review","title":"Reply to Scott Lee","draft":{"format":"markdown","text":"Hi Scott,"},
		 "actions":[
			{"id":"draft","label":"Save as draft","default":true,
			 "call":{"connection":"gmail","operation":"reply","input":{"id":"INBOX:4812","html":"{{html}}"}}},
			{"id":"send","label":"Send now","detail":"Sends at once",
			 "call":{"connection":"gmail","operation":"reply_send","thread":"RE: Sling CLI","input":{"to":["scott@example.com"],"html":"{{html}}"}}},
			{"id":"discard","label":"Discard"}]},
		{"type":"choose","title":"Pick the mails","multi":true,"actions":[{"id":"send","label":"Send now"}],
		 "options":[{"id":"m1","label":"Ana","group":"First mail","draft":{"format":"text","text":"Hi Ana,"},
			"calls":{"send":{"connection":"gmail-2","operation":"send","input":{"to":["ana@example.com"]}}}}]}]`
	var b RequestCreateBody
	if err := json.Unmarshal([]byte(`{"title":"Reply","expires_in":"24h","forms":`+forms+`}`), &b); err != nil {
		t.Fatal(err)
	}
	// Each field of a form reaches the wire as the caller gave it.
	var want, got any
	_ = json.Unmarshal([]byte(`{"title":"Reply","expires_in":"24h","forms":`+forms+`}`), &want)
	req := BuildRequestCreate(b)
	raw, err := json.Marshal(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(raw, &got)
	if req.Method != "POST" || req.Path != "/v1/requests" || !reflect.DeepEqual(want, got) {
		t.Fatalf("create %+v %s", req, raw)
	}
	var a RequestAnswerBody
	in := `{"forms":[{"idx":0,"decision":"choose","choices":["m1"],"action":"send","edits":{"m1":"Hi Ana,\n\nChanged."}}],"via":"cli"}`
	if err := json.Unmarshal([]byte(in), &a); err != nil {
		t.Fatal(err)
	}
	req = BuildRequestAnswer("R1", a, "3")
	body, _ := json.Marshal(req.Body)
	if req.Method != "POST" || req.Path != "/v1/requests/R1/answer" || req.IfMatch != "3" || string(body) != in {
		t.Fatalf("answer %+v %s", req, body)
	}
}

func TestBuildWorkspaceAndMemoryAndRules(t *testing.T) {
	t.Parallel()
	req := BuildWorkspaceDelete("ws1", false, false)
	if req.Method != "DELETE" || req.Path != "/v1/workspaces/ws1" {
		t.Fatalf("delete %+v", req)
	}
	req = BuildWorkspaceDelete("ws1", true, false)
	if req.Path != "/v1/workspaces/ws1?confirm=1" {
		t.Fatalf("confirmed delete %+v", req)
	}
	req = BuildWorkspaceDelete("ws1", true, true)
	if req.Path != "/v1/workspaces/ws1?confirm=1&delete_folder=1" {
		t.Fatalf("delete with folder %+v", req)
	}
	// The first call of a delete has no confirm. It must not lose the other choices.
	req = BuildAgentDelete("ws1", "cmo", AgentDelete{Purge: true, MoveJobsTo: "cfo"})
	if req.Path != "/v1/workspaces/ws1/agents/cmo?move_jobs_to=cfo&purge=1" {
		t.Fatalf("agent delete with no confirm %+v", req)
	}
	req = BuildWorkspaceRename("ws1", "new")
	if req.Method != "PATCH" {
		t.Fatalf("rename %+v", req)
	}
	req = BuildWorkspaceMove("ws1", "/tmp/new", true, true, true)
	if req.Method != "POST" || req.Path != "/v1/workspaces/ws1/move?confirm=1" {
		t.Fatalf("move %+v", req)
	}
	body, _ := req.Body.(map[string]any)
	if body["path"] != "/tmp/new" || body["mkdir"] != true || body["dry_run"] != true {
		t.Fatalf("move body %+v", body)
	}
	req = JobMemory("demo", "ws1").Put("hello", "h2", false)
	if req.Method != "PUT" || !strings.Contains(req.Path, "/memory") || req.IfMatch != "h2" {
		t.Fatalf("mem put %+v", req)
	}
	if strings.Contains(req.Path, "force") {
		t.Fatalf("mem put must omit force when false: %s", req.Path)
	}
	req = JobMemory("demo", "ws1").Put("hello", "", true)
	if !strings.Contains(req.Path, "force=1") {
		t.Fatalf("mem put force %+v", req)
	}
	req = JobMemory("demo", "ws1").Clear("", true)
	if req.Method != "DELETE" || !strings.Contains(req.Path, "confirm=1") {
		t.Fatalf("mem clear %+v", req)
	}
	if req.Body != nil {
		t.Fatalf("mem clear must carry no body: %+v", req.Body)
	}
	req = RuleTest{Match: "true", Extract: "x"}.Build("", "", map[string]any{"a": 1})
	if req.Method != "POST" || req.Path != "/v1/rules/test" {
		t.Fatalf("rules test %+v", req)
	}
	req = RuleTest{Match: "true", Rooms: []string{"r1"}}.Build("01E", "", nil)
	if b := req.Body.(map[string]any); b["event_id"] != "01E" || b["event"] != nil || len(b["rooms"].([]string)) != 1 {
		t.Fatalf("rules test by id %+v", req)
	}
	req = RuleTest{Match: "true"}.BuildBatch([]string{"01A", "01B"})
	if req.Path != "/v1/rules/test-batch" || len(req.Body.(map[string]any)["event_ids"].([]string)) != 2 {
		t.Fatalf("rules test batch %+v", req)
	}
	req = BuildRulesFire("mail", "ws", "job", "true", "", map[string]any{"a": 1}, "rt_0123456789")
	if req.Path != "/v1/rules/fire" {
		t.Fatalf("rules fire %+v", req)
	}
	req = BuildConnectorConnect(ConnectorRef{Ref: "mail"})
	if req.Path != "/v1/connectors/mail/connect" {
		t.Fatalf("connect %+v", req)
	}
	req = BuildConnectorDisconnect(ConnectorRef{Ref: "mail"})
	if req.Path != "/v1/connectors/mail/disconnect" {
		t.Fatalf("disconnect %+v", req)
	}
}

func TestFileRootRawRequests(t *testing.T) {
	t.Parallel()
	put := WorkspaceFiles("ws1").Put("a/b.py", []byte("x=1\n"), "text/x-python", "etag-1")
	if put.Method != "PUT" || put.Path != "/v1/workspaces/ws1/files/a/b.py" {
		t.Fatalf("%+v", put)
	}
	if string(put.Raw) != "x=1\n" || put.ContentType != "text/x-python" || put.IfMatch != "etag-1" {
		t.Fatalf("%+v", put)
	}
	del := WorkspaceFiles("ws1").Delete("a/b.py", "etag-2", false)
	if del.Method != "DELETE" || del.Path != "/v1/workspaces/ws1/files/a/b.py" || del.IfMatch != "etag-2" || del.Raw != nil {
		t.Fatalf("%+v", del)
	}
	if c := WorkspaceFiles("ws1").Delete("a/b.py", "", true); c.Path != "/v1/workspaces/ws1/files/a/b.py?confirm=1" {
		t.Fatalf("confirmed %+v", c)
	}
	jp := JobFiles("nightly", "ws1").Put("run.py", []byte("print(1)"), "", "")
	if jp.Path != "/v1/jobs/nightly/files/run.py?workspace=ws1" || jp.ContentType != "" || jp.IfMatch != "" {
		t.Fatalf("%+v", jp)
	}
	jd := JobFiles("nightly", "ws1").Delete("run.py", "e", false)
	if jd.Path != "/v1/jobs/nightly/files/run.py?workspace=ws1" || jd.IfMatch != "e" {
		t.Fatalf("%+v", jd)
	}
	sp := SkillFiles(SkillRef{Name: "deploy"}).Put("run.sh", []byte("set -e\n"), "", "e2")
	if sp.Path != "/v1/skills/deploy/files/run.sh" || sp.IfMatch != "e2" {
		t.Fatalf("%+v", sp)
	}
	sd := SkillFiles(SkillRef{Name: "deploy"}).Delete("run.sh", "", false)
	if sd.Path != "/v1/skills/deploy/files/run.sh" || sd.IfMatch != "" {
		t.Fatalf("%+v", sd)
	}
}

// TestIfMatchOnDocumentWrites covers A3: every file-backed document write
// carries If-Match, so a concurrent edit is refused instead of clobbered.
func TestIfMatchOnDocumentWrites(t *testing.T) {
	t.Parallel()
	cases := map[string]HTTPRequest{
		"job put":                BuildJobPutMarkdown("demo", "ws1", "# job", "h"),
		"job delete":             BuildJobDelete("demo", "ws1", "h", false, true),
		"job pause":              BuildJobPause("demo", "ws1", "h", true),
		"job unpause":            BuildJobPause("demo", "ws1", "h", false),
		"job memory put":         JobMemory("demo", "ws1").Put("m", "h", false),
		"job memory clear":       JobMemory("demo", "ws1").Clear("h", true),
		"assistant override put": BuildAssistantSettingsPut("ws1", map[string]any{"mode": "ask"}, "h"),
		"assistant mem put":      AssistantMemory("ws1").Put("m", "h", false),
		"assistant mem clr":      AssistantMemory("ws1").Clear("h", true),
		"skill put":              BuildSkillPut(SkillRef{Name: "demo"}, "# s", "h"),
	}
	for name, req := range cases {
		if req.IfMatch != "h" {
			t.Errorf("%s: if-match %q, want h", name, req.IfMatch)
		}
	}
}

func TestBuildRunsActivity(t *testing.T) {
	t.Parallel()
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 3, 29, 12, 0, 0, 0, berlin)
	cases := []struct {
		rng, from, to, bin string
		bins               int
	}{
		{"today", "2026-03-28T23:00:00Z", "2026-03-29T22:00:00Z", "15m", 92},
		{"7d", "2026-03-22T23:00:00Z", "2026-03-29T22:00:00Z", "1h", 167},
		{"30d", "2026-02-27T23:00:00Z", "2026-03-29T22:00:00Z", "4h", 0},
		{"", "2026-03-22T23:00:00Z", "2026-03-29T22:00:00Z", "1h", 167},
	}
	for _, c := range cases {
		req, err := BuildRunsActivity(c.rng, now, berlin, "ops", "ws1")
		if err != nil {
			t.Fatalf("%q: %v", c.rng, err)
		}
		u, err := url.Parse(req.Path)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		if req.Method != "GET" || u.Path != "/v1/stats/activity" || q.Get("from") != c.from || q.Get("to") != c.to ||
			q.Get("bin") != c.bin || q.Get("group") != "agent" || q.Get("agent") != "ops" || q.Get("workspace") != "ws1" {
			t.Errorf("%q: %+v", c.rng, req)
		}
		if c.bins > 0 {
			from, _ := time.Parse(time.RFC3339, q.Get("from"))
			to, _ := time.Parse(time.RFC3339, q.Get("to"))
			bin, _ := time.ParseDuration(c.bin)
			if n := int((to.Sub(from) + bin - 1) / bin); n != c.bins {
				t.Errorf("%q: %d bins, want %d", c.rng, n, c.bins)
			}
		}
	}
	if _, err := BuildRunsActivity("year", now, berlin, "", ""); err == nil {
		t.Error("a bad range must fail")
	}
}

func TestBuildRoutingPatch(t *testing.T) {
	t.Parallel()
	s := func(v string) *string { return &v }
	f := 0.8
	rules := []map[string]any{{"sender_is": "a@b.co", "to": "ops"}}
	got, err := BuildRoutingPatch(RoutingPatch{
		Mode: s("on"), Notes: s("n"), Unsure: s("guess"), NoFit: s("ask"), SureAt: &f,
		Routes:       []map[string]any{{"id": "rt_a", "gets": "chosen"}},
		RemoveRoutes: []string{"rt_b"}, Rules: &rules,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"mode": "on", "notes": "n", "unsure": "guess", "no_fit": "ask", "sure_at": 0.8,
		"routes":        []map[string]any{{"id": "rt_a", "gets": "chosen"}},
		"remove_routes": []string{"rt_b"}, "rules": rules,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("body = %v, want %v", got, want)
	}
	if got, err := BuildRoutingPatch(RoutingPatch{}); err != nil || len(got) != 0 {
		t.Fatalf("empty = %v %v", got, err)
	}
	empty := []map[string]any{}
	if got, _ := BuildRoutingPatch(RoutingPatch{Rules: &empty}); !reflect.DeepEqual(got["rules"], empty) {
		t.Fatalf("an empty rules list must clear the rules: %v", got)
	}
	big := 1.5
	for name, p := range map[string]RoutingPatch{
		"mode": {Mode: s("maybe")}, "unsure": {Unsure: s("x")}, "no_fit": {NoFit: s("x")}, "sure_at": {SureAt: &big},
	} {
		if _, err := BuildRoutingPatch(p); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if got := BuildRoutingPath("ws 1", "gmail-2"); got != "/v1/workspaces/ws%201/connectors/gmail-2/routing" {
		t.Fatalf("path = %s", got)
	}
	if r := BuildRoutingSet("w", "gmail", RoutingPatch{Mode: s("on")}, `"h"`); r.Method != "PATCH" || r.IfMatch != `"h"` {
		t.Fatalf("set = %+v", r)
	}
}

func TestParseStepOutput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		spec string
		want string
	}{
		{"rows=integer", `{"type":"integer"}`}, {"size=number", `{"type":"number"}`}, {"ok=boolean", `{"type":"boolean"}`},
		{"title=string", `{"type":"string"}`}, {"title=line", `{"type":"string"}`},
		{"body=text", `{"format":"multiline","type":"string"}`}, {"tone=one-of: friendly, formal", `{"enum":["friendly","formal"],"type":"string"}`},
	} {
		got, err := ParseStepOutput(tc.spec)
		raw, _ := json.Marshal(got)
		if err != nil || string(raw) != tc.want {
			t.Errorf("ParseStepOutput(%q) = %s, %v; want %s", tc.spec, raw, err, tc.want)
		}
	}
	for _, bad := range []string{"rows", "9rows=integer", "rows=str", "tone=one-of:", "tone=one-of:a,,b"} {
		if _, err := ParseStepOutput(bad); err == nil {
			t.Errorf("ParseStepOutput(%q) parses", bad)
		}
	}
}

func TestStepSetValue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ key, v, want string }{
		{"timeout", "5m", `"5m"`}, {"timeout", "", `null`}, {"timeout", "null", `null`},
		{"retry.attempts", "3", `3`}, {"retry.backoff", "1.5", `1.5`}, {"retry.attempts", "many", `"many"`},
		{"retry.on_exit", "1,75", `[1,75]`}, {"allow_exit", "1, 75", `[1,75]`}, {"retry.on_exit", "null", `null`},
		{"retry", `{"attempts": 2, "delay": "30s"}`, `{"attempts":2,"delay":"30s"}`}, {"inputs", `["a"]`, `["a"]`},
		{"run", "[not json", `"[not json"`}, {"if", "steps.a.status == 'ok'", `"steps.a.status == 'ok'"`},
	} {
		raw, _ := json.Marshal(StepSetValue(tc.key, tc.v))
		if string(raw) != tc.want {
			t.Errorf("StepSetValue(%q, %q) = %s, want %s", tc.key, tc.v, raw, tc.want)
		}
	}
}
