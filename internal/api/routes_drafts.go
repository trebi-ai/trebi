package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/drafts"
)

func (s *Server) routeDrafts(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/agent-drafts", s.handleAgentDraftCreate)
	mux.HandleFunc("GET /v1/drafts/{id}", s.handleDraftGet)
	mux.HandleFunc("POST /v1/agent-drafts/{id}/accept", s.handleAgentDraftAccept)
	mux.HandleFunc("POST /v1/conversations/{id}/job-draft", s.handleJobDraftCreate)
	mux.HandleFunc("POST /v1/job-drafts/{id}/accept", s.handleJobDraftAccept)
}

func (s *Server) handleAgentDraftCreate(w http.ResponseWriter, r *http.Request) {
	if rejectAnyRunToken(w, r, "propose an agent") {
		return
	}
	var body struct {
		Workspace   string `json:"workspace"`
		Description string `json:"description"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	ws, ok := s.findWorkspace(r.Context(), w, body.Workspace)
	if !ok || !s.assistantScoped(w, r, ws.ID) {
		return
	}
	by, _ := personOf(r)
	d, err := s.drafts.ProposeAgent(r.Context(), ws.ID, body.Description, by)
	if err != nil {
		writeDraftErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, d)
}

func (s *Server) handleJobDraftCreate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if rejectAnyRunToken(w, r, "propose a job") || !s.conversationOwned(w, r) || !s.threadOwned(w, r, id) {
		return
	}
	var body struct {
		Cadence string `json:"cadence"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && err != io.EOF {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	by, _ := personOf(r)
	d, err := s.drafts.ProposeJob(r.Context(), id, body.Cadence, by)
	if err != nil {
		writeDraftErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, d)
}

// draftFor gets the draft of the path. A phone sees the drafts of its person,
// and an admin sees each draft of the workspace.
func (s *Server) draftFor(w http.ResponseWriter, r *http.Request) (drafts.Draft, bool) {
	if rejectAnyRunToken(w, r, "use a proposal") {
		return drafts.Draft{}, false
	}
	d, err := s.drafts.Get(r.Context(), r.PathValue("id"))
	if err == nil {
		if person, ok := personOf(r); ok && d.CreatedBy != person {
			role, found, rerr := s.ws.Role(r.Context(), d.Workspace, person)
			if rerr != nil || !found || role != audience.RoleAdmin {
				err = drafts.ErrNotFound
			}
		}
	}
	if err != nil {
		writeDraftErr(w, err)
		return d, false
	}
	return d, s.assistantScoped(w, r, d.Workspace)
}

func (s *Server) handleDraftGet(w http.ResponseWriter, r *http.Request) {
	if d, ok := s.draftFor(w, r); ok {
		writeJSON(w, http.StatusOK, d)
	}
}

func (s *Server) handleAgentDraftAccept(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Proposal *drafts.AgentProposal `json:"proposal"`
	}
	s.acceptDraft(w, r, drafts.KindAgent, &body, func() (*drafts.AgentProposal, *drafts.JobProposal) { return body.Proposal, nil })
}

func (s *Server) handleJobDraftAccept(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Proposal *drafts.JobProposal `json:"proposal"`
	}
	s.acceptDraft(w, r, drafts.KindJob, &body, func() (*drafts.AgentProposal, *drafts.JobProposal) { return nil, body.Proposal })
}

func (s *Server) acceptDraft(w http.ResponseWriter, r *http.Request, kind drafts.Kind, body any,
	proposal func() (*drafts.AgentProposal, *drafts.JobProposal),
) {
	d, ok := s.draftFor(w, r)
	if !ok {
		return
	}
	if d.Kind != kind {
		writeDraftErr(w, drafts.ErrNotFound)
		return
	}
	// The thread can change hands after the proposal.
	if person, ok := personOf(r); ok && kind == drafts.KindJob {
		c, err := s.conv.Get(r.Context(), d.Input)
		if s.convErr(w, err, "conversation not found") || !s.personReads(w, r, person, c) || !s.threadOwned(w, r, c.ID) {
			return
		}
	}
	if err := json.NewDecoder(r.Body).Decode(body); err != nil && err != io.EOF {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	agent, job := proposal()
	by, _ := personOf(r)
	out, err := s.drafts.Accept(r.Context(), d.ID, by, agent, job)
	if err != nil {
		writeDraftErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func writeDraftErr(w http.ResponseWriter, err error) {
	var invalid drafts.Invalid
	switch {
	case errors.As(err, &invalid):
		writeErrDetails(w, http.StatusBadRequest, "validation", invalid.Error(), map[string]any{"problems": invalid.Problems})
	case errors.Is(err, drafts.ErrNotFound), errors.Is(err, drafts.ErrExpired), errors.Is(err, conversations.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, drafts.ErrNotReady):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, drafts.ErrForbidden):
		writeForbidden(w, err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	}
}
