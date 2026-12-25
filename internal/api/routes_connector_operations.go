package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/requests"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/tools"
)

func (s *Server) routeConnectorOperations(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/connectors/{ref}/operations", s.handleOperationsList)
	mux.HandleFunc("POST /v1/connectors/{ref}/operations/{op}/call", s.handleOperationCall)
	mux.HandleFunc("PUT /v1/connectors/{ref}/operations/{op}", s.handleOperationState)
	// The MCP proxy of an online server; the tool states apply to it too.
	mux.HandleFunc("GET /v1/connectors/{ref}/mcp", s.handleConnectorMCP)
	mux.HandleFunc("POST /v1/connectors/{ref}/mcp", s.handleConnectorMCP)
	mux.HandleFunc("DELETE /v1/connectors/{ref}/mcp", s.handleConnectorMCP)
}

// operations builds the operations runner over the current services.
func (s *Server) operations() *connectors.Operations {
	return connectors.NewOperations(s.connectors, s.runs, opAsker{s}, s.sendGate, s.outbox).WithJournal(s.jr)
}

func writeOperationErr(w http.ResponseWriter, s *Server, err error) {
	var appr *connectors.ApprovalError
	var call *connectors.CallError
	var in *manifest.InputError
	var held *connectors.HeldError
	var refused *connectors.RecipientError
	var mime *manifest.MimeError
	var confirm *connectors.ConfirmError
	switch {
	case errors.As(err, &mime):
		writeErrDetails(w, http.StatusBadRequest, "validation", err.Error(), map[string]any{"field": mime.Field})
	case errors.As(err, &held):
		body := heldBody(held.OutboxID, held.InboxID, nil)
		body["status"] = "held"
		writeJSON(w, http.StatusAccepted, body)
	case errors.As(err, &refused):
		s.writeOperationRefusal(w, refused)
	case errors.As(err, &confirm):
		writeErrDetails(w, http.StatusConflict, "confirm_required", err.Error(),
			map[string]any{"operation": confirm.Operation, "title": confirm.Title, "summary": confirm.Summary})
	case errors.Is(err, requests.ErrStepRun):
		writeErr(w, http.StatusConflict, codeStepCannotAsk, err.Error())
	case errors.As(err, &appr):
		writeErrDetails(w, http.StatusConflict, "approval_required", err.Error(), map[string]any{"request_id": appr.RequestID})
	case errors.As(err, &call):
		writeErrDetails(w, http.StatusBadGateway, "operation_failed", err.Error(),
			map[string]any{"exit_code": call.ExitCode, "stderr": call.Stderr})
	case errors.As(err, &in):
		writeErrDetails(w, http.StatusUnprocessableEntity, "invalid", err.Error(), map[string]any{"fields": in.Fields})
	case errors.Is(err, connectors.ErrNoOperation):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, connectors.ErrOperationOff):
		writeErr(w, http.StatusConflict, "operation_off", err.Error())
	case errors.Is(err, connectors.ErrNotReadOnly):
		writeErr(w, http.StatusConflict, "not_readonly", err.Error())
	case errors.Is(err, connectors.ErrConnectorNotKit):
		writeForbidden(w, err.Error())
	case errors.Is(err, connectors.ErrNoOAuth):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, connectors.ErrMCPEndpoint):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	case errors.Is(err, connectors.ErrOperationTooLong):
		writeErr(w, http.StatusRequestEntityTooLarge, "too_large", err.Error())
	default:
		if !s.writeConnectorErr(w, err) {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		}
	}
}

// writeOperationRefusal writes the refusal of an operation recipient. The
// error text of a call names no workspace, so the answer looks it up.
func (s *Server) writeOperationRefusal(w http.ResponseWriter, e *connectors.RecipientError) {
	ctx := context.Background()
	ws, err := s.ws.Get(ctx, e.WorkspaceID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "validation", e.Error())
		return
	}
	f := s.newRecipientRefusal(ws, e.Caller.Sender, e.Caller.RunID, e.Policy, e.Outside)
	f.channel = true
	s.raiseRecipientRefusal(ctx, f)
	f.write(w)
}

func (s *Server) handleOperationsList(w http.ResponseWriter, r *http.Request) {
	ws := r.URL.Query().Get("workspace")
	if a, ok := tools.ActorFrom(r.Context()); ok && a.WorkspaceID != "" {
		ws = a.WorkspaceID
	}
	list, err := s.operations().List(r.Context(), ws, r.PathValue("ref"))
	if err != nil {
		writeOperationErr(w, s, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

func (s *Server) handleOperationCall(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Workspace string         `json:"workspace"`
		Input     map[string]any `json:"input"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	c := connectors.CallOpts{Workspace: body.Workspace, Connection: r.PathValue("ref"), Operation: r.PathValue("op"), Input: body.Input}
	if a, ok := tools.ActorFrom(r.Context()); ok {
		if a.WorkspaceID != "" {
			c.Workspace = a.WorkspaceID
		}
		c.RunID = a.RunID
		c.Agent = a.Kind != tools.ActorMobile
		c.Caller = callerOf(a, true)
	}
	res, err := s.operations().Call(r.Context(), c)
	if err != nil {
		s.recordNotKit(r.Context(), c.RunID, err)
		writeOperationErr(w, s, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleOperationState(w http.ResponseWriter, r *http.Request) {
	if a, ok := tools.ActorFrom(r.Context()); ok && a.Kind != tools.ActorMobile {
		writeForbidden(w, "only the user can change the state of an operation")
		return
	}
	var body struct {
		State manifest.OpState `json:"state"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	ops := s.operations()
	if err := ops.SetState(r.Context(), r.PathValue("ref"), r.PathValue("op"), body.State); err != nil {
		writeOperationErr(w, s, err)
		return
	}
	list, err := ops.List(r.Context(), "", r.PathValue("ref"))
	if err != nil {
		writeOperationErr(w, s, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

// handleConnectorMCP forwards one MCP request of a run to the online
// server of the connection, with the token of the connection.
func (s *Server) handleConnectorMCP(w http.ResponseWriter, r *http.Request) {
	call := connectors.MCPCall{Ref: r.PathValue("ref"), Workspace: r.URL.Query().Get("workspace"), Self: r.URL.Path}
	if a, ok := tools.ActorFrom(r.Context()); ok {
		if a.WorkspaceID != "" {
			call.Workspace = a.WorkspaceID
		}
		call.RunID = a.RunID
		call.Agent = a.Kind != tools.ActorMobile
	}
	proxy := connectors.NewMCPProxy(s.operations(), opAsker{s}, nil)
	if err := proxy.Serve(w, r, call); err != nil {
		s.recordNotKit(r.Context(), call.RunID, err)
		writeOperationErr(w, s, err)
	}
}

// recordNotKit keeps the connection that a call of a run cannot use.
func (s *Server) recordNotKit(ctx context.Context, runID string, err error) {
	var e *connectors.NotKitError
	if errors.As(err, &e) {
		s.runs.RecordRefused(ctx, runID, runs.AccessEntry{ID: e.ID, Slug: e.Slug, Title: e.Title})
	}
}

// opAsker turns a call in state ask into a confirm request of the run.
type opAsker struct{ s *Server }

func (a opAsker) UseApproval(ctx context.Context, runID, target string) (bool, error) {
	return a.s.requests.UseApproval(ctx, runID, target)
}

// Ask opens one approval form for the call. The form and the request have
// the same title, and the form carries the call for the screen.
func (a opAsker) Ask(ctx context.Context, q connectors.ApprovalAsk) (string, error) {
	c := q.Call
	r, err := a.s.requests.CreateSystem(ctx, q.RunID, requests.CreateOpts{
		Source: requests.SourceOperation, Title: q.Title, Summary: q.Summary,
		Forms: []requests.FormOpts{{Type: requests.TypeConfirm, Title: q.Title, Summary: q.Summary, Target: q.Target,
			Payload: requests.Payload{Operation: &requests.Call{
				Connection: c.Connection, Operation: c.Operation, Input: c.Input,
				ConnectionID: c.ConnectionID, ConnectionTitle: c.ConnectionTitle, OperationLabel: c.OperationLabel,
				Recipients: c.Recipients, Subject: c.Subject, Text: c.Text, TextFormat: c.TextFormat,
				Sends: c.Sends, RecipientKind: c.RecipientKind, From: c.From,
			}},
			Allow: []requests.Decision{requests.DecisionApprove, requests.DecisionReject}}},
	})
	if errors.Is(err, requests.ErrStepRun) {
		return "", stepApprovalError{}
	}
	return r.ID, err
}

// stepApprovalError refuses a call of a command step that needs an approval.
type stepApprovalError struct{}

func (stepApprovalError) Error() string {
	return "This action needs an approval. A command step cannot wait for one."
}

func (stepApprovalError) Unwrap() error { return requests.ErrStepRun }

// Elicit opens a form request for an MCP elicitation and waits for the
// answer. A request that closes with no answer, or a wait that ends, is a
// no.
func (a opAsker) Elicit(ctx context.Context, runID, title, summary string, schema json.RawMessage) (json.RawMessage, bool, error) {
	form := requests.FormOpts{Type: requests.TypeConfirm, Title: title, Summary: summary,
		Allow: []requests.Decision{requests.DecisionApprove, requests.DecisionReject}}
	if schema != nil {
		form = requests.FormOpts{Type: requests.TypeForm, Title: title, Summary: summary, Payload: requests.Payload{Schema: schema},
			Allow: []requests.Decision{requests.DecisionSubmit, requests.DecisionReject}}
	}
	req, err := a.s.requests.CreateSystem(ctx, runID, requests.CreateOpts{Title: title, Summary: summary, Forms: []requests.FormOpts{form}})
	if err != nil || len(req.Forms) == 0 {
		return nil, false, err
	}
	idx := req.Forms[len(req.Forms)-1].Idx
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			if len(req.Forms) == 1 {
				_, _ = a.s.requests.Dismiss(context.WithoutCancel(ctx), req.ID, "trebi") //nolint:errcheck // the answer is already no
			}
			return nil, false, nil
		case <-tick.C:
		}
		cur, err := a.s.requests.Get(ctx, req.ID)
		if err != nil {
			return nil, false, err
		}
		for _, f := range cur.Forms {
			if f.Idx == idx && f.Answer != nil {
				d := f.Answer.Decision
				return f.Answer.Values, d == requests.DecisionApprove || d == requests.DecisionSubmit, nil
			}
		}
		if cur.Status != requests.StatusPending {
			return nil, false, nil
		}
	}
}
