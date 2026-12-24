package request

import (
	"encoding/json"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestAgentToolRequestBuilders(t *testing.T) {
	t.Parallel()
	if r := BuildAgentTools("ws 1", "a/b"); r.Method != "GET" || r.Path != "/v1/workspaces/ws%201/agents/a%2Fb/tools" {
		t.Fatalf("tools %+v", r)
	}
	r := BuildAgentToolAdd("ws1", "cmo", ToolAddBody{Name: "ffmpeg", From: "github:acme/ffmpeg"})
	if r.Method != "POST" || r.Path != "/v1/workspaces/ws1/agents/cmo/tools" {
		t.Fatalf("add %+v", r)
	}
	if b, _ := json.Marshal(r.Body); string(b) != `{"name":"ffmpeg","from":"github:acme/ffmpeg"}` {
		t.Fatalf("add body %s", b)
	}
	if r := BuildAgentToolRemove("ws1", "cmo", "ffmpeg"); r.Method != "DELETE" || r.Path != "/v1/workspaces/ws1/agents/cmo/tools/ffmpeg" {
		t.Fatalf("remove %+v", r)
	}
}

func TestRunSpecBuild(t *testing.T) {
	t.Parallel()
	req := RunSpec{Job: "demo", Workspace: "ws1", Prompt: "extra text", DryRun: true}.Build()
	if req.Method != "POST" || req.Path != "/v1/jobs/demo/run?workspace=ws1" {
		t.Fatalf("method/path: %+v", req)
	}
	b, _ := json.Marshal(req.Body)
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if m["prompt_override"] != "extra text" {
		t.Fatalf("prompt: %s", b)
	}
	if m["dry_run"] != true {
		t.Fatalf("dry_run: %s", b)
	}
	if m["reason"] != "manual" {
		t.Fatalf("reason: %s", b)
	}
}

func TestRunFromEventBuilders(t *testing.T) {
	t.Parallel()
	spec := RunSpec{Job: "reply", Workspace: "ws1", Event: "01EV", RouteID: "rt_0123456789", Force: true, Inputs: map[string]any{"tone": "warm"}}
	b, _ := json.Marshal(spec.BuildRunsCreate().Body)
	if string(b) != `{"event":{"id":"01EV","route_id":"rt_0123456789"},"force":true,"inputs":{"tone":"warm"},"job":"reply","reason":"manual","workspace":"ws1"}` {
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
	if sim.Path != "/v1/jobs/simulate" || string(b) != `{"event_ids":["01EV"],"job":"reply","limit":5,"preview":true,"route_id":"rt_0123456789","workspace":"ws1"}` {
		t.Fatalf("simulate %s %s", sim.Path, b)
	}
	if b, _ := json.Marshal((RuleTest{Job: "reply", RouteID: "rt_0123456789"}).body()); !strings.Contains(string(b), `"route_id":"rt_0123456789"`) {
		t.Fatalf("rules test %s", b)
	}
}

func TestBuildRunTranscript(t *testing.T) {
	t.Parallel()
	req := BuildRunTranscript("01ABC", false)
	if req.Method != "GET" || req.Path != "/v1/runs/01ABC/transcript" {
		t.Fatalf("parsed: %+v", req)
	}
	raw := BuildRunTranscript("01ABC", true)
	if raw.Path != "/v1/runs/01ABC/transcript?raw=1" {
		t.Fatalf("raw: %s", raw.Path)
	}
}

func TestRunsQueryPath(t *testing.T) {
	t.Parallel()
	path := RunsQuery{
		Status: "running", Job: "demo", Workspace: "ws1", Kind: "job", Cursor: "01ABC",
		Harness: "claude", Model: "sonnet", Conversation: "conv1", EndReason: "sentinel",
		Q: "deploy", Since: "24h", Until: "1h", Limit: 20,
	}.Path()
	if !strings.Contains(path, "/v1/runs?") {
		t.Fatalf("path: %s", path)
	}
	for _, want := range []string{
		"status=running", "job=demo", "workspace=ws1", "kind=job",
		"cursor=01ABC", "harness=claude", "model=sonnet", "limit=20",
		"conversation=conv1", "end_reason=sentinel", "q=deploy", "since=24h", "until=1h",
	} {
		if !strings.Contains(path, want) {
			t.Fatalf("missing %q in %s", want, path)
		}
	}
	if got := (RunsQuery{Limit: 5}).Path(); got != "/v1/runs?limit=5" {
		t.Fatalf("empty filters must be dropped: %s", got)
	}
}

func TestMatchConversation(t *testing.T) {
	t.Parallel()
	if !MatchConversation("thread-abc", "ABC") {
		t.Fatal("expected case-insensitive match")
	}
	if MatchConversation("x", "y") {
		t.Fatal("expected no match")
	}
	if !MatchConversation("any", "") {
		t.Fatal("empty substr matches all")
	}
}

func TestFileRootPaths(t *testing.T) {
	t.Parallel()
	list := WorkspaceFiles("ws1").ListPath(FileList{Prefix: "reports/", Cursor: "reports/a.py", Limit: 20, Recursive: true})
	if !strings.HasPrefix(list, "/v1/workspaces/ws1/files?") {
		t.Fatalf("list %s", list)
	}
	for _, want := range []string{"prefix=reports", "cursor=reports", "limit=20", "recursive=1"} {
		if !strings.Contains(list, want) {
			t.Fatalf("missing %q in %s", want, list)
		}
	}
	get := WorkspaceFiles("ws1").GetPath("reports/render.py", true)
	if !strings.Contains(get, "/files/reports/render.py") || !strings.Contains(get, "stat=1") {
		t.Fatalf("get %s", get)
	}
	if p := WorkspaceFiles("ws1").Put("a/b.py", nil, "", "").Path; p != "/v1/workspaces/ws1/files/a/b.py" {
		t.Fatalf("put %s", p)
	}
	if p := WorkspaceFiles("ws1").Delete("a/b.py", "", false).Path; p != "/v1/workspaces/ws1/files/a/b.py" {
		t.Fatalf("delete %s", p)
	}
}

func TestFileRootJobPaths(t *testing.T) {
	t.Parallel()
	list := JobFiles("report", "ws1").ListPath(FileList{Prefix: "tools/", Cursor: "tools/a.py", Limit: 20, Children: true})
	if !strings.HasPrefix(list, "/v1/jobs/report/files?") {
		t.Fatalf("list %s", list)
	}
	for _, want := range []string{"prefix=tools", "cursor=tools", "limit=20", "workspace=ws1", "children=1"} {
		if !strings.Contains(list, want) {
			t.Fatalf("missing %q in %s", want, list)
		}
	}
	get := JobFiles("report", "ws1").GetPath("render.py", true)
	if !strings.Contains(get, "/v1/jobs/report/files/render.py") || !strings.Contains(get, "stat=1") || !strings.Contains(get, "workspace=ws1") {
		t.Fatalf("get %s", get)
	}
	if p := JobFiles("report", "ws1").Put("a/b.py", nil, "", "").Path; p != "/v1/jobs/report/files/a/b.py?workspace=ws1" {
		t.Fatalf("put %s", p)
	}
	if p := JobFiles("report", "").Delete("a/b.py", "", false).Path; p != "/v1/jobs/report/files/a/b.py" {
		t.Fatalf("delete %s", p)
	}
}

func TestFileRootSkillPaths(t *testing.T) {
	t.Parallel()
	list := SkillFiles(SkillRef{Name: "demo"}).ListPath(FileList{Prefix: "scripts/", Cursor: "scripts/a.py", Limit: 20})
	if !strings.HasPrefix(list, "/v1/skills/demo/files?") {
		t.Fatalf("list %s", list)
	}
	get := SkillFiles(SkillRef{Name: "demo"}).GetPath("helper.py", true)
	if !strings.Contains(get, "/v1/skills/demo/files/helper.py") || !strings.Contains(get, "stat=1") {
		t.Fatalf("get %s", get)
	}
	if p := SkillFiles(SkillRef{Name: "demo"}).Put("a/b.py", nil, "", "").Path; p != "/v1/skills/demo/files/a/b.py" {
		t.Fatalf("put %s", p)
	}
	if p := SkillFiles(SkillRef{Name: "demo"}).Delete("a/b.py", "", false).Path; p != "/v1/skills/demo/files/a/b.py" {
		t.Fatalf("delete %s", p)
	}
}

func TestBuildWorkspaceAdd(t *testing.T) {
	t.Parallel()
	people := []Person{
		{Name: "fritz", IDs: []string{"fritz@example.com"}, Role: "admin"},
		{Name: "emma", IDs: []string{"emma@example.com"}},
	}
	req := BuildWorkspaceAdd("/tmp/ws", "reports", "acme", people, true)
	if req.Method != "POST" || req.Path != "/v1/workspaces" {
		t.Fatalf("%+v", req)
	}
	body, _ := req.Body.(map[string]any)
	if body["path"] != "/tmp/ws" || body["name"] != "reports" || body["handle"] != "acme" || body["create"] != true {
		t.Fatalf("body %+v", body)
	}
	if !reflect.DeepEqual(body["people"], people) {
		t.Fatalf("people %+v", body["people"])
	}
	if _, ok := body["admins"]; ok {
		t.Fatalf("admins is gone: %+v", body)
	}
	req = BuildWorkspaceAdd("", "reports", "", nil, true)
	body, _ = req.Body.(map[string]any)
	if _, ok := body["people"]; ok {
		t.Fatalf("no people should be omitted: %+v", body)
	}
	if _, ok := body["path"]; ok {
		t.Fatalf("pathless should omit path: %+v", body)
	}
	if _, ok := body["handle"]; ok {
		t.Fatalf("empty handle should omit handle: %+v", body)
	}
}

func TestBuildWorkspacePersonPatch(t *testing.T) {
	t.Parallel()
	role := "admin"
	ids := []string{"fritz@example.com", "wa:11@lid"}
	req := BuildWorkspacePersonPatch("ws 1", "Fritz", PersonPatch{Role: &role}, false)
	if req.Method != "PATCH" || req.Path != "/v1/workspaces/ws%201/people/Fritz" {
		t.Fatalf("%+v", req)
	}
	if body, _ := req.Body.(map[string]any); !reflect.DeepEqual(body, map[string]any{"role": "admin"}) {
		t.Fatalf("body %+v", req.Body)
	}
	req = BuildWorkspacePersonPatch("ws1", "f", PersonPatch{IDs: &ids}, true)
	if req.Path != "/v1/workspaces/ws1/people/f?confirm=1" {
		t.Fatalf("path %s", req.Path)
	}
	if body, _ := req.Body.(map[string]any); !reflect.DeepEqual(body, map[string]any{"ids": ids}) {
		t.Fatalf("body %+v", req.Body)
	}
	req = BuildWorkspacePersonPatch("ws1", "f", PersonPatch{}, false)
	if body, _ := req.Body.(map[string]any); len(body) != 0 || req.Path != "/v1/workspaces/ws1/people/f" {
		t.Fatalf("an empty patch: %+v", req)
	}
}

func TestBuildFolderRequests(t *testing.T) {
	t.Parallel()
	list := BuildFolderList("ws1", "")
	if list.Method != "GET" || list.Path != "/v1/workspaces/ws1/linked-folders" {
		t.Fatalf("workspace list %+v", list)
	}
	all := BuildFolderList("", "/tmp/reports")
	if all.Method != "GET" || all.Path != "/v1/linked-folders?path=%2Ftmp%2Freports" {
		t.Fatalf("all list %+v", all)
	}
	add := BuildFolderAdd("ws1", FolderSpec{Path: "/tmp/reports", Agent: "reports", Context: "matches"})
	if add.Method != "POST" || add.Path != "/v1/workspaces/ws1/linked-folders" {
		t.Fatalf("add %+v", add)
	}
	body, _ := add.Body.(map[string]any)
	if body["path"] != "/tmp/reports" || body["agent"] != "reports" || body["context"] != "matches" {
		t.Fatalf("add body %+v", body)
	}
	addNoCtx := BuildFolderAdd("ws1", FolderSpec{Path: "/tmp/reports", Agent: "reports"})
	body, _ = addNoCtx.Body.(map[string]any)
	if _, ok := body["context"]; ok {
		t.Fatalf("empty context should be omitted: %+v", body)
	}
	agent, contextLevel := "reports", "full"
	set := BuildFolderSet("ws1", "fld_1", &agent, &contextLevel)
	if set.Method != "PATCH" || set.Path != "/v1/workspaces/ws1/linked-folders/fld_1" {
		t.Fatalf("set %+v", set)
	}
	body, _ = set.Body.(map[string]any)
	if body["agent"] != "reports" || body["context"] != "full" {
		t.Fatalf("set body %+v", body)
	}
	emptySet := BuildFolderSet("ws1", "fld_1", nil, nil)
	body, _ = emptySet.Body.(map[string]any)
	if len(body) != 0 {
		t.Fatalf("empty set body %+v", body)
	}
	remove := BuildFolderRemove("ws1", "fld_1")
	if remove.Method != "DELETE" || remove.Path != "/v1/workspaces/ws1/linked-folders/fld_1" {
		t.Fatalf("remove %+v", remove)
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

func TestBuildMobilePairing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		req          HTTPRequest
		method, path string
	}{
		{BuildMobilePending(), "GET", "/v1/mobile/pairings/pending"},
		{BuildMobileApprove("p 1", MobileApprove{Person: "Fritz"}), "POST", "/v1/mobile/pairings/pending/p%201/approve"},
		{BuildMobileApprove("p1", MobileApprove{Person: "Fritz", Confirm: true}), "POST", "/v1/mobile/pairings/pending/p1/approve?confirm=1"},
		{BuildMobileDeny("p1"), "POST", "/v1/mobile/pairings/pending/p1/deny"},
	} {
		if tc.req.Method != tc.method || tc.req.Path != tc.path {
			t.Errorf("%s %s, want %s %s", tc.req.Method, tc.req.Path, tc.method, tc.path)
		}
	}
	raw, err := json.Marshal(BuildMobileApprove("p1", MobileApprove{Person: "Fritz", Scope: "read", Confirm: true}).Body)
	if err != nil || string(raw) != `{"person":"Fritz","scope":"read"}` {
		t.Fatalf("body %s %v", raw, err)
	}
}

func TestPlanJobSchedule(t *testing.T) {
	t.Parallel()
	p, err := PlanJobSchedule("j", "ws", "enable")
	if err != nil || p.Mode != "unpause" || p.HTTP.Path == "" {
		t.Fatalf("%+v %v", p, err)
	}
	p, err = PlanJobSchedule("j", "ws", "disable")
	if err != nil || p.Mode != "pause" {
		t.Fatalf("%+v %v", p, err)
	}
	p, err = PlanJobSchedule("j", "ws", "@every 30m")
	if err != nil || p.Mode != "put_markdown" {
		t.Fatalf("%+v %v", p, err)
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

func TestAppendExtraPrompt(t *testing.T) {
	t.Parallel()
	got := AppendExtraPrompt("base body", "extra")
	if got != "base body\nextra" {
		t.Fatalf("%q", got)
	}
	if AppendExtraPrompt("", "only") != "only" {
		t.Fatal("empty base")
	}
}

func TestSplitScheduleValues(t *testing.T) {
	t.Parallel()
	parts := splitScheduleValues("0 9 * * 1,3,5")
	if len(parts) != 1 || parts[0] != "0 9 * * 1,3,5" {
		t.Fatalf("%v", parts)
	}
	parts = splitScheduleValues("0 8 * * 1, 50 * * * *")
	if len(parts) != 2 {
		t.Fatalf("%v", parts)
	}
}

func TestBuildConnectorRestart(t *testing.T) {
	t.Parallel()
	req := BuildConnectorRestart(ConnectorRef{Ref: "echo-src"})
	if req.Method != "POST" || req.Path != "/v1/connectors/echo-src/restart" {
		t.Fatalf("%+v", req)
	}
	req = BuildConnectorRestart(ConnectorRef{Ref: "con_01k6abcdefghjkmnpqrstvwxyz"})
	if req.Path != "/v1/connectors/con_01k6abcdefghjkmnpqrstvwxyz/restart" {
		t.Fatalf("an id ref names the path: %+v", req)
	}
}

func TestConnectorPatchBuild(t *testing.T) {
	t.Parallel()
	slug, title, version, track := "echo-2", "Echo", "1.2.0", "pinned"
	req := ConnectorPatch{
		Ref: "echo", Slug: &slug, Title: &title, Version: &version, Track: &track, Inputs: map[string]string{"A": "1"},
		Patch: json.RawMessage(`{"events":{"restart":"never"}}`),
	}.Build()
	if req.Method != "PATCH" || req.Path != "/v1/connectors/echo" {
		t.Fatalf("%+v", req)
	}
	b, _ := json.Marshal(req.Body)
	s := string(b)
	for _, want := range []string{`"slug":"echo-2"`, `"title":"Echo"`, `"version":"1.2.0"`, `"track":"pinned"`, `"inputs":{"A":"1"}`, `"patch":{"events":{"restart":"never"}}`} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %s in %s", want, s)
		}
	}
	if strings.Contains(s, "manifest") {
		t.Fatalf("nil manifest must be omitted: %s", s)
	}
	b, _ = json.Marshal(ConnectorPatch{Ref: "echo", Patch: json.RawMessage("null")}.Build().Body)
	if string(b) != `{"patch":null}` {
		t.Fatalf("null must survive as a clear: %s", b)
	}
}

func TestBuildConnectorCatalogPaths(t *testing.T) {
	t.Parallel()
	path := BuildConnectorCatalogPath("ops", "official", "CUR1", 25)
	for _, want := range []string{"/v1/connectors/catalog?", "q=ops", "registry=official", "cursor=CUR1", "limit=25"} {
		if !strings.Contains(path, want) {
			t.Fatalf("path %q missing %q", path, want)
		}
	}
	if BuildConnectorCatalogPath("", "", "", 0) != "/v1/connectors/catalog" {
		t.Fatalf("empty path = %q", BuildConnectorCatalogPath("", "", "", 0))
	}
	entry := BuildConnectorCatalogEntryPath("official", "acme/tool", "1.0.0")
	for _, want := range []string{"/v1/connectors/catalog/entry?", "name=acme%2Ftool", "version=1.0.0", "registry=official"} {
		if !strings.Contains(entry, want) {
			t.Fatalf("entry path %q missing %q", entry, want)
		}
	}
}

func TestBuildConnectorInstall(t *testing.T) {
	t.Parallel()
	req := ConnectorInstall{
		Registry: "official", Name: "ai.adtest/adtest-mcp", Version: "1.1.0", Slug: "adtest", Title: "Ad test",
		Package: 0, Remote: -1, Inputs: map[string]string{"ADTEST_API_KEY": "k"},
	}.Build()
	if req.Method != "POST" || req.Path != "/v1/connectors/install" {
		t.Fatalf("%+v", req)
	}
	b, _ := json.Marshal(req.Body)
	s := string(b)
	for _, want := range []string{`"registry":"official"`, `"name":"ai.adtest/adtest-mcp"`, `"version":"1.1.0"`, `"slug":"adtest"`, `"title":"Ad test"`, `"package":0`, `"inputs":{"ADTEST_API_KEY":"k"}`} {
		if !strings.Contains(s, want) {
			t.Fatalf("body %s missing %s", s, want)
		}
	}
	if strings.Contains(s, `"remote"`) || strings.Contains(s, `"as"`) {
		t.Fatalf("remote -1 and as must be omitted: %s", s)
	}
	b, _ = json.Marshal(ConnectorInstall{Name: "m", Package: -1, Remote: 1}.Build().Body)
	s = string(b)
	if !strings.Contains(s, `"remote":1`) || strings.Contains(s, `"package"`) || strings.Contains(s, `"inputs"`) {
		t.Fatalf("remote body: %s", s)
	}
	b, _ = json.Marshal(ConnectorInstall{Source: &ConnectorSource{URL: "flarco/cli-tools/vitally-cli", CheckID: "chk_1"}, Force: true, Package: -1, Remote: -1}.Build().Body)
	if s = string(b); s != `{"force":true,"source":{"url":"flarco/cli-tools/vitally-cli","check_id":"chk_1"}}` {
		t.Fatalf("source body: %s", s)
	}
	chk := BuildConnectorSourceCheck("flarco/cli-tools")
	if chk.Method != "POST" || chk.Path != "/v1/connectors/sources/check" || chk.Body.(map[string]any)["url"] != "flarco/cli-tools" {
		t.Fatalf("check: %+v", chk)
	}
}

func TestBuildChannelSend(t *testing.T) {
	t.Parallel()
	wa := ConnectorRef{Ref: "whatsapp"}
	file := EmailFile{Path: "out/a.pdf"}
	cases := []struct {
		name string
		spec ChannelSendSpec
		body string
		err  string
	}{
		{"room", ChannelSendSpec{Ref: wa, Workspace: "ws1", Room: "r 1", Text: "hi", Key: "k"}, `{"key":"k","room":"r 1","text":"hi","workspace":"ws1"}`, ""},
		{"person with thread and format", ChannelSendSpec{Ref: wa, Person: "u1", Thread: "t1", Text: "hi", Format: "md"}, `{"format":"md","person":"u1","text":"hi","thread":"t1"}`, ""},
		{"files only", ChannelSendSpec{Ref: wa, Room: "r1", Attachments: []EmailFile{file}}, `{"attachments":[{"path":"out/a.pdf"}],"room":"r1"}`, ""},
		{"room and person", ChannelSendSpec{Ref: wa, Room: "r1", Person: "u1", Text: "hi"}, "", "use --to or --person, not both"},
		{"neither", ChannelSendSpec{Ref: wa, Text: "hi"}, "", "add --to or --person"},
		{"empty", ChannelSendSpec{Ref: wa, Room: "r1", Text: " "}, "", "add --text or --attach"},
	}
	for _, c := range cases {
		req, err := c.spec.Build()
		if c.err != "" {
			if err == nil || err.Error() != c.err {
				t.Errorf("%s: err %v, want %q", c.name, err, c.err)
			}
			continue
		}
		b, _ := json.Marshal(req.Body)
		if err != nil || req.Method != "POST" || req.Path != "/v1/connectors/whatsapp/send" || string(b) != c.body {
			t.Errorf("%s: %v %s %s %s", c.name, err, req.Method, req.Path, b)
		}
	}
	if p := BuildConnectorHistoryPath(wa, "r 1", "t1", "B1", 20); p != "/v1/connectors/whatsapp/rooms/r%201/messages?before=B1&limit=20&thread=t1" {
		t.Errorf("history %s", p)
	}
}

func TestBuildConnectorSessions(t *testing.T) {
	t.Parallel()
	wa := ConnectorRef{Ref: "whatsapp"}
	cases := []struct {
		name         string
		req          HTTPRequest
		method, path string
		body         string
	}{
		{"login", BuildConnectorLogin(wa, "qr"), "POST", "/v1/connectors/whatsapp/login", `{"method":"qr"}`},
		{"login methods", BuildConnectorLoginMethods(wa), "GET", "/v1/connectors/whatsapp/login/methods", `null`},
		{"login bare", BuildConnectorLogin(ConnectorRef{Ref: "whatsapp"}, ""), "POST", "/v1/connectors/whatsapp/login", `{}`},
		{"submit", BuildConnectorLoginSubmit("whatsapp", "f1", map[string]any{"code": "1", "teams": []string{"T1", "T2"}}), "POST", "/v1/connectors/whatsapp/login/f1", `{"fields":{"code":"1","teams":["T1","T2"]}}`},
		{"cancel", BuildConnectorLoginCancel("whatsapp", "f1"), "DELETE", "/v1/connectors/whatsapp/login/f1", `null`},
		{"logout", BuildConnectorLogout(wa), "POST", "/v1/connectors/whatsapp/logout", `{}`},
		{"bind", BuildConnectorBind(wa, "ws1", "r 1", "t1", "triage"), "POST", "/v1/connectors/whatsapp/rooms/r%201/bind", `{"operator":"triage","thread":"t1","workspace":"ws1"}`},
		{"subscribe", BuildConnectorSubscribe(wa, map[string]any{"repo": "a/b"}, nil), "POST", "/v1/connectors/whatsapp/subscriptions", `{"values":{"repo":"a/b"}}`},
		{"subscription set clears types", BuildConnectorSubscriptionSet(wa, "sub_1", nil, []string{}), "PATCH", "/v1/connectors/whatsapp/subscriptions/sub_1", `{"types":[]}`},
		{"unsubscribe", BuildConnectorUnsubscribe(wa, "sub_1"), "DELETE", "/v1/connectors/whatsapp/subscriptions/sub_1", `null`},
		{"subscription submit", BuildConnectorSubscriptionSubmit(wa, "sub_1", nil), "POST", "/v1/connectors/whatsapp/subscriptions/sub_1/submit", `{"fields":{}}`},
		{"subscriptions sync", BuildConnectorSubscriptionsSync(wa), "POST", "/v1/connectors/whatsapp/subscriptions/sync", `{}`},
		{"subscription options", BuildConnectorSubscriptionOptions(wa, "repo", "tre", nil, "c1", 5), "POST", "/v1/connectors/whatsapp/subscriptions/options", `{"cursor":"c1","field":"repo","limit":5,"q":"tre"}`},
		{"override get", BuildConnectorOverrideGet("ws1", "whatsapp"), "GET", "/v1/workspaces/ws1/connectors/whatsapp", `null`},
		{"override set", BuildConnectorOverrideSet("ws1", "whatsapp", map[string]any{"disabled": true}), "PUT", "/v1/workspaces/ws1/connectors/whatsapp", `{"disabled":true}`},
		{"override delete", BuildConnectorOverrideDelete("ws1", "whatsapp"), "DELETE", "/v1/workspaces/ws1/connectors/whatsapp", `null`},
	}
	for _, c := range cases {
		b, _ := json.Marshal(c.req.Body)
		if c.req.Method != c.method || c.req.Path != c.path || string(b) != c.body {
			t.Errorf("%s: %s %s %s", c.name, c.req.Method, c.req.Path, b)
		}
	}
	if p := BuildConnectorRoomsPath(wa, "fam", "group", "C1", 10); p != "/v1/connectors/whatsapp/rooms?cursor=C1&kind=group&limit=10&q=fam" {
		t.Errorf("rooms %s", p)
	}
	if p := BuildConnectorThreadsPath(ConnectorRef{Ref: "email"}, "mbx", "", 0); p != "/v1/connectors/email/rooms/mbx/threads" {
		t.Errorf("threads %s", p)
	}
	if p := BuildConnectorLogsPath(wa, true); p != "/v1/connectors/whatsapp/logs?follow=1" {
		t.Errorf("logs %s", p)
	}
}

// TestBuildConnectorConformance proves the suites ride the body only when
// set.
func TestBuildConnectorConformance(t *testing.T) {
	t.Parallel()
	req := BuildConnectorConformance(ConnectorRef{Ref: "wa-work"}, "123@g.us", []string{"protocol"})
	b, _ := json.Marshal(req.Body)
	if req.Method != "POST" || req.Path != "/v1/connectors/wa-work/conformance" || string(b) != `{"room":"123@g.us","suites":["protocol"]}` {
		t.Fatalf("%s %s %s", req.Method, req.Path, b)
	}
	b, _ = json.Marshal(BuildConnectorConformance(ConnectorRef{Ref: "wa-work"}, "", nil).Body)
	if strings.Contains(string(b), "suites") {
		t.Fatalf("no suites must omit the field: %s", b)
	}
}

func TestBuildConfigSet(t *testing.T) {
	t.Parallel()
	req := BuildConfigSet("defaults.command", "claude")
	if req.Method != "PATCH" || req.Path != "/v1/config" {
		t.Fatalf("%+v", req)
	}
	b, _ := json.Marshal(req.Body)
	if !strings.Contains(string(b), `"defaults.command":"claude"`) {
		t.Fatalf("body %s", b)
	}
}

func TestBuildConfigBridgeSet(t *testing.T) {
	t.Parallel()
	req, err := BuildConfigBridgeSet("claude", "skills", "inherit")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(req.Body)
	if !strings.Contains(string(b), "tools.claude.bridge.resources.skills") {
		t.Fatalf("%s", b)
	}
	req, err = BuildConfigBridgeSet("", "mcp", "false")
	if err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(req.Body)
	if !strings.Contains(string(b), "tools.bridge.resources.mcp") {
		t.Fatalf("%s", b)
	}
}

func TestBuildHarnessUsageRefresh(t *testing.T) {
	t.Parallel()
	all := BuildHarnessUsageRefresh("")
	if all.Method != "POST" || all.Path != "/v1/harnesses/usage/refresh" || all.Body != nil {
		t.Fatalf("%+v", all)
	}
	one := BuildHarnessUsageRefresh("claude-btd")
	if one.Path != all.Path || one.Body.(map[string]any)["harness"] != "claude-btd" {
		t.Fatalf("%+v", one)
	}
}

func TestBuildHarnessEnsureAndAuth(t *testing.T) {
	t.Parallel()
	e := BuildHarnessEnsure("claude")
	if e.Path != "/v1/harnesses/claude/ensure" || e.Method != "POST" {
		t.Fatalf("%+v", e)
	}
	a := BuildHarnessAuthGet("claude", false)
	if a.Path != "/v1/harnesses/claude/auth" || a.Method != "GET" {
		t.Fatalf("%+v", a)
	}
	live := BuildHarnessAuthGet("claude", true)
	if live.Path != "/v1/harnesses/claude/auth?live=1" {
		t.Fatalf("%+v", live)
	}
	p := BuildHarnessLoginStart("claude", "", "")
	if p.Method != "POST" || p.Path != "/v1/harnesses/claude/login" {
		t.Fatalf("%+v", p)
	}
	tok := BuildHarnessLoginToken("claude", "sk", "")
	if tok.Body.(map[string]any)["token"] != "sk" {
		t.Fatalf("%+v", tok)
	}
	code := BuildHarnessLoginCode("claude", "ABCD")
	if code.Body.(map[string]any)["code"] != "ABCD" {
		t.Fatalf("%+v", code)
	}
	lo := BuildHarnessLogout("claude", "shared", true)
	if lo.Method != "POST" || lo.Path != "/v1/harnesses/claude/logout" {
		t.Fatalf("%+v", lo)
	}
	md := BuildHarnessPatch("claude", map[string]any{"auth_mode": "separate"})
	if md.Method != "PATCH" {
		t.Fatalf("%+v", md)
	}
}

func TestBuildRunsKill(t *testing.T) {
	t.Parallel()
	req := BuildRunsKill("01ABC")
	if req.Method != "POST" || req.Path != "/v1/runs/01ABC/kill" {
		t.Fatalf("%+v", req)
	}
}

func TestBuildRunMark(t *testing.T) {
	t.Parallel()
	req := BuildRunMark("01ABC", "success", "digest was sent", false)
	if req.Method != "POST" || req.Path != "/v1/runs/01ABC/mark" {
		t.Fatalf("%+v", req)
	}
	body, _ := req.Body.(map[string]any)
	if body["status"] != "success" || body["note"] != "digest was sent" || body["clear"] != nil {
		t.Fatalf("body %+v", body)
	}
	req = BuildRunMark("01ABC", "", "", true)
	body, _ = req.Body.(map[string]any)
	if body["clear"] != true || body["status"] != nil || body["note"] != nil {
		t.Fatalf("clear body %+v", body)
	}
}

func TestBuildContractGapRequests(t *testing.T) {
	t.Parallel()
	req := BuildRunsRetry("01ABC", "")
	if req.Method != "POST" || req.Path != "/v1/runs/01ABC/retry" || req.Body != nil {
		t.Fatalf("retry %+v", req)
	}
	req = BuildEventsRetrigger("01EV")
	if req.Method != "POST" || req.Path != "/v1/events/01EV/retrigger" {
		t.Fatalf("retrigger %+v", req)
	}
	req = BuildConversationGet("01C")
	if req.Method != "GET" || req.Path != "/v1/conversations/01C" {
		t.Fatalf("conv get %+v", req)
	}
	req = BuildServiceShutdown(true)
	if req.Method != "POST" || req.Path != "/v1/system/shutdown?confirm=1" {
		t.Fatalf("shutdown %+v", req)
	}
	req = JobMemory("demo", "ws1").EntryAdd("lessons", "2026-09-14 09:00", "note")
	if req.Method != "POST" || !strings.Contains(req.Path, "/v1/jobs/demo/memory/lessons") {
		t.Fatalf("mem add %+v", req)
	}
	if body, _ := req.Body.(map[string]any); body["text"] != "note" || body["at"] != "2026-09-14 09:00" {
		t.Fatalf("mem add body %+v", req.Body)
	}
	req = JobMemory("demo", "ws1").EntryDelete("lessons", "e1")
	if req.Method != "DELETE" || !strings.Contains(req.Path, "/memory/lessons/e1") {
		t.Fatalf("mem del %+v", req)
	}
	req = AssistantMemory("ws1").EntryAdd("lessons", "", "note")
	if req.Method != "POST" || !strings.Contains(req.Path, "/assistant/memory/lessons") {
		t.Fatalf("asst add %+v", req)
	}
	req = AssistantMemory("ws1").EntryDelete("lessons", "e1")
	if req.Method != "DELETE" || !strings.Contains(req.Path, "/memory/lessons/e1") {
		t.Fatalf("asst del %+v", req)
	}
	path := EventsQuery{Cursor: "01C", Limit: 10}.Path()
	if !strings.Contains(path, "cursor=01C") || !strings.Contains(path, "limit=10") {
		t.Fatalf("events list %s", path)
	}
	path = EventsQuery{After: "01A", Follow: true, Workspace: "w1"}.Path()
	if path != "/v1/events?after=01A&follow=1&workspace=w1" {
		t.Fatalf("events after %s", path)
	}
	path = BuildQueueListPath("pending", "01Q", 5)
	if !strings.Contains(path, "status=pending") || !strings.Contains(path, "cursor=01Q") {
		t.Fatalf("queue list %s", path)
	}
}

func TestBuildInboxAndAlerts(t *testing.T) {
	t.Parallel()
	path := BuildInboxListPath(InboxQuery{View: "done", Kind: "failure", Workspace: "ws1", Query: "disk full", Unread: true, Cursor: "01ABC", Limit: 20})
	if !strings.Contains(path, "/v1/inbox?") {
		t.Fatalf("path %s", path)
	}
	for _, want := range []string{"view=done", "kind=failure", "workspace=ws1", "q=disk+full", "unread=1", "cursor=01ABC", "limit=20"} {
		if !strings.Contains(path, want) {
			t.Fatalf("missing %q in %s", want, path)
		}
	}
	if got := BuildInboxListPath(InboxQuery{}); got != "/v1/inbox" {
		t.Fatalf("empty query %s", got)
	}
	got := BuildInboxGet("01XYZ")
	if got.Method != "GET" || got.Path != "/v1/inbox/01XYZ" {
		t.Fatalf("%+v", got)
	}
	got = BuildInboxApply(InboxApply{Op: "archive", IDs: []string{"01XYZ"}, Confirm: true})
	b, _ := got.Body.(InboxApply)
	if got.Method != "POST" || got.Path != "/v1/inbox/apply" || b.Op != "archive" || !b.Confirm || len(b.IDs) != 1 {
		t.Fatalf("%+v", got)
	}
	ap := BuildAlertsPath("2026-08-28T00:00:00Z", 5)
	if !strings.Contains(ap, "/v1/alerts?") || !strings.Contains(ap, "since=2026-08-28T00%3A00%3A00Z") {
		t.Fatalf("alerts path %s", ap)
	}
	if !strings.Contains(ap, "limit=5") {
		t.Fatalf("alerts limit %s", ap)
	}
	if strings.Contains(BuildAlertsPath("", 0), "limit=") {
		t.Fatalf("no limit must omit the parameter")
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

func TestAssistantSettingsBuilders(t *testing.T) {
	t.Parallel()
	get := BuildAssistantDefaultsGet()
	if get.Method != "GET" || get.Path != "/v1/assistant" {
		t.Fatalf("defaults get %+v", get)
	}
	put := BuildAssistantDefaultsPut(map[string]any{"harness": "codex", "mode": "auto_edit"})
	if put.Method != "PUT" || put.Path != "/v1/assistant" {
		t.Fatalf("defaults put %+v", put)
	}
	body, _ := put.Body.(map[string]any)
	if body["harness"] != "codex" || body["mode"] != "auto_edit" {
		t.Fatalf("defaults body %+v", body)
	}
	wput := BuildAssistantSettingsPut("ws1", map[string]any{"harness": "codex"}, "h3")
	if wput.Method != "PUT" || wput.Path != "/v1/workspaces/ws1/assistant" || wput.IfMatch != "h3" {
		t.Fatalf("override put %+v", wput)
	}
	wbody, _ := wput.Body.(map[string]any)
	ov, _ := wbody["override"].(map[string]any)
	if ov["harness"] != "codex" {
		t.Fatalf("override body %+v", wbody)
	}
	if p := BuildAssistantPreviewPath("ws1"); p != "/v1/workspaces/ws1/assistant/preview" {
		t.Fatalf("preview %s", p)
	}
}

func TestConversationSessionBuilders(t *testing.T) {
	t.Parallel()
	del := BuildConversationDelete("01C", true)
	if del.Method != "DELETE" || del.Path != "/v1/conversations/01C?confirm=1" {
		t.Fatalf("delete %+v", del)
	}
	ev := BuildConversationEventsPath("01C", 7, 100, false)
	if ev != "/v1/conversations/01C/events?after=7&limit=100" {
		t.Fatalf("events %s", ev)
	}
	follow := BuildConversationEventsPath("01C", 0, 0, true)
	if follow != "/v1/conversations/01C/events?follow=1" {
		t.Fatalf("follow %s", follow)
	}
	interrupt := BuildConversationInterrupt("01C")
	if interrupt.Method != "POST" || interrupt.Path != "/v1/conversations/01C/interrupt" {
		t.Fatalf("interrupt %+v", interrupt)
	}
	closeReq := BuildConversationClose("01C")
	if closeReq.Method != "POST" || closeReq.Path != "/v1/conversations/01C/close" {
		t.Fatalf("close %+v", closeReq)
	}
	perm := BuildConversationPermission("01C", "p1", "allow_once", "")
	if perm.Method != "POST" || perm.Path != "/v1/conversations/01C/permissions/p1" {
		t.Fatalf("permission %+v", perm)
	}
	if b, _ := perm.Body.(map[string]any); b["decision"] != "allow_once" || len(b) != 1 {
		t.Fatalf("permission body %+v", perm.Body)
	}
	if msg := BuildConversationPermission("01C", "p1", "deny", "no"); msg.Body.(map[string]any)["message"] != "no" {
		t.Fatalf("permission message %+v", msg.Body)
	}
	mode := BuildConversationMode("01C", "ask")
	if mode.Method != "POST" || mode.Path != "/v1/conversations/01C/mode" {
		t.Fatalf("mode %+v", mode)
	}
	revert := BuildConversationRevert("01C", 3, "a/b.txt")
	if revert.Method != "POST" || revert.Path != "/v1/conversations/01C/revert" {
		t.Fatalf("revert %+v", revert)
	}
	if b, _ := revert.Body.(map[string]any); b["turn"] != 3 || b["path"] != "a/b.txt" {
		t.Fatalf("revert body %+v", revert.Body)
	}
}

func TestBuildConversationChatRequests(t *testing.T) {
	t.Parallel()
	path := BuildConversationsListPath("ws1", "cli", "", "01C", "tax", 10, false)
	if !strings.Contains(path, "workspace=ws1") || !strings.Contains(path, "channel=cli") {
		t.Fatalf("list %s", path)
	}
	req := BuildConversationCreate("ws1", "t", "cli", "cli", "ws1", "", "", "")
	if req.Method != "POST" || req.Path != "/v1/conversations" {
		t.Fatalf("create %+v", req)
	}
	title, summary, empty := "n", "s", ""
	req = BuildConversationPatch("01C", ConversationPatch{Title: &title, Summary: &summary, Revision: 2})
	if req.Method != "PATCH" || req.Path != "/v1/conversations/01C" {
		t.Fatalf("patch %+v", req)
	}
	// Presence, not emptiness: a pointer to "" clears; nil leaves alone.
	patch, _ := BuildConversationPatch("01C", ConversationPatch{Title: &empty}).Body.(map[string]any)
	if v, ok := patch["title"]; !ok || v != "" {
		t.Fatalf("clear title %+v", patch)
	}
	if _, ok := patch["summary"]; ok {
		t.Fatalf("absent summary must stay absent: %+v", patch)
	}
	mp := BuildConversationMessagesPath("01C", "01M", 20)
	if !strings.Contains(mp, "/v1/conversations/01C/messages") || !strings.Contains(mp, "cursor=01M") {
		t.Fatalf("messages %s", mp)
	}
	req = BuildConversationSend("01C", "hi", "cli", "ws1", "k1")
	if req.Method != "POST" || !strings.Contains(req.Path, "/messages") {
		t.Fatalf("send %+v", req)
	}
	req = BuildPointerGet("cli", "ws1", "", "ws1")
	if req.Method != "GET" || !strings.Contains(req.Path, "/v1/channel-pointers/cli/ws1") ||
		!strings.Contains(req.Path, "workspace=ws1") {
		t.Fatalf("ptr get %+v", req)
	}
	req = BuildPointerPut("cli", "ws1", "", "01C")
	if req.Method != "PUT" || req.Path != "/v1/channel-pointers/cli/ws1" {
		t.Fatalf("ptr put %+v", req)
	}
	if got := BuildConversationOutboxPath("01C"); got != "/v1/conversations/01C/outbox" {
		t.Fatalf("outbox path %s", got)
	}
	req = BuildConversationOutboxRetry("01C", "01R")
	if req.Method != "POST" || req.Path != "/v1/conversations/01C/outbox/01R/retry" {
		t.Fatalf("outbox retry %+v", req)
	}
	// The ask route lets the daemon resolve the conversation, so a client
	// sends no pointer calls of its own.
	ask := AskSpec{Workspace: "ws1", Text: "hi"}.Build()
	if ask.Method != "POST" || ask.Path != "/v1/workspaces/ws1/assistant/messages" {
		t.Fatalf("ask %+v", ask)
	}
	if body, _ := ask.Body.(map[string]any); body["text"] != "hi" || len(body) != 1 {
		t.Fatalf("ask body %+v", ask.Body)
	}
	waited := AskSpec{Workspace: "ws1", Text: "hi", Connector: "ui", WaitMS: 5000}.Build()
	if waited.Path != "/v1/workspaces/ws1/assistant/messages?wait_ms=5000" {
		t.Fatalf("ask wait %+v", waited)
	}
	if body, _ := waited.Body.(map[string]any); body["connector"] != "ui" {
		t.Fatalf("ask channel %+v", waited.Body)
	}
}

func TestBuildRunMessage(t *testing.T) {
	t.Parallel()
	req := BuildRunMessage("a/b", "hello world")
	if req.Method != "POST" || req.Path != "/v1/runs/a%2Fb/message" {
		t.Fatalf("%+v", req)
	}
	b, _ := json.Marshal(req.Body)
	if string(b) != `{"text":"hello world"}` {
		t.Fatalf("body %s", b)
	}
}

func TestBuildStreamPath(t *testing.T) {
	t.Parallel()
	path := BuildStreamPath("run.failed,alert", "42")
	if !strings.Contains(path, "/v1/stream?") {
		t.Fatalf("%s", path)
	}
	if !strings.Contains(path, "topics=run.failed%2Calert") && !strings.Contains(path, "topics=run.failed,alert") {
		t.Fatalf("topics %s", path)
	}
	if !strings.Contains(path, "cursor=42") {
		t.Fatalf("cursor %s", path)
	}
	bare := BuildStreamPath("run", "")
	if strings.Contains(bare, "cursor=") {
		t.Fatalf("empty cursor should be omitted: %s", bare)
	}
	if !strings.Contains(bare, "topics=run") {
		t.Fatalf("%s", bare)
	}
}

func TestBuildDoctorFix(t *testing.T) {
	t.Parallel()
	req := BuildDoctorFix("config-missing")
	if req.Method != "POST" || req.Path != "/v1/system/doctor/config-missing/fix" {
		t.Fatalf("%+v", req)
	}
}

func TestBuildSkillPut(t *testing.T) {
	t.Parallel()
	req := BuildSkillPut(SkillRef{Name: "demo"}, "# skill", map[string]string{"claude": "sk/demo"}, "h1")
	if req.Method != "PUT" || req.Path != "/v1/skills/demo" || req.IfMatch != "h1" {
		t.Fatalf("%+v", req)
	}
	b, _ := json.Marshal(req.Body)
	for _, want := range []string{`"skill_md":"# skill"`, `"harnesses":{"claude":"sk/demo"}`} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("missing %s in %s", want, b)
		}
	}
	if _, ok := BuildSkillPut(SkillRef{Name: "demo"}, "# skill", nil, "").Body.(map[string]any)["harnesses"]; ok {
		t.Fatalf("no harnesses must omit the field")
	}
}

func TestBuildConnectorCursor(t *testing.T) {
	t.Parallel()
	mail := ConnectorRef{Ref: "mail"}
	got := BuildConnectorCursorGet(mail)
	if got.Method != "GET" || got.Path != "/v1/connectors/mail/cursor" {
		t.Fatalf("get %+v", got)
	}
	got = BuildConnectorCursorSet(mail, "evt-1")
	if got.Path != "/v1/connectors/mail/cursor" {
		t.Fatalf("set path %q", got.Path)
	}
	if got.Method != "PUT" || got.Body == nil {
		t.Fatalf("set %+v", got)
	}
	b, _ := json.Marshal(got.Body)
	if !strings.Contains(string(b), `"last_event_id":"evt-1"`) {
		t.Fatalf("%s", b)
	}
	got = BuildConnectorCursorReset(mail)
	if got.Method != "PUT" || got.Body != nil {
		t.Fatalf("reset must send empty body, got %+v", got)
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

func TestParseJobListKind(t *testing.T) {
	t.Parallel()
	got, err := ParseJobListKind("")
	if err != nil || got != "job" {
		t.Fatalf("%q %v", got, err)
	}
	got, err = ParseJobListKind("all")
	if err != nil || got != "all" {
		t.Fatalf("%q %v", got, err)
	}
	got, err = ParseJobListKind("agent")
	if err != nil || got != "agent" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := ParseJobListKind("bogus"); err == nil {
		t.Fatal("expected error")
	}
}

func TestKeepJobKind(t *testing.T) {
	t.Parallel()
	rows := []map[string]any{
		{"kind": "job", "name": "a"},
		{"kind": "agent", "name": "cmo"},
		{"kind": "", "name": "c"},
	}
	jobs := FilterJobsByKindFlag(rows, "job")
	if len(jobs) != 2 || jobs[0]["name"] != "a" {
		t.Fatalf("%v", jobs)
	}
	ag := FilterJobsByKindFlag(rows, "agent")
	if len(ag) != 1 || ag[0]["name"] != "cmo" {
		t.Fatalf("%v", ag)
	}
	all := FilterJobsByKindFlag(rows, "all")
	if len(all) != 3 {
		t.Fatalf("%v", all)
	}
	if _, err := ParseJobListKind("assistant"); err == nil {
		t.Fatal("assistant must no longer be a job list kind")
	}
}

func TestBuildJobPaths(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		got  string
		want string
	}{
		{"list", BuildJobsListPath("ws1", "", "", "", ""), "/v1/jobs?workspace=ws1"},
		{"list no workspace", BuildJobsListPath("", "", "", "", ""), "/v1/jobs"},
		{"list archived", BuildJobsListPath("", "", "", "", "all"), "/v1/jobs?archived=all"},
		{"agent list archived", BuildAgentListPath("ws1", "", "true"), "/v1/workspaces/ws1/agents?archived=true"},
		{"agent list all archived", BuildAgentListAllPath("", "", "all"), "/v1/agents?archived=all"},
		{"job archive", BuildJobArchive("nightly", "ws1", "", true).Path, "/v1/jobs/nightly/archive?workspace=ws1"},
		{"job unarchive", BuildJobArchive("nightly", "", "", false).Path, "/v1/jobs/nightly/unarchive"},
		{"agent archive", BuildAgentArchive("ws1", "cmo", "", true).Path, "/v1/workspaces/ws1/agents/cmo/archive"},
		{"agent unarchive", BuildAgentArchive("ws1", "cmo", "", false).Path, "/v1/workspaces/ws1/agents/cmo/unarchive"},
		{"get", BuildJobGetPath("nightly", "ws1"), "/v1/jobs/nightly?workspace=ws1"},
		{"validate", BuildJobValidatePath("nightly", ""), "/v1/jobs/nightly/validate"},
		{"job usage", BuildJobUsagePath("keeper/build", "ws_1", 30), "/v1/jobs/keeper%2Fbuild/usage?runs=30&workspace=ws_1"},
		{"job usage bare", BuildJobUsagePath("nightly", "", 0), "/v1/jobs/nightly/usage"},
		{"memory", JobMemory("nightly", "ws1").Path(), "/v1/jobs/nightly/memory?workspace=ws1"},
	}
	for _, tc := range cases {
		if tc.got != tc.want {
			t.Fatalf("%s: got %s want %s", tc.name, tc.got, tc.want)
		}
	}
}

func TestBuildStreamDumpPath(t *testing.T) {
	t.Parallel()
	if p := BuildStreamDumpPath("", ""); p != "/v1/stream?follow=0" {
		t.Fatalf("bare %s", p)
	}
	p := BuildStreamDumpPath("run,alert", "42")
	for _, want := range []string{"follow=0", "cursor=42"} {
		if !strings.Contains(p, want) {
			t.Fatalf("missing %q in %s", want, p)
		}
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

func TestBuildRunPathsAndActions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		req        HTTPRequest
		wantMethod string
		wantPath   string
		wantBody   string
	}{
		{"resume", BuildRunResume("01ABC"), "POST", "/v1/runs/01ABC/resume", ""},
		{"replay", BuildRunReplay("01ABC"), "POST", "/v1/runs/01ABC/replay", ""},
		{"approve", BuildRunApprove("01ABC", "allow", ""), "POST", "/v1/runs/01ABC/approve", `{"decision":"allow"}`},
	}
	for _, tc := range cases {
		if tc.req.Method != tc.wantMethod || tc.req.Path != tc.wantPath {
			t.Fatalf("%s: %+v", tc.name, tc.req)
		}
		if tc.wantBody != "" {
			b, _ := json.Marshal(tc.req.Body)
			if string(b) != tc.wantBody {
				t.Fatalf("%s body: %s", tc.name, b)
			}
		}
	}
	if p := BuildRunGetPath("01ABC", 0); p != "/v1/runs/01ABC" {
		t.Fatalf("get %s", p)
	}
	if p := BuildRunGetPath("01ABC", 5000); p != "/v1/runs/01ABC?wait_ms=5000" {
		t.Fatalf("get wait %s", p)
	}
	if p := BuildRunTimelinePath("01ABC"); p != "/v1/runs/01ABC/timeline" {
		t.Fatalf("timeline %s", p)
	}
	if p := BuildRunChaptersPath("01ABC"); p != "/v1/runs/01ABC/chapters" {
		t.Fatalf("chapters %s", p)
	}
	if p := BuildRunResourcesPath("01ABC"); p != "/v1/runs/01ABC/resources" {
		t.Fatalf("resources %s", p)
	}
	if p := BuildRunLogPath("01ABC", false); p != "/v1/runs/01ABC/log" {
		t.Fatalf("log %s", p)
	}
	if p := BuildRunLogPath("01ABC", true); p != "/v1/runs/01ABC/log?follow=1" {
		t.Fatalf("log follow %s", p)
	}
}

func TestBuildJobCreatePatchRun(t *testing.T) {
	t.Parallel()
	create := JobSpec{Name: "nightly", Workspace: "ws1", Content: "---\nharness: claude\n---\n"}.Build()
	if create.Method != "POST" || create.Path != "/v1/jobs" {
		t.Fatalf("%+v", create)
	}
	m, _ := create.Body.(map[string]any)
	if m["name"] != "nightly" || m["workspace"] != "ws1" || m["content"] == "" {
		t.Fatalf("%v", m)
	}
	patch := BuildJobPatch("nightly", "ws1", map[string]any{"active": false}, "etag-1")
	if patch.Method != "PATCH" || patch.Path != "/v1/jobs/nightly?workspace=ws1" || patch.IfMatch != "etag-1" {
		t.Fatalf("%+v", patch)
	}
	if r := (RunSpec{Job: "nightly", Workspace: "ws1"}).Build(); r.Path != "/v1/jobs/nightly/run?workspace=ws1" {
		t.Fatalf("run %s", r.Path)
	}
	if r := (RunSpec{Job: "nightly"}).Build(); r.Path != "/v1/jobs/nightly/run" {
		t.Fatalf("run no ws %s", r.Path)
	}
}

func TestBuildWorkspaceAndAssistantRequests(t *testing.T) {
	t.Parallel()
	if p := BuildWorkspacesListPath(0); p != "/v1/workspaces" {
		t.Fatalf("list %s", p)
	}
	if p := BuildWorkspacesListPath(7); p != "/v1/workspaces?limit=7" {
		t.Fatalf("list limit %s", p)
	}
	if p := BuildWorkspaceGetPath("ws1"); p != "/v1/workspaces/ws1" {
		t.Fatalf("get %s", p)
	}
	defaults := BuildOnboardingDefaults("")
	if defaults.Path != "/v1/onboarding/defaults" || defaults.Body != nil {
		t.Fatalf("defaults %+v", defaults)
	}
	if body, _ := BuildOnboardingDefaults("me@example.com").Body.(map[string]any); body["admin"] != "me@example.com" {
		t.Fatalf("defaults admin %+v", body)
	}
	patch := BuildWorkspacePatch("ws1", nil, nil, map[string]any{"people": []string{"probe"}}, false)
	if body, _ := patch.Body.(map[string]any); body["people"] == nil {
		t.Fatalf("patch people %+v", patch)
	}
	if p := BuildAssistantGetPath("ws1"); p != "/v1/workspaces/ws1/assistant" {
		t.Fatalf("asst %s", p)
	}
	if p := AssistantMemory("ws1").Path(); p != "/v1/workspaces/ws1/assistant/memory" {
		t.Fatalf("asst mem %s", p)
	}
}

func TestBuildHarnessConnectorQueueRequests(t *testing.T) {
	t.Parallel()
	if p := BuildHarnessesListPath(); p != "/v1/harnesses" {
		t.Fatalf("harnesses %s", p)
	}
	cancel := BuildHarnessLoginCancel("claude")
	if cancel.Method != "DELETE" || cancel.Path != "/v1/harnesses/claude/login" {
		t.Fatalf("%+v", cancel)
	}
	if p := BuildHarnessMachineService("codex-zai"); p.Method != "GET" || p.Path != "/v1/harnesses/codex-zai/machine-service" || p.Body != nil {
		t.Fatalf("%+v", p)
	}
	if p := BuildConnectorGetPath("mail", ""); p != "/v1/connectors/mail" {
		t.Fatalf("connector get %s", p)
	}
	if p := BuildConnectorGetPath("mail", "ws1"); p != "/v1/connectors/mail?workspace=ws1" {
		t.Fatalf("connector get %s", p)
	}
	def := map[string]any{"type": "mail", "slug": "mail-ops", "from": "catalog"}
	create := BuildConnectorCreate(def)
	if create.Method != "POST" || create.Path != "/v1/connectors" || create.Body.(map[string]any)["slug"] != "mail-ops" {
		t.Fatalf("%+v", create)
	}
	rq := BuildQueueRequeue("01ABC")
	if rq.Method != "POST" || rq.Path != "/v1/queue/01ABC/requeue" {
		t.Fatalf("requeue %+v", rq)
	}
	cl := BuildQueueCancel("01ABC")
	if cl.Method != "POST" || cl.Path != "/v1/queue/01ABC/cancel" {
		t.Fatalf("cancel %+v", cl)
	}
}

func TestBuildSkillSecretRequests(t *testing.T) {
	t.Parallel()
	if p := BuildSkillGetPath(SkillRef{Name: "deploy"}); p != "/v1/skills/deploy" {
		t.Fatalf("get %s", p)
	}
	sc := SkillSpec{Name: "deploy", SkillMD: "# SKILL.md\n"}.Build()
	if sc.Method != "POST" || sc.Path != "/v1/skills" {
		t.Fatalf("%+v", sc)
	}
	m, _ := sc.Body.(map[string]any)
	if m["name"] != "deploy" || m["skill_md"] != "# SKILL.md\n" {
		t.Fatalf("%v", m)
	}
	src, _ := SkillSpec{Name: "deploy", SourceGit: "git@host:x.git"}.Build().Body.(map[string]any)
	if _, ok := src["skill_md"]; ok {
		t.Fatalf("source spec must not send skill_md: %v", src)
	}
	if got := src["source"].(map[string]any); got["kind"] != "git" || got["url"] != "git@host:x.git" {
		t.Fatalf("%v", got)
	}
	up := BuildSkillRefresh(SkillRef{Name: "deploy"})
	if up.Method != "POST" || up.Path != "/v1/skills/deploy/refresh" {
		t.Fatalf("%+v", up)
	}
	del := BuildSkillDelete(SkillRef{Name: "deploy"}, true)
	if del.Method != "DELETE" || del.Path != "/v1/skills/deploy?confirm=1" {
		t.Fatalf("%+v", del)
	}
	if p := BuildSecretsListPath(SecretsFilter{}); p != "/v1/secrets" {
		t.Fatalf("secrets %s", p)
	}
	sp := BuildSecretPut("api_key", SecretPut{Value: "s3cr3t"})
	if sp.Method != "PUT" || sp.Path != "/v1/secrets/api_key" {
		t.Fatalf("%+v", sp)
	}
	sm, _ := sp.Body.(map[string]string)
	if sm["value"] != "s3cr3t" {
		t.Fatalf("%v", sm)
	}
	sd := BuildSecretDelete("api_key", true)
	if sd.Method != "DELETE" || sd.Path != "/v1/secrets/api_key?confirm=1" {
		t.Fatalf("%+v", sd)
	}
}

func TestBuildSystemAndCloudRequests(t *testing.T) {
	t.Parallel()
	paths := map[string]string{
		"health": BuildSystemHealthPath(),
		"doctor": BuildSystemDoctorPath(),
		"logs":   BuildSystemLogsPath(),
		"update": BuildSystemUpdatePath(),
		"cloud":  BuildCloudStatusPath(),
	}
	for name, p := range paths {
		if p == "" {
			t.Fatalf("%s empty", name)
		}
	}
	if BuildSystemHealthPath() != "/v1/system/health" || BuildSystemDoctorPath() != "/v1/system/doctor" {
		t.Fatal("system paths")
	}
	if BuildSystemLogsPath() != "/v1/system/logs" || BuildSystemUpdatePath() != "/v1/system/update" {
		t.Fatal("system paths 2")
	}
	if BuildSystemGuidesPath() != "/v1/system/guides" {
		t.Fatal("guides path")
	}
	if BuildSystemGuidePath("getting-started") != "/v1/system/guides/getting-started" {
		t.Fatal("guide topic path")
	}
	if BuildCloudStatusPath() != "/v1/cloud/status" {
		t.Fatal("cloud status")
	}
	if BuildCloudAddressesPath(false) != "/v1/cloud/addresses" || BuildCloudAddressesPath(true) != "/v1/cloud/addresses?reveal=1" {
		t.Fatal("cloud addresses path")
	}
	if BuildHooksPath(true) != "/v1/hooks?reveal=1" {
		t.Fatal("hooks path")
	}
	cases := []struct {
		name string
		req  HTTPRequest
		want string
	}{
		{"drain", BuildSystemDrain(), "POST /v1/system/drain"},
		{"undrain", BuildSystemUndrain(), "POST /v1/system/undrain"},
		{"link", BuildCloudLink("ABCD-EFGH", "mbp"), "POST /v1/cloud/link"},
		{"unlink", BuildCloudUnlink(true), "DELETE /v1/cloud/link?confirm=1"},
		{"notifications request", BuildNotificationsRequest(), "POST /v1/system/notifications/request"},
		{"link request", BuildCloudLinkRequest("a@b.co", ""), "POST /v1/cloud/link-request"},
		{"link resend", BuildCloudLinkResend(), "POST /v1/cloud/link-request/resend"},
		{"link cancel", BuildCloudLinkCancel(), "DELETE /v1/cloud/link-request"},
		{"hook create", BuildHookCreate("ws1", "deploy"), "POST /v1/hooks"},
		{"hook delete", BuildHookDelete("01ABC", true), "DELETE /v1/hooks/01ABC?confirm=1"},
		{"config get", BuildConfigGet(), "GET /v1/config"},
	}
	for _, tc := range cases {
		if got := tc.req.Method + " " + tc.req.Path; got != tc.want {
			t.Fatalf("%s: %s", tc.name, got)
		}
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
		"skill put":              BuildSkillPut(SkillRef{Name: "demo"}, "# s", nil, "h"),
	}
	for name, req := range cases {
		if req.IfMatch != "h" {
			t.Errorf("%s: if-match %q, want h", name, req.IfMatch)
		}
	}
}

// TestBuildConfigSetValues covers the multi-key typed form of config.set.
func TestBuildConfigSetValues(t *testing.T) {
	t.Parallel()
	req := BuildConfigSetValues(map[string]any{"a": 1, "b": true})
	if req.Method != "PATCH" || req.Path != "/v1/config" {
		t.Fatalf("%+v", req)
	}
	body, _ := req.Body.(map[string]any)
	set, _ := body["set"].(map[string]any)
	if set["a"] != 1 || set["b"] != true {
		t.Fatalf("set %+v", body)
	}
}

// TestBuildSecretsListLimit covers the limit parameter added in A3.
func TestBuildSecretsListLimit(t *testing.T) {
	t.Parallel()
	if p := BuildSecretsListPath(SecretsFilter{Limit: 3}); p != "/v1/secrets?limit=3" {
		t.Fatalf("limit %s", p)
	}
	if p := BuildSecretsListPath(SecretsFilter{}); p != "/v1/secrets" {
		t.Fatalf("no limit %s", p)
	}
}

func TestBuildSecretSources(t *testing.T) {
	t.Parallel()
	f := SecretsFilter{Query: "git hub", Source: "bitwarden", Folder: "Dev", Page: "abc", Limit: 25, Managed: true}
	if p := BuildSecretsListPath(f); p != "/v1/secrets?cursor=abc&folder=Dev&limit=25&managed=true&query=git+hub&source=bitwarden" {
		t.Fatalf("list %s", p)
	}
	if p := BuildSecretItemsPath("bit warden", f); p != "/v1/secrets/sources/bit%20warden/items?cursor=abc&folder=Dev&limit=25&query=git+hub" {
		t.Fatalf("items %s", p)
	}
	if p := BuildSecretActivityPath("trebi", "A", 5, "x"); p != "/v1/secrets/activity?cursor=x&limit=5&name=A&source=trebi" {
		t.Fatalf("activity %s", p)
	}
	put := BuildSecretPut("A", SecretPut{Source: "bitwarden", Ref: "Dev/A#password", Folder: "Dev", Field: "password"})
	body, _ := put.Body.(map[string]string)
	if put.Method != "PUT" || body["value"] != "" || body["ref"] != "Dev/A#password" || body["field"] != "password" || len(body) != 4 {
		t.Fatalf("put %+v", put)
	}
	if d := BuildSecretDeleteValue("A", true); d.Method != "DELETE" || d.Path != "/v1/secrets/A?confirm=1&remove_value=true" {
		t.Fatalf("delete value %+v", d)
	}
	if r := BuildSecretSourceRefresh("bitwarden"); r.Method != "POST" || r.Path != "/v1/secrets/sources/bitwarden/refresh" {
		t.Fatalf("refresh %+v", r)
	}
}

func TestBuildEmailRequests(t *testing.T) {
	t.Parallel()
	if p := BuildEmailStatusPath(); p != "/v1/email/status" {
		t.Fatalf("status %s", p)
	}
	test := BuildEmailTest("")
	if test.Method != "POST" || test.Path != "/v1/email/test" || test.Body != nil {
		t.Fatalf("test %+v", test)
	}
	if body, _ := BuildEmailTest("ws1").Body.(map[string]any); body["workspace"] != "ws1" {
		t.Fatalf("test workspace %+v", body)
	}
	rot := BuildWorkspaceEmailRotate("ws_1", "", true)
	if rot.Method != "POST" || rot.Path != "/v1/workspaces/ws_1/email/rotate?confirm=1" || rot.Body != nil {
		t.Fatalf("rotate %+v", rot)
	}
	if bare := BuildWorkspaceEmailRotate("ws_1", "", false); bare.Path != "/v1/workspaces/ws_1/email/rotate" {
		t.Fatalf("rotate unconfirmed %+v", bare)
	}
	renamed := BuildWorkspaceEmailRotate("ws_1", "acme", true)
	if body, _ := renamed.Body.(map[string]any); body["handle"] != "acme" {
		t.Fatalf("rotate with handle %+v", renamed)
	}
	show := BuildEmailMessagePath("01A")
	if show != "/v1/email/messages/01A" {
		t.Fatalf("show %s", show)
	}
	att := BuildEmailAttachmentPath("01A", "a1")
	if att != "/v1/email/messages/01A/attachments/a1" {
		t.Fatalf("attachment %s", att)
	}
	poll := BuildEmailPoll()
	if poll.Method != "POST" || poll.Path != "/v1/email/poll" {
		t.Fatalf("poll %+v", poll)
	}
	// An artifact send with no to leaves it to the report.
	for _, tc := range []struct {
		spec   EmailSendSpec
		withTo bool
	}{
		{EmailSendSpec{Workspace: "ws1", Artifact: &EmailArtifact{Ref: "cars"}}, false},
		{EmailSendSpec{Workspace: "ws1", To: []string{"a@x.io"}, Artifact: &EmailArtifact{Ref: "cars"}}, true},
		{EmailSendSpec{Workspace: "ws1", To: []string{"a@x.io"}, Subject: "Hi", Text: "x"}, true},
	} {
		body, _ := tc.spec.Build().Body.(map[string]any)
		if _, ok := body["to"]; ok != tc.withTo {
			t.Errorf("send %+v: body %v", tc.spec, body)
		}
	}
}

func TestBuildEmailMessagesQuery(t *testing.T) {
	t.Parallel()
	if p := BuildEmailMessagesPath("", "", "", "", "", 0); p != "/v1/email/messages" {
		t.Fatalf("bare %s", p)
	}
	p := BuildEmailMessagesPath("in", "ws_1", "<a@x>", "invoice", "01B", 25)
	for _, want := range []string{
		"direction=in", "workspace=ws_1", "thread=%3Ca%40x%3E", "q=invoice", "cursor=01B", "limit=25",
	} {
		if !strings.Contains(p, want) {
			t.Fatalf("missing %q in %s", want, p)
		}
	}
	if p := BuildEmailMessagesPath("", "", "", "", "", 0); strings.Contains(p, "limit=") {
		t.Fatalf("limit must stay absent when zero: %s", p)
	}
}

func TestBuildWorkspaceEmailReveal(t *testing.T) {
	t.Parallel()
	if p := BuildWorkspaceEmailGetPath("ws_1", false); p != "/v1/workspaces/ws_1/email" {
		t.Fatalf("masked %s", p)
	}
	if p := BuildWorkspaceEmailGetPath("ws_1", true); p != "/v1/workspaces/ws_1/email?reveal=1" {
		t.Fatalf("revealed %s", p)
	}
}

func TestOutboxBuilders(t *testing.T) {
	t.Parallel()
	if got := BuildOutboxListPath(OutboxQuery{}); got != "/v1/outbox" {
		t.Fatalf("bare list %s", got)
	}
	got := BuildOutboxListPath(OutboxQuery{Kind: "email", Status: "failed", Workspace: "ws1", Query: "acme", Limit: 5})
	for _, want := range []string{"/v1/outbox?", "kind=email", "status=failed", "workspace=ws1", "q=acme", "limit=5"} {
		if !strings.Contains(got, want) {
			t.Fatalf("list %s misses %s", got, want)
		}
	}
	if strings.Contains(got, "purpose=") || strings.Contains(got, "held=") {
		t.Fatalf("empty field in %s", got)
	}
	if got := BuildOutboxListPath(OutboxQuery{Held: true}); got != "/v1/outbox?held=1" {
		t.Fatalf("held list %s", got)
	}
	if got := BuildOutboxListPath(OutboxQuery{Batch: "01BATCH"}); got != "/v1/outbox?batch=01BATCH" {
		t.Fatalf("batch list %s", got)
	}
	for _, tc := range []struct {
		req  HTTPRequest
		want string
	}{
		{BuildOutboxGet("01R"), "GET /v1/outbox/01R"},
		{BuildOutboxRetry("01R"), "POST /v1/outbox/01R/retry"},
		{BuildOutboxCancel("01R"), "POST /v1/outbox/01R/cancel"},
		{BuildOutboxRelease("01R", "once"), "POST /v1/outbox/01R/release?scope=once"},
		{BuildOutboxRelease("01R", "contact"), "POST /v1/outbox/01R/release?scope=contact"},
		{BuildOutboxRelease("01R", "parent"), "POST /v1/outbox/01R/release?scope=parent"},
		{BuildOutboxRelease("01R", "connection"), "POST /v1/outbox/01R/release?scope=connection"},
	} {
		if tc.req.Method+" "+tc.req.Path != tc.want {
			t.Fatalf("%+v, want %s", tc.req, tc.want)
		}
	}
}

func TestBuildState(t *testing.T) {
	t.Parallel()
	body := func(r HTTPRequest) string {
		b, _ := json.Marshal(r.Body)
		return string(b)
	}
	cases := []struct {
		name, method, path, body string
		req                      HTTPRequest
	}{
		{"summary self", "GET", "/v1/state/self", "null", BuildStateSummary("self", "")},
		{"summary name", "GET", "/v1/state/digest?workspace=ws1", "null", BuildStateSummary("digest", "ws1")},
		{"query", "POST", "/v1/state/jb_0123456789/reported/query", `{"q":"alz","since":"7d","fields":["key","title"],"limit":5}`,
			BuildStateQuery("jb_0123456789", "", "reported", StateQuery{Q: "alz", Since: "7d", Fields: []string{"key", "title"}, Limit: 5})},
		{"get", "POST", "/v1/state/self/reported/get", `{"keys":["doi:10/1"]}`, BuildStateGet("self", "", "reported", []string{"doi:10/1"})},
		{"has", "POST", "/v1/state/self/reported/has", `{"keys":["a","b"]}`, BuildStateHas("self", "", "reported", []string{"a", "b"})},
		{"put", "POST", "/v1/state/self/reported/rows", `{"mode":"merge","rows":[{"key":"a"}]}`,
			BuildStatePut("self", "", "reported", []any{map[string]any{"key": "a"}}, "merge")},
		{"put upsert", "POST", "/v1/state/self/reported/rows", `{"rows":[]}`, BuildStatePut("self", "", "reported", []any{}, "")},
		{"delete", "POST", "/v1/state/agt_0123456789/reported/delete?confirm=1", `{"keys":["a"]}`,
			BuildStateDelete("agt_0123456789", "", "reported", []string{"a"}, true)},
		{"prune", "POST", "/v1/state/digest/reported/prune?workspace=ws1", `{"until":"180d"}`,
			BuildStatePrune("digest", "ws1", "reported", "", "180d", "", false)},
		{"drop", "DELETE", "/v1/state/self/reported?confirm=1", "null", BuildStateDrop("self", "", "reported", true)},
	}
	for _, c := range cases {
		if c.req.Method != c.method || c.req.Path != c.path || body(c.req) != c.body {
			t.Errorf("%s: got %s %s %s", c.name, c.req.Method, c.req.Path, body(c.req))
		}
	}
}

func TestArtifactBuilders(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ ref, name, n string }{
		{"weekly", "weekly", "latest"}, {"weekly@3", "weekly", "3"}, {"art_01x", "art_01x", "latest"},
	} {
		if name, n := SplitArtifactRef(c.ref); name != c.name || n != c.n {
			t.Errorf("%s: %s %s", c.ref, name, n)
		}
	}
	a := ArtifactRef{Ref: "weekly", Workspace: "ws1"}
	base := 2
	data := true
	for _, c := range []struct {
		name string
		req  HTTPRequest
		want string
	}{
		{"list", HTTPRequest{Method: "GET", Path: BuildArtifactListPath(ArtifactFilter{Workspace: "ws1", Data: &data, Limit: 5})}, "GET /v1/artifacts?data=true&limit=5&workspace=ws1"},
		{"content", HTTPRequest{Method: "GET", Path: a.ContentPath("3", ContentOpts{Download: true})}, "GET /v1/artifacts/weekly/versions/3/content?download=1&workspace=ws1"},
		{"access", HTTPRequest{Method: "GET", Path: a.AccessPath()}, "GET /v1/artifacts/weekly/access?workspace=ws1"},
		{"records", HTTPRequest{Method: "GET", Path: a.RecordsPath("notes", "owner", "k1", 20)}, "GET /v1/artifacts/weekly/records?after=k1&collection=notes&limit=20&viewer=owner&workspace=ws1"},
		{"records all", HTTPRequest{Method: "GET", Path: a.RecordsPath("", "", "", 0)}, "GET /v1/artifacts/weekly/records?workspace=ws1"},
		{"datasets", HTTPRequest{Method: "GET", Path: a.DatasetsPath()}, "GET /v1/artifacts/weekly/datasets?workspace=ws1"},
		{"dataset", HTTPRequest{Method: "GET", Path: a.DatasetPath("deals", 3)}, "GET /v1/artifacts/weekly/datasets/deals?version=3&workspace=ws1"},
		{"dataset rows", HTTPRequest{Method: "GET", Path: a.DatasetRowsPath("deals", DatasetRowsOpts{Columns: []string{"id", "amount"}, Offset: 10, Limit: 5})},
			"GET /v1/artifacts/weekly/datasets/deals/rows?columns=id%2Camount&limit=5&offset=10&workspace=ws1"},
		{"dataset versions", HTTPRequest{Method: "GET", Path: a.DatasetVersionsPath("deals", 7)}, "GET /v1/artifacts/weekly/datasets/deals/versions?limit=7&workspace=ws1"},
		{"dataset append", a.DatasetAppend("notes", []string{"at", "text"}, [][]string{{"2026-12-05", "called"}}),
			`POST /v1/artifacts/weekly/datasets/notes/rows?workspace=ws1 {"columns":["at","text"],"rows":[["2026-12-05","called"]]}`},
		{"refresh dataset", a.Refresh("deals", map[string]string{"period": "30d"}), `POST /v1/artifacts/weekly/refresh?workspace=ws1 {"dataset":"deals","inputs":{"period":"30d"}}`},
		{"access allow", a.AccessDecide("allow", nil), `POST /v1/artifacts/weekly/access/decide?workspace=ws1 {"decision":"allow"}`},
		{"access deny some", a.AccessDecide("deny", []string{"hubspot.deals", "bad"}),
			`POST /v1/artifacts/weekly/access/decide?workspace=ws1 {"decision":"deny","operations":[{"connection":"hubspot","operation":"deals"},"bad"]}`},
		{"access set", a.AccessSet("hubspot.update", "", "allow"), `PATCH /v1/artifacts/weekly/access?workspace=ws1 {"connection":"hubspot","mode":"allow","operation":"update"}`},
		{"access set state", a.AccessSet("hubspot.deals", "denied", ""), `PATCH /v1/artifacts/weekly/access?workspace=ws1 {"connection":"hubspot","operation":"deals","state":"denied"}`},
		{"pin off", a.Pin("3", false), "DELETE /v1/artifacts/weekly/versions/3/pin?workspace=ws1"},
		{"delete", a.Delete(true), "DELETE /v1/artifacts/weekly?confirm=1&workspace=ws1"},
		{"send", a.Send("latest", "draft"), `POST /v1/artifacts/weekly/versions/latest/send?workspace=ws1 {"mode":"draft"}`},
		{"put", ArtifactPutSpec{Workspace: "ws1", Name: "weekly", Content: "x", Base: &base}.Build(), `POST /v1/artifacts {"base":2,"content":"x","name":"weekly","workspace":"ws1"}`},
		{"edit", a.Edit(ArtifactEdit{Base: 2, BaseRev: &base, Path: "app.js", Note: "n", Edits: []map[string]string{{"old": "a", "new": "b"}, {"old": "c", "new": "d"}}}),
			`POST /v1/artifacts/weekly/edit?workspace=ws1 {"base":2,"base_rev":2,"edits":[{"new":"b","old":"a"},{"new":"d","old":"c"}],"note":"n","path":"app.js"}`},
		{"edit default path", a.Edit(ArtifactEdit{Base: 1, Edits: []map[string]string{{"old": "a", "new": "b"}}}),
			`POST /v1/artifacts/weekly/edit?workspace=ws1 {"base":1,"edits":[{"new":"b","old":"a"}]}`},
		{"files", HTTPRequest{Method: "GET", Path: a.FilesPath("latest")}, "GET /v1/artifacts/weekly/versions/latest/files?workspace=ws1"},
		{"file", HTTPRequest{Method: "GET", Path: a.FilePath("3", "assets/my logo#1.svg")}, "GET /v1/artifacts/weekly/versions/3/files/assets/my%20logo%231.svg?workspace=ws1"},
		{"link", a.Link("latest"), "POST /v1/artifacts/weekly/versions/latest/link?workspace=ws1 {}"},
		{"fill", a.Fill(json.RawMessage(`{"cars":[]}`), "Week 41"), `POST /v1/artifacts/weekly/fill?workspace=ws1 {"data":{"cars":[]},"note":"Week 41"}`},
		{"render", a.Render("3", json.RawMessage(`{"cars":[]}`), "html"), `POST /v1/artifacts/weekly/versions/3/render?workspace=ws1 {"data":{"cars":[]},"format":"html"}`},
		{"render saved data", a.Render("latest", nil, ""), "POST /v1/artifacts/weekly/versions/latest/render?workspace=ws1 {}"},
		{"put files", ArtifactPutSpec{Workspace: "ws1", Name: "site", Mode: "replace", Remove: []string{"old.js"}, FromDir: "dist", BaseRev: &base,
			Files: []ArtifactFileSpec{{Path: "index.html", Content: "<p>"}, {Path: "a.bin", ContentBase64: "AA=="}, {FromPath: "/w/x.css"}}}.Build(),
			`POST /v1/artifacts {"base_rev":2,"files":[{"content":"\u003cp\u003e","path":"index.html"},{"content_base64":"AA==","path":"a.bin"},{"from_path":"/w/x.css"}],"from_dir":"dist","mode":"replace","name":"site","remove":["old.js"],"workspace":"ws1"}`},
		{"call", BuildOperationCall("pg", "query", "", map[string]any{"sql": "select 1"}), `POST /v1/connectors/pg/operations/query/call {"input":{"sql":"select 1"}}`},
		{"state", BuildOperationState("pg", "query", "ask"), `PUT /v1/connectors/pg/operations/query {"state":"ask"}`},
	} {
		got := c.req.Method + " " + c.req.Path
		if c.req.Body != nil {
			b, _ := json.Marshal(c.req.Body)
			got += " " + string(b)
		}
		if got != c.want {
			t.Errorf("%s: %s", c.name, got)
		}
	}
	if r := a.Patch(nil, nil, 4); r.IfMatch != "4" || r.Method != "PATCH" {
		t.Errorf("patch: %+v", r)
	}
}

func TestBuildJobMove(t *testing.T) {
	t.Parallel()
	none, folder := "", "SEO"
	cases := []struct {
		m    JobMove
		want string
	}{
		{JobMove{Folder: &folder}, `{"folder":"SEO"}`},
		{JobMove{Agent: &none}, `{"agent":""}`},
		{JobMove{Agent: &folder, Folder: &none, DryRun: true}, `{"agent":"SEO","folder":"","dry_run":true}`},
	}
	for _, c := range cases {
		req := BuildJobMove("ws1", "cmo/x", c.m)
		if req.Method != "POST" || req.Path != "/v1/jobs/cmo%2Fx/move?workspace=ws1" {
			t.Fatalf("method/path: %+v", req)
		}
		if b, _ := json.Marshal(req.Body); string(b) != c.want {
			t.Fatalf("body=%s want %s", b, c.want)
		}
	}
	req := BuildAgentFolderRename("ws1", "cmo", "Customers", "")
	if req.Path != "/v1/workspaces/ws1/agents/cmo/folders/rename" {
		t.Fatalf("path=%s", req.Path)
	}
	if b, _ := json.Marshal(req.Body); string(b) != `{"from":"Customers","to":""}` {
		t.Fatalf("body=%s", b)
	}
}

func TestBuildSkillScopeRequests(t *testing.T) {
	t.Parallel()
	r := SkillRef{Name: "deploy", Scope: "agent", Owner: "support", Workspace: "ops"}
	if p := BuildSkillGetPath(r); p != "/v1/skills/deploy?owner=support&scope=agent&workspace=ops" {
		t.Fatalf("get %s", p)
	}
	if p := SkillFiles(r).GetPath("a b.py", true); p != "/v1/skills/deploy/files/a%20b.py?owner=support&scope=agent&stat=1&workspace=ops" {
		t.Fatalf("file get %s", p)
	}
	mv := BuildSkillMove(SkillRef{Name: "deploy"}, SkillMove{ToScope: "workspace", ToOwner: "ops", Replace: true})
	body, _ := mv.Body.(map[string]any)
	if mv.Path != "/v1/skills/deploy/move" || body["to_scope"] != "workspace" || body["to_owner"] != "ops" || body["replace"] != true {
		t.Fatalf("move %+v", mv)
	}
	if _, ok := body["rename"]; ok {
		t.Fatalf("empty rename sent: %v", body)
	}
	if ap := BuildSkillApprove(r); ap.Method != "POST" || ap.Path != "/v1/skills/deploy/approve?owner=support&scope=agent&workspace=ops" {
		t.Fatalf("approve %+v", ap)
	}
	if p := (SkillList{EffectiveFor: "support", Workspace: "ops", Limit: 5}).Path(); p != "/v1/skills?limit=5&effective_for=support&workspace=ops" {
		t.Fatalf("list %s", p)
	}
	sc, _ := SkillSpec{Name: "deploy", SkillMD: "x", Scope: "job", Owner: "daily", Note: "share"}.Build().Body.(map[string]any)
	if sc["scope"] != "job" || sc["owner"] != "daily" || sc["note"] != "share" {
		t.Fatalf("create %v", sc)
	}
	if _, ok := sc["workspace"]; ok {
		t.Fatalf("empty workspace sent: %v", sc)
	}
}

func TestInboxApplyKeepsEmptyFilter(t *testing.T) {
	t.Parallel()
	b, _ := json.Marshal(BuildInboxApply(InboxApply{Op: "read", Filter: map[string]any{}}).Body)
	if !strings.Contains(string(b), `"filter":{}`) {
		t.Fatalf("empty filter dropped: %s", b)
	}
}

func TestBuildPause(t *testing.T) {
	t.Parallel()
	note := ""
	cases := []struct {
		name string
		req  HTTPRequest
		want string
	}{
		{"list", BuildPauseList(true), `GET /v1/pauses?all=true null`},
		{"set", BuildPauseSet(PauseSpec{Scope: "harness", Target: "claude", Until: "reset", Missed: "once"}),
			`POST /v1/pauses {"missed":"once","scope":"harness","target":"claude","until":"reset"}`},
		{"no end", BuildPauseSet(PauseSpec{Scope: "all", NoEnd: true}), `POST /v1/pauses {"scope":"all","until":""}`},
		{"update", BuildPauseUpdate("pse_1", PauseSpec{Scope: "all", For: "2d", Note: &note}),
			`PATCH /v1/pauses/pse_1 {"for":"2d","note":""}`},
		{"resume", BuildPauseResume("pse_1"), `POST /v1/pauses/pse_1/resume null`},
	}
	for _, c := range cases {
		b, _ := json.Marshal(c.req.Body)
		if got := c.req.Method + " " + c.req.Path + " " + string(b); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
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

func TestRouteTestAndDecisionFilterBuilders(t *testing.T) {
	t.Parallel()
	on := "on"
	r := BuildConnectorRouteTest("ws1", "gmail", ConnectorRouteTest{EventIDs: []string{"01EV"}, Text: "Hi", Routing: map[string]any{"mode": on}})
	b, _ := json.Marshal(r.Body)
	if r.Method != "POST" || r.Path != "/v1/workspaces/ws1/connectors/gmail/routing/test" ||
		string(b) != `{"event_ids":["01EV"],"routing":{"mode":"on"},"text":"Hi"}` {
		t.Fatalf("route test %+v %s", r, b)
	}
	f := DecisionFilter{Kind: "event.route", Scope: "gmail", Feedback: "disagree", Waiting: true}
	if p := BuildDecisionListPath(f); p != "/v1/decisions?feedback=disagree&kind=event.route&scope=gmail&waiting=1" {
		t.Fatalf("list path %s", p)
	}
	if p := BuildDecisionStatsPath("ws1", "event.route", "gmail", ""); p != "/v1/decisions/stats?kind=event.route&scope=gmail&workspace=ws1" {
		t.Fatalf("stats path %s", p)
	}
}

func TestEventRerouteBuilder(t *testing.T) {
	t.Parallel()
	r := BuildEventReroute("01EV", EventReroute{Workspace: "ws1", To: "nobody", Ignore: true})
	b, _ := json.Marshal(r.Body)
	if r.Method != "POST" || r.Path != "/v1/events/01EV/reroute" || string(b) != `{"ignore":true,"to":"nobody","workspace":"ws1"}` {
		t.Fatalf("reroute %+v %s", r, b)
	}
	b, _ = json.Marshal(BuildEventReroute("01EV", EventReroute{To: "rt_0123456789", Force: true}).Body)
	if string(b) != `{"force":true,"to":"rt_0123456789"}` {
		t.Fatalf("force %s", b)
	}
	if p := BuildInboxListPath(InboxQuery{AlertKind: "route_wait", Connector: "gmail"}); p != "/v1/inbox?alert_kind=route_wait&connector=gmail" {
		t.Fatalf("inbox path %s", p)
	}
}

func TestMemoryRootPaths(t *testing.T) {
	roots := []struct {
		name   string
		root   MemoryRoot
		base   string
		suffix string
	}{
		{"job", JobMemory("a b", "ws1"), "/v1/jobs/a%20b/memory", "workspace=ws1"},
		{"agent", AgentMemory("ws1", "scout"), "/v1/workspaces/ws1/agents/scout/memory", ""},
		{"assistant", AssistantMemory("ws1"), "/v1/workspaces/ws1/assistant/memory", ""},
	}
	with := func(path, q, extra string) string {
		kv := []string{}
		for _, p := range []string{q, extra} {
			if p != "" {
				kv = append(kv, p)
			}
		}
		sort.Strings(kv)
		if len(kv) == 0 {
			return path
		}
		return path + "?" + strings.Join(kv, "&")
	}
	for _, c := range roots {
		t.Run(c.name, func(t *testing.T) {
			if got := c.root.Path(); got != with(c.base, c.suffix, "") {
				t.Fatalf("path %q", got)
			}
			put := c.root.Put("hello", "h2", true)
			if put.Method != "PUT" || put.Path != with(c.base, c.suffix, "force=1") || put.IfMatch != "h2" {
				t.Fatalf("put %+v", put)
			}
			if body, _ := put.Body.(map[string]any); body["content"] != "hello" {
				t.Fatalf("put body %+v", put.Body)
			}
			if put := c.root.Put("hello", "", false); put.Path != with(c.base, c.suffix, "") {
				t.Fatalf("put no force %+v", put)
			}
			clr := c.root.Clear("h", true)
			if clr.Method != "DELETE" || clr.Path != with(c.base, c.suffix, "confirm=1") || clr.IfMatch != "h" {
				t.Fatalf("clear %+v", clr)
			}
			val := c.root.Validate("")
			if val.Method != "POST" || val.Path != with(c.base+"/validate", c.suffix, "") || len(val.Body.(map[string]any)) != 0 {
				t.Fatalf("validate %+v", val)
			}
			if val := c.root.Validate("x"); len(val.Body.(map[string]any)) != 1 {
				t.Fatalf("validate body %+v", val)
			}
			sec := c.root.Section("context", "text")
			if sec.Method != "PUT" || sec.Path != with(c.base+"/context", c.suffix, "") {
				t.Fatalf("section %+v", sec)
			}
			add := c.root.EntryAdd("lessons", "", "note")
			if add.Method != "POST" || add.Path != with(c.base+"/lessons", c.suffix, "") {
				t.Fatalf("add %+v", add)
			}
			if body, _ := add.Body.(map[string]any); body["text"] != "note" || body["at"] != nil {
				t.Fatalf("add body %+v", add.Body)
			}
			del := c.root.EntryDelete("lessons", "e/1")
			if del.Method != "DELETE" || del.Path != with(c.base+"/lessons/e%2F1", c.suffix, "") {
				t.Fatalf("delete %+v", del)
			}
		})
	}
}

func TestFileRootFoldersAndMove(t *testing.T) {
	t.Parallel()
	mv := FileMove{From: "a b", To: "c", Overwrite: true, IfMatch: "e"}
	cases := []struct {
		name                          string
		root                          FileRoot
		move, create, del, delConfirm string
	}{
		{"workspace", WorkspaceFiles("ws1"), "/v1/workspaces/ws1/files/move", "/v1/workspaces/ws1/folders/x/y%20z", "/v1/workspaces/ws1/folders/x/y%20z", "/v1/workspaces/ws1/folders/x/y%20z?confirm=1"},
		{"job", JobFiles("j", "ws1"), "/v1/jobs/j/files/move?workspace=ws1", "/v1/jobs/j/folders/x/y%20z?workspace=ws1", "/v1/jobs/j/folders/x/y%20z?workspace=ws1", "/v1/jobs/j/folders/x/y%20z?confirm=1&workspace=ws1"},
		{"skill", SkillFiles(SkillRef{Name: "s", Scope: "agent", Owner: "o"}), "/v1/skills/s/files/move?owner=o&scope=agent", "/v1/skills/s/folders/x/y%20z?owner=o&scope=agent", "/v1/skills/s/folders/x/y%20z?owner=o&scope=agent", "/v1/skills/s/folders/x/y%20z?confirm=1&owner=o&scope=agent"},
	}
	for _, c := range cases {
		if got := c.root.Move(mv); got.Method != "POST" || got.Path != c.move || got.IfMatch != "e" {
			t.Fatalf("%s move %+v", c.name, got)
		}
		if got := c.root.FolderCreate("x/y z"); got.Method != "POST" || got.Path != c.create {
			t.Fatalf("%s create %+v", c.name, got)
		}
		if got := c.root.FolderDelete("x/y z", false); got.Method != "DELETE" || got.Path != c.del {
			t.Fatalf("%s delete %+v", c.name, got)
		}
		if got := c.root.FolderDelete("x/y z", true); got.Path != c.delConfirm {
			t.Fatalf("%s delete confirm %+v", c.name, got)
		}
		if got := c.root.Delete("f", "", false); strings.Contains(got.Path, "confirm") {
			t.Fatalf("%s file delete %+v", c.name, got)
		}
	}
}

func TestBuildSecretExec(t *testing.T) {
	t.Parallel()
	r := BuildSecretExec(map[string]string{"GH": "GITHUB_TOKEN"}, "deploy")
	body, _ := r.Body.(map[string]any)
	if r.Method != "POST" || r.Path != "/v1/secrets/exec" || body["reason"] != "deploy" || body["names"].(map[string]string)["GH"] != "GITHUB_TOKEN" {
		t.Fatalf("%+v", r)
	}
	if _, ok := BuildSecretExec(map[string]string{"A": "B"}, "").Body.(map[string]any)["reason"]; ok {
		t.Fatal("empty reason is sent")
	}
	if got := BuildSecretExecWaitPath("01 ABC", 5000); got != "/v1/secrets/exec/01%20ABC?wait_ms=5000" {
		t.Fatalf("%s", got)
	}
	if got := BuildSecretExecWaitPath("R1", 0); got != "/v1/secrets/exec/R1" {
		t.Fatalf("%s", got)
	}
}

func TestBuildMCPClientAdd(t *testing.T) {
	t.Parallel()
	if BuildMCPClientsPath() != "/v1/mcp/clients" {
		t.Fatal("clients path")
	}
	r := BuildMCPClientAdd("claude-desktop", false)
	if r.Method != "POST" || r.Path != "/v1/mcp/clients/claude-desktop/add" || r.Body != nil {
		t.Fatalf("%+v", r)
	}
	r = BuildMCPClientAdd("a/b c", true)
	if r.Path != "/v1/mcp/clients/a%2Fb%20c/add" {
		t.Fatalf("escape: %s", r.Path)
	}
	if body, _ := r.Body.(map[string]any); body["replace"] != true {
		t.Fatalf("body: %+v", r.Body)
	}
}

func TestBuildRoomShare(t *testing.T) {
	t.Parallel()
	on := BuildRoomShare("ws 1", "whatsapp", "22@lid", true, true)
	if on.Method != "PATCH" || on.Path != "/v1/workspaces/ws%201/rooms/whatsapp/22@lid?confirm=1" {
		t.Fatalf("share %+v", on)
	}
	if body, _ := on.Body.(map[string]any); body["shared"] != true {
		t.Fatalf("share body %+v", on.Body)
	}
	off := BuildRoomShare("ws1", "ui", "01CONV", false, false)
	if off.Path != "/v1/workspaces/ws1/rooms/ui/01CONV" || off.Body.(map[string]any)["shared"] != false {
		t.Fatalf("off %+v", off)
	}
	if r := BuildWorkspaceRooms("ws1"); r.Method != "GET" || r.Path != "/v1/workspaces/ws1/rooms" {
		t.Fatalf("rooms %+v", r)
	}
	if p := BuildWorkspacePatch("ws1", nil, nil, map[string]any{"people": nil}, true); p.Path != "/v1/workspaces/ws1?confirm=1" {
		t.Fatalf("patch with confirm %+v", p)
	}
}

func TestBuildNoteAdd(t *testing.T) {
	t.Parallel()
	req := BuildNoteAdd(NoteSpec{Text: "Train booked", Kind: "booked", Ref: "trip", Owner: "ellis", Workspace: "ws1", Private: true})
	if req.Method != "POST" || req.Path != "/v1/notes" {
		t.Fatalf("add %+v", req)
	}
	body, err := json.Marshal(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != `{"text":"Train booked","kind":"booked","ref":"trip","owner":"ellis","workspace":"ws1","private":true}` {
		t.Fatalf("body %s", body)
	}
	if body, _ := json.Marshal(BuildNoteAdd(NoteSpec{Text: "x"}).Body); string(body) != `{"text":"x"}` {
		t.Fatalf("run body %s", body)
	}
	if del := BuildNoteDelete("jr_1/2"); del.Method != "DELETE" || del.Path != "/v1/notes/jr_1%2F2" {
		t.Fatalf("delete %+v", del)
	}
}

func TestBuildQuestionAsk(t *testing.T) {
	t.Parallel()
	req := BuildQuestionAsk(QuestionAsk{Text: "What for?", Subject: "stem", Item: 1, To: "Emma", Via: "whatsapp-ellis", Room: "120@g.us", Message: "wamid.1", Expires: "4d"})
	body, err := json.Marshal(req.Body)
	if err != nil {
		t.Fatal(err)
	}
	if req.Method != "POST" || req.Path != "/v1/questions" ||
		string(body) != `{"text":"What for?","subject":"stem","item":1,"to":"Emma","via":"whatsapp-ellis","room":"120@g.us","message":"wamid.1","expires":"4d"}` {
		t.Fatalf("ask %+v %s", req, body)
	}
	for _, c := range []struct {
		req        HTTPRequest
		path, body string
	}{
		{BuildQuestionGet("qs_1"), "/v1/questions/qs_1", "null"},
		{BuildQuestionAnswer("qs_1", "Kindle", "ellis", 2), "/v1/questions/qs_1/answer", `{"by":"ellis","revision":2,"text":"Kindle"}`},
		{BuildQuestionAnswer("qs_1", "Kindle", "", 0), "/v1/questions/qs_1/answer", `{"text":"Kindle"}`},
		{BuildQuestionClose("qs_1", "paid", 0), "/v1/questions/qs_1/close", `{"reason":"paid"}`},
		{BuildQuestionRemind("qs_1", "wamid.2"), "/v1/questions/qs_1/remind", `{"message":"wamid.2"}`},
	} {
		b, _ := json.Marshal(c.req.Body)
		if c.req.Path != c.path || string(b) != c.body {
			t.Errorf("%s %s, want %s %s", c.req.Path, b, c.path, c.body)
		}
	}
	q := QuestionQuery{Owner: "self", Due: true, Age: "6h", Status: "open", Limit: 5}
	if got := q.Path(); got != "/v1/questions?age=6h&due=1&limit=5&owner=self&status=open" {
		t.Fatalf("query %s", got)
	}
}

func TestJournalQueryPath(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		q    JournalQuery
		want string
	}{
		{JournalQuery{}, "/v1/journal"},
		{JournalQuery{Q: "serra verde", Since: "7d", Kind: "note,message", Room: "wa/g1@g.us", Limit: 8}, "/v1/journal?kind=note%2Cmessage&limit=8&q=serra+verde&room=wa%2Fg1%40g.us&since=7d"},
		{JournalQuery{Owner: "ellis", Workspace: "home", Cursor: "jr_9"}, "/v1/journal?cursor=jr_9&owner=ellis&workspace=home"},
		{JournalQuery{Owner: "ellis", Job: "ellis/transfer-purpose"}, "/v1/journal?job=ellis%2Ftransfer-purpose&owner=ellis"},
	} {
		if got := c.q.Path(); got != c.want {
			t.Errorf("%+v: %s, want %s", c.q, got, c.want)
		}
	}
	if g := BuildJournalGet("sr_12"); g.Method != "GET" || g.Path != "/v1/journal/sr_12" {
		t.Fatalf("get %+v", g)
	}
}

func TestTemplateExportBuilders(t *testing.T) {
	ref := TemplateRef{Name: "sales-rep", Scope: "workspace", Workspace: "ws1"}
	get := TemplateExport(ref, "1.2.0")
	if get.Method != "GET" || get.Path != "/v1/templates/sales-rep/export?scope=workspace&version=1.2.0&workspace=ws1" {
		t.Fatalf("get %+v", get)
	}
	post := TemplateExportTo(ref, "", "ws1", "out/x.trebi-template")
	body, _ := post.Body.(map[string]any)
	if post.Method != "POST" || post.Path != "/v1/templates/sales-rep/export" || body["path"] != "out/x.trebi-template" || body["workspace"] != "ws1" || body["scope"] != "workspace" {
		t.Fatalf("post %+v", post)
	}
	if _, has := body["version"]; has {
		t.Fatalf("empty version in body: %v", body)
	}
}

func TestTemplateBundleBuilders(t *testing.T) {
	if r := TemplateCheckURL("github.com/a/b"); r.Method != "POST" || r.Path != "/v1/templates/sources/check" || r.Body.(map[string]any)["url"] != "github.com/a/b" {
		t.Fatalf("url %+v", r)
	}
	if r := TemplateCheckPath("ws1", "x.trebi-template"); r.Body.(map[string]any)["path"] != "x.trebi-template" {
		t.Fatalf("path %+v", r)
	}
	r := TemplateCheckFile("ws1", "x.trebi-template", []byte("zz"))
	if r.Path != "/v1/templates/sources/check?filename=x.trebi-template&workspace=ws1" || string(r.Raw) != "zz" || r.Body != nil {
		t.Fatalf("file %+v", r)
	}
	if g := TemplateCheckGet("chk_1"); g.Method != "GET" || g.Path != "/v1/templates/sources/check/chk_1" {
		t.Fatalf("get %+v", g)
	}
	imp := TemplateImport(TemplateImportOpts{CheckID: "chk_1", Scope: "global", Name: "n"})
	body := imp.Body.(map[string]any)
	if imp.Path != "/v1/templates/import" || body["source"].(map[string]any)["check_id"] != "chk_1" || body["scope"] != "global" {
		t.Fatalf("import %+v", imp)
	}
	if _, has := body["workspace"]; has {
		t.Fatalf("empty workspace in body: %v", body)
	}
}

func TestTemplateJobPatch(t *testing.T) {
	ref := TemplateRef{Name: "sales-rep", Scope: "workspace", Workspace: "ws1"}
	r := TemplateJobPatch(ref, "weekly", map[string]any{"memory": true}, `"h1"`)
	if r.Method != "PATCH" || r.Path != "/v1/templates/sales-rep/jobs/weekly?scope=workspace&workspace=ws1" || r.IfMatch != `"h1"` || r.Body.(map[string]any)["memory"] != true {
		t.Fatalf("patch = %+v", r)
	}
	add := TemplateJobAdd(ref, TemplateJobSpec{Name: "weekly", Prompt: "p", Memory: true}, "")
	if add.Body.(map[string]any)["memory"] != true {
		t.Fatalf("add = %+v", add)
	}
}

func TestBuildToolLoginLogoutEnv(t *testing.T) {
	t.Parallel()
	if r := BuildToolLogin("slack-cli"); r.Method != "POST" || r.Path != "/v1/tools/slack-cli/login" || r.Body != nil {
		t.Fatalf("login %+v", r)
	}
	if r := BuildToolLogout("@scope/tool"); r.Method != "POST" || r.Path != "/v1/tools/@scope%2Ftool/logout" {
		t.Fatalf("logout %+v", r)
	}
	r := BuildToolEnvSet("slack-cli", "SLACK_TOKEN", "tok")
	if r.Method != "PUT" || r.Path != "/v1/tools/slack-cli/env/SLACK_TOKEN" {
		t.Fatalf("env set %+v", r)
	}
	if body, _ := r.Body.(map[string]any); body["value"] != "tok" {
		t.Fatalf("env body %+v", r.Body)
	}
	if r := BuildToolEnvRemove("slack-cli", "SLACK_TOKEN"); r.Method != "DELETE" || r.Path != "/v1/tools/slack-cli/env/SLACK_TOKEN" {
		t.Fatalf("env remove %+v", r)
	}
}

func TestBuildToolsUsedPath(t *testing.T) {
	t.Parallel()
	tests := []struct {
		workspace, since, want string
	}{
		{"", "", "/v1/tools/used"},
		{"ws_1", "", "/v1/tools/used?workspace=ws_1"},
		{"ws_1", "30d", "/v1/tools/used?since=30d&workspace=ws_1"},
		{"", "168h", "/v1/tools/used?since=168h"},
	}
	for _, tt := range tests {
		if got := BuildToolsUsedPath(tt.workspace, tt.since); got != tt.want {
			t.Errorf("BuildToolsUsedPath(%q, %q) = %q, want %q", tt.workspace, tt.since, got, tt.want)
		}
	}
}

func TestBuildWorkspaceUsagePath(t *testing.T) {
	t.Parallel()
	if got := BuildWorkspaceUsagePath("ws_1", ""); got != "/v1/workspaces/ws_1/usage" {
		t.Errorf("empty since: %q", got)
	}
	if got := BuildWorkspaceUsagePath("ws_1", "30d"); got != "/v1/workspaces/ws_1/usage?since=30d" {
		t.Errorf("since: %q", got)
	}
}

func TestBuildWorkspaceMoveToMachineRoutes(t *testing.T) {
	req := BuildWorkspaceMoveToMachine("ws1", "mini", nil, true)
	if req.Method != "POST" || req.Path != "/v1/workspaces/ws1/move?confirm=1" {
		t.Fatalf("move to machine %+v", req)
	}
	body, _ := req.Body.(map[string]any)
	if body["machine"] != "mini" {
		t.Fatalf("move body %+v", body)
	}
	if _, has := body["copy_skills"]; has {
		t.Fatalf("move body has copy_skills with no skill: %+v", body)
	}
	req = BuildWorkspaceMoveToMachine("ws1", "mini", []string{"axiom"}, false)
	body, _ = req.Body.(map[string]any)
	if req.Path != "/v1/workspaces/ws1/move" || len(body["copy_skills"].([]string)) != 1 {
		t.Fatalf("move with a skill %+v", req)
	}

	req = BuildWorkspaceMoveCheck("ws1", "mini", "")
	if req.Method != "POST" || req.Path != "/v1/workspaces/ws1/move-check" {
		t.Fatalf("check %+v", req)
	}
	if body, _ = req.Body.(map[string]any); body["machine"] != "mini" || body["since"] != nil {
		t.Fatalf("check body %+v", body)
	}
	if req = BuildWorkspaceMoveCheck("ws1", "mini", "7d"); req.Body.(map[string]any)["since"] != "7d" {
		t.Fatalf("check with a window %+v", req)
	}

	req = BuildWorkspaceMoveFix("ws1", "mini", []string{"nodex"}, "7d", true)
	if req.Method != "POST" || req.Path != "/v1/workspaces/ws1/move-fix?confirm=1" {
		t.Fatalf("fix %+v", req)
	}
	body, _ = req.Body.(map[string]any)
	if !reflect.DeepEqual(body["tools"], []string{"nodex"}) || body["since"] != "7d" || body["machine"] != "mini" {
		t.Fatalf("fix body %+v", body)
	}
}

func TestJobStepBuilders(t *testing.T) {
	t.Parallel()
	opts := StepWriteOpts{IfMatch: "abc", Note: "why"}
	if p := BuildJobStepsListPath("nightly-sync", "ws1"); p != "/v1/jobs/nightly-sync/steps?workspace=ws1" || BuildJobStepsListPath("ops/report", "") != "/v1/jobs/ops%2Freport/steps" {
		t.Fatalf("list path %q", p)
	}
	if p := BuildJobStepGetPath("ops/report", "ws1", "upload"); p != "/v1/jobs/ops%2Freport/steps/upload?workspace=ws1" {
		t.Fatalf("get path %q", p)
	}
	def := map[string]any{"id": "upload", "run": "./upload.sh"}
	for pos, want := range map[StepPos]string{{After: "dump"}: `"after":"dump"`, {Before: "dump"}: `"before":"dump"`, {To: "first"}: `"to":"first"`, {}: ``} {
		req := BuildJobStepAdd("nightly-sync", "ws1", def, pos, opts)
		body, _ := json.Marshal(req.Body)
		if req.Method != "POST" || req.Path != "/v1/jobs/nightly-sync/steps?workspace=ws1" || req.IfMatch != "abc" ||
			!strings.Contains(string(body), want) || !strings.Contains(string(body), `"definition":{"id":"upload","run":"./upload.sh"}`) || !strings.Contains(string(body), `"note":"why"`) {
			t.Fatalf("add %+v %s", pos, body)
		}
	}
	req := BuildJobStepSet("nightly-sync", "ws1", "upload", map[string]any{"timeout": "10m"}, opts)
	if body, _ := json.Marshal(req.Body); req.Method != "PATCH" || req.Path != "/v1/jobs/nightly-sync/steps/upload?workspace=ws1" || req.IfMatch != "abc" || string(body) != `{"note":"why","set":{"timeout":"10m"}}` {
		t.Fatalf("set %+v %s", req, body)
	}
	req = BuildJobStepRemove("nightly-sync", "ws1", "upload", true, StepWriteOpts{IfMatch: "abc", Note: "why not"})
	if req.Method != "DELETE" || req.Path != "/v1/jobs/nightly-sync/steps/upload?confirm=1&note=why+not&workspace=ws1" || req.IfMatch != "abc" || req.Body != nil {
		t.Fatalf("remove %+v", req)
	}
	req = BuildJobStepMove("nightly-sync", "ws1", "prune", StepPos{After: "upload"}, StepWriteOpts{})
	if body, _ := json.Marshal(req.Body); req.Method != "POST" || req.Path != "/v1/jobs/nightly-sync/steps/prune/move?workspace=ws1" || string(body) != `{"after":"upload"}` {
		t.Fatalf("move %+v %s", req, body)
	}
	if p := BuildRunStepsPath("01ABC"); p != "/v1/runs/01ABC/steps" {
		t.Fatalf("run steps path %q", p)
	}
	for _, tc := range []struct {
		try        int
		stdout     bool
		follow     bool
		wantSuffix string
	}{
		{0, false, false, ""}, {2, false, false, "?try=2"}, {0, true, false, "?stream=stdout"},
		{1, true, true, "?follow=1&stream=stdout&try=1"},
	} {
		if p := BuildRunStepLogPath("01ABC", "upload", tc.try, tc.stdout, tc.follow); p != "/v1/runs/01ABC/steps/upload/log"+tc.wantSuffix {
			t.Errorf("log path try %d stdout %v follow %v = %q", tc.try, tc.stdout, tc.follow, p)
		}
	}
}

func TestJobChangeBuilders(t *testing.T) {
	t.Parallel()
	if p := BuildJobChangesPath("nightly-sync", "", "", "", 0); p != "/v1/jobs/nightly-sync/changes" {
		t.Errorf("list path %q", p)
	}
	if p := BuildJobChangesPath("ops/report", "ws1", "kept", "chg_1", 7); p != "/v1/jobs/ops%2Freport/changes?cursor=chg_1&limit=7&status=kept&workspace=ws1" {
		t.Errorf("filtered list path %q", p)
	}
	if p := BuildJobChangeGetPath("ops/report", "ws1", ""); p != "/v1/jobs/ops%2Freport/changes/latest?workspace=ws1" {
		t.Errorf("get path %q", p)
	}
	for verb, build := range map[string]func(string, string, string) HTTPRequest{"keep": BuildJobChangeKeep, "undo": BuildJobChangeUndo} {
		if req := build("ops/report", "ws1", "chg_1"); req.Method != "POST" || req.Path != "/v1/jobs/ops%2Freport/changes/chg_1/"+verb+"?workspace=ws1" || req.Body != nil {
			t.Errorf("%s %+v", verb, req)
		}
		if req := build("nightly-sync", "", ""); req.Path != "/v1/jobs/nightly-sync/changes/latest/"+verb {
			t.Errorf("%s with no change %+v", verb, req)
		}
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

func TestBuildRunsRetryFromStep(t *testing.T) {
	t.Parallel()
	if req := BuildRunsRetry("01ABC", ""); req.Body != nil {
		t.Fatalf("no step: body %+v", req.Body)
	}
	req := BuildRunsRetry("01ABC", "upload")
	if body, _ := json.Marshal(req.Body); req.Method != "POST" || req.Path != "/v1/runs/01ABC/retry" || string(body) != `{"from_step":"upload"}` {
		t.Fatalf("retry from a step %+v %s", req, body)
	}
}

func TestBuildJobStepTest(t *testing.T) {
	t.Parallel()
	req := BuildJobStepTest("ops/nightly", "", "upload", StepTest{})
	if body, _ := json.Marshal(req.Body); req.Method != "POST" || req.Path != "/v1/jobs/ops%2Fnightly/steps/upload/test" || string(body) != "{}" {
		t.Fatalf("the bare test: %+v %s", req, body)
	}
	req = BuildJobStepTest("ops/nightly", "ws1", "upload", StepTest{Inputs: map[string]any{"path": "/tmp/dump.sql"}, FromRun: "01ABC", RunEarlier: true, Show: true, WaitMS: 5000})
	want := `{"from_run":"01ABC","inputs":{"path":"/tmp/dump.sql"},"run_earlier":true,"show":true,"wait_ms":5000}`
	if body, _ := json.Marshal(req.Body); req.Path != "/v1/jobs/ops%2Fnightly/steps/upload/test?workspace=ws1" || string(body) != want {
		t.Fatalf("the test with each field: %s %s", req.Path, body)
	}
}

func TestRunSpecSkipChecks(t *testing.T) {
	t.Parallel()
	body := func(r HTTPRequest) map[string]any {
		raw, _ := json.Marshal(r.Body)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		return m
	}
	if _, has := body(RunSpec{Job: "demo"}.Build())["skip_checks"]; has {
		t.Fatal("the body has skip_checks when it is not set")
	}
	for _, r := range []HTTPRequest{RunSpec{Job: "demo", SkipChecks: true}.Build(), RunSpec{Job: "demo", SkipChecks: true}.BuildRunsCreate()} {
		if body(r)["skip_checks"] != true {
			t.Fatalf("%s %s: body %+v has no skip_checks", r.Method, r.Path, r.Body)
		}
	}
	// An agent wake has no check steps: the body leaves the key out.
	if _, has := body(RunSpec{Job: "cmo", SkipChecks: true}.BuildAgentWake())["skip_checks"]; has {
		t.Fatal("an agent wake carries skip_checks")
	}
	if _, has := body(JobSpec{Name: "a"}.Build())["steps"]; has {
		t.Fatal("a prompt job has steps")
	}
	if steps := body(JobSpec{Name: "a", StepJob: true}.Build())["steps"]; len(steps.([]any)) != 0 {
		t.Fatalf("an empty step job: %+v", body(JobSpec{Name: "a", StepJob: true}.Build()))
	}
	if steps := body(JobSpec{Name: "a", Steps: []any{map[string]any{"id": "dump"}}}.Build())["steps"]; len(steps.([]any)) != 1 {
		t.Fatalf("steps: %+v", steps)
	}
	if q := (RunsQuery{Role: "test"}).Path(); q != "/v1/runs?role=test" {
		t.Fatalf("role query %q", q)
	}
}
