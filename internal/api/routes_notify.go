package api

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

func (s *Server) routeNotify(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/notify/route", s.handleNotifyRoute)
	mux.HandleFunc("GET /v1/notify/groups", s.handleNotifyGroups)
	mux.HandleFunc("GET /v1/notify/person", s.handleNotifyPerson)
	mux.HandleFunc("POST /v1/notify/test", s.handleNotifyTest)
	mux.HandleFunc("POST /v1/notify/send", s.handleNotifySend)
	mux.HandleFunc("GET /v1/notify/digest", s.handleNotifyDigest)
	mux.HandleFunc("POST /v1/notify/digest/send", s.handleNotifyDigestSend)
}

// BindRouter sets the daemon's route resolver. Without it the notify routes
// return 503.
func (s *Server) BindRouter(r *notify.Resolver) { s.router = r }

// handleNotifySend puts news in the Inbox of people and tells what happened for
// each person. A run sends only from its own workspace and as its own agent.
func (s *Server) handleNotifySend(w http.ResponseWriter, r *http.Request) {
	if s.alerts == nil {
		writeErr(w, http.StatusServiceUnavailable, "internal", "alerts are not running")
		return
	}
	var body request.NotifySendSpec
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, notifySendBodyCap)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	n := alerts.Notice{Agent: body.Agent, To: body.To, Title: body.Title, Text: body.Text, Urgent: body.Urgent, Key: body.Key}
	actor, _ := tools.ActorFrom(r.Context())
	ref := cmp.Or(body.Workspace, actor.WorkspaceID)
	if ref == "" {
		writeErr(w, http.StatusBadRequest, "validation", "workspace is required")
		return
	}
	ws, ok := s.findWorkspace(r.Context(), w, ref)
	if !ok {
		return
	}
	n.Workspace = ws.ID
	if refusal := noticeSender(actor, &n); refusal != "" {
		writeForbidden(w, refusal)
		return
	}
	if body.Artifact != "" {
		ref, _, _, err := s.emailArtifact(r, ws.ID, request.EmailArtifact{Ref: body.Artifact})
		if err != nil {
			writeArtifactErr(w, err)
			return
		}
		n.ArtifactID = ref.ID
	}
	var err error
	if n.From, err = s.noticeFrom(r.Context(), actor, ws.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	res, err := s.alerts.Notify(r.Context(), n)
	if err != nil {
		writeInboxErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

// noticeFrom names the people of the chat of an actor. It names nobody for an
// actor with no chat, and for a chat with a member that is no known person. A
// job with no chat reads as each person of the workspace.
func (s *Server) noticeFrom(ctx context.Context, actor tools.Actor, workspaceID string) ([]string, error) {
	var viewer audience.Audience
	switch {
	case s.aud == nil:
		return nil, nil
	case actor.Kind == "assistant" && actor.Conversation != "":
		v, err := s.conv.Viewer(ctx, workspaceID, actor.Conversation)
		if err != nil {
			return nil, err
		}
		viewer = v
	case (actor.Kind == "agent" || actor.Kind == "job") && actor.RunID != "":
		run, err := s.runs.Get(ctx, actor.RunID)
		if err != nil {
			return nil, fmt.Errorf("caller run %s: %w", actor.RunID, err)
		}
		if viewer, err = s.runs.ViewerOf(ctx, run); err != nil {
			return nil, err
		}
	}
	people, err := s.aud.People(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, m := range people.Resolve(viewer).Members {
		p, ok := people.Lookup(people.Name(m))
		if !ok {
			return nil, nil
		}
		names = append(names, p.Name)
	}
	return names, nil
}

// noticeSender puts the run of an actor on a notice. The refusal is empty
// when the actor can send it.
func noticeSender(actor tools.Actor, n *alerts.Notice) (refusal string) {
	self := actor.Job
	switch actor.Kind {
	case "agent", "assistant":
	case "job":
		self, n.JobID = job.OwnerOf(actor.Job), actor.JobID
	default:
		return ""
	}
	if actor.WorkspaceID != n.Workspace {
		return actor.Kind + " may notify only from its own workspace"
	}
	if actor.Kind == "assistant" {
		return ""
	}
	if n.Agent != "" && n.Agent != self {
		return actor.Kind + " may notify only as its own agent"
	}
	n.Agent, n.RunID = self, actor.RunID
	return ""
}

// handleNotifyDigest shows the next digest of a person and sends nothing.
func (s *Server) handleNotifyDigest(w http.ResponseWriter, r *http.Request) {
	s.writeDigest(w, r, r.URL.Query().Get("person"), (*alerts.Service).Digest)
}

// handleNotifyDigestSend sends the next digest of a person now.
func (s *Server) handleNotifyDigestSend(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Person string `json:"person"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, "validation", "invalid JSON body")
			return
		}
	}
	s.writeDigest(w, r, body.Person, (*alerts.Service).SendDigestNow)
}

func (s *Server) writeDigest(w http.ResponseWriter, r *http.Request, person string, read func(*alerts.Service, context.Context, string) (alerts.Digest, error)) {
	if s.alerts == nil {
		writeErr(w, http.StatusServiceUnavailable, "internal", "alerts are not running")
		return
	}
	d, err := read(s.alerts, r.Context(), person)
	if err != nil {
		writeInboxErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// notifySendBodyCap is the most bytes of a notify send.
const notifySendBodyCap = 64 << 10

// notifyTestResult is the outcome of one tested step.
type notifyTestResult struct {
	Step     int    `json:"step"`
	Via      string `json:"via,omitempty"`
	OutboxID string `json:"outbox_id,omitempty"`
	Status   string `json:"status"`
	Error    string `json:"error,omitempty"`
}

// notifyScope reads the scope of a notify request. An assistant sees only
// its own workspace. A request with no workspace fans out to every live
// workspace. A kind must be an alert kind of the catalog.
func (s *Server) notifyScope(ctx context.Context, ws, agent, job, kind string) (notify.Scope, error) {
	if _, ok := notify.GroupOf(kind); !ok && kind != "" {
		return notify.Scope{}, fmt.Errorf("unknown alert kind %q", kind)
	}
	sc := notify.Scope{WorkspaceID: s.workspaceID(ctx, ws), Agent: agent, Job: job, Kind: kind}
	if a, ok := tools.ActorFrom(ctx); ok && a.Kind == "assistant" && a.WorkspaceID != "" {
		sc.WorkspaceID = a.WorkspaceID
	}
	if sc.WorkspaceID == "" {
		sc.Workspaces, _ = s.ws.LiveIDs(ctx) //nolint:errcheck // an unreadable list shows no admins
	}
	return sc, nil
}

// handleNotifyGroups lists the alert groups with their kinds, the numbers of
// today, and the presets. The numbers are a guide, so an error shows zeros.
func (s *Server) handleNotifyGroups(w http.ResponseWriter, r *http.Request) {
	var stats map[string]notify.KindStat
	if s.alerts != nil {
		var err error
		if stats, err = s.alerts.KindStats(r.Context()); err != nil {
			s.log.Warn("notify.groups", "error", err)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"groups": notify.GroupsWith(stats), "presets": notify.Presets()})
}

// handleNotifyRoute returns the resolved route of a scope (plan 2026-09-28
// E.2). With kind, it also says the level of that kind and the layer that
// sets it (level and level_source).
func (s *Server) handleNotifyRoute(w http.ResponseWriter, r *http.Request) {
	if s.router == nil {
		writeErr(w, http.StatusServiceUnavailable, "internal", "notify router is not running")
		return
	}
	q := r.URL.Query()
	sc, err := s.notifyScope(r.Context(), q.Get("workspace"), q.Get("agent"), q.Get("job"), q.Get("kind"))
	if err != nil {
		writeErrDetails(w, http.StatusBadRequest, "validation", err.Error(), map[string]any{"field": "kind"})
		return
	}
	writeJSON(w, http.StatusOK, s.router.Resolve(r.Context(), sc))
}

// personRail is the answer of GET /v1/notify/person: the order that Trebi
// uses for the person, with the problems of its steps.
type personRail struct {
	Rail     notify.Rail        `json:"rail"`
	Source   string             `json:"source"`
	Urgent   notify.UrgentRules `json:"urgent"`
	Problems []notify.Problem   `json:"problems"`
}

// handleNotifyPerson returns the rail of one person: the order that Trebi
// uses (the default when the person set none), the urgent rules, and the
// problem of each step that cannot reach the person.
func (s *Server) handleNotifyPerson(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("person") == "" {
		writeErr(w, http.StatusBadRequest, "validation", "person is required")
		return
	}
	ws := s.workspaceID(r.Context(), q.Get("workspace"))
	if ws == "" {
		writeErr(w, http.StatusBadRequest, "validation", "workspace is required")
		return
	}
	_, rail, err := s.personRailOf(r.Context(), ws, q.Get("person"))
	if !writePersonRailErr(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, rail)
}

// personRailOf gives the rail of a person as Trebi uses it. The default rail
// needs a device of the person that can show a notification. The
// problems are those of the rail, then one problem on a step that cannot
// reach the person on this machine.
func (s *Server) personRailOf(ctx context.Context, workspaceID, name string) (audience.Person, personRail, error) {
	person, found, err := s.ws.Person(ctx, workspaceID, name)
	if err != nil || !found {
		if err == nil {
			err = workspaces.ErrPersonNotFound
		}
		return person, personRail{}, err
	}
	var devices []alerts.PersonDevice
	if s.alerts != nil {
		if devices, err = s.alerts.Devices(ctx, name); err != nil {
			return person, personRail{}, err
		}
	}
	rail := notify.Effective(person.Notify, canShow(devices))
	out := personRail{Rail: rail, Source: "default", Urgent: notify.DefaultUrgent(), Problems: rail.Validate(person.Admin())}
	if person.Notify != nil {
		out.Urgent = person.Notify.UrgentOn()
		if len(person.Notify.Order) > 0 {
			out.Source = "set"
		}
	}
	flagged := map[int]bool{}
	for _, p := range out.Problems {
		flagged[p.Step] = true
	}
	for i, st := range out.Rail.Order {
		if flagged[i] {
			continue
		}
		if p := s.stepProblem(ctx, person, i, st, devices); p.Code != "" {
			out.Problems = append(out.Problems, p)
		}
	}
	return person, out, nil
}

// stepProblem gives the problem of a step of the order of a person on this
// machine, or none when the step can reach the person.
func (s *Server) stepProblem(ctx context.Context, person audience.Person, i int, st notify.RailStep, devices []alerts.PersonDevice) notify.Problem {
	switch {
	case st.Via == notify.ViaApp && canShow(devices):
	case st.Via == notify.ViaApp && !slices.ContainsFunc(devices, func(d alerts.PersonDevice) bool { return d.ID != alerts.DeviceLocal }):
		return notify.Problem{Step: i, Code: notify.ProblemNoPhone, Message: "This person has no paired phone. Pair one in Settings, Phones."}
	case st.Via == notify.ViaApp:
		return notify.Problem{Step: i, Code: notify.ProblemNoPushPlan,
			Message: "No push without Trebi Cloud. Items stay in the Inbox of the app, and Trebi goes to the next channel."}
	case st.Via == notify.ViaEmail && person.Address() == "":
		return notify.Problem{Step: i, Code: notify.ProblemNoAddr, Message: "This person has no email address. Add one to the person."}
	case st.Via != notify.ViaEmail:
		return s.connectionProblem(ctx, person, i, st)
	}
	return notify.Problem{}
}

// connectionProblem gives the problem of a step on a connection: the
// connection is not there, or the person has no id on it.
func (s *Server) connectionProblem(_ context.Context, person audience.Person, i int, st notify.RailStep) notify.Problem {
	if _, err := s.connectors.Lookup(st.Via); err != nil {
		return notify.Problem{Step: i, Code: notify.ProblemBadVia, Message: fmt.Sprintf("The connection %q is not there.", st.Via)}
	}
	if person.ChannelID(st.Via) == "" {
		return notify.Problem{Step: i, Code: notify.ProblemNoAddr, Message: fmt.Sprintf("This person has no address on %s.", st.Via)}
	}
	return notify.Problem{}
}

// canShow reports whether one of the devices can show a notification.
func canShow(devices []alerts.PersonDevice) bool {
	return slices.ContainsFunc(devices, alerts.PersonDevice.CanShow)
}

// handleNotifyTest sends one test message per usable step, or only the given
// step. A failed step does not stop the test; each step gets one attempt.
// With person, the steps are those of the order of the person.
func (s *Server) handleNotifyTest(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Workspace string `json:"workspace"`
		Agent     string `json:"agent"`
		Job       string `json:"job"`
		Person    string `json:"person"`
		Step      *int   `json:"step"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, "validation", "invalid JSON body")
			return
		}
	}
	if body.Person != "" {
		s.handleNotifyTestPerson(w, r, body.Workspace, body.Person, body.Step)
		return
	}
	if s.router == nil {
		writeErr(w, http.StatusServiceUnavailable, "internal", "notify router is not running")
		return
	}
	ctx := r.Context()
	sc, _ := s.notifyScope(ctx, body.Workspace, body.Agent, body.Job, "") //nolint:errcheck // an empty kind never fails
	route := s.router.Resolve(ctx, sc)
	if body.Step != nil && (*body.Step < 0 || *body.Step >= len(route.Steps)) {
		writeErr(w, http.StatusBadRequest, "validation", "step is out of range")
		return
	}
	results := []notifyTestResult{}
	for i, st := range route.Steps {
		if body.Step != nil && i != *body.Step {
			continue
		}
		res := notifyTestResult{Step: i}
		if st.Problem != "" {
			res.Status, res.Error = "skipped", st.Problem
			results = append(results, res)
			continue
		}
		row, err := s.enqueueNotifyTest(ctx, sc.WorkspaceID, st)
		if err == nil {
			row, err = s.outbox.SendNow(ctx, row.ID)
		}
		res.OutboxID, res.Status, res.Error = row.ID, string(row.Status), row.ErrorMessage
		if err != nil {
			res.Status, res.Error = string(outbox.StatusFailed), err.Error()
		}
		results = append(results, res)
	}
	writeJSON(w, http.StatusOK, map[string]any{"route": route, "results": results})
}

// writePersonRailErr writes the error of a read of the rail of a person. It
// returns false when it wrote one.
func writePersonRailErr(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, workspaces.ErrPersonNotFound):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, workspaces.ErrNotFound), errors.Is(err, sql.ErrNoRows):
		writeErr(w, http.StatusNotFound, "not_found", "workspace not found")
	default:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	}
	return false
}

// handleNotifyTestPerson sends a test on each step of the order of a person,
// or only the given step. A step with a problem is skipped and names it.
func (s *Server) handleNotifyTestPerson(w http.ResponseWriter, r *http.Request, workspace, name string, only *int) {
	ctx := r.Context()
	wsID := s.workspaceID(ctx, workspace)
	if wsID == "" {
		writeErr(w, http.StatusBadRequest, "validation", "workspace is required with person")
		return
	}
	person, rail, err := s.personRailOf(ctx, wsID, name)
	if !writePersonRailErr(w, err) {
		return
	}
	if only != nil && (*only < 0 || *only >= len(rail.Rail.Order)) {
		writeErr(w, http.StatusBadRequest, "validation", "step is out of range")
		return
	}
	problems := map[int]string{}
	for _, p := range rail.Problems {
		if p.Step >= 0 {
			problems[p.Step] = p.Code
		}
	}
	results := []notifyTestResult{}
	for i, st := range rail.Rail.Order {
		if only != nil && i != *only {
			continue
		}
		if code, bad := problems[i]; bad {
			results = append(results, notifyTestResult{Step: i, Via: st.Via, Status: "skipped", Error: code})
			continue
		}
		results = append(results, s.personTestStep(ctx, wsID, person, i, st))
	}
	writeJSON(w, http.StatusOK, map[string]any{"rail": rail, "results": results})
}

// personTestStep sends the test of one step of the order of a person: a push
// for the app, a test mail for email, and a test message for a connection.
func (s *Server) personTestStep(ctx context.Context, wsID string, person audience.Person, i int, st notify.RailStep) notifyTestResult {
	res := notifyTestResult{Step: i, Via: st.Via}
	if st.Via == notify.ViaApp {
		res.Status = "sent"
		if err := s.alerts.PushTest(ctx, person.Name); err != nil {
			res.Status, res.Error = string(outbox.StatusFailed), err.Error()
		}
		return res
	}
	row, err := s.enqueuePersonTest(ctx, wsID, person, st)
	if err == nil {
		row, err = s.outbox.SendNow(ctx, row.ID)
	}
	res.OutboxID, res.Status, res.Error = row.ID, string(row.Status), row.ErrorMessage
	if err != nil {
		res.Status, res.Error = string(outbox.StatusFailed), err.Error()
	}
	return res
}

// enqueuePersonTest writes the test row of one step of the order of a person.
func (s *Server) enqueuePersonTest(ctx context.Context, wsID string, person audience.Person, st notify.RailStep) (outbox.Row, error) {
	if st.Via == notify.ViaEmail {
		return s.email.SendTest(ctx, wsID, []string{person.Address()})
	}
	return s.outbox.Enqueue(ctx, outbox.Row{
		Kind: outbox.KindChannel, Purpose: outbox.PurposeTest, MaxAttempts: 1,
		WorkspaceID: wsID, Instance: st.Via, Room: person.ChannelID(st.Via),
		Body: fmt.Sprintf("This is a test message from trebi, %s. This step of your order works.", person.Name),
	})
}

// enqueueNotifyTest writes the test row of one usable step.
func (s *Server) enqueueNotifyTest(ctx context.Context, workspaceID string, st notify.ResolvedStep) (outbox.Row, error) {
	if st.Via == notify.ViaEmail {
		return s.email.SendTest(ctx, workspaceID, st.Targets)
	}
	return s.outbox.Enqueue(ctx, outbox.Row{
		Kind: outbox.KindChannel, Purpose: outbox.PurposeTest, MaxAttempts: 1,
		WorkspaceID: workspaceID, Instance: st.Via, Room: st.To,
		Body: "This is a test message from trebi. This step of the notify route works.",
	})
}
