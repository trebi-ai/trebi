package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/requests"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// agentScope is the write guardrail for one kind=agent run (2026-09-24 F).
type agentScope struct {
	workspaceID string
	runID       string
	agentID     string
	agent       string // <name>
	dir         string // agents/<name>
}

// scopeFrom returns the scope of an agent caller. Jobs, the assistant, and
// humans are not scoped by this guardrail.
func scopeFrom(ctx context.Context) (agentScope, bool) {
	a, ok := tools.ActorFrom(ctx)
	if !ok || a.Kind != "agent" || !job.IsAgentName(a.Job) {
		return agentScope{}, false
	}
	return agentScope{workspaceID: a.WorkspaceID, runID: a.RunID, agentID: a.JobID, agent: a.Job, dir: job.Dir(a.Job)}, true
}

func (a agentScope) canActOnRun(run runs.Run, ownerID string) bool {
	return run.Workspace == a.workspaceID && (run.ID == a.runID || run.JobID == a.agentID || ownerID == a.agentID)
}

func (a agentScope) canWriteJob(row workspaces.JobRow) bool {
	return row.WorkspaceID == a.workspaceID && row.OwnerID == a.agentID
}

func (a agentScope) canWritePath(workspaceID, rel string) bool {
	clean := path.Clean("/" + strings.ReplaceAll(rel, "\\", "/"))
	return workspaceID == a.workspaceID && strings.HasPrefix(clean, "/"+a.dir+"/")
}

// requireAgentJobScope rejects a mutation of a job of another agent.
func (s *Server) requireAgentJobScope(w http.ResponseWriter, r *http.Request, row workspaces.JobRow) bool {
	scope, ok := scopeFrom(r.Context())
	if !ok || scope.canWriteJob(row) {
		return true
	}
	writeErr(w, http.StatusForbidden, "forbidden", "agent may change only jobs owned by "+scope.agent)
	return false
}

// requireAgentRunScope permits an agent to manage its own run, a run of one
// of its owned jobs, or another run it owns as an agent job.
func (s *Server) requireAgentRunScope(w http.ResponseWriter, r *http.Request, runID string) bool {
	scope, ok := scopeFrom(r.Context())
	if !ok {
		return true
	}
	run, err := s.runs.Get(r.Context(), runID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "not_found", "run not found")
		return false
	}
	var ownerID string
	if row, err := s.ws.JobByID(r.Context(), run.JobID); err == nil {
		ownerID = row.OwnerID
	}
	if scope.canActOnRun(*run, ownerID) {
		return true
	}
	writeForbidden(w, "agent may change only its own runs")
	return false
}

func (s *Server) requireAgentQueueScope(w http.ResponseWriter, r *http.Request, id string) bool {
	scope, ok := scopeFrom(r.Context())
	if !ok {
		return true
	}
	var jobID string
	err := s.st.DB().QueryRowContext(r.Context(), `SELECT job_id FROM event_queue WHERE id=?`, id).Scan(&jobID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "not_found", "queue item not found")
		return false
	}
	row, err := s.ws.JobByID(r.Context(), jobID)
	if err != nil || !scope.canWriteJob(*row) {
		writeForbidden(w, "agent may change only queue items for jobs it owns")
		return false
	}
	return true
}

func (s *Server) requireAgentMemoryScope(w http.ResponseWriter, r *http.Request, target *memoryTarget) bool {
	scope, ok := scopeFrom(r.Context())
	if !ok || scope.canWritePath(target.ws.ID, target.rel) {
		return true
	}
	writeForbidden(w, "agent may write only its own ledger and owned jobs' ledgers")
	return false
}

func writeForbidden(w http.ResponseWriter, msg string) {
	writeErr(w, http.StatusForbidden, "forbidden", msg)
}

// assistantScoped rejects an assistant session actor whose token belongs to
// another workspace. Humans and agents pass; the handler owns the rest.
func (s *Server) assistantScoped(w http.ResponseWriter, r *http.Request, workspaceID string) bool {
	a, ok := tools.ActorFrom(r.Context())
	if !ok || a.Kind != "assistant" {
		return true
	}
	if a.WorkspaceID == workspaceID {
		return true
	}
	writeForbidden(w, "assistant may act only on its own workspace")
	return false
}

func rejectAnyAgentScope(w http.ResponseWriter, r *http.Request) bool {
	if _, ok := scopeFrom(r.Context()); ok {
		writeForbidden(w, "agent callers may not change this resource")
		return true
	}
	return false
}

// rejectAnyRunToken refuses a job or agent run. The assistant and humans pass.
// action names what the run tried, for example "share an artifact".
func rejectAnyRunToken(w http.ResponseWriter, r *http.Request, action string) bool {
	if a, ok := tools.ActorFrom(r.Context()); ok && a.RunID != "" && a.Kind != "assistant" {
		writeForbidden(w, "a run cannot "+action+"; ask the user to do it")
		return true
	}
	return false
}

// viewerOf returns the viewer audience of an agent or job run caller. ok is
// false for a person, a phone, a remote client, and the workspace assistant:
// they read with no filter.
func (s *Server) viewerOf(r *http.Request) (audience.Audience, bool, error) {
	a, ok := tools.ActorFrom(r.Context())
	if !ok || a.RunID == "" || a.Kind == "assistant" {
		return audience.Audience{}, false, nil
	}
	run, err := s.runs.Get(r.Context(), a.RunID)
	if err != nil {
		return audience.Audience{}, true, fmt.Errorf("caller run %s: %w", a.RunID, err)
	}
	v, err := s.runs.ViewerOf(r.Context(), run)
	return v, true, err
}

// visibleTo returns the audiences that the caller may read in the
// workspace, or nil for a reader with no filter. An empty workspace takes
// the workspace of the run. It writes 500 on an error.
func (s *Server) visibleTo(w http.ResponseWriter, r *http.Request, workspaceID string) (*audience.Visibility, bool) {
	viewer, run, err := s.viewerOf(r)
	if err == nil && run && s.aud == nil {
		err = errors.New("audience service is not bound")
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return nil, false
	}
	if !run {
		return nil, true
	}
	a, _ := tools.ActorFrom(r.Context())
	vis, err := s.aud.Visible(r.Context(), cmp.Or(workspaceID, a.WorkspaceID), viewer)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return nil, false
	}
	return &vis, true
}

// requireCovered writes 404 when a run caller may not read a row of the
// audience. A private row reads as missing, with the not-found text of what,
// so a run cannot learn that it exists. The own run of the caller passes.
func (s *Server) requireCovered(w http.ResponseWriter, r *http.Request, workspaceID, audienceID, runID, what string) bool {
	if a, ok := tools.ActorFrom(r.Context()); ok && runID != "" && a.RunID == runID {
		return true
	}
	vis, ok := s.visibleTo(w, r, workspaceID)
	if !ok {
		return false
	}
	if vis != nil && !vis.Allows(audienceID) {
		writeErr(w, http.StatusNotFound, "not_found", what+" not found")
		return false
	}
	return true
}

// requireRunCovered is requireCovered for the run of the path.
func (s *Server) requireRunCovered(w http.ResponseWriter, r *http.Request, runID string) bool {
	if a, ok := tools.ActorFrom(r.Context()); !ok || a.RunID == "" || a.Kind == "assistant" || a.RunID == runID {
		return true
	}
	run, err := s.runs.Get(r.Context(), runID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "not_found", "run not found")
		return false
	}
	return s.requireCovered(w, r, run.Workspace, run.AudienceID, run.ID, "run")
}

// personOf returns the person of a paired phone. The UI on this machine, a
// run, the assistant, and a linked machine have none: they keep their rules.
// An empty person is never a phone: personGate refuses that one.
func personOf(r *http.Request) (string, bool) {
	a, _ := tools.ActorFrom(r.Context())
	return a.Person, a.Kind == tools.ActorMobile && a.Person != ""
}

// reactor is the reaction key of a caller. The phone of the owner, this
// machine, and the assistant share the key of the owner.
func (s *Server) reactor(r *http.Request) conversations.Reactor {
	owner := config.OwnerName()
	if person, ok := personOf(r); ok && !strings.EqualFold(person, owner) {
		return conversations.Reactor{Who: conversations.PersonReactor(person), Name: person}
	}
	return conversations.Reactor{Who: conversations.ReactorOwner, Name: owner}
}

// agentVisible reports whether an active agent, by name or id, is for person.
func (s *Server) agentVisible(ctx context.Context, person, workspaceID, agent string) (bool, error) {
	people, err := s.ws.AgentPeople(ctx, workspaceID, agent)
	if errors.Is(err, workspaces.ErrNoAgent) {
		return false, nil
	}
	return slices.ContainsFunc(people, func(n string) bool { return strings.EqualFold(n, person) }), err
}

// personView is what the person of a phone may see. An admin sees all of a
// workspace.
type personView struct {
	admin  []string // workspace ids
	listed []string // workspace ids
	// limited holds the workspaces with people where the person is not an admin.
	limited []string
	agents  []string // visible agent ids
	owners  []string // the agents and their jobs
	shared  []string // thread ids
	own     []string // key prefixes of the threads that the person started
	closed  []string // artifact ids of the apps that the person cannot open
}

// memberIn reports whether the member rules apply in the workspace: the
// person is an admin of no workspace, or not of this one.
func (v *personView) memberIn(workspaceID string) bool {
	return len(v.admin) == 0 || slices.Contains(v.limited, workspaceID)
}

// machineAdmin reports whether the person is an admin of each workspace that
// has people. Only such a phone pairs a device or uses another machine.
func (v *personView) machineAdmin() bool {
	return len(v.admin) > 0 && len(v.limited) == 0
}

// answers reports whether the person may answer for the run: a run of their
// agent, or of a workspace that they are admin of.
func (v *personView) answers(run *runs.Run) bool {
	return slices.Contains(v.admin, run.Workspace) || slices.Contains(v.owners, run.JobID)
}

// viewFor returns the view of the person of a phone, or nil for a caller
// with no person, which is never a phone. It writes 500 on an error.
func (s *Server) viewFor(w http.ResponseWriter, r *http.Request) (*personView, bool) {
	person, ok := personOf(r)
	if !ok {
		return nil, true
	}
	if v, ok := r.Context().Value(phoneViewKey{}).(*personView); ok {
		return v, true
	}
	v, err := s.personView(r.Context(), person)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return nil, false
	}
	return v, true
}

func (s *Server) personView(ctx context.Context, person string) (*personView, error) {
	all, err := s.ws.List(ctx)
	if err != nil {
		return nil, err
	}
	v := &personView{}
	if v.shared, err = s.conv.SharedWith(ctx, person); err != nil {
		return nil, err
	}
	for _, ws := range all {
		role, found, err := s.ws.Role(ctx, ws.ID, person)
		if err != nil {
			return nil, err
		}
		if len(ws.People) > 0 && role != audience.RoleAdmin {
			v.limited = append(v.limited, ws.ID)
		}
		if !found {
			continue
		}
		v.listed = append(v.listed, ws.ID)
		if role == audience.RoleAdmin {
			v.admin = append(v.admin, ws.ID)
			continue
		}
		if err := s.ownAgents(ctx, v, person, ws.ID); err != nil {
			return nil, err
		}
	}
	if s.apps != nil {
		if v.closed, err = s.apps.ClosedTo(ctx, person); err != nil {
			return nil, err
		}
	}
	v.own = []string{conversations.PersonKeyPrefix(person)}
	// The phone of the owner also holds the chats of the compact app on this machine.
	if v.machineAdmin() && strings.EqualFold(person, config.OwnerName()) {
		v.own = append(v.own, conversations.PersonKeyPrefix(""))
	}
	return v, nil
}

// ownAgents adds to v the agents of person in a workspace that they are not admin of, with their jobs.
func (s *Server) ownAgents(ctx context.Context, v *personView, person, wsID string) error {
	rows, err := s.ws.ListJobs(ctx, wsID)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.Kind != "agent" {
			continue
		}
		visible, err := s.agentVisible(ctx, person, wsID, row.ID)
		if err != nil {
			return err
		}
		if !visible {
			continue
		}
		v.agents = append(v.agents, row.ID)
		v.owners = append(v.owners, row.ID)
		for _, j := range rows {
			if j.OwnerID == row.ID {
				v.owners = append(v.owners, j.ID)
			}
		}
	}
	return nil
}

// agent reports whether the view holds the agent. A nil view holds all.
func (v *personView) agent(row workspaces.JobRow) bool {
	return v == nil || slices.Contains(v.admin, row.WorkspaceID) || slices.Contains(v.agents, row.ID)
}

// job reports whether the view holds the job: the jobs of the agents that it
// holds. A nil view holds all.
func (v *personView) job(row workspaces.JobRow) bool {
	return v == nil || slices.Contains(v.admin, row.WorkspaceID) || slices.Contains(v.agents, row.OwnerID)
}

// conversations is the thread filter of the view of person.
func (v *personView) conversations(person string) *conversations.Reach {
	return &conversations.Reach{Person: person, Listed: v.listed, KeyPrefixes: v.own, Shared: v.shared}
}

// isCompact reports whether the compact app on this machine makes the call.
// The header only narrows the result, so a false one gives nothing.
func isCompact(r *http.Request) bool {
	return r.Header.Get("X-Trebi-Client") == "compact" && onThisMachine(r)
}

// chatReach is the thread filter of the caller: that of the person of a phone,
// or of the owner for the compact app on this machine. Nil keeps all. It
// writes 500 on an error.
func (s *Server) chatReach(w http.ResponseWriter, r *http.Request) (*conversations.Reach, bool) {
	if person, ok := personOf(r); ok {
		v, ok := s.viewFor(w, r)
		if !ok {
			return nil, false
		}
		return v.conversations(person), true
	}
	if !isCompact(r) {
		return nil, true
	}
	owner := config.OwnerName()
	reach := &conversations.Reach{Person: owner, KeyPrefixes: []string{conversations.PersonKeyPrefix("")}}
	all, err := s.ws.List(r.Context())
	if err == nil && owner != "" {
		reach.KeyPrefixes = append(reach.KeyPrefixes, conversations.PersonKeyPrefix(owner))
		reach.Shared, err = s.conv.SharedWith(r.Context(), owner)
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return nil, false
	}
	for _, ws := range all {
		reach.Listed = append(reach.Listed, ws.ID)
	}
	return reach, true
}

// chatPrefix starts the key of a chat that the caller starts in the compact
// app, or is "".
func chatPrefix(r *http.Request) string {
	person, phone := personOf(r)
	if !phone && !isCompact(r) {
		return ""
	}
	return conversations.PersonKeyPrefix(person)
}

// artifacts is the artifact filter of the view; nil for no view.
func (v *personView) artifacts() *artifacts.Reach {
	if v == nil {
		return nil
	}
	return &artifacts.Reach{Workspaces: v.admin, Owners: v.owners, Listed: v.listed, Hidden: v.closed}
}

// personViewGate answers 404 to a phone on each route of one agent, thread,
// request, run approval, question, app, or artifact that its person may not see,
// and to the compact app on this machine on a thread of another. A missing
// object passes, so the handler words the answer.
func (s *Server) personViewGate(next http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", next)
	gate := func(pattern string, visible func(http.ResponseWriter, *http.Request, string) bool) {
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if person, ok := personOf(r); !ok || visible(w, r, person) {
				next.ServeHTTP(w, r)
			}
		})
		mux.Handle(pattern, h)
		mux.Handle(pattern+"/{rest...}", h)
	}
	gate("/v1/workspaces/{id}/agents/{name}", s.personAgent)
	thread := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.personConversation(w, r) {
			next.ServeHTTP(w, r)
		}
	})
	mux.Handle("/v1/conversations/{id}", thread)
	mux.Handle("/v1/conversations/{id}/{rest...}", thread)
	gate("/v1/requests/{id}", s.personRequest)
	gate("/v1/questions/{id}", s.personQuestion)
	gate("/v1/runs/{id}/approve", s.personApproval)
	gate("/v1/runs/{id}/activity", s.personApproval) // the runs of the agents of the person
	gate("/v1/artifacts/{id}", s.personArtifact)
	// These two name no app.
	mux.Handle("/v1/apps/network", next)
	mux.Handle("/v1/apps/design", next)
	gate("/v1/apps/{id}", s.personApp)
	// A waiting app does not open, so personApp would refuse its approval.
	gate("/v1/apps/{id}/approval/decide", s.personAppApproval)
	return mux
}

func (s *Server) personAgent(w http.ResponseWriter, r *http.Request, person string) bool {
	row, err := s.findAgentRow(r.Context(), r.PathValue("id"), r.PathValue("name"))
	if err != nil {
		return true
	}
	v, ok := s.viewFor(w, r)
	if !ok {
		return false
	}
	if !v.agent(row) {
		writeResolveErr(w, errJobNotFound, "agent")
		return false
	}
	return true
}

func (s *Server) personConversation(w http.ResponseWriter, r *http.Request) bool {
	if _, phone := personOf(r); !phone && !isCompact(r) {
		return true
	}
	c, err := s.conv.Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, conversations.ErrNotFound) {
		return true
	}
	if s.convErr(w, err, "conversation not found") {
		return false
	}
	if r.Method == http.MethodPost && c.OperatorID == "" && s.memberIn(r, c.Workspace) {
		writeForbidden(w, assistantMessage)
		return false
	}
	return s.personReads(w, r, c)
}

// threadOwned writes 403 to a person who sees the thread only because it is
// shared. Such a person cannot delete it, set its mode, or share it.
func (s *Server) threadOwned(w http.ResponseWriter, r *http.Request, id string) bool {
	reach, ok := s.chatReach(w, r)
	if !ok || reach == nil {
		return ok
	}
	c, err := s.conv.Get(r.Context(), id)
	if s.convErr(w, err, "conversation not found") {
		return false
	}
	reach.Shared = nil
	if !reach.Allows(c) {
		writeForbidden(w, "Only the person who started this chat can do this.")
		return false
	}
	return true
}

// personReads writes 404 when the thread is outside the reach of the caller.
func (s *Server) personReads(w http.ResponseWriter, r *http.Request, c *conversations.Conversation) bool {
	reach, ok := s.chatReach(w, r)
	if !ok {
		return false
	}
	if reach != nil && !reach.Allows(c) {
		writeErr(w, http.StatusNotFound, "not_found", "conversation not found")
		return false
	}
	return true
}

func (s *Server) personRequest(w http.ResponseWriter, r *http.Request, person string) bool {
	id := r.PathValue("id")
	named, _, err := s.requests.List(r.Context(), requests.ListOpts{ID: id, Person: person})
	if err == nil && len(named) == 0 {
		err = fmt.Errorf("%w: %s", requests.ErrNotFound, id)
	}
	if err != nil {
		writeRequestErr(w, requests.Request{}, err)
		return false
	}
	// Only an admin saves a secret.
	secret := func(f requests.Form) bool { return f.Type == requests.TypeSecret || f.Payload.Secret != nil }
	if r.Method == http.MethodPost && s.memberIn(r, named[0].WorkspaceID) && slices.ContainsFunc(named[0].Forms, secret) {
		writeForbidden(w, memberMessage)
		return false
	}
	return true
}

// personQuestion lets a person read and answer a question of the inbox items
// that name them, or of a workspace that they are admin of.
func (s *Server) personQuestion(w http.ResponseWriter, r *http.Request, person string) bool {
	if s.qs == nil {
		return true
	}
	q, err := s.qs.Get(r.Context(), r.PathValue("id"), journal.ReadScope{})
	if err != nil {
		return true
	}
	v, ok := s.viewFor(w, r)
	if !ok {
		return false
	}
	if slices.Contains(v.admin, q.WorkspaceID) {
		return true
	}
	named, err := s.alerts.Names(r.Context(), "question/"+q.ID, person)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return false
	}
	if !named {
		writeErr(w, http.StatusNotFound, "not_found", "question not found")
	}
	return named
}

// personApproval lets a person answer the approval of a run of answers. They
// are the people that the push of the approval goes to.
func (s *Server) personApproval(w http.ResponseWriter, r *http.Request, _ string) bool {
	run, err := s.runs.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		return true
	}
	v, ok := s.viewFor(w, r)
	if !ok {
		return false
	}
	if !v.answers(run) {
		writeErr(w, http.StatusNotFound, "not_found", "run or approval not found")
		return false
	}
	return true
}

func (s *Server) personApp(w http.ResponseWriter, r *http.Request, _ string) bool {
	a, ok := s.appFor(w, r)
	if !ok {
		return false
	}
	sees, err := s.phoneSees(r, a.ID)
	if err != nil {
		writeAppErr(w, err)
		return false
	}
	if !sees {
		writeArtifactErr(w, artifacts.ErrNotFound)
	}
	return sees
}

// personAppApproval lets an admin of the workspace of an app answer its approval.
func (s *Server) personAppApproval(w http.ResponseWriter, r *http.Request, _ string) bool {
	a, ok := s.appFor(w, r)
	if !ok {
		return false
	}
	v, ok := s.viewFor(w, r)
	if !ok {
		return false
	}
	if !slices.Contains(v.admin, a.Workspace) {
		writeArtifactErr(w, artifacts.ErrNotFound)
		return false
	}
	return true
}

func (s *Server) personArtifact(w http.ResponseWriter, r *http.Request, _ string) bool {
	a, ok := s.artifactFor(w, r)
	if !ok {
		return false
	}
	v, ok := s.viewFor(w, r)
	if !ok {
		return false
	}
	if !v.artifacts().Allows(a) {
		writeArtifactErr(w, artifacts.ErrNotFound)
		return false
	}
	return true
}
