package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/chains"
	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/followups"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/platform"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/schedule"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

func (s *Server) routeFollowUps(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/follow-ups", s.handleFollowUpsCreate)
	mux.HandleFunc("GET /v1/follow-ups", s.handleFollowUpsList)
	mux.HandleFunc("GET /v1/follow-ups/{id}", s.handleFollowUpGet)
	mux.HandleFunc("PATCH /v1/follow-ups/{id}", s.handleFollowUpEdit)
	mux.HandleFunc("POST /v1/follow-ups/{id}/run", s.handleFollowUpRun)
	mux.HandleFunc("POST /v1/follow-ups/{id}/cancel", s.handleFollowUpCancel)
	mux.HandleFunc("POST /v1/follow-ups/{id}/make-job", s.handleFollowUpMakeJob)
}

// followUpClient is the display-only client block of a follow-up add.
type followUpClient struct {
	App       string `json:"app"`
	SessionID string `json:"session_id"`
	Folder    string `json:"folder"`
}

type followUpCreateRequest struct {
	Workspace string         `json:"workspace"`
	Agent     string         `json:"agent"`
	Text      string         `json:"text"`
	In        string         `json:"in"`
	At        string         `json:"at"`
	DueAt     string         `json:"due_at"`
	IfMissed  string         `json:"if_missed"`
	Session   string         `json:"session"`
	Client    followUpClient `json:"client"`
}

type followUpEditRequest struct {
	In       string  `json:"in"`
	At       string  `json:"at"`
	DueAt    string  `json:"due_at"`
	Text     *string `json:"text"`
	Revision int64   `json:"revision"`
}

type followUpMakeJobRequest struct {
	Name     string `json:"name"`
	Every    string `json:"every"`
	Cron     string `json:"cron"`
	Timezone string `json:"timezone"`
}

// followUpTimeZone is the zone for follow-up times: user.timezone, or the
// zone of this machine.
func followUpTimeZone() string {
	if c, err := config.Load(); err == nil && c != nil {
		if z := c.User.TimeZoneOrLocal(); z != "" {
			return z
		}
	}
	if z := platform.LocalTimeZone(); z != "" {
		return z
	}
	return "UTC"
}

// followUpLocation loads the user zone, falling back to UTC.
func followUpLocation() (string, *time.Location) {
	zone := followUpTimeZone()
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return "UTC", time.UTC
	}
	return zone, loc
}

// parseFollowUpWhen reads exactly one of in, at, or due_at.
func parseFollowUpWhen(in, at, dueAt string) (time.Time, string, error) {
	in, at, dueAt = strings.TrimSpace(in), strings.TrimSpace(at), strings.TrimSpace(dueAt)
	n := 0
	for _, v := range []string{in, at, dueAt} {
		if v != "" {
			n++
		}
	}
	if n != 1 {
		return time.Time{}, "", fmt.Errorf("set exactly one of in, at, or due_at")
	}
	zone, loc := followUpLocation()
	if dueAt != "" {
		t, err := time.Parse(time.RFC3339, dueAt)
		if err != nil {
			return time.Time{}, "", fmt.Errorf("due_at must be an RFC3339 time")
		}
		return t.UTC(), zone, nil
	}
	t, err := followups.ParseWhen(in, at, time.Now().UTC(), loc)
	if err != nil {
		return time.Time{}, "", err
	}
	return t.UTC(), zone, nil
}

// parseFollowUpDueBefore reads an RFC3339 time or a duration from now.
func parseFollowUpDueBefore(v string) (time.Time, error) {
	v = strings.TrimSpace(v)
	if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
		return t.UTC(), nil
	}
	if d, err := time.ParseDuration(v); err == nil {
		return time.Now().UTC().Add(d), nil
	}
	return time.Time{}, fmt.Errorf("want RFC3339 or a duration such as 24h, got %q", v)
}

// followUpSource fills the trusted source fields from the caller and the
// display fields from the body.
func followUpSource(r *http.Request, client followUpClient) followups.Source {
	src := followups.Source{App: client.App, Session: client.SessionID, Folder: client.Folder}
	ctx := r.Context()
	if scope, ok := scopeFrom(ctx); ok {
		src.Kind, src.RunID, src.AgentID = "agent", scope.runID, scope.agentID
		return src
	}
	if a, ok := tools.ActorFrom(ctx); ok {
		switch a.Kind {
		case "assistant":
			src.Kind, src.ConversationID, src.AgentID = "assistant", a.Conversation, a.JobID
			return src
		case "agent":
			src.Kind, src.RunID, src.AgentID = "agent", a.RunID, a.JobID
			return src
		case "job":
			src.Kind, src.RunID, src.AgentID = "job", a.RunID, a.JobID
			return src
		case tools.ActorRemote, "mcp":
			src.Kind = "mcp"
			return src
		}
	}
	if client.App == "cli" {
		src.Kind = "cli"
		return src
	}
	if tools.Via(ctx) == "mcp" {
		src.Kind = "mcp"
		return src
	}
	src.Kind = "person"
	return src
}

func followUpCaller(src followups.Source) chains.FollowUpCaller {
	return chains.FollowUpCaller{Actor: src.Kind, RunID: src.RunID, Kind: src.Kind}
}

// scanFollowUpErr maps a follow-up service error to its HTTP envelope.
func scanFollowUpErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, followups.ErrInvalid):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	case errors.Is(err, followups.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, followups.ErrConflict):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

// resolveFollowUpAgent finds an agent by name or ID and its team row.
func (s *Server) resolveFollowUpAgent(w http.ResponseWriter, r *http.Request, wsID, ref string) (workspaces.JobRow, *workspaces.TeamAgent, bool) {
	row, err := s.findAgentRow(r.Context(), wsID, ref)
	if err != nil {
		writeResolveErr(w, err, "agent")
		return workspaces.JobRow{}, nil, false
	}
	team, err := s.ws.TeamAgents(r.Context(), row.WorkspaceID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return workspaces.JobRow{}, nil, false
	}
	for i := range team {
		if team[i].ID == row.ID {
			return row, &team[i], true
		}
	}
	writeErr(w, http.StatusNotFound, "not_found", "agent not found")
	return workspaces.JobRow{}, nil, false
}

// followUpAgentByID resolves the agent of a stored follow-up.
func (s *Server) followUpAgentByID(w http.ResponseWriter, r *http.Request, f followups.FollowUp) (workspaces.JobRow, *workspaces.TeamAgent, bool) {
	row, err := s.ws.JobByID(r.Context(), f.AgentID)
	if err != nil || row.WorkspaceID != f.WorkspaceID || row.RetiredAt != "" || row.Kind != runs.KindAgent {
		writeErr(w, http.StatusNotFound, "not_found", "agent not found")
		return workspaces.JobRow{}, nil, false
	}
	team, err := s.ws.TeamAgents(r.Context(), f.WorkspaceID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return workspaces.JobRow{}, nil, false
	}
	for i := range team {
		if team[i].ID == row.ID {
			return *row, &team[i], true
		}
	}
	writeErr(w, http.StatusNotFound, "not_found", "agent not found")
	return workspaces.JobRow{}, nil, false
}

// requireFollowUpMay checks MayFollowUp for the stored source of f.
func (s *Server) requireFollowUpMay(w http.ResponseWriter, r *http.Request, f followups.FollowUp, target *workspaces.TeamAgent) bool {
	if s.chains == nil {
		return true
	}
	if err := s.chains.MayFollowUp(r.Context(), followUpCaller(f.Source), *target); err != nil {
		writeChainErr(w, err)
		return false
	}
	return true
}

// requireFollowUpOwnership limits an agent run to the follow-ups that it made
// or that are for it. forSelfOnly also requires the follow-up to be for the
// caller agent (make-job).
func (s *Server) requireFollowUpOwnership(w http.ResponseWriter, r *http.Request, f followups.FollowUp, forSelfOnly bool) bool {
	scope, ok := scopeFrom(r.Context())
	if !ok {
		return true
	}
	if f.AgentID == scope.agentID {
		return true
	}
	if forSelfOnly {
		writeErr(w, http.StatusForbidden, "forbidden", "An agent can change only its own follow-ups.")
		return false
	}
	if f.Source.AgentID == scope.agentID {
		return true
	}
	if f.Source.RunID != "" {
		var jobID string
		if err := s.st.DB().QueryRowContext(r.Context(), `SELECT job_id FROM runs WHERE id = ?`, f.Source.RunID).Scan(&jobID); err == nil && jobID == scope.agentID {
			return true
		}
	}
	writeErr(w, http.StatusForbidden, "forbidden", "An agent can change only its own follow-ups.")
	return false
}

func (s *Server) loadFollowUp(w http.ResponseWriter, r *http.Request) (followups.FollowUp, bool) {
	f, err := s.followups.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		scanFollowUpErr(w, err)
		return followups.FollowUp{}, false
	}
	return f, true
}

func (s *Server) handleFollowUpsCreate(w http.ResponseWriter, r *http.Request) {
	var body followUpCreateRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	ctx := r.Context()
	src := followUpSource(r, body.Client)
	workspaceRef := strings.TrimSpace(body.Workspace)
	if workspaceRef == "" {
		if scope, ok := scopeFrom(ctx); ok {
			workspaceRef = scope.workspaceID
		} else if a, ok := tools.ActorFrom(ctx); ok && a.WorkspaceID != "" {
			workspaceRef = a.WorkspaceID
		}
	}
	ws, ok := s.findWorkspace(ctx, w, workspaceRef)
	if !ok {
		return
	}
	agentRef := strings.TrimSpace(body.Agent)
	if agentRef == "" {
		if scope, ok := scopeFrom(ctx); ok {
			agentRef = scope.agent
		}
	}
	if agentRef == "" {
		writeErr(w, http.StatusBadRequest, "validation", "agent is required")
		return
	}
	row, target, ok := s.resolveFollowUpAgent(w, r, ws.ID, agentRef)
	if !ok {
		return
	}
	if s.chains != nil {
		if err := s.chains.MayFollowUp(ctx, followUpCaller(src), *target); err != nil {
			writeChainErr(w, err)
			return
		}
	}
	due, zone, err := parseFollowUpWhen(body.In, body.At, body.DueAt)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	f, err := s.followups.Add(ctx, followups.AddOpts{
		WorkspaceID: ws.ID, AgentID: row.ID, Text: body.Text, DueAt: due, TimeZone: zone,
		IfMissed: followups.IfMissed(body.IfMissed), Session: followups.Session(body.Session), Source: src,
	})
	if err != nil {
		scanFollowUpErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, f)
}

func (s *Server) handleFollowUpsList(w http.ResponseWriter, r *http.Request) { //nolint:gocyclo,funlen // one branch per list filter
	ctx, q := r.Context(), r.URL.Query()
	wsID := s.workspaceID(ctx, strings.TrimSpace(q.Get("workspace")))
	agentID := ""
	if ref := strings.TrimSpace(q.Get("agent")); ref != "" {
		row, err := s.findAgentRow(ctx, wsID, ref)
		if err != nil {
			writeResolveErr(w, err, "agent")
			return
		}
		agentID = row.ID
	}
	var states []followups.State
	for _, v := range strings.Split(q.Get("state"), ",") {
		v = strings.TrimSpace(v)
		if v == "" || v == "all" {
			continue
		}
		switch st := followups.State(v); st {
		case followups.StateWaiting, followups.StateDone, followups.StateSkipped, followups.StateCanceled:
			states = append(states, st)
		default:
			writeErrDetails(w, http.StatusBadRequest, "validation", fmt.Sprintf("unknown state %q", v), map[string]any{"field": "state"})
			return
		}
	}
	var dueBefore *time.Time
	if v := strings.TrimSpace(q.Get("due_before")); v != "" {
		t, err := parseFollowUpDueBefore(v)
		if err != nil {
			writeErrDetails(w, http.StatusBadRequest, "validation", "due_before: "+err.Error(), map[string]any{"field": "due_before"})
			return
		}
		dueBefore = &t
	}
	limit, hasLimit := 0, false
	if v := strings.TrimSpace(q.Get("limit")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeErrDetails(w, http.StatusBadRequest, "validation", fmt.Sprintf("limit %q: use a number of 0 or more", v), map[string]any{"field": "limit"})
			return
		}
		limit, hasLimit = n, true
	}
	prefix := strings.TrimSpace(q.Get("id_prefix"))
	if prefix != "" {
		list, _, err := s.followups.List(ctx, followups.ListOpts{
			WorkspaceID: wsID, AgentID: agentID, States: states, DueBefore: dueBefore, IDPrefix: prefix, Limit: 2,
		})
		if err != nil {
			scanFollowUpErr(w, err)
			return
		}
		if len(list) > 1 {
			writeErr(w, http.StatusConflict, "conflict", fmt.Sprintf("id_prefix %q matches more than one follow-up", prefix))
			return
		}
		counts, err := s.followups.CountWaiting(ctx, wsID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"follow_ups": list, "next": "", "counts": map[string]int{"waiting": counts},
		})
		return
	}
	list := []followups.FollowUp{}
	next := ""
	if !hasLimit || limit != 0 {
		l, n, err := s.followups.List(ctx, followups.ListOpts{
			WorkspaceID: wsID, AgentID: agentID, States: states, DueBefore: dueBefore,
			Limit: limit, After: strings.TrimSpace(q.Get("after")),
		})
		if err != nil {
			scanFollowUpErr(w, err)
			return
		}
		list, next = l, n
	}
	counts, err := s.followups.CountWaiting(ctx, wsID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"follow_ups": list, "next": next, "counts": map[string]int{"waiting": counts},
	})
}

func (s *Server) handleFollowUpGet(w http.ResponseWriter, r *http.Request) {
	f, ok := s.loadFollowUp(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, f)
}

func (s *Server) handleFollowUpEdit(w http.ResponseWriter, r *http.Request) {
	var body followUpEditRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	f, ok := s.loadFollowUp(w, r)
	if !ok {
		return
	}
	if !s.requireFollowUpOwnership(w, r, f, false) {
		return
	}
	opts := followups.EditOpts{Text: body.Text, Revision: body.Revision}
	if strings.TrimSpace(body.In) != "" || strings.TrimSpace(body.At) != "" || strings.TrimSpace(body.DueAt) != "" {
		due, zone, err := parseFollowUpWhen(body.In, body.At, body.DueAt)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "validation", err.Error())
			return
		}
		opts.DueAt, opts.TimeZone = &due, &zone
	}
	updated, err := s.followups.Edit(r.Context(), f.ID, opts)
	if err != nil {
		scanFollowUpErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// responseCapture records one handler response for composition.
type responseCapture struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (c *responseCapture) Header() http.Header { return c.header }
func (c *responseCapture) Write(p []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	return c.body.Write(p)
}
func (c *responseCapture) WriteHeader(code int) {
	if c.status == 0 {
		c.status = code
	}
}

func replayCapture(w http.ResponseWriter, c *responseCapture) {
	for k, vs := range c.header {
		w.Header()[k] = vs
	}
	code := c.status
	if code == 0 {
		code = http.StatusInternalServerError
	}
	w.WriteHeader(code)
	_, _ = w.Write(c.body.Bytes())
}

func (s *Server) handleFollowUpRun(w http.ResponseWriter, r *http.Request) { //nolint:gocyclo // one branch per state and body field
	f, ok := s.loadFollowUp(w, r)
	if !ok {
		return
	}
	if !s.requireFollowUpOwnership(w, r, f, false) {
		return
	}
	if f.State != followups.StateWaiting {
		writeErr(w, http.StatusConflict, "conflict", fmt.Sprintf("follow-up %s is %s", f.ID, f.State))
		return
	}
	row, target, ok := s.followUpAgentByID(w, r, f)
	if !ok {
		return
	}
	if !s.requireFollowUpMay(w, r, f, target) {
		return
	}
	body := runCreateRequest{
		Workspace: f.WorkspaceID, Job: row.Name, Kind: runs.KindAgent,
		Reason: string(runs.ReasonFollowUp), ExtraPrompt: f.Text, followUpID: f.ID,
	}
	rec := &responseCapture{header: http.Header{}}
	s.createRun(rec, r, body)
	if rec.status >= 400 || rec.status == 0 {
		replayCapture(w, rec)
		return
	}
	var queueID, runID string
	var runRaw json.RawMessage
	if rec.status == http.StatusAccepted {
		var out struct {
			QueueID string `json:"queue_id"`
		}
		if err := json.Unmarshal(rec.body.Bytes(), &out); err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
		queueID = out.QueueID
	} else {
		var out map[string]json.RawMessage
		if err := json.Unmarshal(rec.body.Bytes(), &out); err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
		runRaw = rec.body.Bytes()
		if nested, ok := out["run"]; ok && len(nested) > 0 {
			runRaw = nested
		}
		var rr struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(runRaw, &rr); err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
		runID = rr.ID
	}
	updated, err := s.followups.MarkFired(r.Context(), f.ID, runID, queueID, "run_now")
	if err != nil {
		scanFollowUpErr(w, err)
		return
	}
	if queueID != "" {
		writeJSON(w, http.StatusAccepted, map[string]any{"follow_up": updated, "queue_id": queueID})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"follow_up": updated, "run": runRaw})
}

func (s *Server) handleFollowUpCancel(w http.ResponseWriter, r *http.Request) {
	f, ok := s.loadFollowUp(w, r)
	if !ok {
		return
	}
	if !s.requireFollowUpOwnership(w, r, f, false) {
		return
	}
	updated, err := s.followups.Cancel(r.Context(), f.ID)
	if err != nil {
		scanFollowUpErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// followUpJobSlug makes the default job name from the first words of the text.
func followUpJobSlug(text string) string {
	words := strings.Fields(strings.TrimSpace(text))
	if len(words) > 4 {
		words = words[:4]
	}
	slug := job.ArtifactSlug(strings.Join(words, " "))
	if slug == "" {
		return "follow-up"
	}
	return slug
}

// uniqueFollowUpJobName adds a number suffix on a clash in the agent folder.
func (s *Server) uniqueFollowUpJobName(ctx context.Context, workspaceID, agent, base string) (string, error) {
	rows, err := s.ws.ListJobs(ctx, workspaceID)
	if err != nil {
		return "", err
	}
	taken := map[string]bool{}
	for _, row := range rows {
		taken[row.Name] = true
	}
	name := base
	for i := 2; taken[agent+"/"+name]; i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	return name, nil
}

func (s *Server) handleFollowUpMakeJob(w http.ResponseWriter, r *http.Request) { //nolint:gocyclo,funlen // one branch per requested job field
	var body followUpMakeJobRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	f, ok := s.loadFollowUp(w, r)
	if !ok {
		return
	}
	if !s.requireFollowUpOwnership(w, r, f, true) {
		return
	}
	if f.State != followups.StateWaiting {
		writeErr(w, http.StatusConflict, "conflict", fmt.Sprintf("follow-up %s is %s", f.ID, f.State))
		return
	}
	row, _, ok := s.followUpAgentByID(w, r, f)
	if !ok {
		return
	}
	if row.ArchivedAt != "" {
		writeErr(w, http.StatusConflict, "archived", fmt.Sprintf("agent %s is archived", row.Name))
		return
	}
	every, cron := strings.TrimSpace(body.Every), strings.TrimSpace(body.Cron)
	if (every == "") == (cron == "") {
		writeErr(w, http.StatusBadRequest, "validation", "set every or cron")
		return
	}
	zone := strings.TrimSpace(body.Timezone)
	if zone == "" {
		zone = followUpTimeZone()
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "validation", fmt.Sprintf("bad timezone %q", zone))
		return
	}
	var jobCron, jobEvery string
	if every != "" {
		cronSpec, interval, err := followups.ParseEvery(every, loc)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "validation", err.Error())
			return
		}
		if cronSpec != "" {
			jobCron = cronSpec
		} else {
			jobEvery = interval.String()
		}
	} else {
		jobCron = cron
		if !strings.HasPrefix(jobCron, "CRON_TZ=") && !strings.HasPrefix(jobCron, "TZ=") && zone != "" && !strings.EqualFold(zone, "UTC") {
			jobCron = "CRON_TZ=" + zone + " " + jobCron
		}
		if err := schedule.ParseSpec(jobCron); err != nil {
			writeErr(w, http.StatusBadRequest, "validation", err.Error())
			return
		}
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		name, err = s.uniqueFollowUpJobName(r.Context(), f.WorkspaceID, row.Name, followUpJobSlug(f.Text))
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
	}
	rec := &responseCapture{header: http.Header{}}
	s.createJob(rec, r, jobCreateRequest{
		Workspace: f.WorkspaceID, Agent: row.Name, Name: name, Prompt: f.Text, Cron: jobCron, Every: jobEvery,
	})
	if rec.status >= 400 || rec.status == 0 {
		replayCapture(w, rec)
		return
	}
	var jobBody map[string]any
	if err := json.Unmarshal(rec.body.Bytes(), &jobBody); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	jobName, _ := jobBody["name"].(string)
	jobRow, err := s.findJobRow(r.Context(), f.WorkspaceID, jobName)
	if err != nil {
		writeResolveErr(w, err, "job")
		return
	}
	updated, err := s.followups.MarkMadeJob(r.Context(), f.ID, jobRow.ID)
	if err != nil {
		scanFollowUpErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"follow_up": updated, "job": jobBody})
}
