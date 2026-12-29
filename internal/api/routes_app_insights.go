package api

import (
	"net/http"
	"slices"

	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/tools"
)

// The usage and the problems of an app are counts for each caller of the app.
// The names of the people are for this machine and for the phone of an admin.
// An error can hold the text of a record, so a member gets no message, no stack
// and no steps: an admin, the assistant and a run of the owner agent do. The same
// callers change the state, but a run can only say that a problem is resolved.
// A run does not ask the owner to fix a problem.
func (s *Server) routeAppInsights(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/apps/{id}/usage", s.handleAppUsage)
	mux.HandleFunc("GET /v1/apps/{id}/problems", s.handleAppProblems)
	mux.HandleFunc("GET /v1/apps/{id}/problems/{pid}", s.handleAppProblem)
	mux.HandleFunc("POST /v1/apps/{id}/problems/{pid}/state", s.handleAppProblemState)
	mux.HandleFunc("POST /v1/apps/{id}/problems/{pid}/ask", s.handleAppProblemAsk)
}

// BindAppInsights swaps in the usage and the problems of the apps.
func (s *Server) BindAppInsights(i *apps.Insights) { bind(&s.insights, i) }

func (s *Server) handleAppUsage(w http.ResponseWriter, r *http.Request) {
	a, v, ok := s.insightsFor(w, r)
	if !ok {
		return
	}
	out, err := s.insights.Usage(r.Context(), a.ID, apps.UsageOpts{Range: r.URL.Query().Get("range"), Names: v.Names})
	writeInsights(w, http.StatusOK, out, err)
}

func (s *Server) handleAppProblems(w http.ResponseWriter, r *http.Request) {
	a, _, ok := s.insightsFor(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	out, err := s.insights.Problems(r.Context(), a.ID, apps.ProblemOpts{State: apps.ProblemState(q.Get("state")), Limit: parseLimit(r), Cursor: q.Get("cursor")})
	writeInsights(w, http.StatusOK, out, err)
}

func (s *Server) handleAppProblem(w http.ResponseWriter, r *http.Request) {
	a, v, ok := s.insightsFor(w, r)
	if !ok {
		return
	}
	out, err := s.insights.Problem(r.Context(), a.ID, r.PathValue("pid"), v)
	writeInsights(w, http.StatusOK, out, err)
}

// handleAppProblemState answers with the problem.
func (s *Server) handleAppProblemState(w http.ResponseWriter, r *http.Request) {
	a, v, ok := s.problemChangeFor(w, r)
	if !ok {
		return
	}
	var body struct {
		State apps.ProblemState `json:"state"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, artifactSmallBody)
	if !decodeBody(w, r, &body) {
		return
	}
	if body.State != apps.ProblemResolved && rejectAnyRunToken(w, r, "ignore a problem or open it again") {
		return
	}
	err := s.insights.SetState(r.Context(), a.ID, r.PathValue("pid"), body.State, designActor(r))
	var out apps.ProblemDetail
	if err == nil {
		out, err = s.insights.Problem(r.Context(), a.ID, r.PathValue("pid"), v)
	}
	writeInsights(w, http.StatusOK, out, err)
}

// handleAppProblemAsk sends the problem to the chat of the app with its owner.
func (s *Server) handleAppProblemAsk(w http.ResponseWriter, r *http.Request) {
	if rejectAnyRunToken(w, r, "ask for the fix of a problem") {
		return
	}
	a, _, ok := s.problemChangeFor(w, r)
	if !ok {
		return
	}
	app, err := s.apps.Get(r.Context(), a.ID)
	if err != nil {
		writeAppErr(w, err)
		return
	}
	text, err := s.insights.AskText(r.Context(), app, r.PathValue("pid"))
	if err != nil {
		writeAppErr(w, err)
		return
	}
	res, err := s.artifacts.Ask(r.Context(), artifacts.AskOpts{ID: a.ID, Text: text})
	writeInsights(w, http.StatusAccepted, res, err)
}

// insightsFor resolves the app of a route of the insights, and what the caller can see of the people and the errors.
func (s *Server) insightsFor(w http.ResponseWriter, r *http.Request) (artifacts.Artifact, apps.ProblemView, bool) {
	a, ok := s.appFor(w, r)
	if !ok {
		return a, apps.ProblemView{}, false
	}
	if s.insights == nil {
		writeAppErr(w, artifacts.ErrUnavailable)
		return a, apps.ProblemView{}, false
	}
	v, err := s.problemView(r, a)
	if err != nil {
		writeAppErr(w, err)
	}
	return a, v, err == nil
}

// problemChangeFor is insightsFor for a caller that can change a problem: one that can see its errors.
func (s *Server) problemChangeFor(w http.ResponseWriter, r *http.Request) (artifacts.Artifact, apps.ProblemView, bool) {
	a, v, ok := s.insightsFor(w, r)
	if ok && !v.Details {
		writeForbidden(w, "only an admin of the workspace of this app, the assistant, and the owner agent of the app can change a problem")
		return a, v, false
	}
	return a, v, ok
}

// problemView is what the caller can see of the problems of a.
func (s *Server) problemView(r *http.Request, a artifacts.Artifact) (apps.ProblemView, error) {
	switch actor := artifactActor(r); {
	case actor == nil:
		return apps.ProblemView{Names: onThisMachine(r), Details: true}, nil
	case actor.Kind == artifacts.OwnerAssistant:
		return apps.ProblemView{Details: true}, nil
	case actor.Kind == tools.ActorMobile:
		if actor.Person == "" {
			return apps.ProblemView{}, nil
		}
		v, err := s.personView(r.Context(), actor.Person)
		if err != nil {
			return apps.ProblemView{}, err
		}
		admin := slices.Contains(v.admin, a.Workspace)
		return apps.ProblemView{Names: admin, Details: admin}, nil
	case actor.RunID != "":
		origin, err := s.artifacts.OriginFor(r.Context(), actor, "", "")
		if err != nil {
			return apps.ProblemView{}, err
		}
		return apps.ProblemView{Details: origin.OwnerKind == a.OwnerKind && origin.OwnerID == a.OwnerID}, nil
	}
	return apps.ProblemView{}, nil
}

func writeInsights(w http.ResponseWriter, status int, out any, err error) {
	if err != nil {
		writeAppErr(w, err)
		return
	}
	writeJSON(w, status, out)
}
