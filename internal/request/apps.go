package request

import (
	"encoding/json"
	"net/url"
	"strconv"
	"strings"

	core "github.com/trebi-ai/trebi-artifacts"
)

// AppRef names one app: an id, or a name in Workspace.
type AppRef struct {
	Ref       string
	Workspace string
	// As is the person for whom a record route acts.
	As string
}

// Reserved reports whether a ref by name reaches no app: it is the name of another view, GET /v1/apps/network or GET /v1/apps/design. An app with that name is reachable only by its id.
func (a AppRef) Reserved() bool { return a.Ref == "network" || a.Ref == "design" }

// DesignBody is the body of PUT /v1/apps/{id}/design. A nil field stays, and an empty string clears the field.
type DesignBody struct {
	Color     *string `json:"color,omitempty"`
	Icon      *string `json:"icon,omitempty"`
	ShortName *string `json:"short_name,omitempty"`
	Theme     *string `json:"theme,omitempty"`
	Revision  int64   `json:"revision,omitempty"`
}

// DesignSet builds PUT /v1/apps/{id}/design.
func (a AppRef) DesignSet(p DesignBody) HTTPRequest {
	return HTTPRequest{Method: "PUT", Path: a.path("/design", nil), Body: p}
}

// AppPeopleBody is the body of PUT /v1/apps/{id}/people. At least one field is set.
type AppPeopleBody struct {
	Everyone *bool    `json:"everyone,omitempty"`
	People   []string `json:"people,omitempty"`
}

// PeopleSet builds PUT /v1/apps/{id}/people: everyone in the workspace, or the people of the list.
func (a AppRef) PeopleSet(everyone bool, people []string) HTTPRequest {
	return HTTPRequest{Method: "PUT", Path: a.path("/people", nil), Body: AppPeopleBody{&everyone, people}}
}

// GuestPasswordSet builds PUT /v1/apps/{id}/guest-password. With an empty password, Trebi makes one.
func (a AppRef) GuestPasswordSet(password string) HTTPRequest {
	return HTTPRequest{Method: "PUT", Path: a.path("/guest-password", nil), Body: PasswordBody{password}}
}

// GuestPasswordRemove builds DELETE /v1/apps/{id}/guest-password.
func (a AppRef) GuestPasswordRemove(confirm bool) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: a.path("/guest-password", confirmQuery(confirm))}
}

// DesignReset builds DELETE /v1/apps/{id}/design.
func (a AppRef) DesignReset() HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: a.path("/design", nil)}
}

// DesignKit builds GET /v1/apps/design.
func DesignKit() HTTPRequest { return HTTPRequest{Method: "GET", Path: "/v1/apps/design"} }

// GetPath builds GET /v1/apps/{id}.
func (a AppRef) GetPath() string { return a.path("", nil) }

// Start builds POST /v1/apps/{id}/start.
func (a AppRef) Start() HTTPRequest { return a.post("/start") }

// Stop builds POST /v1/apps/{id}/stop.
func (a AppRef) Stop() HTTPRequest { return a.post("/stop") }

// Restart builds POST /v1/apps/{id}/restart.
func (a AppRef) Restart() HTTPRequest { return a.post("/restart") }

// ApprovalDecide builds POST /v1/apps/{id}/approval/decide with the decision of a person: allow or deny.
func (a AppRef) ApprovalDecide(allow bool) HTTPRequest {
	decision := "deny"
	if allow {
		decision = "allow"
	}
	return HTTPRequest{Method: "POST", Path: a.path("/approval/decide", nil), Body: map[string]any{"decision": decision}}
}

// Reviews builds GET /v1/apps/{id}/reviews.
func (a AppRef) Reviews() HTTPRequest {
	return HTTPRequest{Method: "GET", Path: a.path("/reviews", nil)}
}

// Review builds POST /v1/apps/{id}/reviews. The level is short or full, and version 0 is the newest version.
func (a AppRef) Review(level string, version int) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: a.path("/reviews", nil), Body: map[string]any{"level": level, "version": version}}
}

// Restore builds POST /v1/apps/{id}/restore with the version to go back to. force skips the check on the current data.
func (a AppRef) Restore(version int, force, confirm bool) HTTPRequest {
	body := map[string]any{"version": version}
	if force {
		body["force"] = true
	}
	return HTTPRequest{Method: "POST", Path: a.path("/restore", confirmQuery(confirm)), Body: body, Timeout: saveTimeout}
}

// PointsPath builds GET /v1/apps/{id}/points.
func (a AppRef) PointsPath() string { return a.path("/points", nil) }

// PointTake builds POST /v1/apps/{id}/points.
func (a AppRef) PointTake() HTTPRequest { return a.post("/points") }

// PointRestore builds POST /v1/apps/{id}/points/{point}/restore.
func (a AppRef) PointRestore(point string, confirm bool) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: a.path("/points/"+url.PathEscape(point)+"/restore", confirmQuery(confirm)), Timeout: saveTimeout}
}

// Rename builds POST /v1/apps/{id}/rename with the new name of the app.
func (a AppRef) Rename(name string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: a.path("/rename", nil), Body: map[string]any{"name": name}, Timeout: saveTimeout}
}

// ToolLaunch builds POST /v1/apps/{id}/tools/{tool}/launch. The reply holds what starts the tool, with values of secrets: a caller on this machine only.
func (a AppRef) ToolLaunch(tool string) HTTPRequest {
	return a.post("/tools/" + url.PathEscape(tool) + "/launch")
}

// ScheduleRun builds POST /v1/apps/{id}/schedules/{name}/run.
func (a AppRef) ScheduleRun(name string) HTTPRequest {
	return a.post("/schedules/" + url.PathEscape(name) + "/run")
}

// Reminders builds GET /v1/apps/{id}/reminders. A limit of 0 is the default.
func (a AppRef) Reminders(limit int) HTTPRequest {
	q := map[string]string{}
	if limit > 0 {
		q["limit"] = strconv.Itoa(limit)
	}
	return HTTPRequest{Method: "GET", Path: a.path("/reminders", q)}
}

// Notify builds POST /v1/apps/{id}/notify.
func (a AppRef) Notify(to []string, title, body string) HTTPRequest {
	r := a.post("/notify")
	r.Body = map[string]any{"to": to, "title": title, "body": body}
	return r
}

// ToolEndBody is the body of POST /v1/apps/{id}/tools/{tool}/end: the end of a tool run, as the CLI of the run reports it. Activities are the notes of the tool.
type ToolEndBody struct {
	LaunchID   string   `json:"launch_id"`
	ExitCode   int      `json:"exit_code"`
	DurationMS int64    `json:"duration_ms"`
	Activities []string `json:"activities,omitempty"`
}

// ToolEnd builds POST /v1/apps/{id}/tools/{tool}/end.
func (a AppRef) ToolEnd(tool string, e ToolEndBody) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: a.path("/tools/"+url.PathEscape(tool)+"/end", nil), Body: e}
}

// SetAgents builds PUT /v1/apps/{id}/agents with the agents that use the app beside its owner. Each name is an agent of the workspace of the app.
func (a AppRef) SetAgents(names []string) HTTPRequest {
	return HTTPRequest{Method: "PUT", Path: a.path("/agents", nil), Body: map[string]any{"agents": names}}
}

// LogQuery is the query of GET /v1/apps/{id}/logs. An empty field does not filter. Since and Until are an RFC 3339 time, or a duration before now such as 1h.
type LogQuery struct {
	Sources                                       []string
	Level, Trace, Thread, Q, Since, Until, Cursor string
	Limit                                         int
	Follow                                        bool
}

// LogsPath builds GET /v1/apps/{id}/logs.
func (a AppRef) LogsPath(l LogQuery) string {
	q := map[string]string{"source": strings.Join(l.Sources, ","), "level": l.Level, "trace": l.Trace, "thread": l.Thread,
		"q": l.Q, "since": l.Since, "until": l.Until, "cursor": l.Cursor}
	if l.Limit > 0 {
		q["limit"] = strconv.Itoa(l.Limit)
	}
	if l.Follow {
		q["follow"] = "1"
	}
	return a.path("/logs", q)
}

// LogDetail builds POST /v1/apps/{id}/logs/detail. 0 minutes turns detailed logs off.
func (a AppRef) LogDetail(minutes int) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: a.path("/logs/detail", nil), Body: map[string]any{"minutes": minutes}}
}

// DataPath builds GET /v1/apps/{id}/data. path is a file or a folder of the data folder of the app; empty is the folder itself.
func (a AppRef) DataPath(path string) string {
	return a.path("/data", map[string]string{"path": path})
}

// RenderPath builds GET /v1/apps/{id}/renders/{n}, the render check of version n. 0 is the current version.
func (a AppRef) RenderPath(n int) string {
	return a.path("/renders/"+strconv.Itoa(n), nil)
}

// RenderShotPath builds GET /v1/apps/{id}/renders/{n}/{size}.png. size is phone, tablet, or desktop.
func (a AppRef) RenderShotPath(n int, size string) string {
	return a.path("/renders/"+strconv.Itoa(n)+"/"+url.PathEscape(size)+".png", nil)
}

// UsagePath builds GET /v1/apps/{id}/usage. span is 24h, 7d, 30d, or 90d; empty is 7d.
func (a AppRef) UsagePath(span string) string {
	return a.path("/usage", map[string]string{"range": span})
}

// ProblemsPath builds GET /v1/apps/{id}/problems. An empty state is open, and a limit of 0 is the default.
func (a AppRef) ProblemsPath(state, cursor string, limit int) string {
	q := map[string]string{"state": state, "cursor": cursor}
	if limit > 0 {
		q["limit"] = strconv.Itoa(limit)
	}
	return a.path("/problems", q)
}

// ProblemPath builds GET /v1/apps/{id}/problems/{pid}.
func (a AppRef) ProblemPath(problem string) string {
	return a.path("/problems/"+url.PathEscape(problem), nil)
}

// ProblemSet builds POST /v1/apps/{id}/problems/{pid}/state. The state is open, resolved, or ignored.
func (a AppRef) ProblemSet(problem, state string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: a.path("/problems/"+url.PathEscape(problem)+"/state", nil), Body: map[string]any{"state": state}}
}

// ProblemAsk builds POST /v1/apps/{id}/problems/{pid}/ask.
func (a AppRef) ProblemAsk(problem string) HTTPRequest {
	return a.post("/problems/" + url.PathEscape(problem) + "/ask")
}

// ActivityPath builds GET /v1/apps/{id}/activity. limit over zero is the page size. before is the time of the last item of the page before.
func (a AppRef) ActivityPath(limit int, before string) string {
	q := map[string]string{"before": before}
	if limit > 0 {
		q["limit"] = strconv.Itoa(limit)
	}
	return a.path("/activity", q)
}

// RecordQuery is the query of a list of records. Each Where is field:op:value.
type RecordQuery struct {
	Where           []string
	Q, Sort, Cursor string
	Limit           int
	Count           bool
}

// RecordAggQuery is the query of the totals of records. Each Group is a field, or field:bucket.
type RecordAggQuery struct {
	Where, Group, Measure []string
	Q                     string
	Limit                 int
}

// RecordTypesPath builds GET /v1/apps/{id}/records.
func (a AppRef) RecordTypesPath() string { return a.path("/records", nil) }

// RecordListPath builds GET /v1/apps/{id}/records/{type}.
func (a AppRef) RecordListPath(typ string, q RecordQuery) string {
	v := url.Values{"where": q.Where}
	count := ""
	if q.Count {
		count = "1"
	}
	return a.recordPath(typ, "", v, map[string]string{"q": q.Q, "sort": q.Sort, "cursor": q.Cursor, "count": count}, q.Limit)
}

// RecordAggregatePath builds GET /v1/apps/{id}/records/{type}/aggregate.
func (a AppRef) RecordAggregatePath(typ string, q RecordAggQuery) string {
	v := url.Values{"where": q.Where, "group": q.Group, "measure": q.Measure}
	return a.recordPath(typ, "/aggregate", v, map[string]string{"q": q.Q}, q.Limit)
}

// ExportPath builds GET /v1/apps/{id}/records/{type}/export.
func (a AppRef) ExportPath(recordType, format string, labels bool) string {
	one := map[string]string{"format": format}
	if labels {
		one["labels"] = "1"
	}
	return a.recordPath(recordType, "/export", url.Values{}, one, 0)
}

// RecordGetPath builds GET /v1/apps/{id}/records/{type}/{rid}.
func (a AppRef) RecordGetPath(typ, rid string) string {
	return a.recordPath(typ, "/"+url.PathEscape(rid), url.Values{}, nil, 0)
}

// RecordAdd builds POST /v1/apps/{id}/records/{type}.
func (a AppRef) RecordAdd(typ string, w core.RecordWrite) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: a.recordPath(typ, "", url.Values{}, nil, 0), Body: w}
}

// RecordChange builds PATCH /v1/apps/{id}/records/{type}/{rid}.
func (a AppRef) RecordChange(typ, rid string, w core.RecordWrite) HTTPRequest {
	return HTTPRequest{Method: "PATCH", Path: a.RecordGetPath(typ, rid), Body: w}
}

// RecordRemove builds DELETE /v1/apps/{id}/records/{type}/{rid}.
func (a AppRef) RecordRemove(typ, rid string, ifRevision *int64) HTTPRequest {
	rev := ""
	if ifRevision != nil {
		rev = strconv.FormatInt(*ifRevision, 10)
	}
	return HTTPRequest{Method: "DELETE", Path: a.recordPath(typ, "/"+url.PathEscape(rid), url.Values{}, map[string]string{"if_revision": rev}, 0)}
}

// OperationsPath builds GET /v1/apps/{id}/operations.
func (a AppRef) OperationsPath(q, kind, cursor string) string {
	return a.path("/operations", map[string]string{"q": q, "kind": kind, "cursor": cursor})
}

// EndpointsPath builds GET /v1/apps/{id}/operations?all=1: each endpoint, also the hidden ones.
func (a AppRef) EndpointsPath() string {
	return a.path("/operations", map[string]string{"all": "1"})
}

// OperationPath builds GET /v1/apps/{id}/operations/{op}.
func (a AppRef) OperationPath(op string) string {
	return a.path("/operations/"+url.PathEscape(op), nil)
}

// OperationCall builds POST /v1/apps/{id}/operations/{op}/call. confirm allows a destructive operation.
func (a AppRef) OperationCall(op string, input json.RawMessage, confirm bool) HTTPRequest {
	body := map[string]any{}
	if len(input) > 0 {
		body["input"] = input
	}
	if confirm {
		body["confirm"] = true
	}
	return HTTPRequest{Method: "POST", Path: a.path("/operations/"+url.PathEscape(op)+"/call", nil), Body: body}
}

// Chats builds GET /v1/apps/{id}/chats. An empty viewer lists the threads of each viewer.
func (a AppRef) Chats(viewer string, limit int, cursor string) HTTPRequest {
	q := map[string]string{"viewer": viewer, "cursor": cursor}
	if limit > 0 {
		q["limit"] = strconv.Itoa(limit)
	}
	return HTTPRequest{Method: "GET", Path: a.path("/chats", q)}
}

// ChatDelete builds DELETE /v1/apps/{id}/chats/{thread}.
func (a AppRef) ChatDelete(thread string, confirm bool) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: a.path("/chats/"+url.PathEscape(thread), confirmQuery(confirm))}
}

// FilePut builds POST /v1/apps/{id}/files with the bytes of one file. name is the file name that a download gives.
func (a AppRef) FilePut(recordType, field, name string, body []byte) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: a.path("/files", map[string]string{"type": recordType, "field": field, "name": name}), Raw: body}
}

// FileGet builds GET /v1/apps/{id}/files/{path}. A thumb over 0 asks for that thumbnail. inline asks for one object with the bytes, not the file.
func (a AppRef) FileGet(path string, thumb int, inline bool) HTTPRequest {
	q := map[string]string{}
	if thumb > 0 {
		q["thumb"] = strconv.Itoa(thumb)
	}
	if inline {
		q["inline"] = "1"
	}
	return HTTPRequest{Method: "GET", Path: a.path("/files/"+(&url.URL{Path: path}).EscapedPath(), q)}
}

// recordPath builds a route under the records of one type. many holds the keys that repeat.
func (a AppRef) recordPath(typ, suffix string, many url.Values, one map[string]string, limit int) string {
	if a.As != "" {
		many.Set("as", a.As)
	}
	for k, s := range one {
		if s != "" {
			many.Set(k, s)
		}
	}
	if limit > 0 {
		many.Set("limit", strconv.Itoa(limit))
	}
	if a.Workspace != "" {
		many.Set("workspace", a.Workspace)
	}
	path := "/v1/apps/" + url.PathEscape(a.Ref) + "/records/" + url.PathEscape(typ) + suffix
	if enc := many.Encode(); enc != "" {
		path += "?" + enc
	}
	return path
}

// post builds a POST with no body.
func (a AppRef) post(suffix string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: a.path(suffix, nil)}
}

// path builds the route of one app. A workspace adds ?workspace=, which finds an app by its name.
func (a AppRef) path(suffix string, q map[string]string) string {
	if q == nil {
		q = map[string]string{}
	}
	q["workspace"] = a.Workspace
	return withQuery("/v1/apps/"+url.PathEscape(a.Ref)+suffix, q)
}

// BuildAppListPath builds GET /v1/apps. An empty workspace lists the apps of each workspace.
func BuildAppListPath(workspace, cursor string, limit int) string {
	q := map[string]string{"workspace": workspace, "cursor": cursor}
	if limit > 0 {
		q["limit"] = strconv.Itoa(limit)
	}
	return withQuery("/v1/apps", q)
}

// BuildAppNetworkGetPath builds GET /v1/apps/network.
func BuildAppNetworkGetPath() string { return "/v1/apps/network" }

// BuildAppNetworkSet builds PUT /v1/apps/network. mode is off or tailnet.
func BuildAppNetworkSet(mode string) HTTPRequest {
	return HTTPRequest{Method: "PUT", Path: "/v1/apps/network", Body: map[string]any{"mode": mode}}
}

// confirmQuery is the query that the confirm gate reads.
func confirmQuery(confirm bool) map[string]string {
	if confirm {
		return map[string]string{"confirm": "1"}
	}
	return nil
}
