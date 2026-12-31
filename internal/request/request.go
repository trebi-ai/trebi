// Package request holds the pure CLI/MCP → API request catalog.
// Every Build* function returns an HTTPRequest describing one /v1 call,
// testable without a daemon. No I/O, no trebi imports.
package request

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// HTTPRequest is a pure description of a CLI→API call (testable without a daemon).
type HTTPRequest struct {
	Method      string
	Path        string
	Body        any    // JSON body; nil when no body
	Raw         []byte // raw body; mutually exclusive with Body
	ContentType string // for Raw; default application/octet-stream
	IfMatch     string // optional If-Match header
	// Timeout is the least time that the answer can need. 0 is the default
	// of the client.
	Timeout time.Duration
}

const (
	// launchTimeout is for a call that starts a run.
	launchTimeout = 120 * time.Second
	// shareTimeout matches the limit of the share work in the daemon: an
	// upload of a large page takes minutes.
	shareTimeout = 15 * time.Minute
	// saveTimeout covers the save of an app: its install (10 minutes at
	// most), its check (10 minutes at most), and 2 minutes more. A caller
	// cannot know that a save is an app, so each save waits.
	saveTimeout = 22 * time.Minute
	// buildTimeout covers the download and the build of a connector from a
	// link. The build has 10 minutes at most.
	buildTimeout = 12 * time.Minute
)

// RunSpec is the launch body of POST /v1/jobs/{name}/run. It is the one
// launch shape: the CLI, the UI, and MCP all fill it.
type RunSpec struct {
	Job            string         `json:"-"`
	Workspace      string         `json:"-"`
	Prompt         string         `json:"prompt_override,omitempty"` // full prompt override
	ExtraPrompt    string         `json:"extra_prompt,omitempty"`    // appended to the job body server-side
	Inputs         map[string]any `json:"inputs,omitempty"`          // a string, a number, or a boolean per input
	Event          string         `json:"-"`                         // a stored event id: a person starts the job with it
	RouteID        string         `json:"-"`                         // with Event: the route to use
	Force          bool           `json:"force,omitempty"`           // with Event: skip match
	Harness        string         `json:"harness,omitempty"`
	Kind           string         `json:"kind,omitempty"`
	Reason         string         `json:"reason"` // defaults to manual
	ConversationID string         `json:"conversation_id,omitempty"`
	IdempotencyKey string         `json:"idempotency_key,omitempty"`
	DryRun         bool           `json:"dry_run,omitempty"`
	WaitMS         int            `json:"-"` // long-poll: return when the run ends or the time elapses
	// SkipChecks passes the check steps of a run of a step job.
	SkipChecks bool `json:"skip_checks,omitempty"`
}

// runBody is the JSON of a RunSpec. Job and Workspace are for POST /v1/runs only.
type runBody struct {
	RunSpec
	Job       *string   `json:"job,omitempty"`
	Workspace string    `json:"workspace,omitempty"`
	Event     *runEvent `json:"event,omitempty"`
}

type runEvent struct {
	ID      string `json:"id"`
	RouteID string `json:"route_id,omitempty"`
}

// Build renders the spec as POST /v1/jobs/{name}/run.
func (r RunSpec) Build() HTTPRequest {
	return HTTPRequest{
		Method:  "POST",
		Path:    withQuery("/v1/jobs/"+url.PathEscape(r.Job)+"/run", mergeQ(workspaceQ(r.Workspace), waitQ(r.WaitMS))),
		Body:    r.body(),
		Timeout: launchTimeout,
	}
}

// BuildRunsCreate renders the spec as POST /v1/runs, the canonical launch
// (B9). Job and workspace ride the body; the sugar routes carry them in the path.
func (r RunSpec) BuildRunsCreate() HTTPRequest {
	body := r.body()
	body.Job, body.Workspace = &r.Job, r.Workspace
	return HTTPRequest{Method: "POST", Path: withQuery("/v1/runs", waitQ(r.WaitMS)), Body: body, Timeout: launchTimeout}
}

// BuildAgentWake renders the spec as POST /v1/workspaces/{id}/agents/{name}/wake.
// Job carries the agent short name; the daemon pins job, kind, and workspace.
// A wake has no event, and no check steps to pass.
func (r RunSpec) BuildAgentWake() HTTPRequest {
	r.Event, r.RouteID, r.Force, r.SkipChecks = "", "", false, false
	return HTTPRequest{
		Method: "POST",
		Path: withQuery("/v1/workspaces/"+url.PathEscape(r.Workspace)+
			"/agents/"+url.PathEscape(r.Job)+"/wake", waitQ(r.WaitMS)),
		Body:    r.body(),
		Timeout: launchTimeout,
	}
}

func (r RunSpec) body() runBody {
	r.Reason = cmp.Or(r.Reason, "manual")
	body := runBody{RunSpec: r}
	if r.Event != "" {
		body.Event = &runEvent{ID: r.Event, RouteID: r.RouteID}
	}
	return body
}

// JobSimulate is the POST /v1/jobs/simulate body. Set Job or Content.
type JobSimulate struct {
	Workspace string         `json:"workspace,omitempty"`
	Job       string         `json:"job,omitempty"`
	Content   string         `json:"content,omitempty"` // draft JOB.md text
	RouteID   string         `json:"route_id,omitempty"`
	EventIDs  []string       `json:"event_ids,omitempty"`
	Since     string         `json:"since,omitempty"`
	Limit     int            `json:"limit,omitempty"`
	Inputs    map[string]any `json:"inputs,omitempty"`
	Preview   bool           `json:"preview,omitempty"`
}

// Build renders POST /v1/jobs/simulate.
func (j JobSimulate) Build() HTTPRequest {
	j.Limit = max(j.Limit, 0)
	return HTTPRequest{Method: "POST", Path: "/v1/jobs/simulate", Body: j}
}

// BuildRunsKill builds POST /v1/runs/{id}/kill.
func BuildRunsKill(id string) HTTPRequest {
	return HTTPRequest{
		Method: "POST",
		Path:   "/v1/runs/" + url.PathEscape(id) + "/kill",
	}
}

// BuildRunsKillBulk builds POST /v1/runs/kill with an id list.
func BuildRunsKillBulk(ids []string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/runs/kill", Body: map[string]any{"ids": ids}}
}

// BuildRunsRetry builds POST /v1/runs/{id}/retry. A fromStep starts a step
// run again at that step.
func BuildRunsRetry(id, fromStep string) HTTPRequest {
	req := HTTPRequest{
		Method:  "POST",
		Path:    "/v1/runs/" + url.PathEscape(id) + "/retry",
		Timeout: launchTimeout,
	}
	if fromStep != "" {
		req.Body = map[string]any{"from_step": fromStep}
	}
	return req
}

// BuildRunMark builds POST /v1/runs/{id}/mark. clear drops the outcome;
// otherwise status is success|complete|failed|skipped.
func BuildRunMark(id, status, note string, clear bool) HTTPRequest {
	body := map[string]any{}
	if clear {
		body["clear"] = true
	} else {
		body["status"] = status
	}
	if note != "" {
		body["note"] = note
	}
	return HTTPRequest{
		Method: "POST",
		Path:   "/v1/runs/" + url.PathEscape(id) + "/mark",
		Body:   body,
	}
}

// BuildRunMessage builds POST /v1/runs/{id}/message. Each attachment is an
// upload id or a workspace file path.
func BuildRunMessage(id, text string, attachments ...string) HTTPRequest {
	body := map[string]any{"text": text}
	if len(attachments) > 0 {
		body["attachments"] = attachments
	}
	return HTTPRequest{
		Method: "POST",
		Path:   "/v1/runs/" + url.PathEscape(id) + "/message",
		Body:   body,
	}
}

// BuildRunAnswer builds POST /v1/runs/{id}/answer with the outputs of a run.
// An empty id is the run of the caller.
func BuildRunAnswer(id string, fields map[string]any) HTTPRequest {
	if id == "" {
		id = "self"
	}
	return HTTPRequest{
		Method: "POST",
		Path:   "/v1/runs/" + url.PathEscape(id) + "/answer",
		Body:   map[string]any{"fields": fields},
	}
}

// BuildRunOutputsPath builds GET /v1/runs/{id}/outputs. A step and a try
// select one try of a step of a steps run; try 0 is the last try.
func BuildRunOutputsPath(id, step string, try int) string {
	q := map[string]string{"step": step}
	if try > 0 {
		q["try"] = strconv.Itoa(try)
	}
	return withQuery("/v1/runs/"+url.PathEscape(id)+"/outputs", q)
}

// BuildRunStepsPath builds GET /v1/runs/{id}/steps?item=. An item above 0
// reads the steps of that item of a For each step.
func BuildRunStepsPath(id string, item int) string {
	q := map[string]string{}
	if item > 0 {
		q["item"] = strconv.Itoa(item)
	}
	return withQuery("/v1/runs/"+url.PathEscape(id)+"/steps", q)
}

// BuildRunStepLogPath builds GET /v1/runs/{id}/steps/{step}/log. try 0 is
// the newest try. stdout reads the printed output in place of the log;
// follow adds follow=1 (SSE).
func BuildRunStepLogPath(id, step string, try int, stdout, follow bool) string {
	q := map[string]string{}
	if try > 0 {
		q["try"] = strconv.Itoa(try)
	}
	if stdout {
		q["stream"] = "stdout"
	}
	if follow {
		q["follow"] = "1"
	}
	return withQuery("/v1/runs/"+url.PathEscape(id)+"/steps/"+url.PathEscape(step)+"/log", q)
}

// BuildUploadPut builds POST /v1/workspaces/{id}/uploads with the bytes of a
// file. An empty name is left out.
func BuildUploadPut(workspaceID, name string, content []byte) HTTPRequest {
	q := map[string]string{}
	if name != "" {
		q["name"] = name
	}
	return HTTPRequest{
		Method:      "POST",
		Path:        withQuery("/v1/workspaces/"+url.PathEscape(workspaceID)+"/uploads", q),
		Raw:         content,
		ContentType: "application/octet-stream",
	}
}

// BuildUploadFromPath builds POST /v1/workspaces/{id}/uploads?path=, which
// stores one workspace file as an upload.
func BuildUploadFromPath(workspaceID, path string) HTTPRequest {
	return HTTPRequest{
		Method: "POST",
		Path:   withQuery("/v1/workspaces/"+url.PathEscape(workspaceID)+"/uploads", map[string]string{"path": path}),
	}
}

// BuildUploadGetPath builds GET /v1/workspaces/{id}/uploads/{uid}.
func BuildUploadGetPath(workspaceID, uploadID string) string {
	return "/v1/workspaces/" + url.PathEscape(workspaceID) + "/uploads/" + url.PathEscape(uploadID)
}

// BuildRunTranscript builds GET /v1/runs/{id}/transcript.
func BuildRunTranscript(id string, raw bool) HTTPRequest {
	path := "/v1/runs/" + url.PathEscape(id) + "/transcript"
	if raw {
		path += "?raw=1"
	}
	return HTTPRequest{Method: "GET", Path: path}
}

// BuildRunGetPath builds GET /v1/runs/{id}. A positive waitMS long-polls until
// the run ends.
func BuildRunGetPath(id string, waitMS int) string {
	return withQuery("/v1/runs/"+url.PathEscape(id), waitQ(waitMS))
}

// BuildRunTimelinePath builds GET /v1/runs/{id}/timeline.
func BuildRunTimelinePath(id string) string {
	return "/v1/runs/" + url.PathEscape(id) + "/timeline"
}

// BuildRunTurnsPath builds GET /v1/runs/{id}/turns.
func BuildRunTurnsPath(id string) string {
	return "/v1/runs/" + url.PathEscape(id) + "/turns"
}

// BuildRunChaptersPath builds GET /v1/runs/{id}/chapters.
func BuildRunChaptersPath(id string) string {
	return "/v1/runs/" + url.PathEscape(id) + "/chapters"
}

// BuildRunActivity builds GET /v1/runs/{id}/activity.
func BuildRunActivity(id string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/runs/" + url.PathEscape(id) + "/activity"}
}

// BuildRunResourcesPath builds GET /v1/runs/{id}/resources.
func BuildRunResourcesPath(id string) string {
	return "/v1/runs/" + url.PathEscape(id) + "/resources"
}

// BuildRunLogPath builds GET /v1/runs/{id}/log. follow adds follow=1 (SSE).
func BuildRunLogPath(id string, follow bool) string {
	path := "/v1/runs/" + url.PathEscape(id) + "/log"
	if follow {
		path += "?follow=1"
	}
	return path
}

// BuildRunResume builds POST /v1/runs/{id}/resume.
func BuildRunResume(id string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/runs/" + url.PathEscape(id) + "/resume", Timeout: launchTimeout}
}

// BuildRunReplay builds POST /v1/runs/{id}/replay.
func BuildRunReplay(id string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/runs/" + url.PathEscape(id) + "/replay", Timeout: launchTimeout}
}

// BuildRunApprove builds POST /v1/runs/{id}/approve. decision is allow|deny.
// An empty approvalID answers the run's pending row.
func BuildRunApprove(id, decision, approvalID string) HTTPRequest {
	body := map[string]string{"decision": decision}
	if approvalID != "" {
		body["approval_id"] = approvalID
	}
	return HTTPRequest{
		Method: "POST",
		Path:   "/v1/runs/" + url.PathEscape(id) + "/approve",
		Body:   body,
	}
}

// BuildRunsStats builds GET /v1/stats/runs. An empty range means 30d.
func BuildRunsStats(workspace, job, rng string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: withQuery("/v1/stats/runs", map[string]string{
		"workspace": workspace, "job": job, "range": rng,
	})}
}

// BuildRunsActivity builds GET /v1/stats/activity for one range in a time
// zone. today is the local day in 15 minute bins, 7d is seven local days in
// 1 hour bins, and 30d is thirty local days in 4 hour bins. The window ends at
// the next local midnight. The instants are RFC3339 UTC.
func BuildRunsActivity(rng string, now time.Time, loc *time.Location, agent, workspace string) (HTTPRequest, error) {
	days, bin := 0, ""
	switch rng {
	case "", "7d":
		days, bin = 6, "1h"
	case "today":
		days, bin = 0, "15m"
	case "30d":
		days, bin = 29, "4h"
	default:
		return HTTPRequest{}, fmt.Errorf("range %q must be today, 7d, or 30d", rng)
	}
	local := now.In(loc)
	from := time.Date(local.Year(), local.Month(), local.Day()-days, 0, 0, 0, 0, loc)
	to := time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, loc)
	return HTTPRequest{Method: "GET", Path: withQuery("/v1/stats/activity", map[string]string{
		"from": from.UTC().Format(time.RFC3339), "to": to.UTC().Format(time.RFC3339), "bin": bin,
		"group": "agent", "agent": agent, "workspace": workspace,
	})}, nil
}

// BuildSessionState builds GET /v1/runs/session-state.
func BuildSessionState() HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/runs/session-state"}
}

// BuildStreamPath builds GET /v1/stream?topics=&cursor=.
// cursor is the bus cursor (event_log.seq); empty omits the param.
func BuildStreamPath(topics, cursor string) string {
	return withQuery("/v1/stream", map[string]string{"topics": topics, "cursor": cursor})
}

// BuildStreamDumpPath builds GET /v1/stream in dump mode (follow=0):
// retained history only, then close.
func BuildStreamDumpPath(topics, cursor string) string {
	return withQuery(BuildStreamPath(topics, cursor), map[string]string{"follow": "0"})
}

// BuildDoctorFix builds POST /v1/system/doctor/{id}/fix.
func BuildDoctorFix(id string) HTTPRequest {
	return HTTPRequest{
		Method: "POST",
		Path:   "/v1/system/doctor/" + url.PathEscape(id) + "/fix",
	}
}

// SkillRef names one skill. Scope and Owner pick the skill when a name is
// in more than one scope. Workspace finds an agent or job owner by name.
type SkillRef struct {
	Name      string
	Scope     string
	Owner     string
	Workspace string
}

// path builds /v1/skills/{name}{tail}?scope=&owner=&workspace= plus kv.
func (r SkillRef) path(tail string, kv map[string]string) string {
	q := map[string]string{"scope": r.Scope, "owner": r.Owner, "workspace": r.Workspace}
	for k, v := range kv {
		q[k] = v
	}
	return withQuery("/v1/skills/"+url.PathEscape(r.Name)+tail, q)
}

// BuildSkillGetPath builds GET /v1/skills/{name}.
func BuildSkillGetPath(r SkillRef) string {
	return r.path("", nil)
}

// SkillSpec is the POST /v1/skills body. Give SkillMD for a local skill, or
// SourceGit or SourceFolder to pull the bundle from a source. An empty
// Scope is global for a person and the own scope for a run.
type SkillSpec struct {
	Name         string
	SkillMD      string
	Provenance   string
	SourceGit    string
	SourceFolder string
	Scope        string
	Owner        string
	Workspace    string
	Note         string
}

// Build builds POST /v1/skills.
func (sp SkillSpec) Build() HTTPRequest {
	body := map[string]any{"name": sp.Name}
	switch {
	case sp.SourceGit != "":
		body["source"] = map[string]any{"kind": "git", "url": sp.SourceGit}
	case sp.SourceFolder != "":
		body["source"] = map[string]any{"kind": "folder", "path": sp.SourceFolder}
	default:
		body["skill_md"] = sp.SkillMD
		body["provenance"] = sp.Provenance
	}
	for k, v := range map[string]string{"scope": sp.Scope, "owner": sp.Owner, "workspace": sp.Workspace, "note": sp.Note} {
		if v != "" {
			body[k] = v
		}
	}
	return HTTPRequest{Method: "POST", Path: "/v1/skills", Body: body}
}

// BuildSkillRefresh builds POST /v1/skills/{name}/refresh, which pulls the
// skill source again.
func BuildSkillRefresh(r SkillRef) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: r.path("/refresh", nil)}
}

// BuildSkillDelete builds DELETE /v1/skills/{name}.
func BuildSkillDelete(r SkillRef, confirm bool) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: r.path("", confirmQ(confirm))}
}

// BuildSkillApprove builds POST /v1/skills/{name}/approve.
func BuildSkillApprove(r SkillRef) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: r.path("/approve", nil)}
}

// BuildSkillArchive builds POST /v1/skills/{name}/archive, or unarchive.
func BuildSkillArchive(r SkillRef, ifMatch string, archive bool) HTTPRequest {
	op := "/unarchive"
	if archive {
		op = "/archive"
	}
	return HTTPRequest{Method: "POST", Path: r.path(op, nil), IfMatch: ifMatch}
}

// SkillMove is the body of POST /v1/skills/{name}/move. Replace deletes the
// skill of the same name at the target; Rename gives the skill a new name.
type SkillMove struct {
	ToScope     string
	ToOwner     string
	ToWorkspace string
	Replace     bool
	Rename      string
}

// BuildSkillMove builds POST /v1/skills/{name}/move.
func BuildSkillMove(r SkillRef, m SkillMove) HTTPRequest {
	body := map[string]any{"to_scope": m.ToScope}
	for k, v := range map[string]string{"to_owner": m.ToOwner, "to_workspace": m.ToWorkspace, "rename": m.Rename} {
		if v != "" {
			body[k] = v
		}
	}
	if m.Replace {
		body["replace"] = true
	}
	return HTTPRequest{Method: "POST", Path: r.path("/move", nil), Body: body}
}

// SecretsFilter is the query of GET /v1/secrets and of the items of a source.
// Page is the opaque token of the last reply (the query name is "cursor").
// Managed lists the names that Trebi writes. Folder and Source narrow the list.
type SecretsFilter struct {
	Query, Source, Folder, Page string
	Limit                       int
	Managed                     bool
}

func (f SecretsFilter) query() map[string]string {
	kv := map[string]string{"query": f.Query, "source": f.Source, "folder": f.Folder, "cursor": f.Page}
	if f.Limit > 0 {
		kv["limit"] = strconv.Itoa(f.Limit)
	}
	if f.Managed {
		kv["managed"] = "true"
	}
	return kv
}

// BuildSecretsListPath builds GET /v1/secrets.
func BuildSecretsListPath(f SecretsFilter) string {
	return withQuery("/v1/secrets", f.query())
}

// SecretPut is the body of PUT /v1/secrets/{name}. Value with Ref updates an
// item of a source. Ref with no Value binds the name to the item.
type SecretPut struct {
	Value, Source, Ref, Folder, Field string
}

// BuildSecretPut builds PUT /v1/secrets/{name}.
func BuildSecretPut(name string, b SecretPut) HTTPRequest {
	body := map[string]string{}
	for k, v := range map[string]string{"value": b.Value, "source": b.Source, "ref": b.Ref, "folder": b.Folder, "field": b.Field} {
		if v != "" {
			body[k] = v
		}
	}
	return HTTPRequest{Method: "PUT", Path: "/v1/secrets/" + url.PathEscape(name), Body: body}
}

// BuildSecretDelete builds DELETE /v1/secrets/{name}.
func BuildSecretDelete(name string, confirm bool) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: withQuery("/v1/secrets/"+url.PathEscape(name), confirmQ(confirm))}
}

// BuildSecretDeleteValue builds DELETE /v1/secrets/{name}?remove_value=true.
// The route deletes the item in the source too.
func BuildSecretDeleteValue(name string, confirm bool) HTTPRequest {
	q := confirmQ(confirm)
	q["remove_value"] = "true"
	return HTTPRequest{Method: "DELETE", Path: withQuery("/v1/secrets/"+url.PathEscape(name), q)}
}

// BuildSecretSourcesPath builds GET /v1/secrets/sources.
func BuildSecretSourcesPath() string { return "/v1/secrets/sources" }

// BuildSecretItemsPath builds GET /v1/secrets/sources/{source}/items. It uses
// the Query, Folder, Page, and Limit of f.
func BuildSecretItemsPath(source string, f SecretsFilter) string {
	kv := f.query()
	delete(kv, "source")
	delete(kv, "managed")
	return withQuery("/v1/secrets/sources/"+url.PathEscape(source)+"/items", kv)
}

// BuildSecretActivityPath builds GET /v1/secrets/activity.
func BuildSecretActivityPath(source, name string, limit int, page string) string {
	kv := map[string]string{"source": source, "name": name, "cursor": page}
	if limit > 0 {
		kv["limit"] = strconv.Itoa(limit)
	}
	return withQuery("/v1/secrets/activity", kv)
}

// BuildSecretSourceRefresh builds POST /v1/secrets/sources/{source}/refresh.
func BuildSecretSourceRefresh(source string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/secrets/sources/" + url.PathEscape(source) + "/refresh"}
}

// BuildSecretRequest builds POST /v1/secrets/requests. The user types the
// value in the Inbox, and the caller never sees it.
func BuildSecretRequest(name, reason, source string) HTTPRequest {
	body := map[string]string{"name": name, "reason": reason}
	if source != "" {
		body["source"] = source
	}
	return HTTPRequest{Method: "POST", Path: "/v1/secrets/requests", Body: body}
}

// BuildSecretExec builds POST /v1/secrets/exec. names maps an env variable to
// a secret name. The reply holds the values: send it only from the CLI of a
// command.
func BuildSecretExec(names map[string]string, reason string) HTTPRequest {
	body := map[string]any{"names": names}
	if reason != "" {
		body["reason"] = reason
	}
	return HTTPRequest{Method: "POST", Path: "/v1/secrets/exec", Body: body}
}

// BuildSecretExecWaitPath builds GET /v1/secrets/exec/{request_id}. A positive
// waitMS long-polls until the user answers.
func BuildSecretExecWaitPath(requestID string, waitMS int) string {
	return withQuery("/v1/secrets/exec/"+url.PathEscape(requestID), waitQ(waitMS))
}

// BuildSecretActionsPath builds GET /v1/secrets/sources/{source}/actions.
func BuildSecretActionsPath(source string) string {
	return "/v1/secrets/sources/" + url.PathEscape(source) + "/actions"
}

// BuildSecretActionState builds PUT /v1/secrets/sources/{source}/actions/{action}.
func BuildSecretActionState(source, action, state string) HTTPRequest {
	return HTTPRequest{Method: "PUT", Path: BuildSecretActionsPath(source) + "/" + url.PathEscape(action),
		Body: map[string]any{"state": state}}
}

// BuildSecretFolders builds PUT /v1/secrets/sources/{source}/folders.
func BuildSecretFolders(source string, folders []string) HTTPRequest {
	if folders == nil {
		folders = []string{}
	}
	return HTTPRequest{Method: "PUT", Path: "/v1/secrets/sources/" + url.PathEscape(source) + "/folders",
		Body: map[string]any{"folders": folders}}
}

// BuildSkillPut builds PUT /v1/skills/{name}.
func BuildSkillPut(r SkillRef, skillMD, ifMatch string) HTTPRequest {
	return HTTPRequest{
		Method:  "PUT",
		Path:    r.path("", nil),
		Body:    map[string]any{"skill_md": skillMD},
		IfMatch: ifMatch,
	}
}

// ConnectorRef names the connection a route acts on: its slug or its id.
type ConnectorRef struct {
	Ref string
}

// path builds /v1/connectors/{ref}{tail} with the query kv.
func (c ConnectorRef) path(tail string, kv map[string]string) string {
	return withQuery("/v1/connectors/"+url.PathEscape(c.Ref)+tail, kv)
}

// BuildConnectorConnect builds POST /v1/connectors/{ref}/connect.
func BuildConnectorConnect(c ConnectorRef) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: c.path("/connect", nil)}
}

// BuildConnectorDisconnect builds POST /v1/connectors/{ref}/disconnect.
func BuildConnectorDisconnect(c ConnectorRef) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: c.path("/disconnect", nil)}
}

// BuildConnectorCursorGet builds GET /v1/connectors/{ref}/cursor.
func BuildConnectorCursorGet(c ConnectorRef) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: c.path("/cursor", nil)}
}

// BuildConnectorCursorSet builds PUT /v1/connectors/{ref}/cursor with last_event_id.
func BuildConnectorCursorSet(c ConnectorRef, lastEventID string) HTTPRequest {
	return HTTPRequest{
		Method: "PUT",
		Path:   c.path("/cursor", nil),
		Body:   map[string]any{"last_event_id": lastEventID},
	}
}

// BuildConnectorCursorReset builds PUT /v1/connectors/{ref}/cursor with an empty body.
func BuildConnectorCursorReset(c ConnectorRef) HTTPRequest {
	return HTTPRequest{Method: "PUT", Path: c.path("/cursor", nil)}
}

// --- Memory (B22 §3.3 rev 2) ---

// MemoryRoot is the memory document of one owner: a job, a folder agent, or
// the assistant. All three share one route shape under a base path.
type MemoryRoot struct {
	base string
	q    map[string]string
}

// JobMemory is the memory root of a job: /v1/jobs/{name}/memory?workspace=.
func JobMemory(name, workspace string) MemoryRoot {
	return MemoryRoot{base: "/v1/jobs/" + url.PathEscape(name) + "/memory", q: workspaceQ(workspace)}
}

// AgentMemory is the memory root of a folder agent.
func AgentMemory(workspaceID, name string) MemoryRoot {
	return MemoryRoot{base: BuildAgentGetPath(workspaceID, name) + "/memory"}
}

// AssistantMemory is the memory root of the workspace assistant.
func AssistantMemory(workspaceID string) MemoryRoot {
	return MemoryRoot{base: "/v1/workspaces/" + url.PathEscape(workspaceID) + "/assistant/memory"}
}

// Path is the GET path of the memory document.
func (m MemoryRoot) Path() string { return withQuery(m.base, m.q) }

// Put builds PUT {base}. A stale ifMatch is 412 precondition_failed.
func (m MemoryRoot) Put(content, ifMatch string, force bool) HTTPRequest {
	return HTTPRequest{
		Method:  "PUT",
		Path:    withQuery(m.base, mergeQ(m.q, forceQ(force))),
		Body:    map[string]any{"content": content},
		IfMatch: ifMatch,
	}
}

// Clear builds DELETE {base} behind the confirm query gate.
func (m MemoryRoot) Clear(ifMatch string, confirm bool) HTTPRequest {
	return HTTPRequest{
		Method:  "DELETE",
		Path:    withQuery(m.base, mergeQ(m.q, confirmQ(confirm))),
		IfMatch: ifMatch,
	}
}

// Validate builds POST {base}/validate. Empty content validates the file on
// disk.
func (m MemoryRoot) Validate(content string) HTTPRequest {
	var body map[string]any
	if content != "" {
		body = map[string]any{"content": content}
	}
	return HTTPRequest{Method: "POST", Path: withQuery(m.base+"/validate", m.q), Body: body}
}

// Section builds PUT {base}/{section} (context or state).
func (m MemoryRoot) Section(section, body string) HTTPRequest {
	return HTTPRequest{
		Method: "PUT",
		Path:   withQuery(m.base+"/"+section, m.q),
		Body:   map[string]any{"body": body},
	}
}

// EntryAdd builds POST {base}/lessons.
func (m MemoryRoot) EntryAdd(section, at, text string) HTTPRequest {
	body := map[string]any{"text": text}
	if at != "" {
		body["at"] = at
	}
	return HTTPRequest{Method: "POST", Path: withQuery(m.base+"/"+section, m.q), Body: body}
}

// EntryDelete builds DELETE {base}/{section}/{entry_id}.
func (m MemoryRoot) EntryDelete(section, entryID string) HTTPRequest {
	return HTTPRequest{
		Method: "DELETE",
		Path:   withQuery(m.base+"/"+section+"/"+url.PathEscape(entryID), m.q),
	}
}

// BuildWorkspacesListPath builds GET /v1/workspaces.
func BuildWorkspacesListPath(limit int) string {
	return withQuery("/v1/workspaces", limitQ(limit))
}

// BuildWorkspaceGetPath builds GET /v1/workspaces/{id}.
func BuildWorkspaceGetPath(id string) string {
	return "/v1/workspaces/" + url.PathEscape(id)
}

// BuildAssistantGetPath builds GET /v1/workspaces/{id}/assistant.
func BuildAssistantGetPath(workspaceID string) string {
	return "/v1/workspaces/" + url.PathEscape(workspaceID) + "/assistant"
}

// BuildAssistantDefaultsGet builds GET /v1/assistant: the global settings
// plus the harness option list.
func BuildAssistantDefaultsGet() HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/assistant"}
}

// BuildAssistantDefaultsPut builds PUT /v1/assistant with a settings object.
// Only the fields the caller changed need to be present.
func BuildAssistantDefaultsPut(settings map[string]any) HTTPRequest {
	return HTTPRequest{Method: "PUT", Path: "/v1/assistant", Body: settings}
}

// BuildAssistantSettingsPut builds PUT /v1/workspaces/{id}/assistant with a
// workspace override object. A stale ifMatch is 412 precondition_failed.
func BuildAssistantSettingsPut(workspaceID string, override map[string]any, ifMatch string) HTTPRequest {
	return HTTPRequest{
		Method:  "PUT",
		Path:    BuildAssistantGetPath(workspaceID),
		Body:    map[string]any{"override": override},
		IfMatch: ifMatch,
	}
}

// BuildAssistantPreviewPath builds GET /v1/workspaces/{id}/assistant/preview:
// the composed instructions of a new session.
func BuildAssistantPreviewPath(workspaceID string) string {
	return BuildAssistantGetPath(workspaceID) + "/preview"
}

// BuildProposalGet builds GET /v1/proposals/{id}.
func BuildProposalGet(id string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/proposals/" + url.PathEscape(id)}
}

// RequestCreateBody is the body of POST /v1/requests. ExpiresIn is a
// duration string such as 24h.
type RequestCreateBody struct {
	Title     string `json:"title,omitempty"`
	Summary   string `json:"summary,omitempty"`
	ExpiresIn string `json:"expires_in,omitempty"`
	// Payment says that the request is about money. Urgent says that the
	// agent marks the request urgent.
	Payment bool              `json:"payment,omitempty"`
	Urgent  bool              `json:"urgent,omitempty"`
	Forms   []RequestFormBody `json:"forms"`
}

// RequestFormBody is one form of a create body. Payload fields are flat.
type RequestFormBody struct {
	Type    string          `json:"type"`
	Title   string          `json:"title"`
	Summary string          `json:"summary,omitempty"`
	Target  string          `json:"target,omitempty"`
	Draft   any             `json:"draft,omitempty"`   // *RequestDraft or raw JSON
	Options any             `json:"options,omitempty"` // []RequestOption or raw JSON
	Multi   bool            `json:"multi,omitempty"`
	Schema  json.RawMessage `json:"schema,omitempty"`
	Allow   []string        `json:"allow,omitempty"`
	Report  string          `json:"report,omitempty"`
	Actions any             `json:"actions,omitempty"` // []RequestAction or raw JSON
}

type RequestDraft struct {
	Format string `json:"format,omitempty"`
	Text   string `json:"text"`
}

// RequestOption is one option of a choose form. Group is a short label, such
// as "First mail". Draft is the text that the person can change. Calls maps
// the id of an action to the call of that action for this option.
type RequestOption struct {
	ID     string                 `json:"id"`
	Label  string                 `json:"label"`
	Detail string                 `json:"detail,omitempty"`
	Group  string                 `json:"group,omitempty"`
	Draft  *RequestDraft          `json:"draft,omitempty"`
	Calls  map[string]RequestCall `json:"calls,omitempty"`
}

// RequestAction is one button of a review form or a choose form. Call is the
// call that Trebi runs when the person picks the action (a review form only).
// An action with no call runs nothing. Pace is the pace of the batch of the
// calls of the action, as raw JSON.
type RequestAction struct {
	ID      string       `json:"id"`
	Label   string       `json:"label"`
	Detail  string       `json:"detail,omitempty"`
	Default bool         `json:"default,omitempty"`
	Call    *RequestCall `json:"call,omitempty"`
	Pace    any          `json:"pace,omitempty"`
}

// RequestCall is the operation call that an action binds. Thread is display
// text, such as the subject of the mail thread.
type RequestCall struct {
	Connection string         `json:"connection"`
	Operation  string         `json:"operation"`
	Input      map[string]any `json:"input,omitempty"`
	Thread     string         `json:"thread,omitempty"`
}

// RequestAnswerBody is the body of POST /v1/requests/{id}/answer: one
// answer for each form.
type RequestAnswerBody struct {
	Forms []RequestFormAnswer `json:"forms"`
	Via   string              `json:"via,omitempty"`
}

// RequestFormAnswer is the answer to the form at Idx. Action is the id of the
// action that the person picked. Edits maps the id of a chosen option to its
// changed text.
type RequestFormAnswer struct {
	Idx      int               `json:"idx"`
	Decision string            `json:"decision"`
	Text     string            `json:"text,omitempty"`
	Message  string            `json:"message,omitempty"`
	Choices  []string          `json:"choices,omitempty"`
	Values   json.RawMessage   `json:"values,omitempty"`
	Note     string            `json:"note,omitempty"`
	Action   string            `json:"action,omitempty"`
	Edits    map[string]string `json:"edits,omitempty"`
}

// BuildRequestCreate builds POST /v1/requests. It needs a run token.
func BuildRequestCreate(b RequestCreateBody) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/requests", Body: b}
}

// BuildRequestGet builds GET /v1/requests/{id}.
func BuildRequestGet(id string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/requests/" + url.PathEscape(id)}
}

// BuildRequestListPath builds GET /v1/requests with its filters.
func BuildRequestListPath(status, run, job, workspace, cursor string, limit int) string {
	q := map[string]string{"status": status, "run": run, "job": job, "workspace": workspace, "cursor": cursor}
	if limit > 0 {
		q["limit"] = strconv.Itoa(limit)
	}
	return withQuery("/v1/requests", q)
}

// BuildRequestReport builds GET /v1/requests/{id}/forms/{idx}/report.
func BuildRequestReport(id string, idx int) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/requests/" + url.PathEscape(id) + "/forms/" + strconv.Itoa(idx) + "/report"}
}

// BuildRequestAnswer builds POST /v1/requests/{id}/answer. ifMatch is the
// request revision; empty skips the check.
func BuildRequestAnswer(id string, b RequestAnswerBody, ifMatch string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/requests/" + url.PathEscape(id) + "/answer", Body: b, IfMatch: ifMatch}
}

// BuildRequestDismiss builds POST /v1/requests/{id}/dismiss.
func BuildRequestDismiss(id string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/requests/" + url.PathEscape(id) + "/dismiss", Body: map[string]any{}}
}

// BuildAgentListPath builds GET /v1/workspaces/{id}/agents.
// forWords filters by name, title, and description.
func BuildAgentListPath(workspaceID, forWords, archived string) string {
	return withQuery("/v1/workspaces/"+url.PathEscape(workspaceID)+"/agents", map[string]string{"for": forWords, "archived": archived})
}

// BuildAgentListAllPath builds GET /v1/agents across workspaces.
func BuildAgentListAllPath(workspaceFilter, forWords, archived string) string {
	return withQuery("/v1/agents", map[string]string{"workspace": workspaceFilter, "for": forWords, "archived": archived})
}

// BuildAgentArchive builds POST /v1/workspaces/{id}/agents/{name}/archive,
// or unarchive.
func BuildAgentArchive(workspaceID, name, ifMatch string, archive bool) HTTPRequest {
	op := "unarchive"
	if archive {
		op = "archive"
	}
	return HTTPRequest{Method: "POST", Path: BuildAgentGetPath(workspaceID, name) + "/" + op, IfMatch: ifMatch}
}

// BuildAgentGetPath builds GET /v1/workspaces/{id}/agents/{name}. name is the
// short name.
func BuildAgentGetPath(workspaceID, name string) string {
	return "/v1/workspaces/" + url.PathEscape(workspaceID) + "/agents/" + url.PathEscape(name)
}

// BuildAgentRename builds POST /v1/workspaces/{id}/agents/{name}/rename.
// A dry run returns the reply without the move.
func BuildAgentRename(workspaceID, from, to string, dryRun bool) HTTPRequest {
	path := BuildAgentGetPath(workspaceID, from) + "/rename"
	if dryRun {
		path += "?dry_run=1"
	}
	return HTTPRequest{Method: "POST", Path: path, Body: map[string]string{"to": to}}
}

// BuildJobRename builds POST /v1/jobs/{name}/rename. to is the new last
// segment of the name.
func BuildJobRename(workspace, name, to string) HTTPRequest {
	return HTTPRequest{
		Method: "POST",
		Path:   withQuery("/v1/jobs/"+url.PathEscape(name)+"/rename", workspaceQ(workspace)),
		Body:   map[string]string{"to": to},
	}
}

// JobMove is the body of a job move. Folder "" is no folder. A nil field
// keeps the current value. A job always moves to an agent.
type JobMove struct {
	Agent  *string `json:"agent,omitempty"`
	Folder *string `json:"folder,omitempty"`
	DryRun bool    `json:"dry_run,omitempty"`
}

// BuildJobMove builds POST /v1/jobs/{name}/move.
func BuildJobMove(workspace, name string, m JobMove) HTTPRequest {
	return HTTPRequest{
		Method: "POST",
		Path:   withQuery("/v1/jobs/"+url.PathEscape(name)+"/move", workspaceQ(workspace)),
		Body:   m,
	}
}

// BuildAgentFolderRename builds POST /v1/workspaces/{id}/agents/{name}/folders/rename.
// to "" takes the jobs out of the folder.
func BuildAgentFolderRename(workspaceID, agent, from, to string) HTTPRequest {
	return HTTPRequest{
		Method: "POST",
		Path:   BuildAgentGetPath(workspaceID, agent) + "/folders/rename",
		Body:   map[string]string{"from": from, "to": to},
	}
}

// AgentAsk is the body of an ask or a hand-off.
type AgentAsk struct {
	Text           string `json:"text"`
	Context        string `json:"context,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
	WaitMS         int    `json:"wait_ms,omitempty"`
}

// BuildAgentAsk builds POST /v1/workspaces/{id}/agents/{name}/ask.
func BuildAgentAsk(workspaceID, name string, b AgentAsk) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: BuildAgentGetPath(workspaceID, name) + "/ask", Body: b}
}

// BuildAgentHandoff builds POST /v1/workspaces/{id}/agents/{name}/handoff.
// A hand-off has no wait.
func BuildAgentHandoff(workspaceID, name string, b AgentAsk) HTTPRequest {
	b.WaitMS = 0
	return HTTPRequest{Method: "POST", Path: BuildAgentGetPath(workspaceID, name) + "/handoff", Body: b}
}

// ChainFilter is the query of GET /v1/chains.
type ChainFilter struct {
	Workspace, Status, Agent, Since, Cursor string
	Live                                    bool
	Limit                                   int
}

// BuildChainListPath builds GET /v1/chains.
func BuildChainListPath(f ChainFilter) string {
	q := map[string]string{"workspace": f.Workspace, "status": f.Status, "agent": f.Agent, "since": f.Since, "cursor": f.Cursor}
	if f.Live {
		q["live"] = "true"
	}
	if f.Limit > 0 {
		q["limit"] = strconv.Itoa(f.Limit)
	}
	return withQuery("/v1/chains", q)
}

// BuildChainGetPath builds GET /v1/chains/{trace_id}. A run ID also works.
func BuildChainGetPath(traceOrRunID string) string {
	return "/v1/chains/" + url.PathEscape(traceOrRunID)
}

// BuildHopGetPath builds GET /v1/hops/{id}.
func BuildHopGetPath(id string) string {
	return "/v1/hops/" + url.PathEscape(id)
}

// BuildChainStop builds POST /v1/chains/{trace_id}/stop.
func BuildChainStop(traceID, reason string, confirm bool) HTTPRequest {
	body := map[string]any{}
	if reason != "" {
		body["reason"] = reason
	}
	return HTTPRequest{
		Method: "POST",
		Path:   withQuery("/v1/chains/"+url.PathEscape(traceID)+"/stop", confirmQ(confirm)),
		Body:   body,
	}
}

// BuildAgentEscalate builds POST /v1/workspaces/{id}/agents/{name}/escalate.
func BuildAgentEscalate(workspaceID, name, to, reason, runID string) HTTPRequest {
	body := map[string]string{"to": to, "reason": reason}
	if runID != "" {
		body["run_id"] = runID
	}
	return HTTPRequest{
		Method: "POST",
		Path:   BuildAgentGetPath(workspaceID, name) + "/escalate",
		Body:   body,
	}
}

// AgentSpec is the PUT /v1/workspaces/{id}/agents/{name} create body. Give
// Content for full control, or the structured fields and let the daemon
// compose the front matter. Every field empty seeds the default AGENT.md.
type AgentSpec struct {
	Workspace   string
	Name        string // short name
	Content     string
	Prompt      string
	Harness     string
	Description string
	Cron        string
	Every       string
	Title       string
	Contacts    []string
	// ContactsOther is ask or block. Empty keeps the default, ask.
	ContactsOther string
}

// Build renders the spec as PUT /v1/workspaces/{id}/agents/{name} (upsert).
func (a AgentSpec) Build() HTTPRequest {
	body := map[string]any{"content": a.Content}
	for k, v := range map[string]string{
		"prompt": a.Prompt, "harness": a.Harness, "description": a.Description,
		"cron": a.Cron, "every": a.Every,
	} {
		if v != "" {
			body[k] = v
		}
	}
	if a.Title != "" {
		body["title"] = a.Title
	}
	if len(a.Contacts) > 0 {
		body["contacts"] = a.Contacts
	}
	if a.ContactsOther != "" {
		body["contacts_other"] = a.ContactsOther
	}
	return HTTPRequest{Method: "PUT", Path: BuildAgentGetPath(a.Workspace, a.Name), Body: body}
}

// BuildAgentPut builds PUT /v1/workspaces/{id}/agents/{name} with the full
// AGENT.md content (set).
func BuildAgentPut(workspaceID, name, content, ifMatch string) HTTPRequest {
	return HTTPRequest{
		Method:  "PUT",
		Path:    BuildAgentGetPath(workspaceID, name),
		Body:    map[string]string{"content": content},
		IfMatch: ifMatch,
	}
}

// BuildAgentPatch builds PATCH /v1/workspaces/{id}/agents/{name} with a
// JSON-merge-patch of frontmatter scalar fields.
func BuildAgentPatch(workspaceID, name string, patch map[string]any, ifMatch string) HTTPRequest {
	return HTTPRequest{
		Method:  "PATCH",
		Path:    BuildAgentGetPath(workspaceID, name),
		Body:    patch,
		IfMatch: ifMatch,
	}
}

// AgentDelete holds the choices of an agent delete. An agent with jobs
// needs MoveJobsTo (another agent gets them) or Purge (they go too).
type AgentDelete struct {
	MoveJobsTo string
	Purge      bool
	Confirm    bool
	IfMatch    string
}

// BuildAgentDelete builds DELETE /v1/workspaces/{id}/agents/{name}. The
// whole agents/<name>/ folder goes; the call needs confirm.
func BuildAgentDelete(workspaceID, name string, d AgentDelete) HTTPRequest {
	kv := confirmQ(d.Confirm)
	if d.Purge {
		kv["purge"] = "1"
	}
	if d.MoveJobsTo != "" {
		kv["move_jobs_to"] = d.MoveJobsTo
	}
	return HTTPRequest{
		Method:  "DELETE",
		Path:    withQuery(BuildAgentGetPath(workspaceID, name), kv),
		IfMatch: d.IfMatch,
	}
}

// BuildWorkspaceDelete builds DELETE /v1/workspaces/{id}. The folder stays
// unless deleteFolder is set.
func BuildWorkspaceDelete(id string, confirm, deleteFolder bool) HTTPRequest {
	kv := confirmQ(confirm)
	if deleteFolder {
		kv["delete_folder"] = "1"
	}
	return HTTPRequest{Method: "DELETE", Path: withQuery("/v1/workspaces/"+url.PathEscape(id), kv)}
}

// Person is one person of a workspace in the body of POST /v1/workspaces.
// Role is admin or member; no role is member.
type Person struct {
	Name string   `json:"name"`
	IDs  []string `json:"ids"`
	Role string   `json:"role,omitempty"`
}

// PersonPatch is the body of PATCH /v1/workspaces/{id}/people/{name}. A nil
// field stays as it is.
type PersonPatch struct {
	Role *string   `json:"role,omitempty"`
	IDs  *[]string `json:"ids,omitempty"`
	// Notify is the notify object of the person: order, quiet, daily_at,
	// groups, and urgent. A part that it does not name keeps its value.
	Notify any `json:"notify,omitempty"`
}

// BuildWorkspaceAdd builds POST /v1/workspaces. An empty handle lets the
// daemon derive one from the name. The daemon refuses people with no admin.
func BuildWorkspaceAdd(path, name, handle string, people []Person, create bool) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/workspaces", Body: struct {
		People []Person `json:"people,omitempty"`
		Name   string   `json:"name,omitempty"`
		Handle string   `json:"handle,omitempty"`
		Path   string   `json:"path,omitempty"`
		Create bool     `json:"create,omitempty"`
	}{people, name, handle, path, create}}
}

// BuildWorkspacePersonPatch builds PATCH /v1/workspaces/{id}/people/{name}.
// workspace is an id or a name. confirm is the consent of the user; the
// assistant needs it to change a person.
func BuildWorkspacePersonPatch(workspace, name string, p PersonPatch, confirm bool) HTTPRequest {
	return HTTPRequest{
		Method: "PATCH",
		Path:   withQuery("/v1/workspaces/"+url.PathEscape(workspace)+"/people/"+url.PathEscape(name), confirmQ(confirm)),
		Body:   p,
	}
}

// PasswordBody is the body of a route that sets a password. An empty password asks Trebi to make one.
type PasswordBody struct {
	Password string `json:"password,omitempty"`
}

// BuildPersonSignIn builds GET /v1/people/{name}/sign-in.
func BuildPersonSignIn(name string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/people/" + url.PathEscape(name) + "/sign-in"}
}

// BuildPersonPasswordSet builds PUT /v1/people/{name}/password.
func BuildPersonPasswordSet(name, password string) HTTPRequest {
	return HTTPRequest{Method: "PUT", Path: "/v1/people/" + url.PathEscape(name) + "/password", Body: PasswordBody{password}}
}

// BuildPersonPasswordRemove builds DELETE /v1/people/{name}/password.
func BuildPersonPasswordRemove(name string, confirm bool) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: withQuery("/v1/people/"+url.PathEscape(name)+"/password", confirmQ(confirm))}
}

// BuildPersonSignOut builds DELETE /v1/people/{name}/browsers, or of one browser when id is set.
func BuildPersonSignOut(name, id string, confirm bool) HTTPRequest {
	path := "/v1/people/" + url.PathEscape(name) + "/browsers"
	if id != "" {
		path += "/" + url.PathEscape(id)
	}
	return HTTPRequest{Method: "DELETE", Path: withQuery(path, confirmQ(confirm))}
}

// BuildWorkspacePatch builds PATCH /v1/workspaces/{id}.
// route holds alerts and notify as raw values; a nil value removes the key.
// confirm is the consent of the user; the assistant needs it to change people.
func BuildWorkspacePatch(id string, name *string, gitEnabled *bool, route map[string]any, confirm bool) HTTPRequest {
	body := map[string]any{}
	if name != nil {
		body["name"] = *name
	}
	if gitEnabled != nil {
		body["git_enabled"] = *gitEnabled
	}
	for k, v := range route {
		body[k] = v
	}
	return HTTPRequest{
		Method: "PATCH",
		Path:   withQuery("/v1/workspaces/"+url.PathEscape(id), confirmQ(confirm)),
		Body:   body,
	}
}

// FolderSpec is the body of POST /v1/workspaces/{id}/linked-folders.
type FolderSpec struct {
	Path    string
	Agent   string
	Context string
}

// BuildFolderList builds GET /v1/workspaces/{id}/linked-folders, or
// GET /v1/linked-folders when workspace is empty. path is an exact match.
func BuildFolderList(workspace, path string) HTTPRequest {
	if workspace != "" {
		return HTTPRequest{Method: "GET", Path: "/v1/workspaces/" + url.PathEscape(workspace) + "/linked-folders"}
	}
	return HTTPRequest{Method: "GET", Path: withQuery("/v1/linked-folders", map[string]string{"path": path})}
}

// BuildFolderAdd builds POST /v1/workspaces/{id}/linked-folders.
func BuildFolderAdd(workspace string, s FolderSpec) HTTPRequest {
	body := map[string]any{"path": s.Path, "agent": s.Agent}
	if s.Context != "" {
		body["context"] = s.Context
	}
	return HTTPRequest{
		Method: "POST",
		Path:   "/v1/workspaces/" + url.PathEscape(workspace) + "/linked-folders",
		Body:   body,
	}
}

// BuildFolderSet builds PATCH /v1/workspaces/{id}/linked-folders/{fid}.
func BuildFolderSet(workspace, id string, agent, context *string) HTTPRequest {
	body := map[string]any{}
	if agent != nil {
		body["agent"] = *agent
	}
	if context != nil {
		body["context"] = *context
	}
	return HTTPRequest{
		Method: "PATCH",
		Path:   "/v1/workspaces/" + url.PathEscape(workspace) + "/linked-folders/" + url.PathEscape(id),
		Body:   body,
	}
}

// BuildFolderRemove builds DELETE /v1/workspaces/{id}/linked-folders/{fid}.
func BuildFolderRemove(workspace, id string) HTTPRequest {
	return HTTPRequest{
		Method: "DELETE",
		Path:   "/v1/workspaces/" + url.PathEscape(workspace) + "/linked-folders/" + url.PathEscape(id),
	}
}

// BuildFolderResolve builds GET /v1/linked-folders/resolve.
func BuildFolderResolve(path, message, context string, detail bool) HTTPRequest {
	q := map[string]string{"path": path, "message": message, "context": context}
	if detail {
		q["detail"] = "1"
	}
	return HTTPRequest{Method: "GET", Path: withQuery("/v1/linked-folders/resolve", q)}
}

// BuildFolderApps builds GET /v1/linked-folders/apps, or PUT with an on
// value to turn the step of one app on or off.
func BuildFolderApps(app string, on *bool) HTTPRequest {
	if on == nil {
		return HTTPRequest{Method: "GET", Path: "/v1/linked-folders/apps"}
	}
	return HTTPRequest{
		Method: "PUT",
		Path:   "/v1/linked-folders/apps",
		Body:   map[string]any{"app": app, "on": *on},
	}
}

// BuildWorkspaceRooms builds GET /v1/workspaces/{id}/rooms: the rooms with
// BuildWorkspaceRooms builds GET /v1/workspaces/{id}/rooms: the rooms with
// their people and the shared setting.
func BuildWorkspaceRooms(workspace string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/workspaces/" + url.PathEscape(workspace) + "/rooms"}
}

// BuildRoomShare builds PATCH /v1/workspaces/{id}/rooms/{connection}/{room}.
// The connection ui takes a conversation id as the room. A share needs
// confirm.
func BuildRoomShare(workspace, connection, room string, shared, confirm bool) HTTPRequest {
	return HTTPRequest{
		Method: "PATCH",
		Path: withQuery("/v1/workspaces/"+url.PathEscape(workspace)+"/rooms/"+url.PathEscape(connection)+"/"+url.PathEscape(room),
			confirmQ(confirm)),
		Body: map[string]any{"shared": shared},
	}
}

// BuildWorkspaceHandleCheckPath builds GET /v1/workspaces/handle-check.
// workspace is optional: it excludes that workspace from the "taken" test.
func BuildWorkspaceHandleCheckPath(handle, workspace string) string {
	q := url.Values{"handle": {handle}}
	if workspace != "" {
		q.Set("workspace", workspace)
	}
	return "/v1/workspaces/handle-check?" + q.Encode()
}

// BuildOnboardingGetPath builds GET /v1/onboarding.
func BuildOnboardingGetPath() string { return "/v1/onboarding" }

// BuildOnboardingPatch builds PATCH /v1/onboarding. fields holds step,
// completed, hide, unhide, first_job_id, and revision.
func BuildOnboardingPatch(fields map[string]any) HTTPRequest {
	return HTTPRequest{Method: "PATCH", Path: "/v1/onboarding", Body: fields}
}

// BuildOnboardingDefaults builds POST /v1/onboarding/defaults. The admin
// is the address of the first admin of Personal.
func BuildOnboardingDefaults(admin string) HTTPRequest {
	req := HTTPRequest{Method: "POST", Path: "/v1/onboarding/defaults"}
	if admin != "" {
		req.Body = map[string]any{"admin": admin}
	}
	return req
}

// BuildOnboardingRestart builds POST /v1/onboarding/restart.
func BuildOnboardingRestart() HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/onboarding/restart"}
}

// BuildWorkspaceRename builds PATCH /v1/workspaces/{id} with name.
func BuildWorkspaceRename(id, name string) HTTPRequest {
	return BuildWorkspacePatch(id, &name, nil, nil, false)
}

// BuildEmailStatusPath builds GET /v1/email/status.
func BuildEmailStatusPath() string {
	return "/v1/email/status"
}

// BuildEmailTest builds POST /v1/email/test (fixed message to the admins of
// a workspace, or of every workspace when none is named).
func BuildEmailTest(workspace string) HTTPRequest {
	req := HTTPRequest{Method: "POST", Path: "/v1/email/test"}
	if workspace != "" {
		req.Body = map[string]any{"workspace": workspace}
	}
	return req
}

// BuildWorkspaceEmailGetPath builds GET /v1/workspaces/{id}/email. The local
// part is masked unless reveal is set.
func BuildWorkspaceEmailGetPath(id string, reveal bool) string {
	q := map[string]string{}
	if reveal {
		q["reveal"] = "1"
	}
	return withQuery("/v1/workspaces/"+url.PathEscape(id)+"/email", q)
}

// BuildWorkspaceEmailRotate builds POST /v1/workspaces/{id}/email/rotate.
// A non-empty handle replaces the workspace handle.
func BuildWorkspaceEmailRotate(id, handle string, confirm bool) HTTPRequest {
	req := HTTPRequest{Method: "POST",
		Path: withQuery("/v1/workspaces/"+url.PathEscape(id)+"/email/rotate", confirmQ(confirm))}
	if handle != "" {
		req.Body = map[string]any{"handle": handle}
	}
	return req
}

// BuildEmailMessagesPath builds GET /v1/email/messages (the envelope log).
// Empty filters match every row. query is text in subject, sender, recipients, or body.
func BuildEmailMessagesPath(direction, workspace, thread, query, cursor string, limit int) string {
	q := map[string]string{
		"direction": direction,
		"workspace": workspace,
		"thread":    thread,
		"q":         query,
		"cursor":    cursor,
	}
	if limit > 0 {
		q["limit"] = strconv.Itoa(limit)
	}
	return withQuery("/v1/email/messages", q)
}

// BuildEmailMessagePath builds GET /v1/email/messages/{id}.
func BuildEmailMessagePath(id string) string {
	return "/v1/email/messages/" + url.PathEscape(id)
}

// BuildEmailAttachmentPath builds GET /v1/email/messages/{id}/attachments/{aid}.
func BuildEmailAttachmentPath(id, aid string) string {
	return "/v1/email/messages/" + url.PathEscape(id) + "/attachments/" + url.PathEscape(aid)
}

// BuildEmailHeldPath builds GET /v1/email/held.
func BuildEmailHeldPath(workspace string) string {
	return withQuery("/v1/email/held", map[string]string{"workspace": workspace})
}

// BuildEmailRelease builds POST /v1/email/messages/{id}/release.
func BuildEmailRelease(id, scope string, confirm bool) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: withQuery("/v1/email/messages/"+url.PathEscape(id)+"/release", confirmQ(confirm)),
		Body: map[string]any{"scope": scope}}
}

// BuildEmailIgnore builds POST /v1/email/messages/{id}/ignore.
func BuildEmailIgnore(id string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/email/messages/" + url.PathEscape(id) + "/ignore"}
}

// BuildEmailPoll builds POST /v1/email/poll (one pull outside the tick).
func BuildEmailPoll() HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/email/poll"}
}

// EmailSendSpec is POST /v1/email/send (plan I.3): one explicit message
// from the workspace address, or the agent subaddress when Agent is set.
type EmailSendSpec struct {
	Workspace   string         `json:"workspace"`
	Agent       string         `json:"agent,omitempty"`
	To          []string       `json:"to,omitempty"`
	Subject     string         `json:"subject,omitempty"`
	Text        string         `json:"text,omitempty"`
	HTML        string         `json:"html,omitempty"`
	InReplyTo   string         `json:"in_reply_to,omitempty"`
	Attachments []EmailFile    `json:"attachments,omitempty"`
	Artifact    *EmailArtifact `json:"artifact,omitempty"`
}

// EmailArtifact names the artifact version that a mail carries. Ref is an
// id, a name, or name@n.
type EmailArtifact struct {
	Ref     string `json:"ref"`
	Version int    `json:"version,omitempty"`
}

// EmailFile is one file to send. Path names a workspace file that the
// daemon reads. Otherwise Name and Content (base64) carry the file.
type EmailFile struct {
	Path    string `json:"path,omitempty"`
	Name    string `json:"name,omitempty"`
	Type    string `json:"type,omitempty"`
	Content string `json:"content,omitempty"`
}

// Build renders the spec as POST /v1/email/send. An artifact send with no
// to omits it: the daemon uses the to of the report.
func (e EmailSendSpec) Build() HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/email/send", Body: e}
}

// BuildWorkspaceMove builds POST /v1/workspaces/{id}/move.
func BuildWorkspaceMove(id, path string, mkdir, dryRun, confirm bool) HTTPRequest {
	body := map[string]any{"path": path}
	if mkdir {
		body["mkdir"] = true
	}
	if dryRun {
		body["dry_run"] = true
	}
	return HTTPRequest{
		Method: "POST",
		Path:   withQuery("/v1/workspaces/"+url.PathEscape(id)+"/move", confirmQ(confirm)),
		Body:   body,
	}
}

// BuildWorkspaceMoveToMachine builds POST /v1/workspaces/{id}/move with a
// machine: the move of the workspace to another machine.
// BuildWorkspaceMoveToMachine starts a move to another machine. copySkills
// names the global skills that the move copies.
func BuildWorkspaceMoveToMachine(id, machine string, copySkills []string, confirm bool) HTTPRequest {
	body := map[string]any{"machine": machine}
	if len(copySkills) > 0 {
		body["copy_skills"] = copySkills
	}
	return HTTPRequest{
		Method: "POST",
		Path:   withQuery("/v1/workspaces/"+url.PathEscape(id)+"/move", confirmQ(confirm)),
		Body:   body,
	}
}

// BuildWorkspaceMoveCheck builds POST /v1/workspaces/{id}/move-check: the
// needs check of a move. An empty since is 30 days.
func BuildWorkspaceMoveCheck(id, machine, since string) HTTPRequest {
	body := map[string]any{"machine": machine}
	if since != "" {
		body["since"] = since
	}
	return HTTPRequest{Method: "POST", Path: "/v1/workspaces/" + url.PathEscape(id) + "/move-check", Body: body}
}

// BuildWorkspaceMoveFix builds POST /v1/workspaces/{id}/move-fix: the tools
// of the list go into the tool file of the workspace. confirm adds confirm=1.
func BuildWorkspaceMoveFix(id, machine string, tools []string, since string, confirm bool) HTTPRequest {
	body := map[string]any{"machine": machine, "tools": tools}
	if since != "" {
		body["since"] = since
	}
	return HTTPRequest{Method: "POST", Path: withQuery("/v1/workspaces/"+url.PathEscape(id)+"/move-fix", confirmQ(confirm)), Body: body}
}

// BuildWorkspaceMoveGet builds GET /v1/workspaces/{id}/moves/{move}.
func BuildWorkspaceMoveGet(id, move string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/workspaces/" + url.PathEscape(id) + "/moves/" + url.PathEscape(move)}
}

// FileRoot is the file tree of one owner: a workspace, a job, or a skill.
// The three owners share one route shape under a files base and a folders
// base. A job adds ?workspace=, and a skill adds the SkillRef query.
type FileRoot struct {
	files   string
	folders string
	q       map[string]string
}

// WorkspaceFiles is the file root of a workspace: /v1/workspaces/{id}/files.
func WorkspaceFiles(workspaceID string) FileRoot {
	base := "/v1/workspaces/" + url.PathEscape(workspaceID)
	return FileRoot{files: base + "/files", folders: base + "/folders"}
}

// JobFiles is the file root of a job: /v1/jobs/{name}/files?workspace=.
func JobFiles(name, workspace string) FileRoot {
	base := "/v1/jobs/" + url.PathEscape(name)
	return FileRoot{files: base + "/files", folders: base + "/folders", q: workspaceQ(workspace)}
}

// SkillFiles is the file root of a skill: /v1/skills/{name}/files.
func SkillFiles(r SkillRef) FileRoot {
	base := "/v1/skills/" + url.PathEscape(r.Name)
	q := map[string]string{"scope": r.Scope, "owner": r.Owner, "workspace": r.Workspace}
	return FileRoot{files: base + "/files", folders: base + "/folders", q: q}
}

// FileList is the query of one file list page.
type FileList struct {
	Prefix string
	// Cursor is the last path of the previous page.
	Cursor string
	Limit  int
	// Recursive adds a row per folder, so a client sees the tree shape.
	Recursive bool
	// Children lists only the direct children of the Prefix folder.
	Children bool
}

// ListPath builds GET {files}?prefix=&cursor=&limit=&recursive=&children=.
func (f FileRoot) ListPath(l FileList) string {
	kv := map[string]string{"prefix": l.Prefix, "cursor": l.Cursor}
	if l.Limit > 0 {
		kv["limit"] = strconv.Itoa(l.Limit)
	}
	if l.Recursive {
		kv["recursive"] = "1"
	}
	if l.Children {
		kv["children"] = "1"
	}
	return withQuery(f.files, mergeQ(f.q, kv))
}

// GetPath builds GET {files}/{path}. stat adds ?stat=1.
func (f FileRoot) GetPath(rel string, stat bool) string {
	kv := map[string]string{}
	if stat {
		kv["stat"] = "1"
	}
	return withQuery(f.filePath(rel), mergeQ(f.q, kv))
}

// Put builds PUT {files}/{path} with a raw body. An empty contentType
// defaults to application/octet-stream at send time.
func (f FileRoot) Put(rel string, content []byte, contentType, ifMatch string) HTTPRequest {
	return HTTPRequest{
		Method:      "PUT",
		Path:        withQuery(f.filePath(rel), f.q),
		Raw:         content,
		ContentType: contentType,
		IfMatch:     ifMatch,
	}
}

// Delete builds DELETE {files}/{path} with an optional If-Match. confirm adds
// ?confirm=1; only the workspace root gates a delete on it.
func (f FileRoot) Delete(rel, ifMatch string, confirm bool) HTTPRequest {
	return HTTPRequest{
		Method:  "DELETE",
		Path:    withQuery(f.filePath(rel), mergeQ(f.q, confirmQ(confirm))),
		IfMatch: ifMatch,
	}
}

// Move builds POST {files}/move.
func (f FileRoot) Move(m FileMove) HTTPRequest {
	return m.request(withQuery(f.files+"/move", f.q))
}

// FolderCreate builds POST {folders}/{path}.
func (f FileRoot) FolderCreate(rel string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: withQuery(f.folders+"/"+escapeFileRel(rel), f.q)}
}

// FolderDelete builds DELETE {folders}/{path}.
func (f FileRoot) FolderDelete(rel string, confirm bool) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: withQuery(f.folders+"/"+escapeFileRel(rel), mergeQ(f.q, confirmQ(confirm)))}
}

func (f FileRoot) filePath(rel string) string { return f.files + "/" + escapeFileRel(rel) }

// FileMove is the body of POST <owner>/files/move. IfMatch guards a file source.
type FileMove struct {
	From, To  string
	Overwrite bool
	IfMatch   string
}

func (m FileMove) request(path string) HTTPRequest {
	body := map[string]any{"from": m.From, "to": m.To}
	if m.Overwrite {
		body["overwrite"] = true
	}
	return HTTPRequest{Method: "POST", Path: path, Body: body, IfMatch: m.IfMatch}
}

// RuleTest is the trigger side of a rules test: the code and the scope.
// Replies is "continue" or "off". With Job, an event of an open conversation
// of that job is a continuation. Batch is the batch window, such as 10m.
type RuleTest struct {
	Match     string
	Extract   string
	Rooms     []string
	Allowlist []string
	Contains  []string
	From      string
	Replies   string
	Batch     string
	Workspace string
	Job       string
	RouteID   string // with Job: the route that fills the inputs
}

// Build builds POST /v1/rules/test against a stored event (eventID) or a
// draft event. connector names the connection of a draft.
func (t RuleTest) Build(eventID, connector string, event any) HTTPRequest {
	body := t.body()
	if eventID != "" {
		body["event_id"] = eventID
	} else {
		body["event"] = event
	}
	if connector != "" {
		body["connector"] = connector
	}
	return HTTPRequest{Method: "POST", Path: "/v1/rules/test", Body: body}
}

// BuildBatch builds POST /v1/rules/test-batch over stored events.
func (t RuleTest) BuildBatch(eventIDs []string) HTTPRequest {
	body := t.body()
	body["event_ids"] = eventIDs
	return HTTPRequest{Method: "POST", Path: "/v1/rules/test-batch", Body: body}
}

// BuildRulesFire builds POST /v1/rules/fire.
func BuildRulesFire(connector, workspace, job, match, extract string, event any, routeID string) HTTPRequest {
	return HTTPRequest{
		Method: "POST",
		Path:   "/v1/rules/fire",
		Body: map[string]any{
			"connector": connector,
			"workspace": workspace,
			"job":       job,
			"match":     match,
			"extract":   extract,
			"event":     event,
			"route_id":  routeID,
		},
	}
}

// EventsQuery is the filter set of GET /v1/events. Cursor pages back from
// the newest event. After reads forward in id order; Follow keeps the
// response open as an NDJSON stream of new events.
type EventsQuery struct {
	Cursor    string
	After     string
	Follow    bool
	Connector string
	Workspace string
	Since     string
	Q         string
	Outcome   string // for example manual: events that a person can run a job with
	Accepts   string // <workspace>/<job>: events that a trigger of the job takes
	Limit     int
}

// Path renders the query as GET /v1/events.
func (e EventsQuery) Path() string {
	kv := map[string]string{
		"cursor": e.Cursor, "after": e.After, "connector": e.Connector,
		"workspace": e.Workspace, "since": e.Since, "q": e.Q,
		"outcome": e.Outcome, "accepts": e.Accepts,
	}
	if e.Follow {
		kv["follow"] = "1"
	}
	return withQuery("/v1/events", mergeQ(kv, limitQ(e.Limit)))
}

// BuildEventGet builds GET /v1/events/{id}.
func BuildEventGet(id string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/events/" + url.PathEscape(id)}
}

// BuildEventJobs builds GET /v1/events/{id}/jobs.
func BuildEventJobs(id string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/events/" + url.PathEscape(id) + "/jobs"}
}

// BuildEventsRetrigger builds POST /v1/events/{id}/retrigger.
func BuildEventsRetrigger(id string) HTTPRequest {
	return HTTPRequest{
		Method: "POST",
		Path:   "/v1/events/" + url.PathEscape(id) + "/retrigger",
	}
}

// EventReroute is the body of POST /v1/events/{id}/reroute. To is a route
// id, a target name, or nobody. Ignore applies only with To nobody.
type EventReroute struct {
	Workspace, To string
	Force, Ignore bool
}

// BuildEventReroute builds POST /v1/events/{id}/reroute.
func BuildEventReroute(id string, b EventReroute) HTTPRequest {
	body := map[string]any{"to": b.To}
	if b.Workspace != "" {
		body["workspace"] = b.Workspace
	}
	if b.Force {
		body["force"] = true
	}
	if b.Ignore {
		body["ignore"] = true
	}
	return HTTPRequest{Method: "POST", Path: "/v1/events/" + url.PathEscape(id) + "/reroute", Body: body}
}

// BuildConversationsListPath builds GET /v1/conversations?workspace=&channel=&cursor=&q=&limit=&archived=.
func BuildConversationsListPath(workspace, channel, operator, cursor, q string, limit int, archived bool) string {
	kv := map[string]string{"workspace": workspace, "channel": channel, "operator": operator, "cursor": cursor, "q": q}
	if archived {
		kv["archived"] = "true"
	}
	if limit > 0 {
		kv["limit"] = strconv.Itoa(limit)
	}
	return withQuery("/v1/conversations", kv)
}

// BuildConversationGet builds GET /v1/conversations/{id}.
func BuildConversationGet(id string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/conversations/" + url.PathEscape(id)}
}

// BuildConversationActivity builds GET /v1/conversations/{id}/activity.
func BuildConversationActivity(id string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/conversations/" + url.PathEscape(id) + "/activity"}
}

// BuildConversationCreate builds POST /v1/conversations.
func BuildConversationCreate(workspace, title, originChannel, connector, room, operator, model, effort string, power bool) HTTPRequest {
	var activate map[string]string
	if connector != "" && room != "" {
		activate = map[string]string{"connector": connector, "room": room}
	}
	return HTTPRequest{Method: "POST", Path: "/v1/conversations", Body: struct {
		Workspace     string            `json:"workspace"`
		OriginChannel string            `json:"origin_channel"`
		Title         string            `json:"title,omitempty"`
		Activate      map[string]string `json:"activate,omitempty"`
		Operator      string            `json:"operator,omitempty"`
		Model         string            `json:"model,omitempty"`
		Effort        string            `json:"effort,omitempty"`
		Power         bool              `json:"power,omitempty"`
	}{workspace, originChannel, title, activate, operator, model, effort, power}}
}

// BuildAgentConversationsPath builds the filtered agent conversation list.
func BuildAgentConversationsPath(workspace, agent string) string {
	return "/v1/workspaces/" + url.PathEscape(workspace) + "/agents/" +
		url.PathEscape(agent) + "/conversations"
}

// ConversationPatch is the body of a thread change. A nil field is left
// alone; a pointer to "" clears the title or the summary.
type ConversationPatch struct {
	Title    *string `json:"title,omitempty"`
	Summary  *string `json:"summary,omitempty"`
	Power    *bool   `json:"power,omitempty"`
	Revision int64   `json:"revision,omitempty"`
	Pinned   *bool   `json:"pinned,omitempty"`
	Archived *bool   `json:"archived,omitempty"`
	Unread   *bool   `json:"unread,omitempty"`
	// Add and Remove name the people that the thread is shared with.
	Add    []string `json:"-"`
	Remove []string `json:"-"`
}

// BuildConversationPatch builds PATCH /v1/conversations/{id}.
func BuildConversationPatch(id string, p ConversationPatch) HTTPRequest {
	p.Revision = max(p.Revision, 0)
	body := struct {
		ConversationPatch
		People map[string][]string `json:"people,omitempty"`
	}{ConversationPatch: p}
	if len(p.Add)+len(p.Remove) > 0 {
		body.People = map[string][]string{"add": p.Add, "remove": p.Remove}
	}
	return HTTPRequest{Method: "PATCH", Path: "/v1/conversations/" + url.PathEscape(id), Body: body}
}

// BuildConversationMessagesPath builds GET /v1/conversations/{id}/messages.
// latest asks for the newest rows.
func BuildConversationMessagesPath(id, cursor string, limit int, latest bool) string {
	q := map[string]string{"cursor": cursor}
	if limit > 0 {
		q["limit"] = strconv.Itoa(limit)
	}
	if latest {
		q["latest"] = "true"
	}
	return withQuery("/v1/conversations/"+url.PathEscape(id)+"/messages", q)
}

// BuildConversationMediaPath builds GET /v1/conversations/{id}/messages/{message}/media/{media}.
func BuildConversationMediaPath(id, message, media string) string {
	return "/v1/conversations/" + url.PathEscape(id) + "/messages/" + url.PathEscape(message) + "/media/" + url.PathEscape(media)
}

// BuildConversationReact builds PUT .../messages/{message}/reaction.
func BuildConversationReact(id, message, emoji string) HTTPRequest {
	return HTTPRequest{Method: "PUT", Path: conversationReactionPath(id, message), Body: map[string]any{"emoji": emoji}}
}

// BuildConversationUnreact builds DELETE .../messages/{message}/reaction.
func BuildConversationUnreact(id, message string) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: conversationReactionPath(id, message)}
}

// BuildConversationSend builds POST /v1/conversations/{id}/messages.
func BuildConversationSend(id, text, connector, room, idempotencyKey string) HTTPRequest {
	body := map[string]any{"text": text, "connector": connector, "room": room}
	if idempotencyKey != "" {
		body["idempotency_key"] = idempotencyKey
	}
	return HTTPRequest{
		Method: "POST",
		Path:   "/v1/conversations/" + url.PathEscape(id) + "/messages",
		Body:   body,
	}
}

// BuildConversationView builds GET /v1/conversations/{id}/view.
func BuildConversationView(id string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/conversations/" + url.PathEscape(id) + "/view"}
}

// BuildConversationAct builds POST /v1/conversations/{id}/view/actions.
func BuildConversationAct(id, name string, input any) HTTPRequest {
	return HTTPRequest{
		Method: "POST",
		Path:   "/v1/conversations/" + url.PathEscape(id) + "/view/actions",
		Body:   map[string]any{"name": name, "input": input},
	}
}

// BuildConversationDelete builds DELETE /v1/conversations/{id}. It closes the
// assistant process and deletes the conversation with its messages, events,
// and session row. confirm rides the shared destructive gate.
func BuildConversationDelete(id string, confirm bool) HTTPRequest {
	return HTTPRequest{
		Method: "DELETE",
		Path:   withQuery("/v1/conversations/"+url.PathEscape(id), confirmQ(confirm)),
	}
}

// BuildConversationEventsPath builds GET /v1/conversations/{id}/events.
// after is the last seq seen; follow=1 streams live events as SSE and must
// not be used by a one-shot caller.
func BuildConversationEventsPath(id string, after int64, limit int, follow bool) string {
	q := map[string]string{}
	if after > 0 {
		q["after"] = strconv.FormatInt(after, 10)
	}
	if limit > 0 {
		q["limit"] = strconv.Itoa(limit)
	}
	if follow {
		q["follow"] = "1"
	}
	return withQuery("/v1/conversations/"+url.PathEscape(id)+"/events", q)
}

// BuildConversationInterrupt builds POST /v1/conversations/{id}/interrupt.
func BuildConversationInterrupt(id string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/conversations/" + url.PathEscape(id) + "/interrupt"}
}

// BuildConversationReadNow builds POST /v1/conversations/{id}/read-now.
func BuildConversationReadNow(id string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/conversations/" + url.PathEscape(id) + "/read-now"}
}

// BuildConversationClose builds POST /v1/conversations/{id}/close. The
// conversation stays; the process goes.
func BuildConversationClose(id string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/conversations/" + url.PathEscape(id) + "/close"}
}

// BuildAgentDraft builds POST /v1/agent-drafts.
func BuildAgentDraft(workspace, description string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/agent-drafts", Body: map[string]any{"workspace": workspace, "description": description}}
}

// BuildDraftGet builds GET /v1/drafts/{id}.
func BuildDraftGet(id string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/drafts/" + url.PathEscape(id)}
}

// BuildJobDraft builds POST /v1/conversations/{id}/job-draft.
func BuildJobDraft(conversation, cadence string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/conversations/" + url.PathEscape(conversation) + "/job-draft", Body: map[string]any{"cadence": cadence}}
}

// BuildDraftAccept builds POST /v1/agent-drafts/{id}/accept or
// /v1/job-drafts/{id}/accept. A nil proposal keeps the stored one.
func BuildDraftAccept(kind, id string, proposal any) HTTPRequest {
	body := map[string]any{}
	if proposal != nil {
		body["proposal"] = proposal
	}
	return HTTPRequest{Method: "POST", Path: "/v1/" + kind + "-drafts/" + url.PathEscape(id) + "/accept", Body: body}
}

// BuildConversationPermission builds POST /v1/conversations/{id}/permissions/{pid}.
// decision is allow_once|allow_session|deny.
func BuildConversationPermission(id, permissionID, decision, message string) HTTPRequest {
	body := map[string]any{"decision": decision}
	if message != "" {
		body["message"] = message
	}
	return HTTPRequest{
		Method: "POST",
		Path:   "/v1/conversations/" + url.PathEscape(id) + "/permissions/" + url.PathEscape(permissionID),
		Body:   body,
	}
}

// BuildConversationOutboxPath builds GET /v1/conversations/{id}/outbox.
func BuildConversationOutboxPath(id string) string {
	return "/v1/conversations/" + url.PathEscape(id) + "/outbox"
}

// BuildConversationOutboxRetry builds POST /v1/conversations/{id}/outbox/{row}/retry.
func BuildConversationOutboxRetry(id, row string) HTTPRequest {
	return HTTPRequest{
		Method: "POST",
		Path:   "/v1/conversations/" + url.PathEscape(id) + "/outbox/" + url.PathEscape(row) + "/retry",
	}
}

// BuildPointerGet builds GET /v1/channel-pointers/{connector}/{room}?workspace=&thread=.
// Pointers are workspace-scoped, so the caller names the workspace.
func BuildPointerGet(connector, room, thread, workspace string) HTTPRequest {
	return HTTPRequest{
		Method: "GET",
		Path: withQuery("/v1/channel-pointers/"+url.PathEscape(connector)+"/"+url.PathEscape(room),
			map[string]string{"workspace": workspace, "thread": thread}),
	}
}

// BuildPointerPut builds PUT /v1/channel-pointers/{connector}/{room}.
func BuildPointerPut(connector, room, thread, conversationID string) HTTPRequest {
	body := map[string]any{"conversation_id": conversationID}
	if thread != "" {
		body["thread"] = thread
	}
	return HTTPRequest{
		Method: "PUT",
		Path:   "/v1/channel-pointers/" + url.PathEscape(connector) + "/" + url.PathEscape(room),
		Body:   body,
	}
}

// BuildApprovalsListPath builds GET /v1/approvals?cursor=&limit=&state=.
func BuildApprovalsListPath(cursor string, limit int, state string) string {
	return withQuery(listQuery("/v1/approvals", cursor, limit), map[string]string{"state": state})
}

// BuildServiceShutdown builds POST /v1/system/shutdown.
func BuildServiceShutdown(confirm bool) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: withQuery("/v1/system/shutdown", confirmQ(confirm))}
}

// BuildSystemRestart builds POST /v1/system/restart.
func BuildSystemRestart(confirm bool) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: withQuery("/v1/system/restart", confirmQ(confirm))}
}

// BuildSpeechPath builds GET /v1/speech.
func BuildSpeechPath() string { return "/v1/speech" }

// BuildSpeechInstall builds POST /v1/speech/install.
func BuildSpeechInstall() HTTPRequest { return HTTPRequest{Method: "POST", Path: "/v1/speech/install"} }

// BuildSpeechRemove builds DELETE /v1/speech.
func BuildSpeechRemove(confirm bool) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: withQuery("/v1/speech", confirmQ(confirm))}
}

// BuildSystemHealthPath builds GET /v1/system/health.
func BuildSystemHealthPath() string {
	return "/v1/system/health"
}

// BuildSystemDoctorPath builds GET /v1/system/doctor.
func BuildSystemDoctorPath() string {
	return "/v1/system/doctor"
}

// BuildSystemConnectionPath builds GET /v1/system/connection.
func BuildSystemConnectionPath() string {
	return "/v1/system/connection"
}

// BuildSystemLogsPath builds GET /v1/system/logs (last 200 daemon log lines).
func BuildSystemLogsPath() string {
	return "/v1/system/logs"
}

// BuildSystemUpdatePath builds GET /v1/system/update (version check).
func BuildSystemUpdatePath() string {
	return "/v1/system/update"
}

// BuildSystemGuidesPath builds GET /v1/system/guides.
func BuildSystemGuidesPath() string {
	return "/v1/system/guides"
}

// BuildSystemGuidePath builds GET /v1/system/guides/{topic}.
func BuildSystemGuidePath(topic string) string {
	return "/v1/system/guides/" + url.PathEscape(topic)
}

// BuildSystemDrain builds POST /v1/system/drain.
func BuildSystemDrain() HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/system/drain"}
}

// BuildSystemUndrain builds POST /v1/system/undrain.
func BuildSystemUndrain() HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/system/undrain"}
}

// BuildNotificationsPath builds GET /v1/system/notifications.
func BuildNotificationsPath() string {
	return "/v1/system/notifications"
}

// BuildNotificationsRequest builds POST /v1/system/notifications/request.
func BuildNotificationsRequest() HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/system/notifications/request"}
}

// BuildSystemOverviewPath builds GET /v1/system/overview. A set workspace
// scopes the inbox counts.
func BuildSystemOverviewPath(workspace string) string {
	return withQuery("/v1/system/overview", map[string]string{"workspace": workspace})
}

// BuildCloudStatusPath builds GET /v1/cloud/status.
func BuildCloudStatusPath() string {
	return "/v1/cloud/status"
}

// BuildMCPClientsPath builds GET /v1/mcp/clients.
func BuildMCPClientsPath() string {
	return "/v1/mcp/clients"
}

// BuildMCPClientAdd builds POST /v1/mcp/clients/{client}/add: write the
// Trebi entry into the settings of one AI app on this machine.
func BuildMCPClientAdd(client string, replace bool) HTTPRequest {
	r := HTTPRequest{Method: "POST", Path: "/v1/mcp/clients/" + url.PathEscape(client) + "/add"}
	if replace {
		r.Body = map[string]any{"replace": true}
	}
	return r
}

// BuildMCPClientRemove builds DELETE /v1/mcp/clients/{client}: take the entry
// that Trebi made out of the settings of one AI app.
func BuildMCPClientRemove(client string) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: "/v1/mcp/clients/" + url.PathEscape(client)}
}

// BuildCloudAddressesPath builds GET /v1/cloud/addresses. The rows are
// masked unless reveal is set.
func BuildCloudAddressesPath(reveal bool) string {
	q := map[string]string{}
	if reveal {
		q["reveal"] = "1"
	}
	return withQuery("/v1/cloud/addresses", q)
}

// BuildCloudLink builds POST /v1/cloud/link: exchange the enrollment code
// from the account page for a device identity.
func BuildCloudLink(enrollToken, name string) HTTPRequest {
	body := map[string]any{"enrollment_token": enrollToken}
	if name != "" {
		body["name"] = name
	}
	return HTTPRequest{Method: "POST", Path: "/v1/cloud/link", Body: body}
}

// BuildCloudLinkRequest builds POST /v1/cloud/link-request: link this
// machine by email. An empty name lets the daemon pick the machine name.
func BuildCloudLinkRequest(email, name string) HTTPRequest {
	body := map[string]any{"email": email}
	if name != "" {
		body["name"] = name
	}
	return HTTPRequest{Method: "POST", Path: "/v1/cloud/link-request", Body: body}
}

// BuildCloudLinkResend builds POST /v1/cloud/link-request/resend.
func BuildCloudLinkResend() HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/cloud/link-request/resend"}
}

// BuildCloudLinkCancel builds DELETE /v1/cloud/link-request.
func BuildCloudLinkCancel() HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: "/v1/cloud/link-request"}
}

// BuildCloudUnlink builds DELETE /v1/cloud/link.
func BuildCloudUnlink(confirm bool) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: withQuery("/v1/cloud/link", confirmQ(confirm))}
}

// BuildHooksPath builds GET /v1/hooks. The URLs are masked unless reveal
// is set: the token is the URL, so it is a weak credential.
func BuildHooksPath(reveal bool) string {
	q := map[string]string{}
	if reveal {
		q["reveal"] = "1"
	}
	return withQuery("/v1/hooks", q)
}

// BuildHookCreate builds POST /v1/hooks: mint one hosted webhook and get
// its URL back once.
func BuildHookCreate(workspace, label string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/hooks",
		Body: map[string]any{"workspace_id": workspace, "label": label}}
}

// BuildHookDelete builds DELETE /v1/hooks/{id}.
func BuildHookDelete(id string, confirm bool) HTTPRequest {
	return HTTPRequest{Method: "DELETE",
		Path: withQuery("/v1/hooks/"+url.PathEscape(id), confirmQ(confirm))}
}

// MobilePair holds the optional pairing values. Zero means the default.
// Person names who uses the phone; a link for another machine leaves it.
type MobilePair struct {
	Name   string `json:"name,omitempty"`
	Person string `json:"person,omitempty"`
	TTL    string `json:"ttl,omitempty"` // Go duration, for example 10m
	Uses   int    `json:"uses,omitempty"`
	// Confirm is for a caller that asked the user first.
	Confirm bool `json:"-"`
}

// BuildMobilePair builds POST /v1/mobile/pairings.
func BuildMobilePair(p MobilePair) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: withQuery("/v1/mobile/pairings", confirmQ(p.Confirm)), Body: p}
}

// BuildMobilePairCancel builds DELETE /v1/mobile/pairings/{id}.
func BuildMobilePairCancel(id string) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: "/v1/mobile/pairings/" + url.PathEscape(id)}
}

// MobileApprove is what an admin chooses for a waiting device. Confirm is for
// a caller that asked the user first.
type MobileApprove struct {
	Person  string
	Scope   string
	Name    string
	Confirm bool
}

// BuildMobilePending builds GET /v1/mobile/pairings/pending.
func BuildMobilePending() HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/mobile/pairings/pending"}
}

// BuildMobileApprove builds POST /v1/mobile/pairings/pending/{id}/approve.
func BuildMobileApprove(id string, a MobileApprove) HTTPRequest {
	body := map[string]any{}
	if a.Person != "" {
		body["person"] = a.Person
	}
	if a.Scope != "" {
		body["scope"] = a.Scope
	}
	if a.Name != "" {
		body["name"] = a.Name
	}
	return HTTPRequest{Method: "POST", Path: withQuery("/v1/mobile/pairings/pending/"+url.PathEscape(id)+"/approve", confirmQ(a.Confirm)), Body: body}
}

// BuildMobileDeny builds POST /v1/mobile/pairings/pending/{id}/deny.
func BuildMobileDeny(id string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/mobile/pairings/pending/" + url.PathEscape(id) + "/deny"}
}

// BuildMachinesPath builds GET /v1/machines.
func BuildMachinesPath() string { return "/v1/machines" }

// BuildMachineGet builds GET /v1/machines/{id}. The id "self" is this machine.
func BuildMachineGet(id string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/machines/" + url.PathEscape(id)}
}

// BuildMachineLink builds POST /v1/machines/{id}/link: connect to that
// machine with the pairing link that it made.
func BuildMachineLink(id, link string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/machines/" + url.PathEscape(id) + "/link", Body: map[string]any{"link": link}}
}

// BuildMachineUnlink builds DELETE /v1/machines/{id}/link.
func BuildMachineUnlink(id string, confirm bool) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: withQuery("/v1/machines/"+url.PathEscape(id)+"/link", confirmQ(confirm))}
}

// BuildMachineSessions builds GET /v1/machines/{id}/sessions: the agent
// sessions that started outside Trebi.
func BuildMachineSessions(id string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/machines/" + url.PathEscape(id) + "/sessions"}
}

// BuildMachineSession builds GET /v1/machines/{id}/sessions/{session}.
func BuildMachineSession(id, session string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/machines/" + url.PathEscape(id) + "/sessions/" + url.PathEscape(session)}
}

// BuildToolsPath builds GET /v1/tools.
func BuildToolsPath() string { return "/v1/tools" }

// BuildToolsUsedPath builds GET /v1/tools/used. An empty workspace reads
// each workspace; an empty since is 30 days.
func BuildToolsUsedPath(workspace, since string) string {
	kv := workspaceQ(workspace)
	if since != "" {
		kv = mergeQ(kv, map[string]string{"since": since})
	}
	return withQuery("/v1/tools/used", kv)
}

// BuildWorkspaceUsagePath builds GET /v1/workspaces/{id}/usage. An empty
// since is 30 days.
func BuildWorkspaceUsagePath(id, since string) string {
	var kv map[string]string
	if since != "" {
		kv = map[string]string{"since": since}
	}
	return withQuery("/v1/workspaces/"+url.PathEscape(id)+"/usage", kv)
}

// BuildToolGet builds GET /v1/tools/{name}.
func BuildToolGet(name string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/tools/" + url.PathEscape(name)}
}

// ToolAddBody is the body of POST /v1/tools.
type ToolAddBody struct {
	Name      string `json:"name"`
	From      string `json:"from,omitempty"`
	Workspace string `json:"workspace,omitempty"`
}

// BuildToolAdd builds POST /v1/tools.
func BuildToolAdd(b ToolAddBody) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/tools", Body: b}
}

// BuildToolRemove builds DELETE /v1/tools/{name}.
func BuildToolRemove(name string) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: "/v1/tools/" + url.PathEscape(name)}
}

// BuildToolPin builds POST /v1/tools/{name}/pin.
func BuildToolPin(name string, keep bool) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/tools/" + url.PathEscape(name) + "/pin", Body: map[string]any{"keep": keep}}
}

// BuildToolSync builds POST /v1/tools/sync. An empty workspace syncs all.
func BuildToolSync(workspace string) HTTPRequest {
	body := map[string]any{}
	if workspace != "" {
		body["workspace"] = workspace
	}
	return HTTPRequest{Method: "POST", Path: "/v1/tools/sync", Body: body}
}

// ToolImportBody is the body of POST /v1/tools/import.
type ToolImportBody struct {
	From      []string `json:"from,omitempty"`
	UsedSince string   `json:"used_since,omitempty"`
	Select    []string `json:"select,omitempty"`
	DryRun    bool     `json:"dry_run,omitempty"`
}

// BuildToolImport builds POST /v1/tools/import.
func BuildToolImport(b ToolImportBody) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/tools/import", Body: b}
}

// BuildToolHooks builds GET /v1/tools/hooks.
func BuildToolHooks() HTTPRequest { return HTTPRequest{Method: "GET", Path: "/v1/tools/hooks"} }

// BuildToolHooksSet builds PUT /v1/tools/hooks.
func BuildToolHooksSet(on bool) HTTPRequest {
	return HTTPRequest{Method: "PUT", Path: "/v1/tools/hooks", Body: map[string]any{"on": on}}
}

// BuildToolInstructionsScan builds POST /v1/tools/instructions/scan.
func BuildToolInstructionsScan(root string, fix, confirm, dry bool) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/tools/instructions/scan", Body: struct {
		Root    string `json:"root,omitempty"`
		Fix     bool   `json:"fix,omitempty"`
		Confirm bool   `json:"confirm,omitempty"`
		DryRun  bool   `json:"dry_run,omitempty"`
	}{root, fix, confirm, dry}}
}

// BuildWorkspaceTools builds GET /v1/workspaces/{id}/tools.
func BuildWorkspaceTools(ws string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/workspaces/" + url.PathEscape(ws) + "/tools"}
}

// BuildWorkspaceToolAdd builds POST /v1/workspaces/{id}/tools.
func BuildWorkspaceToolAdd(ws, name string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/workspaces/" + url.PathEscape(ws) + "/tools", Body: map[string]any{"name": name}}
}

// BuildWorkspaceToolRemove builds DELETE /v1/workspaces/{id}/tools/{name}.
func BuildWorkspaceToolRemove(ws, name string) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: "/v1/workspaces/" + url.PathEscape(ws) + "/tools/" + url.PathEscape(name)}
}

// BuildAgentTools builds GET /v1/workspaces/{id}/agents/{agent}/tools.
func BuildAgentTools(ws, agent string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: BuildAgentGetPath(ws, agent) + "/tools"}
}

// BuildAgentToolAdd builds POST /v1/workspaces/{id}/agents/{agent}/tools.
func BuildAgentToolAdd(ws, agent string, b ToolAddBody) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: BuildAgentGetPath(ws, agent) + "/tools", Body: b}
}

// BuildAgentToolRemove builds DELETE /v1/workspaces/{id}/agents/{agent}/tools/{name}.
func BuildAgentToolRemove(ws, agent, name string) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: BuildAgentGetPath(ws, agent) + "/tools/" + url.PathEscape(name)}
}

// BuildToolAsk builds POST /v1/tools/asks/{id}/{verb}: add, check, or dismiss.
func BuildToolAsk(id, verb string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/tools/asks/" + url.PathEscape(id) + "/" + url.PathEscape(verb)}
}

// BuildToolLogin builds POST /v1/tools/{name}/login.
func BuildToolLogin(name string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/tools/" + url.PathEscape(name) + "/login"}
}

// BuildToolLogout builds POST /v1/tools/{name}/logout.
func BuildToolLogout(name string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/tools/" + url.PathEscape(name) + "/logout"}
}

// BuildToolEnvSet builds PUT /v1/tools/{name}/env/{key}.
func BuildToolEnvSet(name, key, value string) HTTPRequest {
	return HTTPRequest{Method: "PUT", Path: "/v1/tools/" + url.PathEscape(name) + "/env/" + url.PathEscape(key), Body: map[string]any{"value": value}}
}

// BuildToolEnvRemove builds DELETE /v1/tools/{name}/env/{key}.
func BuildToolEnvRemove(name, key string) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: "/v1/tools/" + url.PathEscape(name) + "/env/" + url.PathEscape(key)}
}

// BuildToolItems builds GET /v1/tool-items. refresh reads each file again.
func BuildToolItems(refresh bool) HTTPRequest {
	var q map[string]string
	if refresh {
		q = map[string]string{"refresh": "1"}
	}
	return HTTPRequest{Method: "GET", Path: withQuery("/v1/tool-items", q)}
}

// BuildToolItemsSet builds PATCH /v1/tool-items. changes is a list of
// {id, on, harness, exceptions}.
func BuildToolItemsSet(changes any) HTTPRequest {
	return HTTPRequest{Method: "PATCH", Path: "/v1/tool-items", Body: map[string]any{"changes": changes}}
}

// BuildToolItemAdd builds POST /v1/tool-items.
func BuildToolItemAdd(kind, name, source string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/tool-items", Body: map[string]any{"kind": kind, "name": name, "source": source}}
}

// BuildToolItemsPreview builds GET /v1/tool-items/preview.
func BuildToolItemsPreview(harness string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: withQuery("/v1/tool-items/preview", map[string]string{"harness": harness})}
}

// BuildToolItemsSeen builds POST /v1/tool-items/seen.
func BuildToolItemsSeen(reviewed bool) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/tool-items/seen", Body: map[string]any{"reviewed": reviewed}}
}

// BuildToolItem builds GET /v1/tool-items/{id}.
func BuildToolItem(id string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: toolItemPath(id)}
}

// BuildToolItemEdit builds PUT /v1/tool-items/{id}/text. hash is the hash of
// the text that the caller read.
func BuildToolItemEdit(id, text, hash string) HTTPRequest {
	return HTTPRequest{Method: "PUT", Path: toolItemPath(id) + "/text", Body: map[string]any{"text": text, "hash": hash}}
}

// BuildToolItemRemove builds DELETE /v1/tool-items/{id}.
func BuildToolItemRemove(id string, confirm bool) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: withQuery(toolItemPath(id), confirmQ(confirm))}
}

// BuildToolItemCopy builds POST /v1/tool-items/{id}/copy. An empty name gives
// "X (copy)".
func BuildToolItemCopy(id, name string) HTTPRequest {
	body := map[string]any{}
	if name != "" {
		body["name"] = name
	}
	return HTTPRequest{Method: "POST", Path: toolItemPath(id) + "/copy", Body: body}
}

// BuildToolItemLogin builds POST /v1/tool-items/{id}/login.
func BuildToolItemLogin(id string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: toolItemPath(id) + "/login"}
}

// BuildToolItemLogout builds POST /v1/tool-items/{id}/logout.
func BuildToolItemLogout(id string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: toolItemPath(id) + "/logout"}
}

// BuildMobileClientsPath builds GET /v1/mobile/clients.
func BuildMobileClientsPath() string { return "/v1/mobile/clients" }

// BuildMobileLogPath builds GET /v1/mobile/clients/{id}/log. Lines 0 is the
// default of the daemon.
func BuildMobileLogPath(id string, lines int) string {
	q := map[string]string{}
	if lines != 0 {
		q["lines"] = strconv.Itoa(lines)
	}
	return withQuery("/v1/mobile/clients/"+url.PathEscape(id)+"/log", q)
}

// BuildMobileUpdate builds PATCH /v1/mobile/clients/{id}. A nil field stays.
func BuildMobileUpdate(id string, name, scope, person *string, confirm bool) HTTPRequest {
	body := map[string]any{}
	if name != nil {
		body["name"] = *name
	}
	if scope != nil {
		body["scope"] = *scope
	}
	if person != nil {
		body["person"] = *person
	}
	return HTTPRequest{Method: "PATCH", Path: withQuery("/v1/mobile/clients/"+url.PathEscape(id), confirmQ(confirm)), Body: body}
}

// BuildMobileRemove builds DELETE /v1/mobile/clients/{id}.
func BuildMobileRemove(id string, confirm bool) HTTPRequest {
	return HTTPRequest{Method: "DELETE",
		Path: withQuery("/v1/mobile/clients/"+url.PathEscape(id), confirmQ(confirm))}
}

// BuildQueueRequeue builds POST /v1/queue/{id}/requeue.
func BuildQueueRequeue(id string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/queue/" + url.PathEscape(id) + "/requeue"}
}

// BuildQueueCancel builds POST /v1/queue/{id}/cancel.
func BuildQueueCancel(id string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/queue/" + url.PathEscape(id) + "/cancel"}
}

// BuildQueueCancelBulk builds POST /v1/queue/cancel with an id list.
func BuildQueueCancelBulk(ids []string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/queue/cancel", Body: map[string]any{"ids": ids}}
}

// BuildQueueListPath builds GET /v1/queue?status=&cursor=&limit=.
func BuildQueueListPath(status, cursor string, limit int) string {
	kv := map[string]string{"status": status, "cursor": cursor}
	if limit > 0 {
		kv["limit"] = strconv.Itoa(limit)
	}
	return withQuery("/v1/queue", kv)
}

// BuildSchedulesListPath builds GET /v1/schedules?limit=&workspace=&due_before=.
func BuildSchedulesListPath(limit int, workspace, dueBefore string) string {
	return withQuery("/v1/schedules", mergeQ(
		map[string]string{"workspace": workspace, "due_before": dueBefore},
		limitQ(limit)))
}

// BuildConfigValidatePath builds GET /v1/config/validate.
func BuildConfigValidatePath() string { return "/v1/config/validate" }

// BuildConfigSchemaPath builds GET /v1/config/schema.
func BuildConfigSchemaPath() string { return "/v1/config/schema" }

// BuildConfigYAMLPath builds GET /v1/config/yaml.
func BuildConfigYAMLPath() string { return "/v1/config/yaml" }

// BuildConfigValidateDraft builds POST /v1/config/validate. A non-nil yaml
// replaces the file; set and unset change a copy of it.
func BuildConfigValidateDraft(set map[string]any, unset []string, yaml *string) HTTPRequest {
	body := map[string]any{}
	if len(set) > 0 {
		body["set"] = set
	}
	if len(unset) > 0 {
		body["unset"] = unset
	}
	if yaml != nil {
		body["yaml"] = *yaml
	}
	return HTTPRequest{Method: "POST", Path: "/v1/config/validate", Body: body}
}

// SkillList filters GET /v1/skills. EffectiveFor names a job or agent and
// returns the skills its runs get, narrow first.
type SkillList struct {
	Scope        string
	Owner        string
	Workspace    string
	EffectiveFor string
	// Archived is false, true, or all. Empty is false.
	Archived string
	Limit    int
}

// Path builds GET /v1/skills?scope=&owner=&workspace=&effective_for=&archived=&limit=.
func (l SkillList) Path() string {
	return withQuery(listQuery("/v1/skills", "", l.Limit), map[string]string{
		"scope": l.Scope, "owner": l.Owner, "workspace": l.Workspace, "effective_for": l.EffectiveFor, "archived": l.Archived,
	})
}

// BuildConnectorsListPath builds GET /v1/connectors with optional filters.
// A workspace resolves each row with the layer of that workspace.
func BuildConnectorsListPath(limit int, capability, provenance, workspace string) string {
	kv := map[string]string{"capability": capability, "provenance": provenance, "workspace": workspace}
	if limit > 0 {
		kv["limit"] = strconv.Itoa(limit)
	}
	return withQuery("/v1/connectors", kv)
}

// InboxQuery is the filter of GET /v1/inbox. Empty fields stay out.
type InboxQuery struct {
	View, Kind, Workspace, Query, Cursor string
	AlertKind, Connector                 string
	// Person keeps only the items that name the person.
	Person string
	Unread bool
	Limit  int
}

// BuildInboxListPath builds GET /v1/inbox with the filter of q.
func BuildInboxListPath(q InboxQuery) string {
	kv := map[string]string{"view": q.View, "kind": q.Kind, "workspace": q.Workspace, "q": q.Query, "cursor": q.Cursor,
		"alert_kind": q.AlertKind, "connector": q.Connector, "person": q.Person}
	if q.Unread {
		kv["unread"] = "1"
	}
	if q.Limit > 0 {
		kv["limit"] = strconv.Itoa(q.Limit)
	}
	return withQuery("/v1/inbox", kv)
}

// BuildInboxGet builds GET /v1/inbox/{id}.
func BuildInboxGet(id string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/inbox/" + url.PathEscape(id)}
}

// InboxApply is the body of POST /v1/inbox/apply. Set IDs or Filter.
type InboxApply struct {
	Op      string         `json:"op"`
	IDs     []string       `json:"ids,omitempty"`
	Filter  map[string]any `json:"filter"` // an empty map selects all; nil sends null
	Confirm bool           `json:"confirm,omitempty"`
}

// BuildInboxApply builds POST /v1/inbox/apply.
func BuildInboxApply(b InboxApply) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/inbox/apply", Body: b}
}

// BuildAlertsPath builds GET /v1/alerts?since=.
func BuildAlertsPath(since string, limit int) string {
	return withQuery("/v1/alerts", mergeQ(map[string]string{"since": since}, limitQ(limit)))
}

// AskSpec is POST /v1/workspaces/{id}/assistant/messages. The daemon resolves
// or creates the channel conversation, so a client sends no pointer calls.
type AskSpec struct {
	Workspace      string
	Text           string
	Connector      string // defaults to cli server-side
	Room           string // defaults to the workspace id server-side
	IdempotencyKey string
	WaitMS         int      // long-poll for the assistant reply
	Attachments    []string // upload ids or workspace file paths
}

// Build renders the ask as POST /v1/workspaces/{id}/assistant/messages.
func (a AskSpec) Build() HTTPRequest {
	body := map[string]any{"text": a.Text}
	if len(a.Attachments) > 0 {
		body["attachments"] = a.Attachments
	}
	for k, v := range map[string]string{
		"connector":       a.Connector,
		"room":            a.Room,
		"idempotency_key": a.IdempotencyKey,
	} {
		if v != "" {
			body[k] = v
		}
	}
	return HTTPRequest{
		Method: "POST",
		Path: withQuery("/v1/workspaces/"+url.PathEscape(a.Workspace)+"/assistant/messages",
			waitQ(a.WaitMS)),
		Body: body,
	}
}

// AppendExtraPrompt joins the job base prompt with extra text (trebi run -e semantics).
func AppendExtraPrompt(base, extra string) string {
	extra = strings.TrimSpace(extra)
	if extra == "" {
		return base
	}
	base = strings.TrimRight(base, "\n")
	if base == "" {
		return extra
	}
	return base + "\n" + extra
}

// RunsQuery is the filter set of GET /v1/runs. Harness filters runs.harness;
// Model filters tokens_model. Since and Until take RFC3339 or a duration such
// as 24h. Parent keeps the child runs of that run, in start order.
type RunsQuery struct {
	Status       string
	Job          string
	Owner        string
	Workspace    string
	Kind         string
	Cursor       string
	Harness      string
	Model        string
	Conversation string
	EndReason    string
	Reason       string
	Q            string
	Since        string
	Until        string
	// Role filters by the role of the run: test keeps the test runs, all
	// keeps every role. Empty keeps the normal runs only.
	Role   string
	Parent string
	Limit  int
}

// Path renders the query as GET /v1/runs.
func (r RunsQuery) Path() string {
	kv := map[string]string{
		"status":       r.Status,
		"job":          r.Job,
		"owner":        r.Owner,
		"workspace":    r.Workspace,
		"kind":         r.Kind,
		"cursor":       r.Cursor,
		"harness":      r.Harness,
		"model":        r.Model,
		"conversation": r.Conversation,
		"end_reason":   r.EndReason,
		"reason":       r.Reason,
		"q":            r.Q,
		"since":        r.Since,
		"until":        r.Until,
		"parent":       r.Parent,
		"role":         r.Role,
	}
	if r.Limit > 0 {
		kv["limit"] = strconv.Itoa(r.Limit)
	}
	return withQuery("/v1/runs", kv)
}

// MatchConversation reports whether conversation_key contains substr (case-insensitive).
// Empty substr matches all.
func MatchConversation(conversationKey, substr string) bool {
	if substr == "" {
		return true
	}
	return strings.Contains(strings.ToLower(conversationKey), strings.ToLower(substr))
}

// BuildJobsListPath builds GET /v1/jobs?workspace=&q=&harness=&active=.
func BuildJobsListPath(workspace, q, harness, active, archived string) string {
	return withQuery("/v1/jobs", mergeQ(workspaceQ(workspace),
		map[string]string{"q": q, "harness": harness, "active": active, "archived": archived}))
}

// JobSpec is the POST /v1/jobs body. Give Content for full control, or the
// structured fields and let the daemon compose the front matter.
type JobSpec struct {
	Name           string `json:"name"`
	Workspace      string `json:"workspace"`
	Content        string `json:"content"`
	Prompt         string `json:"prompt,omitempty"`
	Harness        string `json:"harness,omitempty"`
	Model          string `json:"model,omitempty"`
	Effort         string `json:"effort,omitempty"`
	Description    string `json:"description,omitempty"`
	Folder         string `json:"folder,omitempty"` // group label under the owner agent
	Cron           string `json:"cron,omitempty"`
	Every          string `json:"every,omitempty"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
	Agent          string `json:"agent,omitempty"` // agent name; the file lands under agents/<agent>/
	Kind           string `json:"kind,omitempty"`  // validate only: job (default) or agent
	// Inputs is the inputs block: a list of input entries in order.
	Inputs []any `json:"inputs,omitempty"`
	// Outputs is the outputs block: the same entries, with no default.
	Outputs []any `json:"outputs,omitempty"`
	// Steps is the steps block: a list of step objects in order. StepJob
	// makes a job that runs steps when Steps is empty.
	Steps   []any `json:"steps,omitzero"`
	StepJob bool  `json:"-"`
}

// Build renders the spec as POST /v1/jobs.
func (j JobSpec) Build() HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/jobs", Body: j.body()}
}

// BuildValidate renders the spec as POST /v1/jobs/validate, which checks the
// definition without writing a job.
func (j JobSpec) BuildValidate() HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/jobs/validate", Body: j.body()}
}

// body sends an empty list of steps only for a step job.
func (j JobSpec) body() JobSpec {
	if len(j.Steps) == 0 {
		j.Steps = nil
		if j.StepJob {
			j.Steps = []any{}
		}
	}
	return j
}

// BuildJobPatch builds PATCH /v1/jobs/{name}?workspace= with a JSON-merge-patch
// of frontmatter scalar fields. ifMatch is sent as If-Match when non-empty.
func BuildJobPatch(name, workspace string, patch map[string]any, ifMatch string) HTTPRequest {
	return HTTPRequest{
		Method:  "PATCH",
		Path:    withQuery("/v1/jobs/"+url.PathEscape(name), workspaceQ(workspace)),
		Body:    patch,
		IfMatch: ifMatch,
	}
}

// BuildJobGetPath builds GET /v1/jobs/{name}?workspace=.
func BuildJobGetPath(name, workspace string) string {
	return withQuery("/v1/jobs/"+url.PathEscape(name), workspaceQ(workspace))
}

// BuildJobValidatePath builds POST /v1/jobs/{name}/validate?workspace=.
func BuildJobValidatePath(name, workspace string) string {
	return withQuery("/v1/jobs/"+url.PathEscape(name)+"/validate", workspaceQ(workspace))
}

// BuildJobUsagePath builds GET /v1/jobs/{name}/usage?workspace=&runs=. runs is
// the count of runs to read; 0 omits it and the daemon reads its default.
func BuildJobUsagePath(name, workspace string, runs int) string {
	kv := workspaceQ(workspace)
	if runs != 0 {
		kv = mergeQ(kv, map[string]string{"runs": strconv.Itoa(runs)})
	}
	return withQuery("/v1/jobs/"+url.PathEscape(name)+"/usage", kv)
}

// BuildJobDelete builds DELETE /v1/jobs/{name}.
func BuildJobDelete(name, workspace, ifMatch string, purge, confirm bool) HTTPRequest {
	kv := mergeQ(workspaceQ(workspace), confirmQ(confirm))
	if purge {
		kv["purge"] = "1"
	}
	return HTTPRequest{
		Method:  "DELETE",
		Path:    withQuery("/v1/jobs/"+url.PathEscape(name), kv),
		IfMatch: ifMatch,
	}
}

// BuildJobPause builds POST pause/unpause.
func BuildJobPause(name, workspace, ifMatch string, pause bool) HTTPRequest {
	op := "unpause"
	if pause {
		op = "pause"
	}
	return HTTPRequest{
		Method:  "POST",
		Path:    withQuery("/v1/jobs/"+url.PathEscape(name)+"/"+op, workspaceQ(workspace)),
		IfMatch: ifMatch,
	}
}

// BuildJobArchive builds POST /v1/jobs/{name}/archive, or unarchive.
func BuildJobArchive(name, workspace, ifMatch string, archive bool) HTTPRequest {
	op := "unarchive"
	if archive {
		op = "archive"
	}
	return HTTPRequest{
		Method:  "POST",
		Path:    withQuery("/v1/jobs/"+url.PathEscape(name)+"/"+op, workspaceQ(workspace)),
		IfMatch: ifMatch,
	}
}

// BuildJobSchedule describes how to apply a schedule value.
// enable/disable → pause endpoints; cron/@every → caller must GET markdown, ApplyScheduleMarkdown, PUT.
type JobSchedulePlan struct {
	Mode string // "pause" | "unpause" | "put_markdown"
	HTTP HTTPRequest
}

// PlanJobSchedule maps enable|disable|cron|@every to an API plan.
// For put_markdown, HTTP is empty — use ApplyScheduleMarkdown + BuildJobPutMarkdown.
func PlanJobSchedule(name, workspace, value string) (JobSchedulePlan, error) {
	v := strings.TrimSpace(value)
	switch v {
	case "enable":
		return JobSchedulePlan{Mode: "unpause", HTTP: BuildJobPause(name, workspace, "", false)}, nil
	case "disable":
		return JobSchedulePlan{Mode: "pause", HTTP: BuildJobPause(name, workspace, "", true)}, nil
	case "":
		return JobSchedulePlan{}, fmt.Errorf("schedule value required (enable|disable|cron|@every …)")
	default:
		return JobSchedulePlan{Mode: "put_markdown"}, nil
	}
}

// BuildJobPutMarkdown builds PUT /v1/jobs/{name} with full markdown body.
func BuildJobPutMarkdown(name, workspace, markdown, ifMatch string) HTTPRequest {
	return HTTPRequest{
		Method:  "PUT",
		Path:    withQuery("/v1/jobs/"+url.PathEscape(name), workspaceQ(workspace)),
		Body:    map[string]any{"markdown": markdown},
		IfMatch: ifMatch,
	}
}

// StepPos is where a step write puts a step in the list: after or before a
// step id, or to first or last of the list, or of the For each step In.
type StepPos struct {
	After, Before, To, In string
}

// Body gives the position as the keys of a step write.
func (p StepPos) Body() map[string]any {
	body := map[string]any{}
	for key, v := range map[string]string{"after": p.After, "before": p.Before, "to": p.To, "in": p.In} {
		if v != "" {
			body[key] = v
		}
	}
	return body
}

// StepWriteOpts are the guards of a write to a step: the hash that the
// file must have, and a note on the change.
type StepWriteOpts struct {
	IfMatch, Note string
}

// BuildJobStepsListPath builds GET /v1/jobs/{name}/steps?workspace=.
func BuildJobStepsListPath(job, workspace string) string {
	return withQuery(stepBase(job)+"/steps", workspaceQ(workspace))
}

// BuildJobStepGetPath builds GET /v1/jobs/{name}/steps/{id}?workspace=.
func BuildJobStepGetPath(job, workspace, step string) string {
	return withQuery(stepBase(job)+"/steps/"+url.PathEscape(step), workspaceQ(workspace))
}

// BuildJobStepAdd builds POST /v1/jobs/{name}/steps with a definition and
// its position.
func BuildJobStepAdd(job, workspace string, def map[string]any, pos StepPos, o StepWriteOpts) HTTPRequest {
	body := pos.Body()
	body["definition"] = def
	if o.Note != "" {
		body["note"] = o.Note
	}
	return HTTPRequest{Method: "POST", Path: withQuery(stepBase(job)+"/steps", workspaceQ(workspace)), Body: body, IfMatch: o.IfMatch}
}

// BuildJobStepSet builds PATCH /v1/jobs/{name}/steps/{id} with the keys to
// change.
func BuildJobStepSet(job, workspace, step string, set map[string]any, o StepWriteOpts) HTTPRequest {
	body := map[string]any{"set": set}
	if o.Note != "" {
		body["note"] = o.Note
	}
	return HTTPRequest{Method: "PATCH", Path: BuildJobStepGetPath(job, workspace, step), Body: body, IfMatch: o.IfMatch}
}

// BuildJobStepRemove builds DELETE /v1/jobs/{name}/steps/{id}. The confirm
// gate and the note go in the query.
func BuildJobStepRemove(job, workspace, step string, confirm bool, o StepWriteOpts) HTTPRequest {
	kv := mergeQ(workspaceQ(workspace), confirmQ(confirm), map[string]string{"note": o.Note})
	return HTTPRequest{Method: "DELETE", Path: withQuery(stepBase(job)+"/steps/"+url.PathEscape(step), kv), IfMatch: o.IfMatch}
}

// BuildJobStepMove builds POST /v1/jobs/{name}/steps/{id}/move.
func BuildJobStepMove(job, workspace, step string, pos StepPos, o StepWriteOpts) HTTPRequest {
	body := pos.Body()
	if o.Note != "" {
		body["note"] = o.Note
	}
	return HTTPRequest{Method: "POST", Path: withQuery(stepBase(job)+"/steps/"+url.PathEscape(step)+"/move", workspaceQ(workspace)), Body: body, IfMatch: o.IfMatch}
}

// BuildJobStepExtract builds POST /v1/jobs/{name}/steps/{id}/extract. to is
// the short name of the new job.
func BuildJobStepExtract(name, step, to, note, ifMatch, workspace string) HTTPRequest {
	body := map[string]any{"to": to}
	if note != "" {
		body["note"] = note
	}
	return HTTPRequest{Method: "POST", Path: withQuery(stepBase(name)+"/steps/"+url.PathEscape(step)+"/extract", workspaceQ(workspace)), Body: body, IfMatch: ifMatch}
}

// BuildJobChangesPath builds GET /v1/jobs/{name}/changes?workspace=&status=&limit=&cursor=.
// An empty status keeps the open changes; "all" keeps each one.
func BuildJobChangesPath(job, workspace, status, cursor string, limit int) string {
	return withQuery(listQuery(stepBase(job)+"/changes", cursor, limit), mergeQ(workspaceQ(workspace), map[string]string{"status": status}))
}

// BuildJobChangeGetPath builds GET /v1/jobs/{name}/changes/{id}?workspace=.
// The id "latest" is the newest open change.
func BuildJobChangeGetPath(job, workspace, change string) string {
	return withQuery(changeBase(job, change), workspaceQ(workspace))
}

// BuildJobChangeKeep builds POST /v1/jobs/{name}/changes/{id}/keep. An empty
// change is "latest".
func BuildJobChangeKeep(job, workspace, change string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: withQuery(changeBase(job, change)+"/keep", workspaceQ(workspace))}
}

// BuildJobChangeUndo builds POST /v1/jobs/{name}/changes/{id}/undo. An empty
// change is "latest".
func BuildJobChangeUndo(job, workspace, change string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: withQuery(changeBase(job, change)+"/undo", workspaceQ(workspace))}
}

// StepTest is the body of POST /v1/jobs/{name}/steps/{id}/test. The inputs
// of the step come from Inputs, from the past run FromRun, or from the
// steps before it with RunEarlier. Item is the item of FromRun for a step of a
// For each step; 0 is the first. Show prints what the step starts with and runs
// nothing. WaitMS waits for the test to end, 60000 at most.
type StepTest struct {
	Inputs     map[string]any `json:"inputs,omitempty"`
	FromRun    string         `json:"from_run,omitempty"`
	Item       int            `json:"item,omitempty"`
	RunEarlier bool           `json:"run_earlier,omitempty"`
	Show       bool           `json:"show,omitempty"`
	WaitMS     int            `json:"wait_ms,omitempty"`
}

// BuildJobStepTest builds POST /v1/jobs/{name}/steps/{id}/test.
func BuildJobStepTest(job, workspace, step string, t StepTest) HTTPRequest {
	t.WaitMS = max(t.WaitMS, 0)
	return HTTPRequest{Method: "POST", Path: withQuery(stepBase(job)+"/steps/"+url.PathEscape(step)+"/test", workspaceQ(workspace)), Body: t}
}

// The types of the output of a step in the CLI form. line is a one-line
// string, text is a string with more than one line, and one-of:a,b,c is a
// string with those choices.
const (
	outputString  = "string"
	outputNumber  = "number"
	outputInteger = "integer"
	outputBoolean = "boolean"
	outputList    = "list"
)

var outputNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`) //nolint:gochecknoglobals // compiled pattern

// ParseStepOutput reads the CLI form of an output, name=type. The result is
// the outputs entry of a step.
func ParseStepOutput(spec string) (map[string]any, error) {
	name, typ, ok := strings.Cut(spec, "=")
	name, typ = strings.TrimSpace(name), strings.TrimSpace(typ)
	if !ok || !outputNameRE.MatchString(name) {
		return nil, fmt.Errorf("output %q: want name=type", spec)
	}
	out := map[string]any{"type": outputString}
	switch {
	case typ == outputString, typ == "line":
	case typ == "text":
		out["format"] = "multiline"
	case typ == outputNumber, typ == outputInteger, typ == outputBoolean, typ == outputList:
		out["type"] = typ
	case strings.HasPrefix(typ, "one-of:"):
		var choices []any
		for _, c := range strings.Split(strings.TrimPrefix(typ, "one-of:"), ",") {
			if c = strings.TrimSpace(c); c == "" {
				return nil, fmt.Errorf("output %q: one-of needs at least one choice", spec)
			}
			choices = append(choices, c)
		}
		out["enum"] = choices
	default:
		return nil, fmt.Errorf("output %q: unknown type %q; use string, number, integer, boolean, list, line, text, or one-of:a,b,c", spec, typ)
	}
	return out, nil
}

// StepSetValue reads one KEY=VALUE of a step set. Empty or null removes the
// key. The attempts and the backoff are numbers; the exit codes are a list
// of numbers; a JSON list or object is that value; each other value is text.
func StepSetValue(key, v string) any {
	if v == "" || v == "null" {
		return nil
	}
	if strings.HasPrefix(v, "[") || strings.HasPrefix(v, "{") {
		var out any
		if json.Unmarshal([]byte(v), &out) == nil {
			return out
		}
	}
	whole := func(s string) (any, bool) {
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f, true
		}
		return nil, false
	}
	switch key {
	case "retry.attempts", "retry.backoff":
		if n, ok := whole(v); ok {
			return n
		}
	case "retry.on_exit", "allow_exit":
		var codes []any
		for _, part := range strings.Split(v, ",") {
			if n, ok := whole(strings.TrimSpace(part)); ok {
				codes = append(codes, n)
			}
		}
		return codes
	}
	return v
}

// ApplyScheduleMarkdown replaces time-based triggers (cron/every) with value.
// value is cron, comma-separated crons, or @every 30m.
func ApplyScheduleMarkdown(markdown, value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", fmt.Errorf("empty schedule")
	}
	fm, body, err := splitFrontmatter(markdown)
	if err != nil {
		return "", err
	}
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(fm), &doc); err != nil {
		return "", fmt.Errorf("parse frontmatter: %w", err)
	}
	if doc == nil {
		doc = map[string]any{}
	}
	// Drop legacy schedule key if present (rejected by trebi parser).
	delete(doc, "schedule")

	kept, err := timeTriggers(value)
	if err != nil {
		return "", err
	}
	if len(kept) == 0 {
		delete(doc, "triggers")
	} else {
		doc["triggers"] = kept
	}
	outFM, err := yaml.Marshal(doc)
	if err != nil {
		return "", err
	}
	return "---\n" + string(outFM) + "---\n" + body, nil
}

// BuildHarnessesListPath builds GET /v1/harnesses.
func BuildHarnessesListPath() string {
	return "/v1/harnesses"
}

// BuildHarnessUsage builds GET /v1/harnesses/usage.
func BuildHarnessUsage() HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/harnesses/usage"}
}

// BuildHarnessUsageRefresh builds POST /v1/harnesses/usage/refresh. An empty
// harness reads each logged-in harness.
func BuildHarnessUsageRefresh(harness string) HTTPRequest {
	req := HTTPRequest{Method: "POST", Path: "/v1/harnesses/usage/refresh"}
	if harness != "" {
		req.Body = map[string]any{"harness": harness}
	}
	return req
}

// BuildHarnessLoginCancel builds DELETE /v1/harnesses/{name}/login.
func BuildHarnessLoginCancel(name string) HTTPRequest {
	return HTTPRequest{
		Method: "DELETE",
		Path:   "/v1/harnesses/" + url.PathEscape(name) + "/login",
	}
}

// BuildHarnessEnsure builds POST /v1/harnesses/{name}/ensure.
func BuildHarnessEnsure(name string) HTTPRequest {
	return HTTPRequest{
		Method: "POST",
		Path:   "/v1/harnesses/" + url.PathEscape(name) + "/ensure",
	}
}

// BuildHarnessAuthGet builds GET /v1/harnesses/{name}/auth.
func BuildHarnessAuthGet(name string, live bool) HTTPRequest {
	path := "/v1/harnesses/" + url.PathEscape(name) + "/auth"
	if live {
		path += "?live=1"
	}
	return HTTPRequest{Method: "GET", Path: path}
}

// BuildHarnessHooks builds GET /v1/harnesses/{name}/hooks, or PUT with on
// set.
func BuildHarnessHooks(name string, on *bool) HTTPRequest {
	path := "/v1/harnesses/" + url.PathEscape(name) + "/hooks"
	if on == nil {
		return HTTPRequest{Method: "GET", Path: path}
	}
	return HTTPRequest{Method: "PUT", Path: path, Body: map[string]any{"on": *on}}
}

// BuildHarnessModels builds GET /v1/harnesses/{name}/models.
func BuildHarnessModels(name string) HTTPRequest {
	return HTTPRequest{
		Method: "GET",
		Path:   "/v1/harnesses/" + url.PathEscape(name) + "/models",
	}
}

// BuildHarnessInstall builds POST /v1/harnesses/{name}/install. An empty
// version installs the newest one.
func BuildHarnessInstall(name, version string) HTTPRequest {
	req := HTTPRequest{Method: "POST", Path: "/v1/harnesses/" + url.PathEscape(name) + "/install"}
	if version != "" {
		req.Body = map[string]any{"version": version}
	}
	return req
}

// BuildHarnessUpdate builds POST /v1/harnesses/{name}/update.
func BuildHarnessUpdate(name string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/harnesses/" + url.PathEscape(name) + "/update"}
}

// BuildPauseHold builds POST /v1/pauses/{id}/hold.
func BuildPauseHold(id string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/pauses/" + url.PathEscape(id) + "/hold"}
}

// BuildHarnessVersionsCheck builds POST /v1/harnesses/{name}/versions/check.
func BuildHarnessVersionsCheck(name string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/harnesses/" + url.PathEscape(name) + "/versions/check"}
}

// BuildHarnessPatch builds PATCH /v1/harnesses/{name}. body holds any of
// enabled, auth_mode, model, effort, updates, version, compat, label, env,
// service, pause_at, and backup.
func BuildHarnessPatch(name string, body map[string]any) HTTPRequest {
	return HTTPRequest{
		Method: "PATCH",
		Path:   "/v1/harnesses/" + url.PathEscape(name),
		Body:   body,
	}
}

// BuildHarnessCreate builds POST /v1/harnesses. body holds name, base, and
// any of label, auth_mode, model, effort, env, and service.
func BuildHarnessCreate(body map[string]any) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/harnesses", Body: body}
}

// BuildHarnessDelete builds DELETE /v1/harnesses/{name}. moveTo names the
// harness that gets the jobs of the removed one.
func BuildHarnessDelete(name, moveTo string) HTTPRequest {
	path := "/v1/harnesses/" + url.PathEscape(name)
	if moveTo != "" {
		path += "?move_to=" + url.QueryEscape(moveTo)
	}
	return HTTPRequest{Method: "DELETE", Path: path}
}

func harnessFilePath(name, key string) string {
	return "/v1/harnesses/" + url.PathEscape(name) + "/files/" + url.PathEscape(key)
}

// BuildHarnessFiles builds GET /v1/harnesses/{name}/files.
func BuildHarnessFiles(name string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/harnesses/" + url.PathEscape(name) + "/files"}
}

// BuildHarnessFileRead builds GET /v1/harnesses/{name}/files/{key}. side is
// user, trebi, or empty (the side that a run uses).
func BuildHarnessFileRead(name, key, side string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: withQuery(harnessFilePath(name, key), map[string]string{"side": side})}
}

// BuildHarnessFileOwn builds POST /v1/harnesses/{name}/files/{key}/own.
func BuildHarnessFileOwn(name, key, start string) HTTPRequest {
	body := map[string]any{}
	if start != "" {
		body["start"] = start
	}
	return HTTPRequest{Method: "POST", Path: harnessFilePath(name, key) + "/own", Body: body}
}

// BuildHarnessFileWrite builds PUT /v1/harnesses/{name}/files/{key}.
func BuildHarnessFileWrite(name, key, content, ifMatch string) HTTPRequest {
	return HTTPRequest{Method: "PUT", Path: harnessFilePath(name, key), Body: map[string]any{"content": content}, IfMatch: ifMatch}
}

// BuildHarnessFileReset builds DELETE /v1/harnesses/{name}/files/{key}/own.
func BuildHarnessFileReset(name, key string, confirm bool) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: withQuery(harnessFilePath(name, key)+"/own", confirmQ(confirm))}
}

// BuildHarnessLogout builds POST /v1/harnesses/{name}/logout.
func BuildHarnessLogout(name, mode string, confirm bool) HTTPRequest {
	body := map[string]any{"confirm": confirm}
	if mode != "" {
		body["mode"] = mode
	}
	return HTTPRequest{
		Method: "POST",
		Path:   "/v1/harnesses/" + url.PathEscape(name) + "/logout",
		Body:   body,
	}
}

// BuildHarnessLoginStart builds POST /v1/harnesses/{name}/login (interactive).
// provider is for OpenCode only.
func BuildHarnessLoginStart(name, mode, provider string) HTTPRequest {
	body := map[string]any{}
	if mode != "" {
		body["mode"] = mode
	}
	if provider != "" {
		body["provider"] = provider
	}
	return HTTPRequest{
		Method: "POST",
		Path:   "/v1/harnesses/" + url.PathEscape(name) + "/login",
		Body:   body,
	}
}

// BuildHarnessLoginToken builds POST /v1/harnesses/{name}/login with an API
// key. provider is for OpenCode only.
func BuildHarnessLoginToken(name, token, provider string) HTTPRequest {
	body := map[string]any{"token": token}
	if provider != "" {
		body["provider"] = provider
	}
	return HTTPRequest{
		Method: "POST",
		Path:   "/v1/harnesses/" + url.PathEscape(name) + "/login",
		Body:   body,
	}
}

// BuildHarnessProviders builds GET /v1/harnesses/{name}/providers.
func BuildHarnessProviders(name string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/harnesses/" + url.PathEscape(name) + "/providers"}
}

// BuildHarnessMachineService builds GET /v1/harnesses/{name}/machine-service.
func BuildHarnessMachineService(name string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/harnesses/" + url.PathEscape(name) + "/machine-service"}
}

// BuildHarnessLoginCode builds POST /v1/harnesses/{name}/login with a paste-back code.
func BuildHarnessLoginCode(name, code string) HTTPRequest {
	return HTTPRequest{
		Method: "POST",
		Path:   "/v1/harnesses/" + url.PathEscape(name) + "/login",
		Body:   map[string]any{"code": code},
	}
}

// BuildHarnessLoginGet builds GET /v1/harnesses/{name}/login.
func BuildHarnessLoginGet(name string) HTTPRequest {
	return HTTPRequest{
		Method: "GET",
		Path:   "/v1/harnesses/" + url.PathEscape(name) + "/login",
	}
}

// BuildConnectorGetPath builds GET /v1/connectors/{ref}?workspace=.
func BuildConnectorGetPath(ref, workspace string) string {
	return withQuery("/v1/connectors/"+url.PathEscape(ref), map[string]string{"workspace": workspace})
}

// BuildConnectorCreate builds POST /v1/connectors with a connection:
// {type, slug, title, from, version, track, inputs, patch, manifest}.
func BuildConnectorCreate(conn map[string]any) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/connectors", Body: conn}
}

// BuildConnectorRestart builds POST /v1/connectors/{ref}/restart.
func BuildConnectorRestart(c ConnectorRef) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: c.path("/restart", nil)}
}

// ConnectorPatch is the PATCH /v1/connectors/{ref} body. A nil field
// stays. Patch and Manifest are a JSON object, or raw "null" to clear.
type ConnectorPatch struct {
	Ref      string            `json:"-"`
	Slug     *string           `json:"slug,omitempty"`
	Title    *string           `json:"title,omitempty"`
	Version  *string           `json:"version,omitempty"`
	Track    *string           `json:"track,omitempty"`
	Login    *string           `json:"login,omitempty"`
	Inputs   map[string]string `json:"inputs,omitzero"` // nil leaves the stored inputs
	Patch    json.RawMessage   `json:"patch,omitzero"`
	Manifest json.RawMessage   `json:"manifest,omitzero"`
	Scope    []string          `json:"scope,omitzero"`   // nil leaves the scope; ["global"] or workspace names or ids
	Receive  map[string]any    `json:"receive,omitzero"` // nil leaves the events to receive; {mode, types, other}
}

// ConnectorOAuthSet is the PATCH /v1/connectors/{ref}/oauth body. A nil
// field stays. ClientSecretName names a stored secret that holds the
// secret of the own app.
type ConnectorOAuthSet struct {
	Ref                                  ConnectorRef
	Mode, Return, Registration, ClientID *string
	Scopes                               []string // nil leaves the scopes
	ClientSecret, ClientSecretName       string
}

// Build renders the patch as PATCH /v1/connectors/{ref}.
func (i ConnectorPatch) Build() HTTPRequest {
	return HTTPRequest{Method: "PATCH", Path: "/v1/connectors/" + url.PathEscape(i.Ref), Body: i}
}

// Build renders the change as PATCH /v1/connectors/{ref}/oauth.
func (i ConnectorOAuthSet) Build() HTTPRequest {
	body := map[string]any{}
	for k, v := range map[string]*string{"mode": i.Mode, "return": i.Return, "registration": i.Registration, "client_id": i.ClientID} {
		if v != nil {
			body[k] = *v
		}
	}
	if i.Scopes != nil {
		body["scopes"] = i.Scopes
	}
	if i.ClientSecret != "" {
		body["client_secret"] = i.ClientSecret
	}
	if i.ClientSecretName != "" {
		body["client_secret_name"] = i.ClientSecretName
	}
	return HTTPRequest{Method: "PATCH", Path: i.Ref.path("/oauth", nil), Body: body}
}

// BuildConnectorDelete builds DELETE /v1/connectors/{ref}.
func BuildConnectorDelete(ref string, confirm bool) HTTPRequest {
	return HTTPRequest{
		Method: "DELETE",
		Path:   withQuery("/v1/connectors/"+url.PathEscape(ref), confirmQ(confirm)),
	}
}

// BuildConnectorTest builds POST /v1/connectors/{ref}/test.
func BuildConnectorTest(ref string, event any) HTTPRequest {
	body := map[string]any{}
	if event != nil {
		body["event"] = event
	}
	return HTTPRequest{
		Method: "POST",
		Path:   "/v1/connectors/" + url.PathEscape(ref) + "/test",
		Body:   body,
	}
}

// BuildConnectorLogsPath builds GET /v1/connectors/{ref}/logs.
func BuildConnectorLogsPath(c ConnectorRef, follow bool) string {
	kv := map[string]string{}
	if follow {
		kv["follow"] = "1"
	}
	return c.path("/logs", kv)
}

// BuildConnectorOverrideGet builds GET /v1/workspaces/{id}/connectors/{ref}.
func BuildConnectorOverrideGet(workspace, ref string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: connectorOverridePath(workspace, ref)}
}

// BuildConnectorOverrideSet builds PUT /v1/workspaces/{id}/connectors/{ref}
// with the whole layer: {patch, disabled}.
func BuildConnectorOverrideSet(workspace, ref string, layer map[string]any) HTTPRequest {
	return HTTPRequest{Method: "PUT", Path: connectorOverridePath(workspace, ref), Body: layer}
}

// BuildConnectorOverrideDelete builds DELETE /v1/workspaces/{id}/connectors/{ref}.
func BuildConnectorOverrideDelete(workspace, ref string) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: connectorOverridePath(workspace, ref)}
}

// RoutingPatch is the body of PATCH .../connectors/{ref}/routing. A nil
// field leaves its value alone.
type RoutingPatch struct {
	Mode, Notes, Unsure, NoFit *string
	SureAt                     *float64
	Routes                     []map[string]any // merge by id; no id adds a route
	RemoveRoutes               []string
	Rules                      *[]map[string]any // replaces the list
}

// BuildRoutingListPath builds GET /v1/workspaces/{id}/routing.
func BuildRoutingListPath(workspace string) string {
	return "/v1/workspaces/" + url.PathEscape(workspace) + "/routing"
}

// BuildRoutingPath builds the path of GET and PATCH
// /v1/workspaces/{id}/connectors/{ref}/routing.
func BuildRoutingPath(workspace, connector string) string {
	return connectorOverridePath(workspace, connector) + "/routing"
}

// BuildRoutingGet builds GET /v1/workspaces/{id}/connectors/{ref}/routing.
func BuildRoutingGet(workspace, connector string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: BuildRoutingPath(workspace, connector)}
}

// BuildRoutingSet builds PATCH /v1/workspaces/{id}/connectors/{ref}/routing.
// The daemon checks the values. A stale ifMatch gives a 412 answer.
func BuildRoutingSet(workspace, connector string, p RoutingPatch, ifMatch string) HTTPRequest {
	return HTTPRequest{Method: "PATCH", Path: BuildRoutingPath(workspace, connector), Body: p.body(), IfMatch: ifMatch}
}

// ConnectorRouteTest is the body of POST .../connectors/{ref}/routing/test.
// It names stored events or gives a text. Routing is a draft that replaces
// the stored file for this test only; build it with BuildRoutingPatch.
type ConnectorRouteTest struct {
	EventIDs                  []string
	Text, From, Subject, Room string
	Routing                   map[string]any
}

// BuildConnectorRouteTest builds POST /v1/workspaces/{id}/connectors/{ref}/routing/test.
func BuildConnectorRouteTest(workspace, connector string, t ConnectorRouteTest) HTTPRequest {
	body := map[string]any{}
	if len(t.EventIDs) > 0 {
		body["event_ids"] = t.EventIDs
	}
	for k, v := range map[string]string{"text": t.Text, "from": t.From, "subject": t.Subject, "room": t.Room} {
		if v != "" {
			body[k] = v
		}
	}
	if t.Routing != nil {
		body["routing"] = t.Routing
	}
	return HTTPRequest{Method: "POST", Path: BuildRoutingPath(workspace, connector) + "/test", Body: body}
}

// BuildRoutingPatch builds the body of a routing patch. It refuses a value
// outside the fixed lists, so a caller can fail before the request.
func BuildRoutingPatch(p RoutingPatch) (map[string]any, error) {
	for _, c := range []struct {
		key     string
		v       *string
		allowed []string
	}{
		{"mode", p.Mode, []string{"on", "off"}},
		{"unsure", p.Unsure, []string{"ask", "guess"}},
		{"no_fit", p.NoFit, []string{"drop", "ask"}},
	} {
		if c.v != nil && !slices.Contains(c.allowed, *c.v) {
			return nil, fmt.Errorf("%s %q: use %s", c.key, *c.v, strings.Join(c.allowed, " or "))
		}
	}
	if p.SureAt != nil && (*p.SureAt < 0 || *p.SureAt > 1) {
		return nil, fmt.Errorf("sure_at %v: use a number from 0 to 1", *p.SureAt)
	}
	return p.body(), nil
}

func (p RoutingPatch) body() map[string]any {
	body := map[string]any{}
	for key, v := range map[string]*string{"mode": p.Mode, "notes": p.Notes, "unsure": p.Unsure, "no_fit": p.NoFit} {
		if v != nil {
			body[key] = *v
		}
	}
	if p.SureAt != nil {
		body["sure_at"] = *p.SureAt
	}
	if len(p.Routes) > 0 {
		body["routes"] = p.Routes
	}
	if len(p.RemoveRoutes) > 0 {
		body["remove_routes"] = p.RemoveRoutes
	}
	if p.Rules != nil {
		body["rules"] = *p.Rules
	}
	return body
}

// BuildConnectorLoginMethods builds GET /v1/connectors/{ref}/login/methods.
func BuildConnectorLoginMethods(c ConnectorRef) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: c.path("/login/methods", nil)}
}

// BuildConnectorLogin builds POST /v1/connectors/{ref}/login. An empty
// method picks the first available one.
func BuildConnectorLogin(c ConnectorRef, method string) HTTPRequest {
	body := map[string]any{}
	if method != "" {
		body["method"] = method
	}
	return HTTPRequest{Method: "POST", Path: c.path("/login", nil), Body: body}
}

// BuildConnectorLoginStreamPath builds GET /v1/connectors/{ref}/login/{flow_id}.
func BuildConnectorLoginStreamPath(ref, flowID string) string {
	return "/v1/connectors/" + url.PathEscape(ref) + "/login/" + url.PathEscape(flowID)
}

// BuildConnectorLoginSubmit builds POST /v1/connectors/{ref}/login/{flow_id}.
// A value is a string, or a list of strings for a field with multiple.
func BuildConnectorLoginSubmit(name, flowID string, fields map[string]any) HTTPRequest {
	if fields == nil {
		fields = map[string]any{}
	}
	return HTTPRequest{
		Method: "POST",
		Path:   BuildConnectorLoginStreamPath(name, flowID),
		Body:   map[string]any{"fields": fields},
	}
}

// BuildConnectorLoginCancel builds DELETE /v1/connectors/{ref}/login/{flow_id}.
func BuildConnectorLoginCancel(name, flowID string) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: BuildConnectorLoginStreamPath(name, flowID)}
}

// BuildConnectorLoginStatus builds GET /v1/connectors/{ref}/login/{flow_id}
// as JSON. With wait, the daemon waits up to that many seconds for the end
// of the login.
func BuildConnectorLoginStatus(name, flowID string, wait int) HTTPRequest {
	p := BuildConnectorLoginStreamPath(name, flowID)
	if wait > 0 {
		p += "?wait=" + strconv.Itoa(wait)
	}
	return HTTPRequest{Method: "GET", Path: p}
}

// BuildConnectorOAuthGet builds GET /v1/connectors/{ref}/oauth.
func BuildConnectorOAuthGet(c ConnectorRef) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: c.path("/oauth", nil)}
}

// BuildConnectorLogout builds POST /v1/connectors/{ref}/logout.
func BuildConnectorLogout(c ConnectorRef) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: c.path("/logout", nil), Body: map[string]any{}}
}

// BuildConnectorRoomsPath builds GET /v1/connectors/{ref}/rooms.
func BuildConnectorRoomsPath(c ConnectorRef, q, kind, cursor string, limit int) string {
	kv := map[string]string{"q": q, "kind": kind, "cursor": cursor}
	if limit > 0 {
		kv["limit"] = strconv.Itoa(limit)
	}
	return c.path("/rooms", kv)
}

// BuildConnectorSendersPath builds GET /v1/connectors/{ref}/senders.
func BuildConnectorSendersPath(c ConnectorRef, q string, limit int) string {
	kv := map[string]string{"q": q}
	if limit > 0 {
		kv["limit"] = strconv.Itoa(limit)
	}
	return c.path("/senders", kv)
}

// BuildConnectorDependentsPath builds GET /v1/connectors/{ref}/dependents.
func BuildConnectorDependentsPath(c ConnectorRef) string {
	return c.path("/dependents", nil)
}

// BuildConnectorSubscriptionsPath builds GET /v1/connectors/{ref}/subscriptions.
func BuildConnectorSubscriptionsPath(c ConnectorRef) string {
	return c.path("/subscriptions", nil)
}

// BuildConnectorSubscriptionPath builds /v1/connectors/{ref}/subscriptions/{id}.
func BuildConnectorSubscriptionPath(c ConnectorRef, id string) string {
	return c.path("/subscriptions/"+url.PathEscape(id), nil)
}

// subscriptionBody holds the present values and types. An empty, non-nil
// types list clears the types.
func subscriptionBody(values map[string]any, types []string) map[string]any {
	body := map[string]any{}
	if values != nil {
		body["values"] = values
	}
	if types != nil {
		body["types"] = types
	}
	return body
}

// BuildConnectorSubscribe builds POST /v1/connectors/{ref}/subscriptions.
func BuildConnectorSubscribe(c ConnectorRef, values map[string]any, types []string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: BuildConnectorSubscriptionsPath(c), Body: subscriptionBody(values, types)}
}

// BuildConnectorSubscriptionSet builds PATCH /v1/connectors/{ref}/subscriptions/{id}.
func BuildConnectorSubscriptionSet(c ConnectorRef, id string, values map[string]any, types []string) HTTPRequest {
	return HTTPRequest{Method: "PATCH", Path: BuildConnectorSubscriptionPath(c, id), Body: subscriptionBody(values, types)}
}

// BuildConnectorUnsubscribe builds DELETE /v1/connectors/{ref}/subscriptions/{id}.
func BuildConnectorUnsubscribe(c ConnectorRef, id string) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: BuildConnectorSubscriptionPath(c, id)}
}

// BuildConnectorSubscriptionSubmit builds POST /v1/connectors/{ref}/subscriptions/{id}/submit.
func BuildConnectorSubscriptionSubmit(c ConnectorRef, id string, fields map[string]string) HTTPRequest {
	if fields == nil {
		fields = map[string]string{}
	}
	return HTTPRequest{Method: "POST", Path: BuildConnectorSubscriptionPath(c, id) + "/submit", Body: map[string]any{"fields": fields}}
}

// BuildConnectorSubscriptionsSync builds POST /v1/connectors/{ref}/subscriptions/sync.
func BuildConnectorSubscriptionsSync(c ConnectorRef) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: c.path("/subscriptions/sync", nil), Body: map[string]any{}}
}

// BuildConnectorSubscriptionOptions builds POST /v1/connectors/{ref}/subscriptions/options.
func BuildConnectorSubscriptionOptions(c ConnectorRef, field, q string, values map[string]any, cursor string, limit int) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: c.path("/subscriptions/options", nil), Body: struct {
		Field  string         `json:"field"`
		Q      string         `json:"q,omitempty"`
		Values map[string]any `json:"values,omitzero"`
		Cursor string         `json:"cursor,omitempty"`
		Limit  int            `json:"limit,omitempty"`
	}{field, q, values, cursor, max(limit, 0)}}
}

// BuildConnectorThreadsPath builds GET /v1/connectors/{ref}/rooms/{room}/threads.
func BuildConnectorThreadsPath(c ConnectorRef, room, cursor string, limit int) string {
	kv := map[string]string{"cursor": cursor}
	if limit > 0 {
		kv["limit"] = strconv.Itoa(limit)
	}
	return c.path("/rooms/"+url.PathEscape(room)+"/threads", kv)
}

// BuildConnectorHistoryPath builds GET /v1/connectors/{ref}/rooms/{room}/messages.
func BuildConnectorHistoryPath(c ConnectorRef, room, thread, before string, limit int) string {
	kv := map[string]string{"thread": thread, "before": before}
	if limit > 0 {
		kv["limit"] = strconv.Itoa(limit)
	}
	return c.path("/rooms/"+url.PathEscape(room)+"/messages", kv)
}

// ChannelSendSpec is POST /v1/connectors/{ref}/send: one message through a
// channel connection. Exactly one of Room and Person names the recipient.
type ChannelSendSpec struct {
	Ref                                                ConnectorRef
	Workspace, Room, Person, Thread, Text, Format, Key string
	Attachments                                        []EmailFile
}

// Build renders the spec as POST /v1/connectors/{ref}/send.
func (s ChannelSendSpec) Build() (HTTPRequest, error) {
	switch {
	case s.Room != "" && s.Person != "":
		return HTTPRequest{}, errors.New("use --to or --person, not both")
	case s.Room == "" && s.Person == "":
		return HTTPRequest{}, errors.New("add --to or --person")
	case strings.TrimSpace(s.Text) == "" && len(s.Attachments) == 0:
		return HTTPRequest{}, errors.New("add --text or --attach")
	}
	body := map[string]any{}
	for k, v := range map[string]string{
		"workspace": s.Workspace, "room": s.Room, "person": s.Person, "thread": s.Thread,
		"text": s.Text, "format": s.Format, "key": s.Key,
	} {
		if v != "" {
			body[k] = v
		}
	}
	if len(s.Attachments) > 0 {
		body["attachments"] = s.Attachments
	}
	return HTTPRequest{Method: "POST", Path: s.Ref.path("/send", nil), Body: body}, nil
}

// ChannelRoomSpec is one action on a room of a channel connection: a
// reaction, a new thread, a thread archive, or a file download.
type ChannelRoomSpec struct {
	Ref                                     ConnectorRef
	Workspace, Room, Thread, Message, Emoji string
	Title, Attachment, Path                 string
}

// React builds POST .../rooms/{room}/messages/{message}/reactions.
func (s ChannelRoomSpec) React() (HTTPRequest, error) {
	if s.Room == "" || s.Message == "" || strings.TrimSpace(s.Emoji) == "" {
		return HTTPRequest{}, errors.New("room, message, and emoji are required")
	}
	return s.post("/rooms/"+url.PathEscape(s.Room)+"/messages/"+url.PathEscape(s.Message)+"/reactions", map[string]string{"emoji": s.Emoji}), nil
}

// StartThread builds POST .../rooms/{room}/threads. Message starts the
// thread from that message.
func (s ChannelRoomSpec) StartThread() (HTTPRequest, error) {
	if s.Room == "" {
		return HTTPRequest{}, errors.New("room is required")
	}
	return s.post("/rooms/"+url.PathEscape(s.Room)+"/threads", map[string]string{"title": s.Title, "from_message": s.Message}), nil
}

// ArchiveThread builds POST .../rooms/{room}/threads/{thread}/archive.
func (s ChannelRoomSpec) ArchiveThread() (HTTPRequest, error) {
	if s.Room == "" || s.Thread == "" {
		return HTTPRequest{}, errors.New("room and thread are required")
	}
	return s.post("/rooms/"+url.PathEscape(s.Room)+"/threads/"+url.PathEscape(s.Thread)+"/archive", nil), nil
}

// Download builds POST .../messages/{message}/attachments/{attachment}/download,
// or POST .../messages/{message}/download for the first file of the message.
func (s ChannelRoomSpec) Download() (HTTPRequest, error) {
	if s.Room == "" || s.Message == "" {
		return HTTPRequest{}, errors.New("room and message are required")
	}
	p := "/rooms/" + url.PathEscape(s.Room) + "/messages/" + url.PathEscape(s.Message)
	if s.Attachment != "" {
		p += "/attachments/" + url.PathEscape(s.Attachment)
	}
	p += "/download"
	return s.post(p, map[string]string{"thread": s.Thread, "path": s.Path}), nil
}

// post builds a POST to the sub path with the workspace and the set fields.
func (s ChannelRoomSpec) post(sub string, fields map[string]string) HTTPRequest {
	body := map[string]any{}
	if s.Workspace != "" {
		body["workspace"] = s.Workspace
	}
	for k, v := range fields {
		if v != "" {
			body[k] = v
		}
	}
	return HTTPRequest{Method: "POST", Path: s.Ref.path(sub, nil), Body: body}
}

// BuildConnectorBind builds POST /v1/connectors/{ref}/rooms/{room}/bind.
// The operator is "assistant" or an agent name; the workspace is required.
func BuildConnectorBind(c ConnectorRef, workspace, room, thread, operator string) HTTPRequest {
	body := map[string]any{}
	if workspace != "" {
		body["workspace"] = workspace
	}
	if thread != "" {
		body["thread"] = thread
	}
	if operator != "" {
		body["operator"] = operator
	}
	return HTTPRequest{
		Method: "POST",
		Path:   c.path("/rooms/"+url.PathEscape(room)+"/bind", nil),
		Body:   body,
	}
}

// BuildConnectorCatalogPath builds GET /v1/connectors/catalog.
func BuildConnectorCatalogPath(q, registry, cursor string, limit int) string {
	kv := map[string]string{"q": q, "registry": registry, "cursor": cursor}
	if limit > 0 {
		kv["limit"] = strconv.Itoa(limit)
	}
	return withQuery("/v1/connectors/catalog", kv)
}

// BuildConnectorCatalogEntryPath builds GET /v1/connectors/catalog/entry.
func BuildConnectorCatalogEntryPath(registry, name, version string) string {
	return withQuery("/v1/connectors/catalog/entry", map[string]string{
		"registry": registry, "name": name, "version": version,
	})
}

// ConnectorInstall is the POST /v1/connectors/install body. Package and
// Remote are indices into the entry; nil omits one. Track applies to a Trebi
// catalog entry only. Slug and Title name the new connection. Source
// installs from a GitHub link in place of a registry entry.
type ConnectorInstall struct {
	Registry  string            `json:"registry"`
	Name      string            `json:"name"`
	Version   string            `json:"version,omitempty"`
	Track     string            `json:"track,omitempty"`
	Slug      string            `json:"slug,omitempty"`
	Title     string            `json:"title,omitempty"`
	Package   *int              `json:"package,omitempty"`
	Remote    *int              `json:"remote,omitempty"`
	Inputs    map[string]string `json:"inputs,omitempty"`
	Source    *ConnectorSource  `json:"source,omitempty"`
	Force     bool              `json:"force,omitempty"`
	Scope     []string          `json:"scope,omitempty"`     // empty: the default scope
	Workspace string            `json:"workspace,omitempty"` // the workspace of the caller; the default scope of an account
	Receive   map[string]any    `json:"receive,omitzero"`
	Login     string            `json:"login,omitempty"` // "own" for a separate login
}

// ConnectorSource is the link of an install. CheckID reuses a check of it.
type ConnectorSource struct {
	URL     string `json:"url"`
	CheckID string `json:"check_id,omitempty"`
}

// Build returns the install request.
func (i ConnectorInstall) Build() HTTPRequest {
	req := HTTPRequest{Method: "POST", Path: "/v1/connectors/install", Body: i}
	if i.Source != nil {
		// A link has no registry entry, so its body leaves both names out.
		req.Body = struct {
			ConnectorInstall
			Registry string `json:"registry,omitempty"`
			Name     string `json:"name,omitempty"`
		}{ConnectorInstall: i}
		req.Timeout = buildTimeout
	}
	return req
}

// BuildConnectorSourceCheck builds POST /v1/connectors/sources/check.
func BuildConnectorSourceCheck(link string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/connectors/sources/check", Body: map[string]any{"url": link}}
}

// BuildConnectorVersions builds GET /v1/connectors/{ref}/versions.
func BuildConnectorVersions(ref string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/connectors/" + url.PathEscape(ref) + "/versions"}
}

// BuildConnectorCheckUpdates builds POST /v1/connectors/{ref}/check-updates,
// or POST /v1/connectors/check-updates for every connection with no ref.
func BuildConnectorCheckUpdates(ref string) HTTPRequest {
	if ref == "" {
		return HTTPRequest{Method: "POST", Path: "/v1/connectors/check-updates"}
	}
	return HTTPRequest{Method: "POST", Path: "/v1/connectors/" + url.PathEscape(ref) + "/check-updates"}
}

// BuildConnectorUpdate builds POST /v1/connectors/{ref}/update. No version
// is the newest version on the track.
func BuildConnectorUpdate(ref, version string) HTTPRequest {
	body := map[string]any{}
	if version != "" {
		body["version"] = version
	}
	return HTTPRequest{Method: "POST", Path: "/v1/connectors/" + url.PathEscape(ref) + "/update", Body: body}
}

// BuildConnectorCapabilities builds GET /v1/connectors/{ref}/capabilities.
// A workspace applies its layer.
func BuildConnectorCapabilities(c ConnectorRef, workspace string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: c.path("/capabilities", map[string]string{"workspace": workspace})}
}

// BuildConnectorConformance builds POST /v1/connectors/{ref}/conformance.
// No suites runs each suite that the manifest has.
func BuildConnectorConformance(c ConnectorRef, room string, suites []string) HTTPRequest {
	body := map[string]any{}
	if room != "" {
		body["room"] = room
	}
	if len(suites) > 0 {
		body["suites"] = suites
	}
	return HTTPRequest{Method: "POST", Path: c.path("/conformance", nil), Body: body}
}

// BuildConnectorGC builds POST /v1/connectors/gc.
func BuildConnectorGC(dryRun bool) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/connectors/gc", Body: map[string]any{"dry_run": dryRun}}
}

// ConnectorPackageSource is the source of a package install: URL (and
// CheckID) for a link, or Catalog (and Version) for a catalog type.
type ConnectorPackageSource struct {
	URL     string `json:"url,omitempty"`
	CheckID string `json:"check_id,omitempty"`
	Catalog string `json:"catalog,omitempty"`
	Version string `json:"version,omitempty"`
}

// BuildConnectorPackageInstall builds POST /v1/connectors/packages.
func BuildConnectorPackageInstall(src ConnectorPackageSource) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/connectors/packages", Body: map[string]any{"source": src}}
}

// BuildConnectorPackages builds GET /v1/connectors/packages.
func BuildConnectorPackages() HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/connectors/packages"}
}

// BuildConnectorPackagesKeep builds PUT /v1/connectors/packages/keep.
func BuildConnectorPackagesKeep(holder string, packages []string) HTTPRequest {
	if packages == nil {
		packages = []string{}
	}
	return HTTPRequest{Method: "PUT", Path: "/v1/connectors/packages/keep", Body: map[string]any{"holder": holder, "packages": packages}}
}

// BuildConfigGet builds GET /v1/config.
func BuildConfigGet() HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/config"}
}

// BuildConfigSet builds PATCH /v1/config with one dotted key.
func BuildConfigSet(key, value string) HTTPRequest {
	return BuildConfigSetValues(map[string]any{key: value})
}

// BuildConfigSetValues builds PATCH /v1/config with several dotted keys. The
// values keep their JSON type: the handler accepts any scalar.
func BuildConfigSetValues(values map[string]any) HTTPRequest {
	return HTTPRequest{
		Method: "PATCH",
		Path:   "/v1/config",
		Body:   map[string]any{"set": values},
	}
}

// BuildConfigUnset builds PATCH /v1/config with an unset list.
func BuildConfigUnset(key string) HTTPRequest {
	return HTTPRequest{
		Method: "PATCH",
		Path:   "/v1/config",
		Body:   map[string]any{"unset": []string{key}},
	}
}

// BuildConfigBridgeSet builds the PATCH body for the mode of one resource of a
// harness.
func BuildConfigBridgeSet(tool, resource, mode string) (HTTPRequest, error) {
	norm, ok := normalizeBridgeModeCLI(mode)
	if !ok {
		return HTTPRequest{}, fmt.Errorf("mode %q not in [inherit|true|link|false|off|none]", mode)
	}
	return BuildConfigSet("tools."+tool+".bridge.resources."+resource, norm), nil
}

// FilterJobsByKindFlag keeps rows matching --kind (job|agent|all).
func FilterJobsByKindFlag(rows []map[string]any, kind string) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	for _, j := range rows {
		rowKind, _ := j["kind"].(string)
		if keepJobKind(kind, rowKind) {
			out = append(out, j)
		}
	}
	return out
}

// ParseJobListKind validates a --kind flag value (job|agent|all). The
// assistant is not a job kind; its sessions list lives under `trebi
// assistant sessions`.
func ParseJobListKind(s string) (string, error) {
	switch strings.TrimSpace(s) {
	case "", "job":
		return "job", nil
	case "agent", "all":
		return s, nil
	default:
		return "", fmt.Errorf("invalid --kind %q (want job|agent|all)", s)
	}
}

// StateQuery is the body of a state query. It matches state.Query.
type StateQuery struct {
	Keys   []string `json:"keys,omitempty"`
	Prefix string   `json:"prefix,omitempty"`
	Q      string   `json:"q,omitempty"`
	Where  string   `json:"where,omitempty"`
	Since  string   `json:"since,omitempty"`
	Until  string   `json:"until,omitempty"`
	By     string   `json:"by,omitempty"`
	Sort   string   `json:"sort,omitempty"`
	Fields []string `json:"fields,omitempty"`
	Limit  int      `json:"limit,omitempty"`
	Cursor string   `json:"cursor,omitempty"`
}

// StatePath is /v1/state/{owner}[/{collection}][/{verb}]. owner is an ID,
// "self", or a name; a name needs workspace.
func StatePath(owner, collection, verb string) string {
	p := "/v1/state/" + url.PathEscape(owner)
	if collection != "" {
		p += "/" + url.PathEscape(collection)
	}
	if verb != "" {
		p += "/" + verb
	}
	return p
}

// BuildStateSummary builds GET /v1/state/{owner}.
func BuildStateSummary(owner, workspace string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: withQuery(StatePath(owner, "", ""), workspaceQ(workspace))}
}

// BuildStateQuery builds POST /v1/state/{owner}/{collection}/query.
func BuildStateQuery(owner, workspace, collection string, q StateQuery) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: withQuery(StatePath(owner, collection, "query"), workspaceQ(workspace)), Body: q}
}

// BuildStateGet builds POST /v1/state/{owner}/{collection}/get.
func BuildStateGet(owner, workspace, collection string, keys []string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: withQuery(StatePath(owner, collection, "get"), workspaceQ(workspace)),
		Body: map[string]any{"keys": keys}}
}

// BuildStateHas builds POST /v1/state/{owner}/{collection}/has.
func BuildStateHas(owner, workspace, collection string, keys []string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: withQuery(StatePath(owner, collection, "has"), workspaceQ(workspace)),
		Body: map[string]any{"keys": keys}}
}

// BuildStatePut builds POST /v1/state/{owner}/{collection}/rows. Each row is
// {key, at, value, inc}. An empty mode is upsert.
func BuildStatePut(owner, workspace, collection string, rows []any, mode string) HTTPRequest {
	body := map[string]any{"rows": rows}
	if mode != "" {
		body["mode"] = mode
	}
	return HTTPRequest{Method: "POST", Path: withQuery(StatePath(owner, collection, "rows"), workspaceQ(workspace)), Body: body}
}

// BuildStateDelete builds POST /v1/state/{owner}/{collection}/delete. A
// caller that is not a run needs confirm.
func BuildStateDelete(owner, workspace, collection string, keys []string, confirm bool) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: withQuery(StatePath(owner, collection, "delete"), mergeQ(workspaceQ(workspace), confirmQ(confirm))),
		Body: map[string]any{"keys": keys}}
}

// BuildStatePrune builds POST /v1/state/{owner}/{collection}/prune. Since or
// until must be set. A caller that is not a run needs confirm.
func BuildStatePrune(owner, workspace, collection, since, until, by string, confirm bool) HTTPRequest {
	body := map[string]any{}
	for k, v := range map[string]string{"since": since, "until": until, "by": by} {
		if v != "" {
			body[k] = v
		}
	}
	return HTTPRequest{Method: "POST", Path: withQuery(StatePath(owner, collection, "prune"), mergeQ(workspaceQ(workspace), confirmQ(confirm))), Body: body}
}

// BuildStateDrop builds DELETE /v1/state/{owner}/{collection}. A caller that
// is not a run needs confirm.
func BuildStateDrop(owner, workspace, collection string, confirm bool) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: withQuery(StatePath(owner, collection, ""), mergeQ(workspaceQ(workspace), confirmQ(confirm)))}
}

// NoteSpec is the body of POST /v1/notes. A run leaves Owner, Workspace,
// and Private empty; a person names the owner and the workspace.
type NoteSpec struct {
	Text      string `json:"text"`
	Kind      string `json:"kind,omitempty"`
	Ref       string `json:"ref,omitempty"`
	Owner     string `json:"owner,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	Private   bool   `json:"private,omitempty"`
}

// BuildNoteAdd builds POST /v1/notes.
func BuildNoteAdd(s NoteSpec) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/notes", Body: s}
}

// JournalQuery is the filter of GET /v1/journal. With Q it is a recall;
// with no Q it lists the newest rows first. Empty fields stay out.
type JournalQuery struct {
	Q, Workspace, Owner, Job, Kind, Since, Room, Cursor string
	Limit                                               int
}

// Path builds GET /v1/journal with the filter of q.
func (q JournalQuery) Path() string {
	kv := map[string]string{
		"q": q.Q, "workspace": q.Workspace, "owner": q.Owner, "job": q.Job, "kind": q.Kind, "since": q.Since, "room": q.Room, "cursor": q.Cursor,
	}
	if q.Limit > 0 {
		kv["limit"] = strconv.Itoa(q.Limit)
	}
	return withQuery("/v1/journal", kv)
}

// BuildJournalGet builds GET /v1/journal/{id}.
func BuildJournalGet(id string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/journal/" + url.PathEscape(id)}
}

// QuestionAsk is the body of POST /v1/questions. A run leaves Owner and
// Workspace empty; a person names them and the chat (Via and Room).
type QuestionAsk struct {
	Text      string `json:"text"`
	Subject   string `json:"subject,omitempty"`
	Item      int    `json:"item,omitempty"`
	To        string `json:"to,omitempty"`
	Via       string `json:"via,omitempty"`
	Room      string `json:"room,omitempty"`
	Thread    string `json:"thread,omitempty"`
	Message   string `json:"message,omitempty"`
	Expires   string `json:"expires,omitempty"`
	Again     bool   `json:"again,omitempty"`
	Owner     string `json:"owner,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	Urgent    bool   `json:"urgent,omitempty"`
	Due       string `json:"due,omitempty"`
}

// BuildQuestionAsk builds POST /v1/questions.
func BuildQuestionAsk(q QuestionAsk) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/questions", Body: q}
}

// QuestionQuery is the filter of GET /v1/questions. Empty fields stay out.
type QuestionQuery struct {
	Workspace, Owner, Job, Status, Room, Subject, Age, Cursor string
	Due                                                       bool
	Limit                                                     int
}

// Path builds GET /v1/questions with the filter of q.
func (q QuestionQuery) Path() string {
	kv := map[string]string{
		"workspace": q.Workspace, "owner": q.Owner, "job": q.Job, "status": q.Status, "room": q.Room, "subject": q.Subject,
		"age": q.Age, "cursor": q.Cursor,
	}
	if q.Due {
		kv["due"] = "1"
	}
	if q.Limit > 0 {
		kv["limit"] = strconv.Itoa(q.Limit)
	}
	return withQuery("/v1/questions", kv)
}

// BuildQuestionGet builds GET /v1/questions/{id}.
func BuildQuestionGet(id string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/questions/" + url.PathEscape(id)}
}

// BuildQuestionAnswer builds POST /v1/questions/{id}/answer. Revision 0
// skips the check.
func BuildQuestionAnswer(id, text, by string, revision int) HTTPRequest {
	body := map[string]any{"text": text}
	if by != "" {
		body["by"] = by
	}
	if revision > 0 {
		body["revision"] = revision
	}
	return HTTPRequest{Method: "POST", Path: "/v1/questions/" + url.PathEscape(id) + "/answer", Body: body}
}

// BuildQuestionClose builds POST /v1/questions/{id}/close.
func BuildQuestionClose(id, reason string, revision int) HTTPRequest {
	body := map[string]any{}
	if reason != "" {
		body["reason"] = reason
	}
	if revision > 0 {
		body["revision"] = revision
	}
	return HTTPRequest{Method: "POST", Path: "/v1/questions/" + url.PathEscape(id) + "/close", Body: body}
}

// BuildQuestionRemind builds POST /v1/questions/{id}/remind.
func BuildQuestionRemind(id, message string) HTTPRequest {
	body := map[string]any{}
	if message != "" {
		body["message"] = message
	}
	return HTTPRequest{Method: "POST", Path: "/v1/questions/" + url.PathEscape(id) + "/remind", Body: body}
}

// FollowUpClient is the display-only source block of a follow-up add.
type FollowUpClient struct {
	App       string `json:"app,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	Folder    string `json:"folder,omitempty"`
}

func (c FollowUpClient) empty() bool {
	return c.App == "" && c.SessionID == "" && c.Folder == ""
}

// FollowUpAdd is the POST /v1/follow-ups body of a new follow-up.
type FollowUpAdd struct {
	Workspace string
	Agent     string
	Text      string
	In        string
	At        string
	DueAt     string
	IfMissed  string
	Session   string
	Client    FollowUpClient
}

type followUpAddBody struct {
	Workspace string          `json:"workspace,omitempty"`
	Agent     string          `json:"agent,omitempty"`
	Text      string          `json:"text,omitempty"`
	In        string          `json:"in,omitempty"`
	At        string          `json:"at,omitempty"`
	DueAt     string          `json:"due_at,omitempty"`
	IfMissed  string          `json:"if_missed,omitempty"`
	Session   string          `json:"session,omitempty"`
	Client    *FollowUpClient `json:"client,omitempty"`
}

// Build builds POST /v1/follow-ups.
func (a FollowUpAdd) Build() HTTPRequest {
	body := followUpAddBody{
		Workspace: a.Workspace, Agent: a.Agent, Text: a.Text,
		In: a.In, At: a.At, DueAt: a.DueAt,
		IfMissed: a.IfMissed, Session: a.Session,
	}
	if !a.Client.empty() {
		c := a.Client
		body.Client = &c
	}
	return HTTPRequest{Method: "POST", Path: "/v1/follow-ups", Body: body}
}

// FollowUpQuery is the filter of GET /v1/follow-ups. Empty fields stay out.
type FollowUpQuery struct {
	Workspace string
	Agent     string
	State     string
	DueBefore string
	After     string
	IDPrefix  string
	Limit     int
}

// Path builds GET /v1/follow-ups with the filter of q.
func (q FollowUpQuery) Path() string {
	kv := map[string]string{
		"workspace": q.Workspace, "agent": q.Agent, "state": q.State, "due_before": q.DueBefore,
		"after": q.After, "id_prefix": q.IDPrefix,
	}
	if q.Limit > 0 {
		kv["limit"] = strconv.Itoa(q.Limit)
	}
	return withQuery("/v1/follow-ups", kv)
}

// FollowUpEdit is the PATCH /v1/follow-ups/{id} body.
type FollowUpEdit struct {
	In       string  `json:"in,omitempty"`
	At       string  `json:"at,omitempty"`
	DueAt    string  `json:"due_at,omitempty"`
	Text     *string `json:"text,omitempty"`
	Revision int64   `json:"revision,omitempty"`
}

// BuildFollowUpGet builds GET /v1/follow-ups/{id}.
func BuildFollowUpGet(id string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/follow-ups/" + url.PathEscape(id)}
}

// BuildFollowUpEdit builds PATCH /v1/follow-ups/{id}.
func BuildFollowUpEdit(id string, e FollowUpEdit) HTTPRequest {
	return HTTPRequest{Method: "PATCH", Path: "/v1/follow-ups/" + url.PathEscape(id), Body: e}
}

// BuildFollowUpRun builds POST /v1/follow-ups/{id}/run.
func BuildFollowUpRun(id string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/follow-ups/" + url.PathEscape(id) + "/run"}
}

// BuildFollowUpCancel builds POST /v1/follow-ups/{id}/cancel.
func BuildFollowUpCancel(id string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/follow-ups/" + url.PathEscape(id) + "/cancel"}
}

// FollowUpMakeJob is the POST /v1/follow-ups/{id}/make-job body.
type FollowUpMakeJob struct {
	Name     string `json:"name,omitempty"`
	Every    string `json:"every,omitempty"`
	Cron     string `json:"cron,omitempty"`
	Timezone string `json:"timezone,omitempty"`
}

// BuildFollowUpMakeJob builds POST /v1/follow-ups/{id}/make-job.
func BuildFollowUpMakeJob(id string, m FollowUpMakeJob) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/follow-ups/" + url.PathEscape(id) + "/make-job", Body: m}
}

// BuildNoteDelete builds DELETE /v1/notes/{id}.
func BuildNoteDelete(id string) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: "/v1/notes/" + url.PathEscape(id)}
}

func keepJobKind(want, rowKind string) bool {
	switch want {
	case "all":
		return true
	case "agent":
		return rowKind == "agent"
	default:
		return rowKind == "job" || rowKind == ""
	}
}

func listQuery(path, cursor string, limit int) string {
	kv := map[string]string{"cursor": cursor}
	if limit > 0 {
		kv["limit"] = strconv.Itoa(limit)
	}
	return withQuery(path, kv)
}

// ArtifactFilter is the query of GET /v1/artifacts. Owner is assistant,
// job:<name>, or agent:<name>.
type ArtifactFilter struct {
	Workspace, Owner, Kind, Query, Cursor, Conversation string
	Data                                                *bool // true: only artifacts with datasets
	Limit                                               int
}

// BuildArtifactListPath builds GET /v1/artifacts.
func BuildArtifactListPath(f ArtifactFilter) string {
	q := map[string]string{"workspace": f.Workspace, "owner": f.Owner, "kind": f.Kind, "q": f.Query, "cursor": f.Cursor,
		"conversation": f.Conversation}
	if f.Data != nil {
		q["data"] = strconv.FormatBool(*f.Data)
	}
	if f.Limit > 0 {
		q["limit"] = strconv.Itoa(f.Limit)
	}
	return withQuery("/v1/artifacts", q)
}

// SplitArtifactRef splits name@n into the name and the version. The version
// is "latest" when ref has none.
func SplitArtifactRef(ref string) (name, version string) {
	if at := strings.LastIndex(ref, "@"); at > 0 {
		return ref[:at], ref[at+1:]
	}
	return ref, "latest"
}

// ArtifactRef names one artifact: an id, or a name in Workspace.
type ArtifactRef struct {
	Ref       string
	Workspace string
}

// GetPath builds GET /v1/artifacts/{id}.
func (a ArtifactRef) GetPath() string { return a.path("", nil) }

// VersionsPath builds GET /v1/artifacts/{id}/versions.
func (a ArtifactRef) VersionsPath() string { return a.path("/versions", nil) }

// VersionPath builds GET /v1/artifacts/{id}/versions/{n}; n is a number or latest.
func (a ArtifactRef) VersionPath(n string) string { return a.path("/versions/"+url.PathEscape(n), nil) }

// ContentOpts are the query of the content route.
type ContentOpts struct {
	Download bool
}

// ContentPath builds GET /v1/artifacts/{id}/versions/{n}/content.
func (a ArtifactRef) ContentPath(n string, o ContentOpts) string {
	q := map[string]string{}
	if o.Download {
		q["download"] = "1"
	}
	return a.path("/versions/"+url.PathEscape(n)+"/content", q)
}

// AccessPath builds GET /v1/artifacts/{id}/access.
func (a ArtifactRef) AccessPath() string { return a.path("/access", nil) }

// AccessDecide builds POST /v1/artifacts/{id}/access/decide. decision is
// allow or deny. Each op is "connection.operation"; none means every
// pending operation.
func (a ArtifactRef) AccessDecide(decision string, ops []string) HTTPRequest {
	body := map[string]any{"decision": decision}
	if len(ops) > 0 {
		list := make([]any, len(ops))
		for i, op := range ops {
			conn, name, ok := strings.Cut(op, ".")
			list[i] = op // the API refuses a text that is not connection.operation
			if ok {
				list[i] = map[string]any{"connection": conn, "operation": name}
			}
		}
		body["operations"] = list
	}
	return HTTPRequest{Method: "POST", Path: a.path("/access/decide", nil), Body: body}
}

// AccessSet builds PATCH /v1/artifacts/{id}/access. op is "connection.operation".
// An empty state or mode stays out of the body.
func (a ArtifactRef) AccessSet(op, state, mode string) HTTPRequest {
	conn, name, _ := strings.Cut(op, ".")
	body := map[string]any{"connection": conn, "operation": name}
	if state != "" {
		body["state"] = state
	}
	if mode != "" {
		body["mode"] = mode
	}
	return HTTPRequest{Method: "PATCH", Path: a.path("/access", nil), Body: body}
}

// RecordsPath builds GET /v1/artifacts/{id}/records. An empty collection or
// viewer stays out of the query and matches all; viewer is the id of one
// viewer.
func (a ArtifactRef) RecordsPath(collection, viewer, after string, limit int) string {
	q := map[string]string{"collection": collection, "viewer": viewer, "after": after}
	if limit > 0 {
		q["limit"] = strconv.Itoa(limit)
	}
	return a.path("/records", q)
}

// Refresh builds POST /v1/artifacts/{id}/refresh. An empty dataset refreshes
// every dataset that has a source.
func (a ArtifactRef) Refresh(dataset string, inputs map[string]string) HTTPRequest {
	body := map[string]any{}
	if dataset != "" {
		body["dataset"] = dataset
	}
	if len(inputs) > 0 {
		body["inputs"] = inputs
	}
	return HTTPRequest{Method: "POST", Path: a.path("/refresh", nil), Body: body}
}

// DatasetsPath builds GET /v1/artifacts/{id}/datasets.
func (a ArtifactRef) DatasetsPath() string { return a.path("/datasets", nil) }

// DatasetPath builds GET /v1/artifacts/{id}/datasets/{name}, the index of a
// data version. Version 0 is the newest.
func (a ArtifactRef) DatasetPath(name string, version int) string {
	q := map[string]string{}
	if version > 0 {
		q["version"] = strconv.Itoa(version)
	}
	return a.path("/datasets/"+url.PathEscape(name), q)
}

// DatasetRowsOpts is the query of GET /v1/artifacts/{id}/datasets/{name}/rows.
// A zero field stays out of the query.
type DatasetRowsOpts struct {
	Columns                []string
	Version, Offset, Limit int
}

// DatasetRowsPath builds GET /v1/artifacts/{id}/datasets/{name}/rows.
func (a ArtifactRef) DatasetRowsPath(name string, o DatasetRowsOpts) string {
	q := map[string]string{"columns": strings.Join(o.Columns, ",")}
	for key, n := range map[string]int{"version": o.Version, "offset": o.Offset, "limit": o.Limit} {
		if n > 0 {
			q[key] = strconv.Itoa(n)
		}
	}
	return a.path("/datasets/"+url.PathEscape(name)+"/rows", q)
}

// DatasetVersionsPath builds GET /v1/artifacts/{id}/datasets/{name}/versions.
func (a ArtifactRef) DatasetVersionsPath(name string, limit int) string {
	q := map[string]string{}
	if limit > 0 {
		q["limit"] = strconv.Itoa(limit)
	}
	return a.path("/datasets/"+url.PathEscape(name)+"/versions", q)
}

// DatasetAppend builds POST /v1/artifacts/{id}/datasets/{name}/rows.
func (a ArtifactRef) DatasetAppend(name string, columns []string, rows [][]string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: a.path("/datasets/"+url.PathEscape(name)+"/rows", nil),
		Body: map[string]any{"columns": columns, "rows": rows}}
}

// ArtifactSchedule is the body of PUT /v1/artifacts/{id}/schedule.
type ArtifactSchedule struct {
	Schedule string
	Timezone string
	EmailTo  []string
	Subject  string
}

// Schedule builds PUT /v1/artifacts/{id}/schedule, or DELETE for an empty
// Schedule.
func (a ArtifactRef) Schedule(s ArtifactSchedule) HTTPRequest {
	if s.Schedule == "" {
		return HTTPRequest{Method: "DELETE", Path: a.path("/schedule", nil)}
	}
	body := map[string]any{"schedule": s.Schedule}
	if s.Timezone != "" {
		body["timezone"] = s.Timezone
	}
	if len(s.EmailTo) > 0 {
		email := map[string]any{"to": s.EmailTo}
		if s.Subject != "" {
			email["subject"] = s.Subject
		}
		body["deliver"] = map[string]any{"email": email}
	}
	return HTTPRequest{Method: "PUT", Path: a.path("/schedule", nil), Body: body}
}

// DeliveriesPath builds GET /v1/artifacts/{id}/deliveries.
func (a ArtifactRef) DeliveriesPath() string { return a.path("/deliveries", nil) }

// Patch builds PATCH /v1/artifacts/{id}. ifRevision 0 sends no If-Match.
func (a ArtifactRef) Patch(title *string, keepVersions *int, ifRevision int) HTTPRequest {
	body := map[string]any{}
	if title != nil {
		body["title"] = *title
	}
	if keepVersions != nil {
		body["keep_versions"] = *keepVersions
	}
	req := HTTPRequest{Method: "PATCH", Path: a.path("", nil), Body: body}
	if ifRevision > 0 {
		req.IfMatch = strconv.Itoa(ifRevision)
	}
	return req
}

// Delete builds DELETE /v1/artifacts/{id}.
func (a ArtifactRef) Delete(confirm bool) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: a.path("", confirmQ(confirm))}
}

// ArtifactShare is the body of PUT and PATCH /v1/artifacts/{id}/share. A nil
// field stays out of the body. ExpiresAt is a time in RFC 3339; "" means no end.
type ArtifactShare struct {
	Access        *string   `json:"access,omitempty"` // public | password | saved
	Password      *string   `json:"password,omitempty"`
	SavedPassword *string   `json:"saved_password,omitempty"` // the id or the name of a saved password
	Follow        *string   `json:"follow,omitempty"`
	Version       *int      `json:"version,omitempty"`
	Data          *string   `json:"data,omitempty"`
	Actions       *[]string `json:"actions,omitempty"`
	ExpiresAt     *string   `json:"expires_at,omitempty"`
}

// SharePath builds GET /v1/artifacts/{id}/share.
func (a ArtifactRef) SharePath() string { return a.path("/share", nil) }

// SharePut builds PUT /v1/artifacts/{id}/share.
func (a ArtifactRef) SharePut(s ArtifactShare, confirm bool) HTTPRequest {
	return HTTPRequest{Method: "PUT", Path: a.path("/share", confirmQ(confirm)), Body: s, Timeout: shareTimeout}
}

// SharePatch builds PATCH /v1/artifacts/{id}/share. ifRevision 0 sends no If-Match.
func (a ArtifactRef) SharePatch(s ArtifactShare, ifRevision int, confirm bool) HTTPRequest {
	req := HTTPRequest{Method: "PATCH", Path: a.path("/share", confirmQ(confirm)), Body: s, Timeout: shareTimeout}
	if ifRevision > 0 {
		req.IfMatch = strconv.Itoa(ifRevision)
	}
	return req
}

// ShareStop builds DELETE /v1/artifacts/{id}/share.
func (a ArtifactRef) ShareStop(confirm bool) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: a.path("/share", confirmQ(confirm))}
}

// ShareSync builds POST /v1/artifacts/{id}/share/sync.
func (a ArtifactRef) ShareSync() HTTPRequest {
	return HTTPRequest{Method: "POST", Path: a.path("/share/sync", nil), Timeout: shareTimeout}
}

// SharePasswordsPath builds GET /v1/share-passwords.
func SharePasswordsPath() string { return "/v1/share-passwords" }

// SharePasswordGeneratePath builds GET /v1/share-passwords/generate.
func SharePasswordGeneratePath() string { return "/v1/share-passwords/generate" }

// SharePasswordAdd builds POST /v1/share-passwords. A nil password makes Trebi generate one.
func SharePasswordAdd(name string, password *string) HTTPRequest {
	body := map[string]any{"name": name}
	if password != nil {
		body["password"] = *password
	}
	return HTTPRequest{Method: "POST", Path: SharePasswordsPath(), Body: body}
}

// SharePasswordPatch builds PATCH /v1/share-passwords/{ref}. A nil field keeps
// its value. ifRevision 0 sends no If-Match.
func SharePasswordPatch(ref string, name, password *string, ifRevision int, confirm bool) HTTPRequest {
	body := map[string]any{}
	if name != nil {
		body["name"] = *name
	}
	if password != nil {
		body["password"] = *password
	}
	req := HTTPRequest{Method: "PATCH", Path: withQuery(sharePasswordPath(ref), confirmQ(confirm)), Body: body, Timeout: shareTimeout}
	if ifRevision > 0 {
		req.IfMatch = strconv.Itoa(ifRevision)
	}
	return req
}

// SharePasswordDelete builds DELETE /v1/share-passwords/{ref}.
func SharePasswordDelete(ref string, confirm bool) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: withQuery(sharePasswordPath(ref), confirmQ(confirm))}
}

// SharePasswordReveal builds POST /v1/share-passwords/{ref}/reveal.
func SharePasswordReveal(ref string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: sharePasswordPath(ref) + "/reveal"}
}

// Pin builds POST or DELETE /v1/artifacts/{id}/versions/{n}/pin.
func (a ArtifactRef) Pin(n string, on bool) HTTPRequest {
	method := "POST"
	if !on {
		method = "DELETE"
	}
	return HTTPRequest{Method: method, Path: a.path("/versions/"+url.PathEscape(n)+"/pin", nil)}
}

// Send builds POST /v1/artifacts/{id}/versions/{n}/send. mode is send or draft.
func (a ArtifactRef) Send(n, mode string) HTTPRequest {
	body := map[string]any{}
	if mode != "" {
		body["mode"] = mode
	}
	return HTTPRequest{Method: "POST", Path: a.path("/versions/"+url.PathEscape(n)+"/send", nil), Body: body}
}

// Ask builds POST /v1/artifacts/{id}/ask.
func (a ArtifactRef) Ask(text, selection string, version int) HTTPRequest {
	body := map[string]any{"text": text}
	if selection != "" {
		body["selection"] = selection
	}
	if version > 0 {
		body["version"] = version
	}
	return HTTPRequest{Method: "POST", Path: a.path("/ask", nil), Body: body}
}

// Chat builds POST /v1/artifacts/{id}/chat.
func (a ArtifactRef) Chat(version int) HTTPRequest {
	body := map[string]any{}
	if version > 0 {
		body["version"] = version
	}
	return HTTPRequest{Method: "POST", Path: a.path("/chat", nil), Body: body}
}

// ArtifactEdit is the body of POST /v1/artifacts/{id}/edit. Path defaults to
// the entry file.
type ArtifactEdit struct {
	Base    int
	BaseRev *int
	Path    string
	Note    string
	Edits   []map[string]string // each has old and new
}

// Edit builds POST /v1/artifacts/{id}/edit.
func (a ArtifactRef) Edit(e ArtifactEdit) HTTPRequest {
	body := map[string]any{"base": e.Base, "edits": e.Edits}
	if e.BaseRev != nil {
		body["base_rev"] = *e.BaseRev
	}
	if e.Path != "" {
		body["path"] = e.Path
	}
	if e.Note != "" {
		body["note"] = e.Note
	}
	return HTTPRequest{Method: "POST", Path: a.path("/edit", nil), Body: body, Timeout: saveTimeout}
}

// Link builds POST /v1/artifacts/{id}/versions/{n}/link.
func (a ArtifactRef) Link(n string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: a.path("/versions/"+url.PathEscape(n)+"/link", nil), Body: map[string]any{}}
}

// FilesPath builds GET /v1/artifacts/{id}/versions/{n}/files.
func (a ArtifactRef) FilesPath(n string) string {
	return a.path("/versions/"+url.PathEscape(n)+"/files", nil)
}

// FilePath builds GET /v1/artifacts/{id}/versions/{n}/files/{path...}. Each
// segment of path is escaped; the slashes stay.
func (a ArtifactRef) FilePath(n, path string) string {
	segs := strings.Split(path, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return a.path("/versions/"+url.PathEscape(n)+"/files/"+strings.Join(segs, "/"), nil)
}

// ArtifactCommentFilter is the query of the comment list.
type ArtifactCommentFilter struct {
	Version int
	State   string
}

// CommentsPath builds GET /v1/artifacts/{id}/comments.
func (a ArtifactRef) CommentsPath(f ArtifactCommentFilter) string {
	q := map[string]string{}
	if f.Version > 0 {
		q["version"] = strconv.Itoa(f.Version)
	}
	if f.State != "" {
		q["state"] = f.State
	}
	return a.path("/comments", q)
}

// ArtifactCommentAdd is the body of POST /v1/artifacts/{id}/comments. Give
// Block or Quote for a new thread, or ParentID for a reply.
type ArtifactCommentAdd struct {
	Text     string `json:"text"`
	Version  int    `json:"version,omitempty"`
	ParentID string `json:"parent_id,omitempty"`
	Block    string `json:"-"`
	Quote    string `json:"-"`
	Prefix   string `json:"-"`
	Suffix   string `json:"-"`
	Send     bool   `json:"send,omitempty"`
}

// CommentAdd builds POST /v1/artifacts/{id}/comments.
func (a ArtifactRef) CommentAdd(c ArtifactCommentAdd) HTTPRequest {
	type anchor struct {
		Block  string `json:"block,omitempty"`
		Quote  string `json:"quote,omitempty"`
		Prefix string `json:"prefix,omitempty"`
		Suffix string `json:"suffix,omitempty"`
	}
	c.Version = max(c.Version, 0)
	return HTTPRequest{Method: "POST", Path: a.path("/comments", nil), Body: struct {
		ArtifactCommentAdd
		Anchor anchor `json:"anchor,omitzero"`
	}{c, anchor{c.Block, c.Quote, c.Prefix, c.Suffix}}}
}

// CommentUpdate builds PATCH /v1/artifacts/{id}/comments/{cid}. A nil state
// or text stays. ifRevision 0 sends no If-Match.
func (a ArtifactRef) CommentUpdate(cid string, state, text *string, ifRevision int) HTTPRequest {
	body := map[string]any{}
	if state != nil {
		body["state"] = *state
	}
	if text != nil {
		body["text"] = *text
	}
	req := HTTPRequest{Method: "PATCH", Path: a.path("/comments/"+url.PathEscape(cid), nil), Body: body}
	if ifRevision > 0 {
		req.IfMatch = strconv.Itoa(ifRevision)
	}
	return req
}

// CommentDelete builds DELETE /v1/artifacts/{id}/comments/{cid}.
func (a ArtifactRef) CommentDelete(cid string) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: a.path("/comments/"+url.PathEscape(cid), nil)}
}

// Export builds POST /v1/artifacts/{id}/versions/{n}/export. format is md,
// html, or docx. images maps a block id to a picture (png base64 or svg).
func (a ArtifactRef) Export(n, format string, images map[string]any) HTTPRequest {
	body := map[string]any{"format": format}
	if len(images) > 0 {
		body["images"] = images
	}
	return HTTPRequest{Method: "POST", Path: a.path("/versions/"+url.PathEscape(n)+"/export", nil), Body: body}
}

// Fill builds POST /v1/artifacts/{id}/fill: data is the new data file of a
// report, a JSON object.
func (a ArtifactRef) Fill(data json.RawMessage, note string) HTTPRequest {
	body := map[string]any{"data": data}
	if note != "" {
		body["note"] = note
	}
	return HTTPRequest{Method: "POST", Path: a.path("/fill", nil), Body: body, Timeout: saveTimeout}
}

// Render builds POST /v1/artifacts/{id}/versions/{n}/render. data replaces
// the data file when it is set; format is md, html, or email.
func (a ArtifactRef) Render(n string, data json.RawMessage, format string) HTTPRequest {
	body := map[string]any{}
	if len(data) > 0 {
		body["data"] = data
	}
	if format != "" {
		body["format"] = format
	}
	return HTTPRequest{Method: "POST", Path: a.path("/versions/"+url.PathEscape(n)+"/render", nil), Body: body}
}

func (a ArtifactRef) path(tail string, q map[string]string) string {
	if q == nil {
		q = map[string]string{}
	}
	q["workspace"] = a.Workspace
	return withQuery("/v1/artifacts/"+url.PathEscape(a.Ref)+tail, q)
}

// ArtifactPutSpec is the body of POST /v1/artifacts. Give Content,
// ContentBase64, or FromPath (a path in the working dir of a run).
type ArtifactPutSpec struct {
	Workspace     string
	Name          string
	ArtifactID    string
	Title         string
	Kind          string
	FileName      string
	Content       string
	ContentBase64 string
	FromPath      string
	Note          string
	Owner         string
	Base          *int
	BaseRev       *int
	Files         []ArtifactFileSpec
	Remove        []string
	Mode          string // patch (default) or replace
	FromDir       string // a folder in the working dir of a run
}

// ArtifactFileSpec is one file of a bundle save. Give Content,
// ContentBase64, or FromPath.
type ArtifactFileSpec struct {
	Path          string
	Content       string
	ContentBase64 string
	FromPath      string
}

// Build renders the spec as POST /v1/artifacts.
func (p ArtifactPutSpec) Build() HTTPRequest {
	body := map[string]any{}
	for k, v := range map[string]string{
		"workspace": p.Workspace, "name": p.Name, "artifact_id": p.ArtifactID, "title": p.Title, "kind": p.Kind,
		"file_name": p.FileName, "content": p.Content, "content_base64": p.ContentBase64, "from_path": p.FromPath,
		"note": p.Note, "owner": p.Owner, "mode": p.Mode, "from_dir": p.FromDir,
	} {
		if v != "" {
			body[k] = v
		}
	}
	if p.Base != nil {
		body["base"] = *p.Base
	}
	if p.BaseRev != nil {
		body["base_rev"] = *p.BaseRev
	}
	if len(p.Files) > 0 {
		files := make([]map[string]string, 0, len(p.Files))
		for _, f := range p.Files {
			m := map[string]string{}
			for k, v := range map[string]string{"path": f.Path, "content": f.Content,
				"content_base64": f.ContentBase64, "from_path": f.FromPath} {
				if v != "" {
					m[k] = v
				}
			}
			files = append(files, m)
		}
		body["files"] = files
	}
	if len(p.Remove) > 0 {
		body["remove"] = p.Remove
	}
	return HTTPRequest{Method: "POST", Path: "/v1/artifacts", Body: body, Timeout: saveTimeout}
}

// BuildRunArtifactsPath builds GET /v1/runs/{id}/artifacts.
func BuildRunArtifactsPath(runID string) string {
	return "/v1/runs/" + url.PathEscape(runID) + "/artifacts"
}

// BuildOperationsListPath builds GET /v1/connectors/{ref}/operations. inspect
// asks an MCP server for its tools now.
func BuildOperationsListPath(ref, workspace string, inspect bool) string {
	kv := map[string]string{"workspace": workspace}
	if inspect {
		kv["inspect"] = "1"
	}
	return withQuery("/v1/connectors/"+url.PathEscape(ref)+"/operations", kv)
}

// BuildOperationCall builds POST /v1/connectors/{ref}/operations/{op}/call.
func BuildOperationCall(ref, op, workspace string, input map[string]any) HTTPRequest {
	body := map[string]any{"input": input}
	if input == nil {
		body["input"] = map[string]any{}
	}
	if workspace != "" {
		body["workspace"] = workspace
	}
	return HTTPRequest{Method: "POST", Path: "/v1/connectors/" + url.PathEscape(ref) + "/operations/" + url.PathEscape(op) + "/call", Body: body}
}

// BuildOperationState builds PUT /v1/connectors/{ref}/operations/{op}.
func BuildOperationState(ref, op, state string) HTTPRequest {
	return HTTPRequest{Method: "PUT", Path: "/v1/connectors/" + url.PathEscape(ref) + "/operations/" + url.PathEscape(op),
		Body: map[string]any{"state": state}}
}

func withQuery(path string, kv map[string]string) string {
	q := url.Values{}
	for k, v := range kv {
		if v == "" {
			continue
		}
		q.Set(k, v)
	}
	enc := q.Encode()
	if enc == "" {
		return path
	}
	if strings.Contains(path, "?") {
		return path + "&" + enc
	}
	return path + "?" + enc
}

func escapeFileRel(rel string) string {
	parts := strings.Split(rel, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

func workspaceQ(ws string) map[string]string {
	if ws == "" {
		return nil
	}
	return map[string]string{"workspace": ws}
}

// timeTriggers parses a schedule value into cron/every trigger maps.
func timeTriggers(value string) ([]any, error) {
	var out []any
	for _, part := range splitScheduleValues(value) {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.HasPrefix(part, "@every") {
			rest := strings.TrimSpace(strings.TrimPrefix(part, "@every"))
			if rest == "" {
				return nil, fmt.Errorf("invalid @every schedule %q", part)
			}
			out = append(out, map[string]any{"every": rest})
			continue
		}
		out = append(out, map[string]any{"cron": part})
	}
	return out, nil
}

func splitScheduleValues(value string) []string {
	// Multiple schedules use ", " (comma+space), matching trebi multi-cron examples.
	// Bare commas inside a field (e.g. DOW 1,3,5) stay intact.
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "@every") {
		return []string{value}
	}
	if !strings.Contains(value, ", ") {
		return []string{value}
	}
	parts := strings.Split(value, ", ")
	var out []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func splitFrontmatter(md string) (fm, body string, err error) {
	if !strings.HasPrefix(md, "---") {
		return "", md, fmt.Errorf("no frontmatter")
	}
	rest := md[3:]
	if strings.HasPrefix(rest, "\n") {
		rest = rest[1:]
	} else if strings.HasPrefix(rest, "\r\n") {
		rest = rest[2:]
	}
	idx := strings.Index(rest, "\n---")
	if idx < 0 {
		return "", "", fmt.Errorf("unclosed frontmatter")
	}
	fm = rest[:idx]
	after := rest[idx+len("\n---"):]
	if strings.HasPrefix(after, "\n") {
		after = after[1:]
	} else if strings.HasPrefix(after, "\r\n") {
		after = after[2:]
	}
	return fm, after, nil
}

func normalizeBridgeModeCLI(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "inherit", "link":
		return "inherit", true
	case "false", "off", "none":
		return "false", true
	default:
		return "", false
	}
}

// limitQ carries a page size. A non-positive limit means "server default".
// waitQ carries the long-poll deadline. The API caps it at 120 s.
func waitQ(waitMS int) map[string]string {
	if waitMS <= 0 {
		return nil
	}
	return map[string]string{"wait_ms": strconv.Itoa(waitMS)}
}

func limitQ(limit int) map[string]string {
	if limit <= 0 {
		return nil
	}
	return map[string]string{"limit": strconv.Itoa(limit)}
}

// confirmQ carries the destructive-route confirm gate. The API answers
// `validation` with `confirm_required` when it is absent.
func confirmQ(confirm bool) map[string]string {
	if !confirm {
		return map[string]string{}
	}
	return map[string]string{"confirm": "1"}
}

// forceQ carries the force flag of memory PUT: the daemon skips validation.
func forceQ(force bool) map[string]string {
	if !force {
		return nil
	}
	return map[string]string{"force": "1"}
}

// mergeQ combines query maps; a later map wins on a repeated key.
func mergeQ(maps ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, m := range maps {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

// OutboxQuery is the filter of GET /v1/outbox. Empty fields stay out.
type OutboxQuery struct {
	Kind, Status, Purpose, Workspace, Conversation, Inbox, Batch, Run, Query, Cursor string
	Limit                                                                            int
	// Held keeps the sends that wait for a person.
	Held bool
}

// BuildOutboxListPath builds GET /v1/outbox with the filter of q.
func BuildOutboxListPath(q OutboxQuery) string {
	kv := map[string]string{
		"kind": q.Kind, "status": q.Status, "purpose": q.Purpose, "workspace": q.Workspace,
		"conversation": q.Conversation, "inbox": q.Inbox, "batch": q.Batch, "run": q.Run, "q": q.Query, "cursor": q.Cursor,
	}
	if q.Limit > 0 {
		kv["limit"] = strconv.Itoa(q.Limit)
	}
	if q.Held {
		kv["held"] = "1"
	}
	return withQuery("/v1/outbox", kv)
}

// BuildOutboxGet builds GET /v1/outbox/{id}.
func BuildOutboxGet(id string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/outbox/" + url.PathEscape(id)}
}

// BuildOutboxRetry builds POST /v1/outbox/{id}/retry.
func BuildOutboxRetry(id string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/outbox/" + url.PathEscape(id) + "/retry"}
}

// BuildOutboxRelease builds POST /v1/outbox/{id}/release. scope is once,
// contact, parent, or connection.
func BuildOutboxRelease(id, scope string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: withQuery("/v1/outbox/"+url.PathEscape(id)+"/release", map[string]string{"scope": scope})}
}

// BuildOutboxCancel builds POST /v1/outbox/{id}/cancel.
func BuildOutboxCancel(id string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/outbox/" + url.PathEscape(id) + "/cancel"}
}

// NotifyScope selects the layers of a notify route. Kind is an alert kind;
// it is read by the route only, not by the test.
// Person names a person of the workspace: the test sends on each step of the
// order of that person.
type NotifyScope struct{ Workspace, Agent, Job, Kind, Person string }

// BuildNotifyPersonPath builds GET /v1/notify/person.
func BuildNotifyPersonPath(workspace, person string) string {
	return withQuery("/v1/notify/person", map[string]string{"workspace": workspace, "person": person})
}

// BuildNotifyRoutePath builds GET /v1/notify/route for sc.
func BuildNotifyRoutePath(sc NotifyScope) string {
	return withQuery("/v1/notify/route", map[string]string{"workspace": sc.Workspace, "agent": sc.Agent, "job": sc.Job, "kind": sc.Kind})
}

// BuildNotifyGroupsPath builds GET /v1/notify/groups.
func BuildNotifyGroupsPath() string { return "/v1/notify/groups" }

// BuildNotifyTest builds POST /v1/notify/test. A nil step tests every step.
func BuildNotifyTest(sc NotifyScope, step *int) HTTPRequest {
	body := map[string]any{}
	for k, v := range map[string]string{"workspace": sc.Workspace, "agent": sc.Agent, "job": sc.Job, "person": sc.Person} {
		if v != "" {
			body[k] = v
		}
	}
	if step != nil {
		body["step"] = *step
	}
	return HTTPRequest{Method: "POST", Path: "/v1/notify/test", Body: body}
}

// NotifySendSpec is POST /v1/notify/send: news for the Inbox of people. News
// from a chat goes out at once to a person who is not in it; other news waits
// for the next digest. A run can leave out Workspace and Agent.
type NotifySendSpec struct {
	Workspace string   `json:"workspace,omitempty"`
	Agent     string   `json:"agent,omitempty"`
	To        []string `json:"to,omitempty"`
	Title     string   `json:"title"`
	Text      string   `json:"text,omitempty"`
	Artifact  string   `json:"artifact,omitempty"`
	Key       string   `json:"key,omitempty"`
	Urgent    bool     `json:"urgent,omitempty"`
}

// Build renders the spec as POST /v1/notify/send.
func (n NotifySendSpec) Build() HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/notify/send", Body: n}
}

// BuildNotifyDigestPath builds GET /v1/notify/digest. An empty person is
// the one person who has items.
func BuildNotifyDigestPath(person string) string {
	return withQuery("/v1/notify/digest", map[string]string{"person": person})
}

// BuildNotifyDigestSend builds POST /v1/notify/digest/send.
func BuildNotifyDigestSend(person string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/notify/digest/send", Body: map[string]any{"person": person}}
}

// BuildNotifySettingsPath builds GET /v1/notify/settings. An empty person is
// the caller.
func BuildNotifySettingsPath(person string) string {
	return withQuery("/v1/notify/settings", map[string]string{"person": person})
}

// NotifySettingsPatch changes what a person gets on the own devices. A nil
// field stays. Quiet is {from, to}, or null for no quiet hours.
type NotifySettingsPatch struct {
	Person  string              `json:"person,omitempty"`
	Answers *bool               `json:"answers,omitempty"`
	Quiet   json.RawMessage     `json:"quiet,omitempty"`
	Devices []NotifyDevicePatch `json:"devices,omitempty"`
}

// NotifyDevicePatch is the switch of one device.
type NotifyDevicePatch struct {
	ID     string `json:"id"`
	Notify bool   `json:"notify"`
}

// BuildNotifySettingsPatch builds PATCH /v1/notify/settings.
func BuildNotifySettingsPatch(p NotifySettingsPatch) HTTPRequest {
	return HTTPRequest{Method: "PATCH", Path: "/v1/notify/settings", Body: p}
}

// BuildAgentNotify builds PUT /v1/workspaces/{id}/agents/{name}/notify: the
// notices of the answers of an agent, for the caller.
func BuildAgentNotify(workspace, name string, answers bool) HTTPRequest {
	return HTTPRequest{Method: "PUT", Path: BuildAgentGetPath(workspace, name) + "/notify", Body: map[string]bool{"answers": answers}}
}

func connectorOverridePath(workspace, ref string) string {
	return "/v1/workspaces/" + url.PathEscape(workspace) + "/connectors/" + url.PathEscape(ref)
}

func (t RuleTest) body() map[string]any {
	body := map[string]any{"match": t.Match, "extract": t.Extract}
	if len(t.Rooms) > 0 {
		body["rooms"] = t.Rooms
	}
	if len(t.Allowlist) > 0 {
		body["allowlist"] = t.Allowlist
	}
	if len(t.Contains) > 0 {
		body["contains"] = t.Contains
	}
	for k, v := range map[string]string{"from": t.From, "replies": t.Replies, "batch": t.Batch, "workspace": t.Workspace, "job": t.Job} {
		if v != "" {
			body[k] = v
		}
	}
	if t.RouteID != "" {
		body["route_id"] = t.RouteID
	}
	return body
}

// DecisionFilter is the query of GET /v1/decisions.
type DecisionFilter struct {
	Workspace, Kind, Outcome, Status, SubjectKind, SubjectID, Cursor string
	Scope, Feedback                                                  string // connection; agree, disagree, or none
	Waiting                                                          bool
	Limit                                                            int
}

// BuildDecisionListPath builds GET /v1/decisions.
func BuildDecisionListPath(f DecisionFilter) string {
	q := map[string]string{"workspace": f.Workspace, "kind": f.Kind, "outcome": f.Outcome, "status": f.Status,
		"subject_kind": f.SubjectKind, "subject_id": f.SubjectID, "cursor": f.Cursor,
		"scope": f.Scope, "feedback": f.Feedback}
	if f.Waiting {
		q["waiting"] = "1"
	}
	if f.Limit > 0 {
		q["limit"] = strconv.Itoa(f.Limit)
	}
	return withQuery("/v1/decisions", q)
}

// BuildDecisionPath builds GET /v1/decisions/{id}.
func BuildDecisionPath(id string) string { return "/v1/decisions/" + url.PathEscape(id) }

// BuildDecisionRawPath builds GET /v1/decisions/{id}/raw.
func BuildDecisionRawPath(id string) string { return BuildDecisionPath(id) + "/raw" }

// BuildDecisionKindsPath builds GET /v1/decisions/kinds.
func BuildDecisionKindsPath() string { return "/v1/decisions/kinds" }

// BuildDecisionStatsPath builds GET /v1/decisions/stats.
func BuildDecisionStatsPath(workspace, kind, scope, since string) string {
	return withQuery("/v1/decisions/stats", map[string]string{"workspace": workspace, "kind": kind, "scope": scope, "since": since})
}

// BuildDecisionFeedback builds POST /v1/decisions/{id}/feedback.
func BuildDecisionFeedback(id, value string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: BuildDecisionPath(id) + "/feedback", Body: map[string]any{"value": value}}
}

// BuildDecisionTest builds POST /v1/decisions/test.
func BuildDecisionTest(kind, text string, facts map[string]string) HTTPRequest {
	body := map[string]any{"kind": kind, "text": text}
	if len(facts) > 0 {
		body["facts"] = facts
	}
	return HTTPRequest{Method: "POST", Path: "/v1/decisions/test", Body: body}
}

// PauseSpec is the body of POST /v1/pauses and PATCH /v1/pauses/{id}. An
// empty field is not sent. Until is RFC 3339 or "reset"; NoEnd sends
// until "" (no end); For is a length such as "3h" or "2d".
type PauseSpec struct {
	Scope     string
	Target    string
	Workspace string
	Until     string
	NoEnd     bool
	For       string
	Missed    string
	Note      *string
}

func (p PauseSpec) body() map[string]any {
	b := map[string]any{}
	for k, v := range map[string]string{"scope": p.Scope, "target": p.Target, "workspace": p.Workspace,
		"until": p.Until, "for": p.For, "missed": p.Missed} {
		if v != "" {
			b[k] = v
		}
	}
	if p.NoEnd && p.Until == "" && p.For == "" {
		b["until"] = ""
	}
	if p.Note != nil {
		b["note"] = *p.Note
	}
	return b
}

// BuildPauseList builds GET /v1/pauses; all adds the ended pauses.
func BuildPauseList(all bool) HTTPRequest {
	path := "/v1/pauses"
	if all {
		path += "?all=true"
	}
	return HTTPRequest{Method: "GET", Path: path}
}

// BuildPauseGet builds GET /v1/pauses/{id}.
func BuildPauseGet(id string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/pauses/" + url.PathEscape(id)}
}

// BuildPauseSet builds POST /v1/pauses.
func BuildPauseSet(p PauseSpec) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/pauses", Body: p.body()}
}

// BuildPauseUpdate builds PATCH /v1/pauses/{id}.
func BuildPauseUpdate(id string, p PauseSpec) HTTPRequest {
	p.Scope, p.Target, p.Workspace = "", "", ""
	return HTTPRequest{Method: "PATCH", Path: "/v1/pauses/" + url.PathEscape(id), Body: p.body()}
}

// BuildPauseResume builds POST /v1/pauses/{id}/resume.
func BuildPauseResume(id string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/pauses/" + url.PathEscape(id) + "/resume"}
}

// BuildBackupStatus builds GET /v1/backups.
func BuildBackupStatus() HTTPRequest { return HTTPRequest{Method: "GET", Path: "/v1/backups"} }

// BuildBackupSet builds PATCH /v1/backups. sets maps a set to on or off.
func BuildBackupSet(enabled *bool, sets map[string]any) HTTPRequest {
	body := map[string]any{}
	if enabled != nil {
		body["enabled"] = *enabled
	}
	if len(sets) > 0 {
		body["sets"] = sets
	}
	return HTTPRequest{Method: "PATCH", Path: "/v1/backups", Body: body}
}

// BuildBackupRun builds POST /v1/backups/run. An empty set is each set that is on.
func BuildBackupRun(set string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/backups/run", Body: map[string]any{"set": set}}
}

// BuildBackupStorage builds GET /v1/backups/storage.
func BuildBackupStorage() HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/backups/storage"}
}

// BuildBackupLeaveOut builds PUT /v1/backups/left-out.
func BuildBackupLeaveOut(workspaceID, path string, out bool) HTTPRequest {
	return HTTPRequest{Method: "PUT", Path: "/v1/backups/left-out", Body: map[string]any{"workspace_id": workspaceID, "path": path, "out": out}}
}

// BuildBackupSets builds GET /v1/backups/sets: all sets of the account.
func BuildBackupSets() HTTPRequest { return HTTPRequest{Method: "GET", Path: "/v1/backups/sets"} }

// BuildBackupDays builds GET /v1/backups/sets/{set}/days.
func BuildBackupDays(set string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/backups/sets/" + url.PathEscape(set) + "/days"}
}

// BuildBackupSetDelete builds DELETE /v1/backups/sets/{set}.
func BuildBackupSetDelete(set string, confirm bool) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: withQuery("/v1/backups/sets/"+url.PathEscape(set), confirmQ(confirm))}
}

// BuildBackupReset builds POST /v1/backups/reset.
func BuildBackupReset(confirm bool) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: withQuery("/v1/backups/reset", confirmQ(confirm))}
}

// BuildBackupOp builds GET /v1/backups/ops/{id}.
func BuildBackupOp(id string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/backups/ops/" + url.PathEscape(id)}
}

// BuildBackupCancel builds POST /v1/backups/ops/{id}/cancel.
func BuildBackupCancel(id string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/backups/ops/" + url.PathEscape(id) + "/cancel"}
}

// BuildBackupSaveFile builds POST /v1/backups/files. An empty path keeps the
// file for a download.
func BuildBackupSaveFile(workspaceID, path string) HTTPRequest {
	body := map[string]any{"workspace_id": workspaceID}
	if path != "" {
		body["path"] = path
	}
	return HTTPRequest{Method: "POST", Path: "/v1/backups/files", Body: body}
}

// BuildBackupDay builds GET /v1/backups/sets/{set}/days/{id}. day is the id
// of a backup or a date.
func BuildBackupDay(set, day string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/backups/sets/" + url.PathEscape(set) + "/days/" + url.PathEscape(day)}
}

// BuildBackupFiles builds GET /v1/backups/sets/{set}/days/{id}/files/{part}.
func BuildBackupFiles(set, day, part, after string) HTTPRequest {
	req := BuildBackupDay(set, day)
	req.Path = withQuery(req.Path+"/files/"+url.PathEscape(part), map[string]string{"after": after})
	return req
}

// BuildBackupFileOpen builds POST /v1/backups/files/open for a file on the machine.
func BuildBackupFileOpen(path string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/backups/files/open", Body: map[string]any{"path": path}}
}

// BuildBackupRestore builds POST /v1/backups/restore.
func BuildBackupRestore(body map[string]any, confirm bool) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: withQuery("/v1/backups/restore", confirmQ(confirm)), Body: body}
}

// BuildBackupNeeds builds GET /v1/backups/needs.
func BuildBackupNeeds() HTTPRequest { return HTTPRequest{Method: "GET", Path: "/v1/backups/needs"} }

// BuildBackupStart builds POST /v1/backups/start.
func BuildBackupStart() HTTPRequest { return HTTPRequest{Method: "POST", Path: "/v1/backups/start"} }

// BuildBackupKey builds POST /v1/backups/key and its reveal and saved steps.
func BuildBackupKey(step string) HTTPRequest {
	path := "/v1/backups/key"
	if step != "" {
		path += "/" + step
	}
	return HTTPRequest{Method: "POST", Path: path}
}

// BuildBackupKeyEnter builds PUT /v1/backups/key.
func BuildBackupKeyEnter(key string) HTTPRequest {
	return HTTPRequest{Method: "PUT", Path: "/v1/backups/key", Body: map[string]any{"key": key}}
}

// BuildBackupKeyFetch builds POST /v1/backups/key/fetch.
func BuildBackupKeyFetch(machine string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/backups/key/fetch", Body: map[string]any{"machine": machine}}
}

func sharePasswordPath(ref string) string { return "/v1/share-passwords/" + url.PathEscape(ref) }

// TemplateRef names one template. Scope (workspace, global or official) and
// Workspace pick it when a name is in more than one source. An empty Scope
// takes the narrowest source.
type TemplateRef struct {
	Name      string
	Scope     string
	Workspace string
}

// Query is the ?scope=&workspace= part of a template call.
func (r TemplateRef) Query() url.Values {
	q := url.Values{}
	if r.Scope != "" {
		q.Set("scope", r.Scope)
	}
	if r.Workspace != "" {
		q.Set("workspace", r.Workspace)
	}
	return q
}

func (r TemplateRef) path(tail string, kv map[string]string) string {
	return withQuery("/v1/templates/"+url.PathEscape(r.Name)+tail, mergeQ(map[string]string{"scope": r.Scope, "workspace": r.Workspace}, kv))
}

// TemplateFiles is the file root of a template: /v1/templates/{name}/files.
func TemplateFiles(r TemplateRef) FileRoot {
	base := "/v1/templates/" + url.PathEscape(r.Name)
	return FileRoot{files: base + "/files", folders: base + "/folders", q: mergeQ(map[string]string{"scope": r.Scope, "workspace": r.Workspace})}
}

// TemplateList builds GET /v1/templates.
func TemplateList(workspace, source, q string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: withQuery("/v1/templates", map[string]string{"workspace": workspace, "source": source, "q": q})}
}

// TemplateGet builds GET /v1/templates/{name}.
func TemplateGet(r TemplateRef) HTTPRequest { return HTTPRequest{Method: "GET", Path: r.path("", nil)} }

// TemplateExport builds GET /v1/templates/{name}/export. The reply is the
// bundle bytes. An empty version takes the publish file, then 0.0.<revision>.
func TemplateExport(r TemplateRef, version string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: r.path("/export", map[string]string{"version": version})}
}

// TemplateExportTo builds POST /v1/templates/{name}/export. The daemon writes
// the bundle to path in the workspace. The workspace also picks the template
// when the scope is workspace.
func TemplateExportTo(r TemplateRef, version, workspace, path string) HTTPRequest {
	body := map[string]any{"workspace": workspace, "path": path}
	if r.Scope != "" {
		body["scope"] = r.Scope
	}
	if version != "" {
		body["version"] = version
	}
	return HTTPRequest{Method: "POST", Path: "/v1/templates/" + url.PathEscape(r.Name) + "/export", Body: body}
}

// TemplateCheckURL builds POST /v1/templates/sources/check for a link.
func TemplateCheckURL(link string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/templates/sources/check", Body: map[string]any{"url": link}}
}

// TemplateCheckPath builds POST /v1/templates/sources/check for a bundle
// file in a workspace.
func TemplateCheckPath(workspace, path string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: "/v1/templates/sources/check", Body: map[string]any{"workspace": workspace, "path": path}}
}

// TemplateCheckFile builds POST /v1/templates/sources/check with the bundle
// bytes as the body.
func TemplateCheckFile(workspace, name string, data []byte) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: withQuery("/v1/templates/sources/check", map[string]string{"workspace": workspace, "filename": name}), Raw: data, ContentType: "application/gzip"}
}

// TemplateCheckCatalog builds POST /v1/templates/sources/check for a template
// of the public catalog. An empty version is the latest. The workspace sets the
// scope of the connections that the check counts.
func TemplateCheckCatalog(name, version, workspace string) HTTPRequest {
	body := map[string]any{"catalog": name}
	if version != "" {
		body["version"] = version
	}
	if workspace != "" {
		body["workspace"] = workspace
	}
	return HTTPRequest{Method: "POST", Path: "/v1/templates/sources/check", Body: body}
}

// TemplateSearchOpts is the filter of GET /v1/templates/catalog. Empty fields
// stay out.
type TemplateSearchOpts struct {
	Q, Publisher, Workspace, Cursor string
	Tags                            []string
	Featured, WorksWith             bool
	Limit                           int
}

// TemplateSearch builds GET /v1/templates/catalog.
func TemplateSearch(o TemplateSearchOpts) HTTPRequest {
	q := url.Values{}
	for k, v := range map[string]string{"q": o.Q, "publisher": o.Publisher, "workspace": o.Workspace, "cursor": o.Cursor} {
		if v != "" {
			q.Set(k, v)
		}
	}
	for _, t := range o.Tags {
		q.Add("tag", t)
	}
	if o.Featured {
		q.Set("featured", "true")
	}
	if o.WorksWith {
		q.Set("works_with", "true")
	}
	if o.Limit > 0 {
		q.Set("limit", strconv.Itoa(o.Limit))
	}
	path := "/v1/templates/catalog"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	return HTTPRequest{Method: "GET", Path: path}
}

// TemplateCheckGet builds GET /v1/templates/sources/check/{id}.
func TemplateCheckGet(id string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: "/v1/templates/sources/check/" + url.PathEscape(id)}
}

// TemplateImportOpts is the POST /v1/templates/import body. Set CheckID, URL,
// or Catalog (with an optional Version). Scope is workspace or global.
type TemplateImportOpts struct {
	CheckID, URL, Catalog, Version, Scope, Workspace, Name string
}

// TemplateImport builds POST /v1/templates/import.
func TemplateImport(o TemplateImportOpts) HTTPRequest {
	src := map[string]any{}
	if o.CheckID != "" {
		src["check_id"] = o.CheckID
	}
	if o.URL != "" {
		src["url"] = o.URL
	}
	if o.Catalog != "" {
		src["catalog"] = o.Catalog
	}
	if o.Version != "" {
		src["version"] = o.Version
	}
	body := map[string]any{"source": src}
	for k, v := range map[string]string{"scope": o.Scope, "workspace": o.Workspace, "name": o.Name} {
		if v != "" {
			body[k] = v
		}
	}
	return HTTPRequest{Method: "POST", Path: "/v1/templates/import", Body: body}
}

// TemplateCheckUpdates builds POST /v1/templates/check-updates. An empty
// name checks each install. The workspace picks the install of a workspace;
// without it, the install for all workspaces.
func TemplateCheckUpdates(name, workspace string) HTTPRequest {
	body := map[string]any{}
	for k, v := range map[string]string{"name": name, "workspace": workspace} {
		if v != "" {
			body[k] = v
		}
	}
	return HTTPRequest{Method: "POST", Path: "/v1/templates/check-updates", Body: body}
}

// TemplateUpdatePreview builds GET /v1/templates/{name}/update.
func TemplateUpdatePreview(name, workspace string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: withQuery("/v1/templates/"+url.PathEscape(name)+"/update", map[string]string{"workspace": workspace})}
}

// TemplateUpdateApply builds POST /v1/templates/{name}/update. Values are the
// input values for each agent, keyed <workspace_id>/<agent>.
func TemplateUpdateApply(name, workspace, checkID string, values map[string]map[string]string) HTTPRequest {
	body := map[string]any{"check_id": checkID}
	if workspace != "" {
		body["workspace"] = workspace
	}
	if len(values) > 0 {
		body["values"] = values
	}
	return HTTPRequest{Method: "POST", Path: "/v1/templates/" + url.PathEscape(name) + "/update", Body: body}
}

// TemplateNew is the POST /v1/templates body. Scope is workspace or global.
type TemplateNew struct {
	Scope, Workspace, Name, Title, Description, Content string
}

// TemplateCreate builds POST /v1/templates.
func TemplateCreate(n TemplateNew) HTTPRequest {
	body := map[string]any{"scope": n.Scope, "name": n.Name}
	for k, v := range map[string]string{"workspace": n.Workspace, "title": n.Title, "description": n.Description, "content": n.Content} {
		if v != "" {
			body[k] = v
		}
	}
	return HTTPRequest{Method: "POST", Path: "/v1/templates", Body: body}
}

// TemplateCopy builds POST /v1/templates/{name}/copy. to is workspace or
// global. A copy to a workspace goes to the workspace of the ref.
func TemplateCopy(r TemplateRef, to, newName string) HTTPRequest {
	body := map[string]any{"to": to}
	if r.Workspace != "" {
		body["workspace"] = r.Workspace
	}
	if newName != "" {
		body["new_name"] = newName
	}
	return HTTPRequest{Method: "POST", Path: r.path("/copy", nil), Body: body}
}

// TemplateSave is the PUT /v1/templates/{name} body: TEMPLATE.md and many
// job files in one write. A nil job value removes the job and needs Confirm.
type TemplateSave struct {
	Content *string
	Jobs    map[string]*string
	Confirm bool
	IfMatch string
}

// TemplatePut builds PUT /v1/templates/{name}.
func TemplatePut(r TemplateRef, v TemplateSave) HTTPRequest {
	body := map[string]any{}
	if v.Content != nil {
		body["content"] = *v.Content
	}
	if v.Jobs != nil {
		body["jobs"] = v.Jobs
	}
	if v.Confirm {
		body["confirm"] = true
	}
	return HTTPRequest{Method: "PUT", Path: r.path("", nil), Body: body, IfMatch: v.IfMatch}
}

// TemplatePatch builds PATCH /v1/templates/{name}. fields holds the keys of
// TEMPLATE.md and instructions.
func TemplatePatch(r TemplateRef, fields map[string]any, ifMatch string) HTTPRequest {
	return HTTPRequest{Method: "PATCH", Path: r.path("", nil), Body: fields, IfMatch: ifMatch}
}

// TemplateDelete builds DELETE /v1/templates/{name}.
func TemplateDelete(r TemplateRef, confirm bool) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: r.path("", confirmQ(confirm))}
}

// TemplateJobSpec is the POST /v1/templates/{name}/jobs body. A job has a
// prompt or steps.
type TemplateJobSpec struct {
	Name, Title, Description, Prompt string
	SuggestedTriggers                []any
	Steps, Outputs                   any
	OnFail                           string
	Harness, Connectors, Skills      any
	Memory                           any
}

// TemplateJobAdd builds POST /v1/templates/{name}/jobs.
func TemplateJobAdd(r TemplateRef, j TemplateJobSpec, ifMatch string) HTTPRequest {
	body := map[string]any{"name": j.Name, "prompt": j.Prompt}
	for k, v := range map[string]string{"title": j.Title, "description": j.Description, "on_fail": j.OnFail} {
		if v != "" {
			body[k] = v
		}
	}
	if len(j.SuggestedTriggers) > 0 {
		body["suggested_triggers"] = j.SuggestedTriggers
	}
	for k, v := range map[string]any{"steps": j.Steps, "outputs": j.Outputs, "harness": j.Harness, "connectors": j.Connectors, "skills": j.Skills, "memory": j.Memory} {
		if v != nil {
			body[k] = v
		}
	}
	return HTTPRequest{Method: "POST", Path: r.path("/jobs", nil), Body: body, IfMatch: ifMatch}
}

// TemplateJobPut builds PUT /v1/templates/{name}/jobs/{job}.
func TemplateJobPut(r TemplateRef, job, content, ifMatch string) HTTPRequest {
	return HTTPRequest{Method: "PUT", Path: r.path("/jobs/"+url.PathEscape(job), nil), Body: map[string]string{"content": content}, IfMatch: ifMatch}
}

// TemplateJobPatch builds PATCH /v1/templates/{name}/jobs/{job}. A nil field
// removes its key.
func TemplateJobPatch(r TemplateRef, job string, fields map[string]any, ifMatch string) HTTPRequest {
	return HTTPRequest{Method: "PATCH", Path: r.path("/jobs/"+url.PathEscape(job), nil), Body: fields, IfMatch: ifMatch}
}

// TemplateJobDelete builds DELETE /v1/templates/{name}/jobs/{job}.
func TemplateJobDelete(r TemplateRef, job string, confirm bool, ifMatch string) HTTPRequest {
	return HTTPRequest{Method: "DELETE", Path: r.path("/jobs/"+url.PathEscape(job), confirmQ(confirm)), IfMatch: ifMatch}
}

// AgentLinkSpec is the POST …/agents/{name}/link body.
type AgentLinkSpec struct {
	Ref           string
	Inputs        map[string]string
	Title         string
	Description   string
	Contacts      []string
	ContactsOther string
	MoveToNotes   bool
}

// AgentLink builds POST /v1/workspaces/{id}/agents/{name}/link.
func AgentLink(workspaceID, name string, l AgentLinkSpec) HTTPRequest {
	body := map[string]any{"ref": l.Ref}
	if len(l.Inputs) > 0 {
		body["inputs"] = l.Inputs
	}
	for k, v := range map[string]string{"title": l.Title, "description": l.Description, "contacts_other": l.ContactsOther} {
		if v != "" {
			body[k] = v
		}
	}
	if len(l.Contacts) > 0 {
		body["contacts"] = l.Contacts
	}
	if l.MoveToNotes {
		body["move_to_notes"] = true
	}
	return HTTPRequest{Method: "POST", Path: BuildAgentGetPath(workspaceID, name) + "/link", Body: body}
}

// AgentUnlink builds POST /v1/workspaces/{id}/agents/{name}/unlink.
func AgentUnlink(workspaceID, name string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: BuildAgentGetPath(workspaceID, name) + "/unlink", Body: map[string]any{}}
}

// AgentRelink builds POST /v1/workspaces/{id}/agents/{name}/relink. An empty
// ref keeps the template of the agent. Jobs false leaves the unlinked jobs
// as own copies.
func AgentRelink(workspaceID, name, ref string, moveToNotes, jobs bool) HTTPRequest {
	body := map[string]any{"jobs": jobs}
	if ref != "" {
		body["ref"] = ref
	}
	if moveToNotes {
		body["move_to_notes"] = true
	}
	return HTTPRequest{Method: "POST", Path: BuildAgentGetPath(workspaceID, name) + "/relink", Body: body}
}

// AgentTemplateGet builds GET /v1/workspaces/{id}/agents/{name}/template.
func AgentTemplateGet(workspaceID, name string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: BuildAgentGetPath(workspaceID, name) + "/template"}
}

// AgentTemplateInputs builds PATCH …/agents/{name}/template. A nil value
// removes the key.
func AgentTemplateInputs(workspaceID, name string, inputs map[string]*string, ifMatch string) HTTPRequest {
	return HTTPRequest{Method: "PATCH", Path: BuildAgentGetPath(workspaceID, name) + "/template", Body: map[string]any{"inputs": inputs}, IfMatch: ifMatch}
}

// JobUnlink builds POST /v1/jobs/{name}/unlink.
func JobUnlink(name, workspace string) HTTPRequest {
	return HTTPRequest{Method: "POST", Path: jobLinkPath(name, workspace, "unlink"), Body: map[string]any{}}
}

// JobRelink builds POST /v1/jobs/{name}/relink. ref is <template>/<job>.
func JobRelink(name, workspace string, moveToNotes bool, ref string) HTTPRequest {
	body := map[string]any{}
	if moveToNotes {
		body["move_to_notes"] = true
	}
	if ref != "" {
		body["ref"] = ref
	}
	return HTTPRequest{Method: "POST", Path: jobLinkPath(name, workspace, "relink"), Body: body}
}

// JobTemplate builds GET /v1/jobs/{name}/template.
func JobTemplate(name, workspace string) HTTPRequest {
	return HTTPRequest{Method: "GET", Path: jobLinkPath(name, workspace, "template")}
}

func jobLinkPath(name, workspace, verb string) string {
	return withQuery("/v1/jobs/"+url.PathEscape(name)+"/"+verb, workspaceQ(workspace))
}

// stepBase is the path of the steps routes of a job. An owned job name
// has a slash, which goes in the path escaped.
func stepBase(job string) string {
	return "/v1/jobs/" + url.PathEscape(job)
}

func changeBase(job, change string) string {
	return stepBase(job) + "/changes/" + url.PathEscape(cmp.Or(change, "latest"))
}

func conversationReactionPath(id, message string) string {
	return "/v1/conversations/" + url.PathEscape(id) + "/messages/" + url.PathEscape(message) + "/reaction"
}

func toolItemPath(id string) string { return "/v1/tool-items/" + url.PathEscape(id) }
