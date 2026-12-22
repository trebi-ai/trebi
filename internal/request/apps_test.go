package request

import (
	"encoding/json"
	"testing"
)

func TestBuildAppRequests(t *testing.T) {
	t.Parallel()
	id := AppRef{Ref: "art_01ABC"}
	for _, c := range []struct {
		name, method, path, body string
		build                    func() HTTPRequest
	}{
		{"get", "GET", "/v1/apps/art_01ABC", "", func() HTTPRequest { return HTTPRequest{Method: "GET", Path: id.GetPath()} }},
		{"start", "POST", "/v1/apps/art_01ABC/start", "", id.Start},
		{"stop", "POST", "/v1/apps/art_01ABC/stop", "", id.Stop},
		{"restart", "POST", "/v1/apps/art_01ABC/restart", "", id.Restart},
		{"restore", "POST", "/v1/apps/art_01ABC/restore", `{"version":2}`, func() HTTPRequest { return id.Restore(2, false, false) }},
		{"rename", "POST", "/v1/apps/art_01ABC/rename", `{"name":"designer"}`, func() HTTPRequest { return id.Rename("designer") }},
		{"tool launch", "POST", "/v1/apps/art_01ABC/tools/designs/launch", "", func() HTTPRequest { return id.ToolLaunch("designs", "") }},
		{"tool end", "POST", "/v1/apps/art_01ABC/tools/designs/end", `{"launch_id":"01A","exit_code":1,"duration_ms":2000,"activities":["Added a chair"]}`, func() HTTPRequest {
			return id.ToolEnd("designs", ToolEndBody{LaunchID: "01A", ExitCode: 1, DurationMS: 2000, Activities: []string{"Added a chair"}})
		}},
		{"notify", "POST", "/v1/apps/art_01ABC/notify", `{"body":"b","title":"t","to":["owner"]}`, func() HTTPRequest { return id.Notify([]string{"owner"}, "t", "b") }},
		{"schedule run", "POST", "/v1/apps/art_01ABC/schedules/morning/run", "", func() HTTPRequest { return id.ScheduleRun("morning") }},
		{"tool end with no note", "POST", "/v1/apps/art_01ABC/tools/designs/end", `{"launch_id":"01A","exit_code":0,"duration_ms":0}`, func() HTTPRequest {
			return id.ToolEnd("designs", ToolEndBody{LaunchID: "01A"})
		}},
		{"agents", "PUT", "/v1/apps/art_01ABC/agents", `{"agents":["cmo","ops"]}`, func() HTTPRequest { return id.SetAgents([]string{"cmo", "ops"}) }},
		{"agents empty", "PUT", "/v1/apps/art_01ABC/agents", `{"agents":[]}`, func() HTTPRequest { return id.SetAgents([]string{}) }},
		{"logs", "GET", "/v1/apps/art_01ABC/logs?level=error&limit=50&source=page%2Ctrebi", "", func() HTTPRequest {
			return HTTPRequest{Method: "GET", Path: id.LogsPath(LogQuery{Sources: []string{"page", "trebi"}, Level: "error", Limit: 50})}
		}},
		{"logs default", "GET", "/v1/apps/art_01ABC/logs", "", func() HTTPRequest { return HTTPRequest{Method: "GET", Path: id.LogsPath(LogQuery{})} }},
		{"log detail", "POST", "/v1/apps/art_01ABC/logs/detail", `{"minutes":30}`, func() HTTPRequest { return id.LogDetail(30) }},
		{"data folder", "GET", "/v1/apps/art_01ABC/data", "", func() HTTPRequest { return HTTPRequest{Method: "GET", Path: id.DataPath("")} }},
		{"data file", "GET", "/v1/apps/art_01ABC/data?path=designs%2Fa.png", "", func() HTTPRequest { return HTTPRequest{Method: "GET", Path: id.DataPath("designs/a.png")} }},
		{"activity", "GET", "/v1/apps/art_01ABC/activity?before=2026-12-19T10%3A00%3A00Z&limit=20", "", func() HTTPRequest {
			return HTTPRequest{Method: "GET", Path: id.ActivityPath(20, "2026-12-19T10:00:00Z")}
		}},
		{"activity default", "GET", "/v1/apps/art_01ABC/activity", "", func() HTTPRequest { return HTTPRequest{Method: "GET", Path: id.ActivityPath(0, "")} }},
		{"list", "GET", "/v1/apps?cursor=cur&limit=20&workspace=ws1", "", func() HTTPRequest { return HTTPRequest{Method: "GET", Path: BuildAppListPath("ws1", "cur", 20)} }},
		{"list all", "GET", "/v1/apps", "", func() HTTPRequest { return HTTPRequest{Method: "GET", Path: BuildAppListPath("", "", 0)} }},
		{"network", "GET", "/v1/apps/network", "", func() HTTPRequest { return HTTPRequest{Method: "GET", Path: BuildAppNetworkGetPath()} }},
		{"network set", "PUT", "/v1/apps/network", `{"mode":"tailnet"}`, func() HTTPRequest { return BuildAppNetworkSet("tailnet") }},
	} {
		r := c.build()
		if r.Method != c.method || r.Path != c.path {
			t.Errorf("%s: %s %s, want %s %s", c.name, r.Method, r.Path, c.method, c.path)
		}
		b, _ := json.Marshal(r.Body)
		if (r.Body == nil && c.body != "") || (r.Body != nil && string(b) != c.body) {
			t.Errorf("%s: body %s, want %s", c.name, b, c.body)
		}
	}

	// A name adds ?workspace=, and the name is escaped.
	name := AppRef{Ref: "my designs", Workspace: "ws 1"}
	if r := name.Restart(); r.Path != "/v1/apps/my%20designs/restart?workspace=ws+1" {
		t.Errorf("a name by workspace: %+v", r)
	}
	if p := name.DataPath("a b"); p != "/v1/apps/my%20designs/data?path=a+b&workspace=ws+1" {
		t.Errorf("a data path by name: %s", p)
	}
	// With no workspace, a name sends no ?workspace=.
	if p := (AppRef{Ref: "designs"}).GetPath(); p != "/v1/apps/designs" {
		t.Errorf("a name with no workspace: %s", p)
	}

	// The name of the view of the private network reaches no app.
	if !(AppRef{Ref: "network", Workspace: "ws1"}).Reserved() || id.Reserved() {
		t.Error("only the name network is reserved")
	}
}

func TestRecordPaths(t *testing.T) {
	t.Parallel()
	a := AppRef{Ref: "car care", Workspace: "ws1"}
	rev := int64(3)
	for _, c := range []struct{ got, want string }{
		{a.RecordListPath("service", RecordQuery{Where: []string{"kind:eq:a&b", "cost:gt:1"}, Count: true, Limit: 5}),
			"/v1/apps/car%20care/records/service?count=1&limit=5&where=kind%3Aeq%3Aa%26b&where=cost%3Agt%3A1&workspace=ws1"},
		{AppRef{Ref: "art_1"}.RecordListPath("service", RecordQuery{}), "/v1/apps/art_1/records/service"},
		{a.RecordRemove("service", "r/1", &rev).Path, "/v1/apps/car%20care/records/service/r%2F1?if_revision=3&workspace=ws1"},
		{a.RecordAggregatePath("service", RecordAggQuery{Group: []string{"done_on:month"}, Measure: []string{"sum(cost)"}}),
			"/v1/apps/car%20care/records/service/aggregate?group=done_on%3Amonth&measure=sum%28cost%29&workspace=ws1"},
		{a.FilePut("service", "photo", "my car.jpg", nil).Path, "/v1/apps/car%20care/files?field=photo&name=my+car.jpg&type=service&workspace=ws1"},
		{a.FileGet("files/service/1.jpg", 256, false).Path, "/v1/apps/car%20care/files/files/service/1.jpg?thumb=256&workspace=ws1"},
		{AppRef{Ref: "art_1"}.FileGet("files/service/1.jpg", 0, true).Path, "/v1/apps/art_1/files/files/service/1.jpg?inline=1"},
		{a.ExportPath("service", "csv", true), "/v1/apps/car%20care/records/service/export?format=csv&labels=1&workspace=ws1"},
	} {
		if c.got != c.want {
			t.Errorf("path %s, want %s", c.got, c.want)
		}
	}
}
