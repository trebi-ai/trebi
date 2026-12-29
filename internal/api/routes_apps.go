package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/apps/records"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/audience"
	config "github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/tools"
)

// {id} is an art_ id, or a name with ?workspace=. A start, a stop, a restart,
// a write of the private network, a rename, detailed logs, and the choice of the agents are
// for a person and for the assistant: each handler refuses a run, also for a
// new restore point and a restore of the data. An agent
// run may go back to a version of the app of its owner. Only a person can
// allow or deny an app. A run of the owner agent, or of an agent that a
// person added, may start a tool of the app and report its end: the CLI of
// the run calls both routes from this machine. The run of an agent reaches only
// the apps of the agent and of its jobs, and the apps that a person added it
// to. Each other app is not found. Only the owner can change the look or go
// back to a version. The service of an app sends notices with its app token, and a person on
// this machine can send one as a test. A person, the assistant, and a run of an agent that uses the
// app read and write its records. A call of an operation follows these rules.
// The chat threads are private: a person and the assistant list and delete
// them. The other reads are for all. A paired phone with a person reaches only
// the apps that its person may see (personViewGate).
func (s *Server) routeApps(mux *http.ServeMux) { //nolint:dupl // a route table, not logic
	mux.HandleFunc("GET /v1/apps", s.handleAppList)
	mux.HandleFunc("GET /v1/apps/network", s.handleAppNetworkGet)
	mux.HandleFunc("PUT /v1/apps/network", s.handleAppNetworkPut)
	mux.HandleFunc("GET /v1/apps/design", s.handleAppDesignKit)
	mux.HandleFunc("GET /v1/apps/{id}", s.handleAppGet)
	mux.HandleFunc("PUT /v1/apps/{id}/design", s.handleAppDesignSet)
	mux.HandleFunc("DELETE /v1/apps/{id}/design", s.handleAppDesignReset)
	mux.HandleFunc("POST /v1/apps/{id}/start", s.handleAppStart)
	mux.HandleFunc("POST /v1/apps/{id}/stop", s.handleAppStop)
	mux.HandleFunc("POST /v1/apps/{id}/restart", s.handleAppRestart)
	mux.HandleFunc("POST /v1/apps/{id}/approval/decide", s.handleAppApprovalDecide)
	mux.HandleFunc("GET /v1/apps/{id}/reviews", s.handleAppReviews)
	mux.HandleFunc("POST /v1/apps/{id}/reviews", s.handleAppReview)
	mux.HandleFunc("GET /v1/apps/{id}/logs", s.handleAppLogs)
	mux.HandleFunc("POST /v1/apps/{id}/logs/detail", s.handleAppLogDetail)
	mux.HandleFunc("GET /v1/apps/{id}/data", s.handleAppData)
	mux.HandleFunc("GET /v1/apps/{id}/renders/{n}", s.handleAppRender)
	mux.HandleFunc("GET /v1/apps/{id}/renders/{n}/{shot}", s.handleAppRenderShot)
	mux.HandleFunc("POST /v1/apps/{id}/restore", s.handleAppRestore)
	mux.HandleFunc("GET /v1/apps/{id}/points", s.handleAppPointList)
	mux.HandleFunc("POST /v1/apps/{id}/points", s.handleAppPointTake)
	mux.HandleFunc("POST /v1/apps/{id}/points/{point}/restore", s.handleAppPointRestore)
	mux.HandleFunc("POST /v1/apps/{id}/rename", s.handleAppRename)
	mux.HandleFunc("GET /v1/apps/{id}/activity", s.handleAppActivity)
	mux.HandleFunc("POST /v1/apps/{id}/mcp", s.handleAppChatMCP)
	mux.HandleFunc("GET /v1/apps/{id}/operations", s.handleAppOperations)
	mux.HandleFunc("GET /v1/apps/{id}/operations/{op}", s.handleAppOperation)
	mux.HandleFunc("POST /v1/apps/{id}/operations/{op}/call", s.handleAppOperationCall)
	mux.HandleFunc("POST /v1/apps/{id}/tools/{tool}/launch", s.handleAppToolLaunch)
	mux.HandleFunc("POST /v1/apps/{id}/tools/{tool}/end", s.handleAppToolEnd)
	mux.HandleFunc("PUT /v1/apps/{id}/agents", s.handleAppAgentsSet)
	mux.HandleFunc("PUT /v1/apps/{id}/people", s.handleAppPeopleSet)
	mux.HandleFunc("PUT /v1/apps/{id}/guest-password", s.handleAppGuestPasswordSet)
	mux.HandleFunc("DELETE /v1/apps/{id}/guest-password", s.handleAppGuestPasswordRemove)
	mux.HandleFunc("POST /v1/apps/{id}/schedules/{name}/run", s.handleAppScheduleRun)
	mux.HandleFunc("GET /v1/apps/{id}/reminders", s.handleAppReminders)
	mux.HandleFunc("POST /v1/apps/{id}/notify", s.handleAppNotify)
	mux.HandleFunc("POST /v1/apps/{id}/files", s.handleAppFilePut)
	mux.HandleFunc("GET /v1/apps/{id}/files/{path...}", s.handleAppFileGet)
	mux.HandleFunc("GET /v1/apps/{id}/records", s.handleAppRecordTypes)
	mux.HandleFunc("GET /v1/apps/{id}/records/{type}", s.handleAppRecordList)
	mux.HandleFunc("POST /v1/apps/{id}/records/{type}", s.handleAppRecordAdd)
	mux.HandleFunc("GET /v1/apps/{id}/records/{type}/aggregate", s.handleAppRecordAggregate)
	mux.HandleFunc("GET /v1/apps/{id}/records/{type}/export", s.handleAppRecordExport)
	mux.HandleFunc("GET /v1/apps/{id}/records/{type}/{rid}", s.handleAppRecordGet)
	mux.HandleFunc("PATCH /v1/apps/{id}/records/{type}/{rid}", s.handleAppRecordChange)
	mux.HandleFunc("DELETE /v1/apps/{id}/records/{type}/{rid}", s.handleAppRecordRemove)
	mux.HandleFunc("GET /v1/apps/{id}/chats", s.handleAppChats)
	mux.HandleFunc("DELETE /v1/apps/{id}/chats/{thread}", s.handleAppChatDelete)
}

// BindAppRecords swaps in the records of the apps.
func (s *Server) BindAppRecords(r *apps.Records) { bind(&s.appRecords, r) }

// BindAppFiles swaps in the files of the apps.
func (s *Server) BindAppFiles(f *apps.Files) { bind(&s.appFiles, f) }

// BindAppApprovals swaps in the approvals of the apps, so that a person can allow or deny an app.
func (s *Server) BindAppApprovals(a *apps.Approvals) { bind(&s.approvals, a) }

// BindAppReviews swaps in the security reviews of the apps.
func (s *Server) BindAppReviews(r *apps.Reviews) { bind(&s.reviews, r) }

// BindAppSchedules swaps in the runner of the schedules of the apps.
func (s *Server) BindAppSchedules(r *apps.ScheduleRunner) { bind(&s.appSchedules, r) }

// BindAppNotices swaps in the notifier of the apps, and the tokens that name the service of an app.
func (s *Server) BindAppNotices(n *apps.Notifier, t *apps.Tokens) {
	bind(&s.appNotifier, n)
	bind(&s.appTokens, t)
}

// BindAppChats swaps in the chats of the apps.
func (s *Server) BindAppChats(c *apps.Chats) { bind(&s.appChats, c) }

// BindAppInsights swaps in the usage of the apps.
func (s *Server) BindAppInsights(i *apps.Insights) { bind(&s.insights, i) }

// ServeAppBridge answers one call of the page bridge of a page of an app at the app address. It is not a route of /v1: the listener of the apps calls it, and p names the person who opens the page. So the body carries no content link, and a body that has one is refused. An ask needs that a person allowed the app to ask the AI. The other errors are the errors of the bridge of a page.
func (s *Server) ServeAppBridge(w http.ResponseWriter, r *http.Request, p artifacts.AppPage) {
	var body artifacts.BridgeCall
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, bridgeBodyCap)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if body.Cap != "" || (body.Hello == nil) == (body.Request == nil) {
		writeErr(w, http.StatusBadRequest, "validation", "send no cap, and one of hello and request")
		return
	}
	w, logCall := s.logBridgeCall(w, r, p, body.Request)
	defer logCall()
	if body.Request != nil && body.Request.Capability == artifacts.CapAsk {
		if err := s.askAllowed(r.Context(), p.ArtifactID); err != nil {
			switch {
			case errors.Is(err, apps.ErrNeedsApproval):
				writeErr(w, http.StatusConflict, "pending_access", "This app waits for approval in the Inbox.")
			case errors.Is(err, apps.ErrApprovalDenied):
				writeErr(w, http.StatusForbidden, "not_allowed", err.Error())
			default:
				writeErr(w, http.StatusInternalServerError, "internal", err.Error())
			}
			return
		}
	}
	b := s.artifacts.Bridge(s.operations(), s.artModel)
	if s.appChats != nil {
		b.WithChat(s.appChats)
	}
	if s.insights != nil {
		b.WithLog(s.insights, apps.TraceFrom(r.Context()))
	}
	var out any
	var err error
	if body.Hello != nil {
		out, err = b.AppHello(r.Context(), p, body)
	} else {
		out, err = b.AppCall(r.Context(), p, body)
	}
	if err != nil {
		s.writeBridgeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// controlAction names what a run cannot do, in the refusal of a control.
const controlAction = "start or stop an app"

func (s *Server) handleAppList(w http.ResponseWriter, r *http.Request) {
	if !s.appsBound(w) {
		return
	}
	q := r.URL.Query()
	ws, ok := s.artifactWorkspace(w, r, q.Get("workspace"))
	if !ok {
		return
	}
	views, next, err := s.apps.Views(r.Context(), apps.ListOpts{Workspace: ws, Cursor: q.Get("cursor"), Limit: parseLimit(r)})
	if err != nil {
		writeAppErr(w, err)
		return
	}
	if _, phone := personOf(r); phone {
		seen := views[:0]
		for _, v := range views {
			ok, err := s.phoneLists(r, v.ID)
			if err != nil {
				writeAppErr(w, err)
				return
			}
			if ok {
				seen = append(seen, v)
			}
		}
		views = seen
	}
	if actor := artifactActor(r); actor != nil && actor.RunID != "" {
		seen := views[:0]
		for _, v := range views {
			a, err := s.artifacts.Get(r.Context(), v.ID)
			var ok bool
			if err == nil {
				ok, err = s.usesApp(r.Context(), actor, a)
			}
			if err != nil {
				writeAppErr(w, err)
				return
			}
			if ok {
				seen = append(seen, v)
			}
		}
		views = seen
	}
	if !s.scopeViews(w, r, views) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": views, "next_cursor": next})
}

func (s *Server) handleAppGet(w http.ResponseWriter, r *http.Request) {
	a, ok := s.appFor(w, r)
	if !ok {
		return
	}
	view, err := s.apps.View(r.Context(), a.ID)
	if err != nil {
		writeAppErr(w, err)
		return
	}
	s.writeAppView(w, r, view)
}

func (s *Server) handleAppStart(w http.ResponseWriter, r *http.Request) {
	s.appControl(w, r, (*apps.Service).Start)
}

func (s *Server) handleAppStop(w http.ResponseWriter, r *http.Request) {
	s.appControl(w, r, (*apps.Service).Stop)
}

func (s *Server) handleAppRestart(w http.ResponseWriter, r *http.Request) {
	s.appControl(w, r, (*apps.Service).Restart)
}

func (s *Server) handleAppData(w http.ResponseWriter, r *http.Request) {
	a, ok := s.appFor(w, r)
	if !ok {
		return
	}
	// The data folder holds each record, so only an admin and the assistant read it when records have one owner each.
	c := appCaller(r)
	admin := c.Assistant || c.Person && c.Name == ""
	if c.Name != "" {
		role, _, err := s.ws.Role(r.Context(), a.Workspace, c.Name)
		if err != nil {
			writeAppErr(w, err)
			return
		}
		admin = role == audience.RoleAdmin
	}
	if !admin {
		app, err := s.apps.Get(r.Context(), a.ID)
		if err != nil {
			writeAppErr(w, err)
			return
		}
		if app.Manifest.Records.EachPerson() {
			writeForbidden(w, "the data of this app has one owner for each record; read its records instead")
			return
		}
	}
	entries, f, err := s.apps.Data(r.Context(), a.ID, r.URL.Query().Get("path"))
	if err != nil {
		writeAppErr(w, err)
		return
	}
	if f == nil {
		writeJSON(w, http.StatusOK, map[string]any{"items": entries})
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	// The file is a download: the browser shows it, and never runs it as a page.
	h := w.Header()
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": fi.Name()}))
	h.Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, fi.Name(), fi.ModTime(), f)
}

func (s *Server) handleAppRender(w http.ResponseWriter, r *http.Request) {
	a, n, ok := s.appRender(w, r)
	if !ok {
		return
	}
	report, err := s.apps.RenderReport(r.Context(), a.ID, n)
	if err != nil {
		writeAppErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}

// handleAppRenderShot serves one screenshot of the render check.
func (s *Server) handleAppRenderShot(w http.ResponseWriter, r *http.Request) {
	a, n, ok := s.appRender(w, r)
	if !ok {
		return
	}
	size, ok := strings.CutSuffix(r.PathValue("shot"), ".png")
	if !ok {
		writeAppErr(w, artifacts.ErrNotFound)
		return
	}
	f, err := s.apps.RenderShot(r.Context(), a.ID, n, size)
	if err != nil {
		writeAppErr(w, err)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	h := w.Header()
	h.Set("Content-Type", "image/png")
	// The URL of the current version (0) can change.
	if n > 0 {
		h.Set("Cache-Control", "private, max-age=31536000, immutable")
	}
	http.ServeContent(w, r, "", fi.ModTime(), f)
}

// appRender resolves the app and the version of a render route. Version 0 is the current version.
func (s *Server) appRender(w http.ResponseWriter, r *http.Request) (artifacts.Artifact, int, bool) {
	a, ok := s.appFor(w, r)
	if !ok {
		return a, 0, false
	}
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n < 0 {
		writeAppErr(w, artifacts.ErrNotFound)
		return a, 0, false
	}
	return a, n, true
}

func (s *Server) handleAppNetworkGet(w http.ResponseWriter, r *http.Request) {
	mode, ok := s.appsNetworkMode(w)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.appsListener.Load().NetworkView(r.Context(), mode))
}

func (s *Server) handleAppNetworkPut(w http.ResponseWriter, r *http.Request) {
	if rejectAnyRunToken(w, r, "change the private network") {
		return
	}
	var body struct {
		Mode string `json:"mode"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, artifactSmallBody)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if body.Mode != config.AppsNetworkOff && body.Mode != config.AppsNetworkTailnet {
		writeErr(w, http.StatusBadRequest, "validation", "mode must be off or tailnet")
		return
	}
	cfg, err := config.Load()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if err := cfg.SetPath("apps.network", body.Mode); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if err := cfg.Save(); err != nil {
		var ce *config.ConfigError
		if errors.As(err, &ce) {
			writeErr(w, http.StatusBadRequest, "validation", err.Error())
			return
		}
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	s.appendBus(r.Context(), store.BusEvent{Topic: "config.updated", Action: "updated"})
	s.applyAppsNetwork(r.Context(), body.Mode)
	s.kickDoctor()
	// A failed apply keeps the config. The view says failed, with the cause.
	writeJSON(w, http.StatusOK, s.appsListener.Load().NetworkView(r.Context(), body.Mode))
}

func (s *Server) handleAppRestore(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ownAppFor(w, r)
	if !ok {
		return
	}
	var body struct {
		Version int  `json:"version"`
		Force   bool `json:"force"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, artifactSmallBody)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	origin, err := s.artifacts.OriginFor(r.Context(), artifactActor(r), "", "")
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	// A run goes back only in the app of its owner: the agent that owns the run.
	if origin.Kind == artifacts.OriginRun && (origin.OwnerKind != a.OwnerKind || origin.OwnerID != a.OwnerID) {
		writeErr(w, http.StatusForbidden, "not_allowed", "only the owner agent of the app can go back to a version")
		return
	}
	if body.Force && (rejectAnyRunToken(w, r, "go back to a version that fails its check") ||
		agentConfirm(w, r, "takes app "+a.Name+" back to version "+strconv.Itoa(body.Version)+" with no check on its data")) {
		return
	}
	view, err := s.apps.Restore(r.Context(), a.ID, body.Version, origin, apps.RestoreOpts{Force: body.Force})
	if err != nil {
		writeAppErr(w, err)
		return
	}
	s.writeAppView(w, r, view)
}

// pointsFor resolves the restore points and the app of a point route.
func (s *Server) pointsFor(w http.ResponseWriter, r *http.Request) (*apps.Points, apps.App, bool) {
	a, ok := s.appFor(w, r)
	if !ok {
		return nil, apps.App{}, false
	}
	points := s.apps.Points()
	if points == nil {
		writeErr(w, http.StatusServiceUnavailable, "unavailable", "the data of the apps of this machine is not available now")
		return nil, apps.App{}, false
	}
	app, err := s.apps.Get(r.Context(), a.ID)
	if err != nil {
		writeAppErr(w, err)
		return nil, apps.App{}, false
	}
	return points, app, true
}

func (s *Server) handleAppPointList(w http.ResponseWriter, r *http.Request) {
	points, a, ok := s.pointsFor(w, r)
	if !ok {
		return
	}
	items, err := points.List(r.Context(), a)
	if err != nil {
		writeAppErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleAppPointTake(w http.ResponseWriter, r *http.Request) {
	// A run could push the older points out.
	if rejectAnyRunToken(w, r, "make a restore point") {
		return
	}
	points, a, ok := s.pointsFor(w, r)
	if !ok {
		return
	}
	pt, err := points.Take(r.Context(), a, apps.PointPerson)
	switch {
	case err != nil:
		writeAppErr(w, err)
	case pt.ID == "":
		writeErr(w, http.StatusUnprocessableEntity, "invalid", "the app has no data yet")
	default:
		writeJSON(w, http.StatusCreated, pt)
	}
}

func (s *Server) handleAppPointRestore(w http.ResponseWriter, r *http.Request) {
	if rejectAnyRunToken(w, r, "put back the data of an app") {
		return
	}
	points, a, ok := s.pointsFor(w, r)
	if !ok {
		return
	}
	before, err := points.Restore(r.Context(), a, r.PathValue("point"), designActor(r))
	if err != nil {
		writeAppErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"before": before})
}

// handleAppRename changes the name of an app. The reply is the view of the app with its new name and addresses. A run cannot rename an app.
func (s *Server) handleAppRename(w http.ResponseWriter, r *http.Request) {
	if rejectAnyRunToken(w, r, "rename an app") {
		return
	}
	a, ok := s.appFor(w, r)
	if !ok {
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, artifactSmallBody)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	origin, err := s.artifacts.OriginFor(r.Context(), artifactActor(r), "", "")
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	view, err := s.apps.Rename(r.Context(), a.ID, body.Name, origin)
	if err != nil {
		writeAppErr(w, err)
		return
	}
	s.writeAppView(w, r, view)
}

func (s *Server) handleAppActivity(w http.ResponseWriter, r *http.Request) {
	a, ok := s.appFor(w, r)
	if !ok {
		return
	}
	o := apps.ActivityOpts{Limit: parseLimit(r)}
	if raw := r.URL.Query().Get("before"); raw != "" {
		before, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "validation", "before must be a time in RFC 3339, such as 2026-12-19T10:00:00Z")
			return
		}
		o.Before = before
	}
	items, err := s.apps.Activity(r.Context(), a.ID, o)
	if err != nil {
		writeAppErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// handleAppApprovalDecide lets a person allow or deny the approval of an app. The reply is the approval of the app.
func (s *Server) handleAppApprovalDecide(w http.ResponseWriter, r *http.Request) {
	if personOnly(w, r, "only a person can allow an app") {
		return
	}
	if s.approvals == nil {
		writeErr(w, http.StatusServiceUnavailable, "unavailable", "the approvals of the apps of this machine are not available now")
		return
	}
	a, ok := s.appFor(w, r)
	if !ok {
		return
	}
	var body struct {
		Decision string `json:"decision"` // allow | deny
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, artifactSmallBody)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if body.Decision != "allow" && body.Decision != "deny" {
		writeErr(w, http.StatusBadRequest, "validation", "decision must be allow or deny")
		return
	}
	ap, err := s.approvals.Decide(r.Context(), a.ID, apps.DecideOpts{Allow: body.Decision == "allow", By: artifacts.OriginUser})
	if err != nil {
		writeAppErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ap)
}

// reviewsFor gives the app of a route of the reviews.
func (s *Server) reviewsFor(w http.ResponseWriter, r *http.Request) (artifacts.Artifact, bool) {
	if s.reviews == nil {
		writeErr(w, http.StatusServiceUnavailable, "unavailable", "the security reviews of the apps of this machine are not available now")
		return artifacts.Artifact{}, false
	}
	return s.appFor(w, r)
}

func (s *Server) handleAppReviews(w http.ResponseWriter, r *http.Request) {
	a, ok := s.reviewsFor(w, r)
	if !ok {
		return
	}
	items, err := s.reviews.List(r.Context(), a.ID)
	if err != nil {
		writeAppErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// handleAppReview queues a security review of an app. A run cannot: the agent that wrote the app is not the one that asks for its review.
func (s *Server) handleAppReview(w http.ResponseWriter, r *http.Request) {
	if rejectAnyRunToken(w, r, "start the security review of an app") {
		return
	}
	a, ok := s.reviewsFor(w, r)
	if !ok {
		return
	}
	var body struct {
		Level   apps.ReviewLevel `json:"level"`
		Version int              `json:"version"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, artifactSmallBody)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	o := apps.ReviewOpts{ArtifactID: a.ID, Version: body.Version, Level: body.Level, By: artifacts.OwnerAssistant}
	if actor := artifactActor(r); actor == nil || actor.Kind == tools.ActorMobile {
		o.Person, o.By = true, artifacts.OriginUser
	}
	review, err := s.reviews.Start(r.Context(), o)
	if err != nil {
		writeAppErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, review)
}

// toolLocalOnly is the refusal of the tool routes for a caller that is not on this machine: the CLI of a run starts the tool in its own process.
const toolLocalOnly = "an app tool runs only on this machine"

// handleAppToolLaunch gives what starts a tool of an app. The reply holds the values of the secrets of the tool: only a caller on this machine gets it, and it is never cached. The values join the redact set of the run before the reply leaves.
func (s *Server) handleAppToolLaunch(w http.ResponseWriter, r *http.Request) {
	if !localCaller(r) {
		writeForbidden(w, toolLocalOnly)
		return
	}
	a, ok := s.appFor(w, r)
	if !ok {
		return
	}
	c := appCaller(r)
	launch, used, err := s.apps.ToolLaunch(r.Context(), a.ID, r.PathValue("tool"), c)
	if err != nil {
		writeAppErr(w, err)
		return
	}
	if c.RunID != "" {
		s.runs.HoldSecrets(c.RunID, used)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, launch)
}

// handleAppToolEnd records the end of a tool run that the launch route made. As the launch, it is for a caller on this machine only.
func (s *Server) handleAppToolEnd(w http.ResponseWriter, r *http.Request) {
	if !localCaller(r) {
		writeForbidden(w, toolLocalOnly)
		return
	}
	a, ok := s.appFor(w, r)
	if !ok {
		return
	}
	var body apps.ToolEnd
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, artifactSmallBody)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if err := s.apps.ToolEnd(r.Context(), a.ID, r.PathValue("tool"), body); err != nil {
		writeAppErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleAppScheduleRun runs one schedule of an app now. The reply leaves before the run ends.
func (s *Server) handleAppScheduleRun(w http.ResponseWriter, r *http.Request) {
	a, ok := s.appFor(w, r)
	if !ok {
		return
	}
	if s.appSchedules == nil {
		writeErr(w, http.StatusServiceUnavailable, "unavailable", "The schedules of the apps do not run here.")
		return
	}
	err := s.apps.MayUse(r.Context(), a.ID, appCaller(r))
	if err == nil {
		err = s.appSchedules.Run(r.Context(), a.ID, r.PathValue("name"))
	}
	if err != nil {
		writeAppErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"started": true})
}

// handleAppReminders lists the reminders of an app that wait. They show titles of records, so they follow the rule of the tools.
func (s *Server) handleAppReminders(w http.ResponseWriter, r *http.Request) {
	a, ok := s.appFor(w, r)
	if !ok {
		return
	}
	reminders := s.apps.Reminders()
	if reminders == nil {
		writeErr(w, http.StatusServiceUnavailable, "unavailable", "The reminders of the apps do not run here.")
		return
	}
	err := s.apps.MayUse(r.Context(), a.ID, appCaller(r))
	var items []apps.ReminderDue
	if err == nil {
		items, err = reminders.Next(r.Context(), a.ID, apps.RecordActor{Caller: appCaller(r)}, parseLimit(r))
	}
	if err != nil {
		writeAppErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// handleAppNotify sends a notice of an app. The caller is the service of the app, or a person on this machine.
func (s *Server) handleAppNotify(w http.ResponseWriter, r *http.Request) {
	a, ok := s.appFor(w, r)
	if !ok {
		return
	}
	if s.appNotifier == nil {
		writeErr(w, http.StatusServiceUnavailable, "unavailable", "The notices of the apps are not available here.")
		return
	}
	// A token must be of this app. With no token, only a person passes.
	from := "person"
	if auth := r.Header.Get("Authorization"); auth != "" {
		token, _ := strings.CutPrefix(auth, "Bearer ")
		g, ok := s.appTokens.Resolve(token)
		if !ok || g.ArtifactID != a.ID {
			writeErr(w, http.StatusForbidden, "not_allowed", "this app token is not of this app")
			return
		}
		from = g.Name
	} else if _, actor := tools.ActorFrom(r.Context()); actor || !onThisMachine(r) {
		writeErr(w, http.StatusForbidden, "not_allowed", "only the app, or a person on this machine, can send its notices")
		return
	}
	var body apps.Notice
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, artifactSmallBody)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	app, err := s.apps.Get(r.Context(), a.ID)
	if err != nil {
		writeAppErr(w, err)
		return
	}
	ids, err := s.appNotifier.Send(r.Context(), app, from, body)
	switch {
	case errors.Is(err, apps.ErrNeedsApproval):
		writeErr(w, http.StatusForbidden, "needs_approval", "The notices of this app wait for approval in the Inbox.")
	case err != nil:
		writeAppErr(w, err)
	default:
		writeJSON(w, http.StatusOK, map[string]any{"items": ids})
	}
}

// handleAppAgentsSet replaces the agents that use an app beside its owner agent. The reply is the view of the app.
func (s *Server) handleAppAgentsSet(w http.ResponseWriter, r *http.Request) {
	if rejectAnyRunToken(w, r, "choose the agents of an app") {
		return
	}
	a, ok := s.appFor(w, r)
	if !ok {
		return
	}
	var body struct {
		Agents []string `json:"agents"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, artifactSmallBody)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	// A body with no list must not empty the list of the agents.
	if body.Agents == nil {
		writeErr(w, http.StatusBadRequest, "validation", "agents is required: the list of the agents that use the app")
		return
	}
	by := artifacts.OriginUser
	if act := artifactActor(r); act != nil && act.Kind == artifacts.OwnerAssistant {
		by = artifacts.OwnerAssistant
	}
	if _, err := s.apps.SetAgents(r.Context(), a.ID, body.Agents, by); err != nil {
		writeAppErr(w, err)
		return
	}
	view, err := s.apps.View(r.Context(), a.ID)
	if err != nil {
		writeAppErr(w, err)
		return
	}
	s.writeAppView(w, r, view)
}

// appAccessFor resolves the app of a route that changes who can open it. A run cannot, and a phone must be the phone of an admin of the workspace of the app.
func (s *Server) appAccessFor(w http.ResponseWriter, r *http.Request) (artifacts.Artifact, bool) {
	if rejectAnyRunToken(w, r, "change who can open an app") {
		return artifacts.Artifact{}, false
	}
	a, ok := s.appFor(w, r)
	if !ok {
		return a, false
	}
	actor, found := tools.ActorFrom(r.Context())
	if !found || actor.Kind != tools.ActorMobile {
		return a, true
	}
	v, err := s.personView(r.Context(), actor.Person)
	switch {
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	case actor.Person == "" || !slices.Contains(v.admin, a.Workspace):
		writeForbidden(w, "Only an admin of the workspace of this app can change who can open it.")
	default:
		return a, true
	}
	return a, false
}

// handleAppPeopleSet sets who can open an app. The reply is the view of the app.
func (s *Server) handleAppPeopleSet(w http.ResponseWriter, r *http.Request) {
	a, ok := s.appAccessFor(w, r)
	if !ok {
		return
	}
	var body request.AppPeopleBody
	r.Body = http.MaxBytesReader(w, r.Body, artifactSmallBody)
	if !decodeBody(w, r, &body) {
		return
	}
	// A body with neither field must not close the app for all but the admins.
	if body.Everyone == nil && body.People == nil {
		writeErr(w, http.StatusBadRequest, "validation", "give everyone or people")
		return
	}
	to := apps.OpenTo{Everyone: body.Everyone != nil && *body.Everyone, People: body.People}
	err := s.apps.SetOpenTo(r.Context(), a.ID, to)
	if err == nil {
		s.endViews()
	}
	s.writeAppAfter(w, r, a.ID, err)
}

// handleAppGuestPasswordSet sets the password of an app for guests. With no password, Trebi makes one and gives it one time.
func (s *Server) handleAppGuestPasswordSet(w http.ResponseWriter, r *http.Request) {
	a, ok := s.appAccessFor(w, r)
	if !ok {
		return
	}
	by, ok := passwordBy(w, r)
	if !ok {
		return
	}
	var body request.PasswordBody
	r.Body = http.MaxBytesReader(w, r.Body, artifactSmallBody)
	if !decodeBody(w, r, &body) {
		return
	}
	generated, err := s.apps.SetGuestPassword(r.Context(), a.ID, body.Password, by)
	if err != nil {
		writeAppErr(w, err)
		return
	}
	s.endViews()
	s.writeGuestPassword(w, r, a.ID, generated)
}

func (s *Server) handleAppGuestPasswordRemove(w http.ResponseWriter, r *http.Request) {
	a, ok := s.appAccessFor(w, r)
	if !ok {
		return
	}
	if err := s.apps.RemoveGuestPassword(r.Context(), a.ID); err != nil {
		writeAppErr(w, err)
		return
	}
	s.endViews()
	s.writeGuestPassword(w, r, a.ID, "")
}

// writeGuestPassword answers the state of the app password. generated is a password that Trebi made now.
func (s *Server) writeGuestPassword(w http.ResponseWriter, r *http.Request, id, generated string) {
	view, err := s.apps.View(r.Context(), id)
	if err != nil {
		writeAppErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		GuestPassword apps.GuestPasswordView `json:"guest_password"`
		Generated     string                 `json:"generated,omitempty"`
	}{view.GuestPassword, generated})
}

func (s *Server) handleAppDesignKit(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, apps.DefaultDesignKit().Options())
}

// handleAppDesignSet changes the look of an app. The agent that makes an app
// picks its look, so a run passes too.
func (s *Server) handleAppDesignSet(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ownAppFor(w, r)
	if !ok {
		return
	}
	var body apps.DesignPatch
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, artifactSmallBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	_, err := s.apps.SetDesign(r.Context(), a.ID, body, designActor(r))
	s.writeAppAfter(w, r, a.ID, err)
}

func (s *Server) handleAppDesignReset(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ownAppFor(w, r)
	if !ok {
		return
	}
	_, err := s.apps.ResetDesign(r.Context(), a.ID, designActor(r))
	s.writeAppAfter(w, r, a.ID, err)
}

// designActor names who changes a look or the data: a person, the assistant, or a run.
func designActor(r *http.Request) string {
	switch a := artifactActor(r); {
	case a == nil:
		return artifacts.OriginUser
	case a.Kind == artifacts.OwnerAssistant:
		return artifacts.OwnerAssistant
	}
	return artifacts.OriginRun
}

// writeAppAfter answers a change of an app with its error, else with its view.
func (s *Server) writeAppAfter(w http.ResponseWriter, r *http.Request, id string, err error) {
	var view apps.View
	if err == nil {
		view, err = s.apps.View(r.Context(), id)
	}
	if err != nil {
		writeAppErr(w, err)
		return
	}
	s.writeAppView(w, r, view)
}

// appCaller is who asks for a tool of an app. No actor is a person, and so is a phone, a linked machine, or a remote client. The assistant has no run. A run names its job, so that the app service finds its agent.
func appCaller(r *http.Request) apps.Caller {
	a := artifactActor(r)
	switch {
	case a == nil:
		return apps.Caller{Person: true}
	case a.Kind == artifacts.OwnerAssistant:
		return apps.Caller{Assistant: true}
	case a.Kind == tools.ActorMobile:
		return apps.Caller{Person: true, Name: a.Person}
	case a.Kind == tools.ActorRemote:
		return apps.Caller{Person: true}
	}
	return apps.Caller{RunID: a.RunID, JobID: a.JobID, WorkspaceID: a.WorkspaceID}
}

// appControl refuses a run, then calls one control of the service of an app, and answers with the view.
func (s *Server) appControl(w http.ResponseWriter, r *http.Request, call func(*apps.Service, context.Context, string) (apps.View, error)) {
	if rejectAnyRunToken(w, r, controlAction) {
		return
	}
	a, ok := s.appFor(w, r)
	if !ok {
		return
	}
	view, err := call(s.apps, r.Context(), a.ID)
	if err != nil {
		writeAppErr(w, err)
		return
	}
	s.writeAppView(w, r, view)
}

// usesApp reports whether the caller can use the app a. The run of an agent uses
// the apps in its reach, and the apps that a person added the agent to.
func (s *Server) usesApp(ctx context.Context, actor *tools.Actor, a artifacts.Artifact) (bool, error) {
	agent, reach, err := s.runReach(ctx, actor)
	if err != nil || reach == nil || reach.Allows(a) {
		return err == nil, err
	}
	if s.apps == nil { // no apps service, so no person added the agent to an app
		return false, nil
	}
	return s.apps.Uses(ctx, a.ID, agent)
}

// ownAppFor is appFor for a change of the content or of the design: the app
// must be in the reach of the run. An added agent cannot do this.
func (s *Server) ownAppFor(w http.ResponseWriter, r *http.Request) (artifacts.Artifact, bool) {
	if a, ok := s.artifactFor(w, r); !ok {
		return a, false
	}
	return s.appFor(w, r)
}

// appFor resolves {id} to an app that the caller can use, and answers 404 for an artifact that is not an app.
func (s *Server) appFor(w http.ResponseWriter, r *http.Request) (artifacts.Artifact, bool) {
	if !s.appsBound(w) {
		return artifacts.Artifact{}, false
	}
	a, ok := s.artifactRef(w, r)
	if !ok {
		return a, false
	}
	uses, err := s.usesApp(r.Context(), artifactActor(r), a)
	if err == nil && !uses {
		err = artifacts.ErrNotFound
	}
	if err != nil {
		writeArtifactErr(w, err)
		return a, false
	}
	if _, err := s.apps.Get(r.Context(), a.ID); err != nil {
		if errors.Is(err, artifacts.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "not_found", "the artifact "+a.Name+" is not an app")
			return a, false
		}
		writeAppErr(w, err)
		return a, false
	}
	return a, true
}

// chatsFor gives the app of a route of the chat threads. A run cannot reach them.
func (s *Server) chatsFor(w http.ResponseWriter, r *http.Request) (artifacts.Artifact, bool) {
	if rejectAnyRunToken(w, r, "read or delete the chats of an app") {
		return artifacts.Artifact{}, false
	}
	a, ok := s.appFor(w, r)
	if ok && s.appChats == nil {
		writeErr(w, http.StatusServiceUnavailable, "unavailable", "the chats of the apps of this machine are not available now")
		return a, false
	}
	return a, ok
}

func (s *Server) handleAppChats(w http.ResponseWriter, r *http.Request) {
	a, ok := s.chatsFor(w, r)
	if !ok {
		return
	}
	cursor, ok := parseULIDCursor(w, r, "chat")
	if !ok {
		return
	}
	items, next, err := s.appChats.Threads(r.Context(), a.ID, r.URL.Query().Get("viewer"),
		conversations.ListOpts{Limit: parseLimit(r), Cursor: cursor})
	if err != nil {
		writeAppErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_cursor": next})
}

func (s *Server) handleAppChatDelete(w http.ResponseWriter, r *http.Request) {
	a, ok := s.chatsFor(w, r)
	if !ok {
		return
	}
	if err := s.appChats.Delete(r.Context(), a.ID, r.PathValue("thread")); err != nil {
		writeAppErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleAppOperations gives one page of the operations that agents can use. all=1 gives each endpoint in one page, with its schemas and its route, also the hidden ones.
func (s *Server) handleAppOperations(w http.ResponseWriter, r *http.Request) {
	a, ok := s.appFor(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	ops := s.apps.Operations()
	var items []apps.Operation
	var next string
	var err error
	if q.Get("all") == "1" {
		items, err = ops.All(r.Context(), a.ID)
	} else {
		items, next, err = ops.Search(r.Context(), a.ID, q.Get("q"), q.Get("kind"), q.Get("cursor"), nil)
	}
	if err != nil {
		writeAppErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_cursor": next})
}

func (s *Server) handleAppOperation(w http.ResponseWriter, r *http.Request) {
	a, ok := s.appFor(w, r)
	if !ok {
		return
	}
	op, err := s.apps.Operations().Get(r.Context(), a.ID, r.PathValue("op"))
	if err != nil {
		writeAppErr(w, err)
		return
	}
	op.Method, op.Path = "", ""
	writeJSON(w, http.StatusOK, op)
}

// handleAppOperationCall runs one operation. A destructive one needs confirm.
func (s *Server) handleAppOperationCall(w http.ResponseWriter, r *http.Request) {
	a, ok := s.appFor(w, r)
	if !ok {
		return
	}
	var body struct {
		Input   json.RawMessage `json:"input"`
		Confirm bool            `json:"confirm"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, bridgeBodyCap)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	ops := s.apps.Operations()
	op, err := ops.Get(r.Context(), a.ID, r.PathValue("op"))
	if err != nil {
		writeAppErr(w, err)
		return
	}
	if op.Effect == apps.EffectDestructive && !body.Confirm && !confirmed(r) {
		writeConfirmRequired(w, "deletes data of app "+a.Name+" with "+op.Title)
		return
	}
	out, err := ops.Call(r.Context(), a.ID, op.ID, body.Input, appCaller(r))
	var input *apps.InputError
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]any{"output": out})
	case op.Kind == apps.KindRecord && !errors.As(err, &input) && !errors.Is(err, apps.ErrNeedsApproval) && !errors.Is(err, apps.ErrApprovalDenied):
		writeRecords(w, http.StatusOK, nil, err)
	default:
		writeAppErr(w, err)
	}
}

// handleAppChatMCP serves the tool server of the chat of an app to its session.
func (s *Server) handleAppChatMCP(w http.ResponseWriter, r *http.Request) {
	a, ok := tools.ActorFrom(r.Context())
	if !ok || a.Kind != tools.ActorAppChat || a.App != r.PathValue("id") {
		writeForbidden(w, "only the chat of this app can use its tools")
		return
	}
	if s.appChats == nil {
		writeErr(w, http.StatusServiceUnavailable, "unavailable", "the app chats of this machine are not available now")
		return
	}
	srv, err := s.appChats.MCPServer(r.Context(), a.App, a)
	switch {
	case errors.Is(err, artifacts.ErrNotAllowed), errors.Is(err, artifacts.ErrPendingAccess):
		writeForbidden(w, err.Error())
		return
	case err != nil:
		writeAppErr(w, err)
		return
	}
	mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}).ServeHTTP(w, r)
}

// recordsFor resolves the app and the caller of a record route.
func (s *Server) recordsFor(w http.ResponseWriter, r *http.Request) (string, apps.RecordActor, bool) {
	who := apps.RecordActor{Caller: appCaller(r), As: r.URL.Query().Get("as")}
	if s.appRecords == nil {
		writeErr(w, http.StatusServiceUnavailable, "unavailable", "the data of the apps of this machine is not available now")
		return "", who, false
	}
	a, ok := s.appFor(w, r)
	return a.ID, who, ok
}

// writeRecords answers a record route with out, or with its error.
func writeRecords(w http.ResponseWriter, status int, out any, err error) {
	switch {
	case err == nil:
		writeJSON(w, status, out)
	case errors.Is(err, apps.ErrNeedsApproval):
		writeErr(w, http.StatusForbidden, "needs_approval", "A change of the data of this app waits for approval in the Inbox.")
	case errors.Is(err, apps.ErrApprovalDenied), errors.Is(err, apps.ErrNotAllowed), errors.Is(err, artifacts.ErrNotFound):
		writeAppErr(w, err)
	default:
		records.WriteError(w, err)
	}
}

func (s *Server) handleAppRecordTypes(w http.ResponseWriter, r *http.Request) {
	id, who, ok := s.recordsFor(w, r)
	if !ok {
		return
	}
	out, err := s.appRecords.Types(r.Context(), id, who)
	writeRecords(w, http.StatusOK, out, err)
}

func (s *Server) handleAppRecordList(w http.ResponseWriter, r *http.Request) {
	id, who, ok := s.recordsFor(w, r)
	if !ok {
		return
	}
	var out any
	q, err := records.ParseQuery(r.URL.Query())
	if err == nil {
		out, err = s.appRecords.List(r.Context(), id, r.PathValue("type"), q, who)
	}
	writeRecords(w, http.StatusOK, out, err)
}

func (s *Server) handleAppRecordAggregate(w http.ResponseWriter, r *http.Request) {
	id, who, ok := s.recordsFor(w, r)
	if !ok {
		return
	}
	var out any
	q, err := records.ParseAggQuery(r.URL.Query())
	if err == nil {
		out, err = s.appRecords.Aggregate(r.Context(), id, r.PathValue("type"), q, who)
	}
	writeRecords(w, http.StatusOK, out, err)
}

// exportTypes is the content type of each format of an export.
var exportTypes = map[apps.ExportFormat]string{ //nolint:gochecknoglobals // read-only
	apps.ExportCSV: "text/csv; charset=utf-8", apps.ExportJSON: "application/json", apps.ExportNDJSON: "application/x-ndjson"}

// exportWriter records that a part of the file left.
type exportWriter struct {
	http.ResponseWriter
	started bool
}

func (w *exportWriter) Write(p []byte) (int, error) {
	w.started = true
	return w.ResponseWriter.Write(p)
}

func (s *Server) handleAppRecordExport(w http.ResponseWriter, r *http.Request) {
	id, who, ok := s.recordsFor(w, r)
	if !ok {
		return
	}
	a, err := s.apps.Get(r.Context(), id)
	if err != nil {
		writeAppErr(w, err)
		return
	}
	q := r.URL.Query()
	o := apps.ExportOpts{Type: r.PathValue("type"), Format: apps.ExportFormat(cmp.Or(q.Get("format"), string(apps.ExportCSV))),
		Labels: q.Get("labels") == "1" || q.Get("labels") == "true", Who: who}
	w.Header().Set("Content-Type", exportTypes[o.Format])
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", a.Name+"-"+o.Type+"-"+time.Now().Format(time.DateOnly)+"."+string(o.Format)))
	out := &exportWriter{ResponseWriter: w}
	if _, err := s.appRecords.Export(r.Context(), id, o, out); err != nil {
		if out.started {
			// A cut connection, so that the client does not keep a part of the file as the whole.
			slog.WarnContext(r.Context(), "app.records_export_failed", "source", "apps", "artifact_id", id, "err", err)
			panic(http.ErrAbortHandler)
		}
		w.Header().Del("Content-Disposition")
		writeRecords(w, http.StatusOK, nil, err)
	}
}

func (s *Server) handleAppRecordGet(w http.ResponseWriter, r *http.Request) {
	id, who, ok := s.recordsFor(w, r)
	if !ok {
		return
	}
	out, err := s.appRecords.Get(r.Context(), id, r.PathValue("type"), r.PathValue("rid"), who)
	writeRecords(w, http.StatusOK, out, err)
}

func (s *Server) handleAppRecordAdd(w http.ResponseWriter, r *http.Request) {
	id, who, ok := s.recordsFor(w, r)
	if !ok {
		return
	}
	var out any
	body, err := records.ReadWrite(w, r)
	if err == nil {
		out, err = s.appRecords.Add(r.Context(), id, r.PathValue("type"), body, who)
	}
	writeRecords(w, http.StatusCreated, out, err)
}

func (s *Server) handleAppRecordChange(w http.ResponseWriter, r *http.Request) {
	id, who, ok := s.recordsFor(w, r)
	if !ok {
		return
	}
	var out any
	body, err := records.ReadWrite(w, r)
	if err == nil {
		out, err = s.appRecords.Change(r.Context(), id, r.PathValue("type"), r.PathValue("rid"), body, who)
	}
	writeRecords(w, http.StatusOK, out, err)
}

func (s *Server) handleAppRecordRemove(w http.ResponseWriter, r *http.Request) {
	id, who, ok := s.recordsFor(w, r)
	if !ok {
		return
	}
	var out any
	revision, err := records.ParseIfRevision(r.URL.Query())
	if err == nil {
		out, err = s.appRecords.Remove(r.Context(), id, r.PathValue("type"), r.PathValue("rid"), revision, who)
	}
	writeRecords(w, http.StatusOK, out, err)
}

// scopeViews sets the parts of views that depend on the caller.
func (s *Server) scopeViews(w http.ResponseWriter, r *http.Request, views []apps.View) bool {
	if reminders := s.apps.Reminders(); reminders != nil {
		if err := reminders.Scope(r.Context(), views, apps.RecordActor{Caller: appCaller(r)}); err != nil {
			writeAppErr(w, err)
			return false
		}
	}
	for i := range views {
		if s.memberIn(r, views[i].Workspace) {
			views[i].Review, views[i].CloudReview = nil, nil // the findings are a list of the weak points of the app
		}
	}
	s.withURLs(r.Context(), views)
	return true
}

// writeAppView answers with the view of one app, with its addresses.
func (s *Server) writeAppView(w http.ResponseWriter, r *http.Request, view apps.View) {
	views := []apps.View{view} // scopeViews changes the slice
	if s.scopeViews(w, r, views) {
		writeJSON(w, http.StatusOK, views[0])
	}
}

// withURLs sets the addresses of views: URL on this machine, and NetworkURL on the private network when the network is on and a person allows the app to open there. It reads the state of the network one time, and only when an app opens there.
func (s *Server) withURLs(ctx context.Context, views []apps.View) {
	if a, ok := tools.ActorFrom(ctx); ok && a.Kind == tools.ActorMobile && a.Person != "" {
		for i := range views {
			views[i].SetPhoneLinks()
		}
	}
	l := s.appsListener.Load()
	if l == nil {
		return
	}
	var net apps.TailnetStatus
	if slices.ContainsFunc(views, func(v apps.View) bool { return v.Access == apps.AccessPrivateNetwork }) {
		net = l.RecentNetworkStatus(ctx)
	}
	for i := range views {
		views[i].URL = l.AppURL(views[i].Name)
		if net.On && views[i].Access == apps.AccessPrivateNetwork && views[i].Approval.GrantsNetwork() {
			views[i].NetworkURL = net.URL + views[i].Name + "/"
		}
	}
}

// phoneSees reports whether the person of the phone of r may see the app id.
func (s *Server) phoneSees(r *http.Request, id string) (bool, error) {
	return s.phoneApp(r, id, (*apps.Listener).PhoneSees)
}

// phoneLists reports whether the app list of that phone has the app id.
func (s *Server) phoneLists(r *http.Request, id string) (bool, error) {
	return s.phoneApp(r, id, (*apps.Listener).PhoneLists)
}

func (s *Server) phoneApp(r *http.Request, id string, may func(*apps.Listener, context.Context, apps.App, tools.Actor) (bool, error)) (bool, error) {
	l := s.appsListener.Load()
	if l == nil {
		return false, nil
	}
	app, err := s.apps.Get(r.Context(), id)
	if err != nil {
		return false, err
	}
	actor, _ := tools.ActorFrom(r.Context())
	return may(l, r.Context(), app, actor)
}

// serveRelayApps answers the apps address of a paired phone. It is not a route
// of /v1: the listener applies the read scope itself. A caller with no person,
// also a linked machine, finds nothing. A phone with no person learns why.
func (s *Server) serveRelayApps(w http.ResponseWriter, r *http.Request) {
	if a, _ := tools.ActorFrom(r.Context()); a.NeedsPerson() {
		writePersonRequired(w)
		return
	}
	if _, ok := personOf(r); !ok {
		writeErr(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	l := s.appsListener.Load()
	if l == nil {
		writeErr(w, http.StatusServiceUnavailable, "unavailable", "the apps of this machine are not available now")
		return
	}
	actor, _ := tools.ActorFrom(r.Context())
	l.ServeRelay(w, r, actor)
}

// appsNetworkMode reads the mode of the private network from the config. It writes the error and answers false when the config does not load.
func (s *Server) appsNetworkMode(w http.ResponseWriter) (string, bool) {
	cfg, err := config.Load()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return "", false
	}
	return cfg.Apps.NetworkMode(), true
}

// appsBound answers 503 when no apps service is bound.
func (s *Server) appsBound(w http.ResponseWriter) bool {
	if s.apps == nil {
		writeErr(w, http.StatusServiceUnavailable, "unavailable", "the apps of this machine are not available now")
		return false
	}
	return true
}

// writeAppErr answers the errors of the app service, then the errors of an artifact.
func writeAppErr(w http.ResponseWriter, err error) {
	var no *apps.NoToolError
	var missing *apps.MissingSecretsError
	var locked *secrets.LockedError
	var refused *apps.RestoreCheckError
	var input *apps.InputError
	var failed *apps.OperationError
	switch {
	case errors.Is(err, apps.ErrNoOperation):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	case errors.As(err, &input):
		writeErrDetails(w, http.StatusBadRequest, "invalid", err.Error(), map[string]any{"schema": input.Schema})
	case errors.As(err, &failed):
		writeErrDetails(w, http.StatusBadGateway, "app_failed", err.Error(), map[string]any{"status": failed.Status, "body": failed.Body})
	case errors.As(err, &refused):
		writeErrDetails(w, http.StatusConflict, "restore_check_failed", err.Error(), map[string]any{"report": refused.Report})
	case errors.Is(err, apps.ErrReviewBlocked):
		writeErr(w, http.StatusConflict, "review_blocked", "The review of this version found a serious problem. Change the app, or ask a person to start the review again.")
	case errors.Is(err, apps.ErrPointsFull):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, apps.ErrNoService):
		writeErr(w, http.StatusUnprocessableEntity, "invalid", err.Error())
	case errors.Is(err, apps.ErrNeedsApproval):
		writeErr(w, http.StatusConflict, "needs_approval", err.Error())
	case errors.Is(err, apps.ErrScheduleBusy):
		writeErr(w, http.StatusConflict, "busy", err.Error())
	case errors.Is(err, apps.ErrAppStopped):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, apps.ErrApprovalDenied), errors.Is(err, apps.ErrNotAllowed):
		writeErr(w, http.StatusForbidden, "not_allowed", err.Error())
	case errors.Is(err, apps.ErrServiceDown):
		writeErr(w, http.StatusServiceUnavailable, "unavailable", err.Error())
	case errors.As(err, &no):
		writeErrDetails(w, http.StatusNotFound, "not_found", err.Error(),
			map[string]any{"fields": []artifacts.FieldError{{Field: "tool", Message: err.Error()}}})
	case errors.As(err, &missing):
		writeErrDetails(w, http.StatusUnprocessableEntity, "invalid", err.Error(), map[string]any{"missing": missing.Names})
	case errors.As(err, &locked):
		writeErrDetails(w, http.StatusConflict, "source_locked", err.Error(),
			map[string]any{"sources": locked.Sources, "names": locked.Names})
	default:
		writeArtifactErr(w, err)
	}
}

// askAllowed gives nil when a person allowed the app to ask the AI. With no approvals bound, the ask waits: nothing can allow it.
func (s *Server) askAllowed(ctx context.Context, artifactID string) error {
	if s.approvals == nil {
		return apps.ErrNeedsApproval
	}
	return s.approvals.Check(ctx, artifactID, apps.Needs{Ask: true})
}

const (
	filesLocalOnly = "the files of an app are for this machine only"
	// maxFileBody is the hard limit of an upload. The field of the file has its own.
	maxFileBody = 100 << 20
	// maxInlineFile is the most bytes of a file that a tool call returns.
	maxInlineFile = 1 << 20
)

// filesFor resolves the app and the actor of a file route: a caller on this machine, and a run only in an app that its agent uses.
func (s *Server) filesFor(w http.ResponseWriter, r *http.Request) (apps.App, string, bool) {
	var a apps.App
	if !localCaller(r) {
		writeForbidden(w, filesLocalOnly)
		return a, "", false
	}
	if s.appFiles == nil {
		writeErr(w, http.StatusServiceUnavailable, "unavailable", "the files of the apps of this machine are not available now")
		return a, "", false
	}
	art, ok := s.appFor(w, r)
	if !ok {
		return a, "", false
	}
	a, err := s.apps.Get(r.Context(), art.ID)
	var actor string
	if err == nil {
		actor, err = s.appFiles.Actor(r.Context(), a, appCaller(r))
	}
	if err != nil {
		writeAppErr(w, err)
		return a, "", false
	}
	return a, actor, true
}

func (s *Server) handleAppFilePut(w http.ResponseWriter, r *http.Request) {
	a, actor, ok := s.filesFor(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	ref, err := s.appFiles.Put(r.Context(), a, apps.PutFile{Type: q.Get("type"), Field: q.Get("field"), Name: q.Get("name"), By: actor,
		Body: http.MaxBytesReader(w, r.Body, maxFileBody), Length: r.ContentLength})
	if err != nil {
		apps.WriteFileError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, ref)
}

// handleAppFileGet serves a file. With inline=1, it answers with the reference and the bytes in one object, for a tool call.
func (s *Server) handleAppFileGet(w http.ResponseWriter, r *http.Request) {
	a, _, ok := s.filesFor(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	thumb, err := strconv.Atoi(cmp.Or(q.Get("thumb"), "0"))
	if err != nil {
		thumb = -1 // Open refuses it
	}
	f, ref, err := s.appFiles.Open(r.Context(), a, r.PathValue("path"), thumb, apps.RecordActor{Caller: appCaller(r), As: q.Get("as")})
	if err != nil {
		apps.WriteFileError(w, err)
		return
	}
	defer f.Close()
	if q.Get("inline") != "1" {
		apps.ServeFile(w, r, f, ref)
		return
	}
	if ref.Size > maxInlineFile {
		writeErr(w, http.StatusRequestEntityTooLarge, "too_large", "the file is larger than 1 MiB; use trebi app file get")
		return
	}
	data, err := io.ReadAll(io.LimitReader(f, maxInlineFile))
	if err != nil {
		writeAppErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		apps.FileRef
		ContentBase64 []byte `json:"content_base64"`
	}{ref, data})
}
