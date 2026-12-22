package request

import (
	"net/url"
	"strconv"
)

// AppRef names one app: an id, or a name in Workspace.
type AppRef struct {
	Ref       string
	Workspace string
}

// Reserved reports whether a ref by name reaches no app: it is the name of the view of the private network, GET /v1/apps/network. An app with that name is reachable only by its id.
func (a AppRef) Reserved() bool { return a.Ref == "network" }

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

// Restore builds POST /v1/apps/{id}/restore with the version to go back to.
func (a AppRef) Restore(version int) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: a.path("/restore", nil), Body: map[string]any{"version": version}}
}

// Rename builds POST /v1/apps/{id}/rename with the new name of the app.
func (a AppRef) Rename(name string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: a.path("/rename", nil), Body: map[string]any{"name": name}}
}

// ToolLaunch builds POST /v1/apps/{id}/tools/{tool}/launch. The reply holds what starts the tool, with values of secrets: a caller on this machine only. workDir is the folder of the caller, or empty.
func (a AppRef) ToolLaunch(tool, workDir string) HTTPRequest {
	r := a.post("/tools/" + url.PathEscape(tool) + "/launch")
	if workDir != "" {
		r.Body = map[string]any{"work_dir": workDir}
	}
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

// LogsPath builds GET /v1/apps/{id}/logs. lines over zero is the size of the tail.
func (a AppRef) LogsPath(lines int) string {
	q := map[string]string{}
	if lines > 0 {
		q["lines"] = strconv.Itoa(lines)
	}
	return a.path("/logs", q)
}

// DataPath builds GET /v1/apps/{id}/data. path is a file or a folder of the data folder of the app; empty is the folder itself.
func (a AppRef) DataPath(path string) string {
	return a.path("/data", map[string]string{"path": path})
}

// ActivityPath builds GET /v1/apps/{id}/activity. limit over zero is the page size. before is the time of the last item of the page before.
func (a AppRef) ActivityPath(limit int, before string) string {
	q := map[string]string{"before": before}
	if limit > 0 {
		q["limit"] = strconv.Itoa(limit)
	}
	return a.path("/activity", q)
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
