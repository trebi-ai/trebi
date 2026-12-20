package tools

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func TestAgentToolActions(t *testing.T) {
	t.Parallel()
	cat := NewCatalog()["agent"]
	req, err := cat["tools"].Build(Input{"workspace": "ws1", "agent": "cmo"})
	if err != nil || req.Method != "GET" || req.Path != "/v1/workspaces/ws1/agents/cmo/tools" {
		t.Fatalf("tools: %+v %v", req, err)
	}
	req, err = cat["tool_add"].Build(Input{"workspace": "ws1", "agent": "cmo", "name": "browser", "from": "github:acme/browser"})
	if err != nil || req.Method != "POST" || req.Path != "/v1/workspaces/ws1/agents/cmo/tools" {
		t.Fatalf("tool_add: %+v %v", req, err)
	}
	if b, _ := json.Marshal(req.Body); string(b) != `{"name":"browser","from":"github:acme/browser"}` {
		t.Fatalf("tool_add body %s", b)
	}
	req, err = cat["tool_remove"].Build(Input{"workspace": "ws1", "agent": "cmo", "name": "browser"})
	if err != nil || req.Method != "DELETE" || req.Path != "/v1/workspaces/ws1/agents/cmo/tools/browser" {
		t.Fatalf("tool_remove: %+v %v", req, err)
	}
	// The older agent action convention with "name" for the agent and
	// "tool" for the tool also builds.
	req, err = cat["tool_add"].Build(Input{"workspace": "ws1", "name": "cmo", "tool": "browser"})
	if err != nil || req.Path != "/v1/workspaces/ws1/agents/cmo/tools" {
		t.Fatalf("tool_add by name: %+v %v", req, err)
	}
	if b, _ := json.Marshal(req.Body); string(b) != `{"name":"browser"}` {
		t.Fatalf("tool_add by name body %s", b)
	}
}

func TestCatalogSamplesBuild(t *testing.T) {
	t.Parallel()
	for tool, actions := range NewCatalog() {
		for name, entry := range actions {
			samples := append([]Input{entry.Sample}, entry.Samples...)
			for i, sample := range samples {
				if _, err := entry.Build(sample); err != nil {
					t.Errorf("%s.%s sample %d: build: %v", tool, name, i, err)
				}
			}
		}
	}
}

func TestBusPollTransform(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		body       string
		wantEvents int
		wantCursor int64
	}{
		{"empty dump", "", 0, 0},
		{"keepalive only", ": ping\n\n", 0, 0},
		{"events in order", "data: {\"seq\":5,\"topic\":\"job.created\"}\n\ndata: {\"seq\":7,\"topic\":\"job.updated\"}\n\n", 2, 7},
		{"cursor takes the max seq", "data: {\"seq\":9}\n\ndata: {\"seq\":2}\n\n", 2, 9},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, err := busPollTransform(nil, 200, []byte(c.body))
			if err != nil {
				t.Fatal(err)
			}
			var res struct {
				Events     []map[string]any `json:"events"`
				NextCursor int64            `json:"next_cursor"`
			}
			if err := json.Unmarshal(got, &res); err != nil {
				t.Fatalf("decode %s: %v", got, err)
			}
			if len(res.Events) != c.wantEvents || res.NextCursor != c.wantCursor {
				t.Fatalf("got %d events, cursor %d; want %d events, cursor %d",
					len(res.Events), res.NextCursor, c.wantEvents, c.wantCursor)
			}
		})
	}
}

func TestConnectorSetPatch(t *testing.T) {
	t.Parallel()
	set := NewCatalog()["connector"]["set"]
	for _, c := range []struct {
		in   Input
		want string
	}{
		{Input{"connector": "x", "version": ""}, `{"version":""}`},
		{Input{"connector": "x", "patch": nil}, `{"patch":null}`},
		{Input{"connector": "x", "manifest": map[string]any{"name": "x"}}, `{"manifest":{"name":"x"}}`},
		{Input{"connector": "x", "inputs": map[string]any{"A": "1"}}, `{"inputs":{"A":"1"}}`},
		{Input{"connector": "x", "slug": "x-work", "title": "Work"}, `{"slug":"x-work","title":"Work"}`},
		{Input{"connector": "x"}, `{}`},
	} {
		req, err := set.Build(c.in)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(req.Body)
		if string(b) != c.want {
			t.Fatalf("%v: body %s, want %s", c.in, b, c.want)
		}
	}
}

// TestConnectorActionsUseConnectionRefs proves the connector actions take a
// slug or id in "connector", install takes slug and title, and replace is
// gone.
func TestConnectorActionsUseConnectionRefs(t *testing.T) {
	t.Parallel()
	cat := NewCatalog()["connector"]
	if _, ok := cat["replace"]; ok {
		t.Fatal("replace action must be gone; set covers every field")
	}
	req, err := cat["restart"].Build(Input{"connector": "con_01k6abcdefghjkmnpqrstvwxyz"})
	if err != nil || req.Path != "/v1/connectors/con_01k6abcdefghjkmnpqrstvwxyz/restart" {
		t.Fatalf("restart by id: %+v %v", req, err)
	}
	if _, err := cat["restart"].Build(Input{"name": "mail"}); err == nil {
		t.Fatal("the old name key must not name a connection")
	}
	req, err = cat["install"].Build(Input{"registry": "trebi", "name": "whatsapp", "slug": "wa-work", "title": "Work phone"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(req.Body)
	if !strings.Contains(string(b), `"slug":"wa-work"`) || !strings.Contains(string(b), `"title":"Work phone"`) || strings.Contains(string(b), `"as"`) {
		t.Fatalf("install body %s", b)
	}
	if _, err := cat["create"].Build(Input{}); err == nil {
		t.Fatal("create without a connection must fail")
	}
	link := "https://github.com/flarco/cli-tools/tree/main/vitally-cli"
	req, err = cat["check_link"].Build(Input{"url": link})
	if err != nil || req.Method != "POST" || req.Path != "/v1/connectors/sources/check" {
		t.Fatalf("check_link: %+v %v", req, err)
	}
	if _, err := cat["check_link"].Build(Input{}); err == nil {
		t.Fatal("check_link without url must fail")
	}
	req, err = cat["install"].Build(Input{"source": map[string]any{"url": link, "check_id": "chk_1"}, "force": true})
	if err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(req.Body)
	if string(b) != `{"force":true,"source":{"url":"`+link+`","check_id":"chk_1"}}` {
		t.Fatalf("install from a link body %s", b)
	}
	for _, in := range []Input{{}, {"name": "whatsapp", "source": map[string]any{"url": link}}} {
		if _, err := cat["install"].Build(in); err == nil {
			t.Fatalf("install %v must need one of name or source", in)
		}
	}
}

// TestJobFolderFields proves job.create, job.validate_text, and job.patch
// send folder, and agent.patch does not take it.
func TestJobFolderFields(t *testing.T) {
	t.Parallel()
	cat := NewCatalog()
	for _, action := range []string{"create", "validate_text"} {
		req, err := cat["job"][action].Build(Input{"name": "a", "workspace": "w", "prompt": "Go.", "agent": "cmo", "folder": "SEO"})
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := json.Marshal(req.Body); !strings.Contains(string(b), `"folder":"SEO"`) {
			t.Fatalf("%s body %s", action, b)
		}
	}
	req, err := cat["job"]["patch"].Build(Input{"name": "a", "folder": ""})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(req.Body); string(b) != `{"folder":""}` {
		t.Fatalf("patch body %s", b)
	}
	if slices.Contains(agentPatchFields, "folder") {
		t.Fatal("agent.patch must not take folder")
	}
}

// TestArchiveActionsBuild proves the archive actions send the method, the
// path, the If-Match header, and the archived list filter.
func TestArchiveActionsBuild(t *testing.T) {
	t.Parallel()
	cat := NewCatalog()
	cases := []struct {
		tool, action string
		in           Input
		path         string
		ifMatch      string
	}{
		{"job", "archive", Input{"name": "nightly", "workspace": "ws1", "if_match": "h1"}, "/v1/jobs/nightly/archive?workspace=ws1", "h1"},
		{"job", "unarchive", Input{"name": "nightly"}, "/v1/jobs/nightly/unarchive", ""},
		{"agent", "archive", Input{"workspace": "ws1", "name": "cmo", "if_match": "h2"}, "/v1/workspaces/ws1/agents/cmo/archive", "h2"},
		{"agent", "unarchive", Input{"workspace": "ws1", "name": "cmo"}, "/v1/workspaces/ws1/agents/cmo/unarchive", ""},
		{"job", "list", Input{"archived": "all"}, "/v1/jobs?archived=all", ""},
		{"agent", "list", Input{"archived": "true"}, "/v1/agents?archived=true", ""},
		{"skill", "archive", Input{"name": "deploy", "scope": "agent", "owner": "ops", "if_match": "h3"}, "/v1/skills/deploy/archive?owner=ops&scope=agent", "h3"},
		{"skill", "unarchive", Input{"name": "deploy"}, "/v1/skills/deploy/unarchive", ""},
		{"skill", "list", Input{"archived": "all"}, "/v1/skills?archived=all", ""},
	}
	for _, c := range cases {
		req, err := cat[c.tool][c.action].Build(c.in)
		if err != nil {
			t.Fatalf("%s.%s: %v", c.tool, c.action, err)
		}
		if req.Path != c.path || req.IfMatch != c.ifMatch {
			t.Errorf("%s.%s: path %q if-match %q, want %q %q", c.tool, c.action, req.Path, req.IfMatch, c.path, c.ifMatch)
		}
		if c.action != "list" && req.Method != "POST" {
			t.Errorf("%s.%s: method %s", c.tool, c.action, req.Method)
		}
	}
}

// TestJobOwnerAgent proves job.create needs an agent, job.move refuses an
// empty agent, and agent.delete sends move_jobs_to.
func TestJobOwnerAgent(t *testing.T) {
	t.Parallel()
	cat := NewCatalog()
	if _, err := cat["job"]["create"].Build(Input{"name": "digest", "workspace": "w", "prompt": "Go."}); err == nil || !strings.Contains(err.Error(), "agent") {
		t.Fatalf("create without agent: err=%v", err)
	}
	for _, in := range []Input{
		{"name": "digest", "workspace": "w", "prompt": "Go.", "agent": "cmo"},
		{"name": "cmo/digest", "workspace": "w", "prompt": "Go."},
	} {
		if _, err := cat["job"]["create"].Build(in); err != nil {
			t.Fatalf("create %v: %v", in, err)
		}
	}
	if _, err := cat["job"]["move"].Build(Input{"workspace": "w", "name": "cmo/digest", "agent": ""}); err == nil {
		t.Fatal(`move with agent "" must fail`)
	}
	req, err := cat["agent"]["delete"].Build(Input{"workspace": "w", "name": "cmo", "move_jobs_to": "ops", "confirm": true})
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(req.Path)
	if err != nil || req.Method != "DELETE" || u.Query().Get("move_jobs_to") != "ops" || u.Query().Get("confirm") == "" {
		t.Fatalf("agent.delete: %+v %v", req, err)
	}
}

func TestEmailShowTransform(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		dir, key, absent string
	}{
		{"in", "untrusted_text", "text"},
		{"out", "text", "untrusted_text"},
	} {
		body := `{"id":"01A","direction":"` + tc.dir + `","content":{"text":"hi","html":"<p>hi</p>"}}`
		out, err := emailShowTransform(nil, 200, []byte(body))
		if err != nil {
			t.Fatal(err)
		}
		var m struct {
			Content map[string]any `json:"content"`
		}
		if err := json.Unmarshal(out, &m); err != nil {
			t.Fatal(err)
		}
		if m.Content[tc.key] != "hi" || m.Content[tc.absent] != nil || m.Content["html"] != nil {
			t.Errorf("%s: content = %v", tc.dir, m.Content)
		}
	}
}

// TestHarnessEnvRefusesSecretValue covers the rule that a secret value never
// passes through the chat: the value of a secret env, and the key of a
// service.
func TestHarnessEnvRefusesSecretValue(t *testing.T) {
	t.Parallel()
	harness := NewCatalog()["harness"]
	secret := map[string]any{"ANTHROPIC_AUTH_TOKEN": map[string]any{"value": "tok", "secret": true}}
	for action, in := range map[string]Input{
		"patch":  {"name": "claude-zai", "env": secret},
		"create": {"name": "claude-zai", "base": "claude", "env": secret},
	} {
		_, err := harness[action].Build(in)
		if err == nil || !strings.Contains(err.Error(), "/settings/harnesses?") {
			t.Fatalf("%s: err=%v", action, err)
		}
	}
	ok := Input{"name": "claude-zai", "env": map[string]any{"ANTHROPIC_AUTH_TOKEN": map[string]any{"secret": true}, "ANTHROPIC_MODEL": map[string]any{"value": "glm-5"}}}
	if _, err := harness["patch"].Build(ok); err != nil {
		t.Fatalf("patch with no secret value: %v", err)
	}
	// The key of a service is a secret too. The error names the page where
	// the user types it, and never the key.
	key := map[string]any{"address": "https://api.z.ai/api/v1", "model": "glm-5.4", "key": "svc-key-123"}
	for action, want := range map[string]string{
		"patch": "/settings/harnesses?configure=codex-zai", "create": "/settings/harnesses?create=codex",
	} {
		in := Input{"name": "codex-zai", "service": key}
		if action == "create" {
			in["base"] = "codex"
		}
		_, err := harness[action].Build(in)
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "svc-key-123") {
			t.Fatalf("%s: err=%v, want the page %s", action, err, want)
		}
	}
	// A null key holds no value: it passes as it came.
	req, err := harness["patch"].Build(Input{"name": "codex-zai", "service": map[string]any{"address": "https://api.z.ai/api/v1", "model": "glm-5.4", "key": nil}})
	if err != nil {
		t.Fatalf("patch with a null key: %v", err)
	}
	if b, _ := json.Marshal(req.Body); !strings.Contains(string(b), `"key":null`) {
		t.Fatalf("a null key must pass as it came: %s", b)
	}
}

// TestHarnessServiceActions covers the service field of create and patch,
// with a null that removes the service, and the machine_service action.
func TestHarnessServiceActions(t *testing.T) {
	t.Parallel()
	cat := NewCatalog()["harness"]
	service := map[string]any{"address": "https://api.z.ai/api/v1", "model": "glm-5.4"}
	for _, c := range []struct {
		action             string
		in                 Input
		method, path, want string
	}{
		{"create", Input{"name": "codex-zai", "base": "codex", "service": service}, "POST", "/v1/harnesses",
			`{"base":"codex","name":"codex-zai","service":{"address":"https://api.z.ai/api/v1","model":"glm-5.4"}}`},
		{"patch", Input{"name": "codex-zai", "service": service}, "PATCH", "/v1/harnesses/codex-zai",
			`{"service":{"address":"https://api.z.ai/api/v1","model":"glm-5.4"}}`},
		{"patch", Input{"name": "codex-zai", "service": nil}, "PATCH", "/v1/harnesses/codex-zai", `{"service":null}`},
	} {
		req, err := cat[c.action].Build(c.in)
		if err != nil {
			t.Fatalf("%s %v: %v", c.action, c.in, err)
		}
		if b, _ := json.Marshal(req.Body); req.Method != c.method || req.Path != c.path || string(b) != c.want {
			t.Fatalf("%s: %s %s %s, want %s %s %s", c.action, req.Method, req.Path, b, c.method, c.path, c.want)
		}
	}
	req, err := cat["machine_service"].Build(Input{"name": "codex"})
	if err != nil || req.Method != "GET" || req.Path != "/v1/harnesses/codex/machine-service" || req.Body != nil {
		t.Fatalf("machine_service: %+v %v", req, err)
	}
	if _, err := cat["machine_service"].Build(Input{}); err == nil {
		t.Fatal("machine_service with no name must fail")
	}
}

func TestMemoryActionsSameRequests(t *testing.T) {
	t.Parallel()
	cat := NewCatalog()
	cases := []struct {
		tool string
		in   Input
		base string
		q    string
	}{
		{"job", Input{"name": "nightly sync", "workspace": "ws1"}, "/v1/jobs/nightly%20sync/memory", "workspace=ws1"},
		{"assistant", Input{"workspace": "ws1"}, "/v1/workspaces/ws1/assistant/memory", ""},
		{"agent", Input{"workspace": "ws1", "name": "cmo"}, "/v1/workspaces/ws1/agents/cmo/memory", ""},
	}
	with := func(in Input, extra Input) Input {
		out := Input{}
		for k, v := range in {
			out[k] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	path := func(base, tail, q string) string {
		if q != "" {
			return base + tail + "?" + q
		}
		return base + tail
	}
	for _, c := range cases {
		memory := 0
		for name := range cat[c.tool] {
			if strings.HasPrefix(name, "memory_") {
				memory++
			}
		}
		if memory != 7 {
			t.Fatalf("%s has %d memory actions", c.tool, memory)
		}
		get := func(name string, extra Input) builtReq {
			req, err := cat[c.tool][name].Build(with(c.in, extra))
			if err != nil {
				t.Fatalf("%s.%s: %v", c.tool, name, err)
			}
			return builtReq{req.Method, req.Path, req.IfMatch}
		}
		force := "force=1"
		confirm := "confirm=1"
		if c.q != "" {
			force, confirm = force+"&"+c.q, confirm+"&"+c.q
		}
		want := map[string]builtReq{
			"memory_show":          {"GET", path(c.base, "", c.q), ""},
			"memory_set":           {"PUT", path(c.base, "", force), "h"},
			"memory_validate":      {"POST", path(c.base, "/validate", c.q), ""},
			"memory_set_context":   {"PUT", path(c.base, "/context", c.q), ""},
			"memory_lesson_add":    {"POST", path(c.base, "/lessons", c.q), ""},
			"memory_lesson_delete": {"DELETE", path(c.base, "/lessons/e1", c.q), ""},
			"memory_clear":         {"DELETE", path(c.base, "", confirm), "h"},
		}
		extra := map[string]Input{
			"memory_set":           {"content": "x", "force": true, "if_match": "h"},
			"memory_set_context":   {"body": "b"},
			"memory_lesson_add":    {"text": "t"},
			"memory_lesson_delete": {"entry_id": "e1"},
			"memory_clear":         {"confirm": true, "if_match": "h"},
		}
		for name, w := range want {
			if got := get(name, extra[name]); got != w {
				t.Errorf("%s.%s = %+v, want %+v", c.tool, name, got, w)
			}
		}
	}
}

// builtReq is the method, path, and If-Match of one built request.
type builtReq struct{ Method, Path, IfMatch string }

// TestWorkspacePeopleFields proves the people reach the workspace create
// and patch requests, and a person patch reaches its route. The API refuses
// a list with no admin.
func TestWorkspacePeopleFields(t *testing.T) {
	t.Parallel()
	cat := NewCatalog()
	people := []any{map[string]any{"name": "ops", "ids": []any{"ops@example.com"}, "role": "admin"}}
	cases := []struct {
		tool, action string
		in           Input
		want         string
	}{
		{"workspace", "create", Input{"path": "/tmp/a", "name": "a", "people": people}, `"people":[{"name":"ops","ids":["ops@example.com"],"role":"admin"}]`},
		{"workspace", "patch", Input{"id": "ws1", "people": people}, `"people":[{"ids":["ops@example.com"],"name":"ops","role":"admin"}]`},
		{"workspace", "person_set", Input{"workspace": "ws1", "name": "ops", "role": "member"}, `"role":"member"`},
		{"workspace", "person_set", Input{"workspace": "ws1", "name": "ops", "ids": []any{"a@example.com"}}, `"ids":["a@example.com"]`},
		{"setup", "defaults", Input{"admin": "me@example.com"}, `{"admin":"me@example.com"}`},
		{"email", "test", Input{"workspace": "ws1"}, `{"workspace":"ws1"}`},
	}
	for _, tc := range cases {
		req, err := cat[tc.tool][tc.action].Build(tc.in)
		if err != nil {
			t.Errorf("%s.%s: %v", tc.tool, tc.action, err)
			continue
		}
		if b, _ := json.Marshal(req.Body); !strings.Contains(string(b), tc.want) {
			t.Errorf("%s.%s body %s, want %s", tc.tool, tc.action, b, tc.want)
		}
	}
	set, err := cat["workspace"]["person_set"].Build(Input{"workspace": "ws1", "name": "ops", "role": "admin", "confirm": true})
	if err != nil || set.Method != "PATCH" || set.Path != "/v1/workspaces/ws1/people/ops?confirm=1" {
		t.Errorf("person_set = %+v, %v", set, err)
	}
	if _, err := cat["workspace"]["create"].Build(Input{"path": "/tmp/a", "people": "ops@example.com"}); err == nil {
		t.Error("people as a string must fail")
	}
	if _, err := cat["workspace"]["create"].Build(Input{"path": "/tmp/a"}); err == nil {
		t.Error("create with no people must fail")
	}
	if _, err := cat["workspace"]["patch"].Build(Input{"id": "ws1", "admins": []any{"ops@example.com"}}); err == nil {
		t.Error("patch with admins only must fail: the key is gone")
	}
}
