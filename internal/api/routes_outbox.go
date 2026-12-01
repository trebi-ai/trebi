package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/trebi-ai/trebi/internal/channels"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

func (s *Server) routeOutbox(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/outbox", s.handleOutboxList)
	mux.HandleFunc("GET /v1/outbox/{id}", s.handleOutboxGet)
	mux.HandleFunc("POST /v1/outbox/{id}/retry", s.handleOutboxRetry)
	mux.HandleFunc("POST /v1/outbox/{id}/cancel", s.handleOutboxCancel)
	mux.HandleFunc("POST /v1/outbox/{id}/release", s.handleOutboxRelease)
}

// BindOutbox replaces the default outbox with the daemon's shared
// instance, so the API and the worker use one set of senders.
func (s *Server) BindOutbox(ob *outbox.Service) {
	if ob != nil {
		s.outbox = ob
		s.email.WithOutbox(ob)
	}
}

// BindChannels swaps in the daemon's channel sender. It keeps the sent-id
// cache of the registered outbox sender and the send route in one place.
func (s *Server) BindChannels(ch *channels.Service) {
	if ch != nil {
		s.channels = ch
	}
}

// handleOutboxList lists outbox rows newest first (plan 2026-09-28 B.4).
// An assistant sees only its workspace. An agent sees only the rows of its
// own conversations and runs.
func (s *Server) handleOutboxList(w http.ResponseWriter, r *http.Request) {
	cursor, ok := parseULIDCursor(w, r, "outbox row")
	if !ok {
		return
	}
	q := r.URL.Query()
	f := outbox.Filter{
		Kind: outbox.Kind(q.Get("kind")), Status: outbox.Status(q.Get("status")),
		Purpose: outbox.Purpose(q.Get("purpose")), WorkspaceID: s.workspaceID(r.Context(), q.Get("workspace")),
		ConversationID: q.Get("conversation"), InboxID: q.Get("inbox"),
		Query: q.Get("q"), Cursor: cursor, Limit: parseLimit(r), Held: q.Get("held") == "1",
	}
	if run := q.Get("run"); run != "" {
		f.RunIDs = []string{run}
	}
	if a, ok := tools.ActorFrom(r.Context()); ok && a.Kind == "assistant" && a.WorkspaceID != "" {
		f.WorkspaceID = a.WorkspaceID
	}
	scope, scoped := scopeFrom(r.Context())
	if scoped {
		f.WorkspaceID = scope.workspaceID
	}
	rows, next, err := s.outbox.List(r.Context(), f)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if scoped {
		kept := rows[:0]
		for _, row := range rows {
			if s.agentOwnsRow(r.Context(), scope, row) {
				kept = append(kept, row)
			}
		}
		rows = kept
	}
	resp := map[string]any{"outbox": rows}
	if next != "" {
		resp["next_cursor"] = next
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleOutboxGet(w http.ResponseWriter, r *http.Request) {
	row, ok := s.outboxRowFor(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, row)
}

func (s *Server) handleOutboxRetry(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.outboxRowFor(w, r); !ok {
		return
	}
	row, err := s.outbox.Retry(r.Context(), r.PathValue("id"))
	if errors.Is(err, outbox.ErrHeld) {
		writeErr(w, http.StatusConflict, "send_held", "a person must release this held send")
		return
	}
	writeOutboxResult(w, row, err, "outbox row is not failed or canceled")
}

// handleOutboxCancel stops a row. Only a person cancels a held send.
func (s *Server) handleOutboxCancel(w http.ResponseWriter, r *http.Request) {
	cur, ok := s.outboxRowFor(w, r)
	if !ok {
		return
	}
	held := cur.HoldReason == outbox.HoldNotInContacts
	if held && personOnly(w, r, "only a person can cancel a held send") {
		return
	}
	row, err := s.outbox.Cancel(r.Context(), cur.ID)
	if err == nil && held {
		s.resolveHeld(r.Context(), cur.ID, "canceled")
	}
	writeOutboxResult(w, row, err, "outbox row is not pending or failed")
}

// handleOutboxRelease sends a held row. With scope contacts it first adds
// the outside recipients to the contacts of the sending agent.
func (s *Server) handleOutboxRelease(w http.ResponseWriter, r *http.Request) {
	if personOnly(w, r, "only a person can release a held send") {
		return
	}
	scope := r.URL.Query().Get("scope")
	if scope != "once" && scope != "contacts" {
		writeErr(w, http.StatusBadRequest, "validation", "scope must be once or contacts")
		return
	}
	cur, ok := s.outboxRowFor(w, r)
	if !ok {
		return
	}
	if cur.Status != outbox.StatusPending || cur.HoldReason != outbox.HoldNotInContacts {
		writeErr(w, http.StatusConflict, "not_held", "outbox row is not held for a person")
		return
	}
	added := []string{}
	if scope == "contacts" {
		if added, ok = s.addHeldContacts(r.Context(), w, cur); !ok {
			return
		}
	}
	row, err := s.outbox.ReleaseHeld(r.Context(), cur.ID)
	if errors.Is(err, outbox.ErrNotHeld) {
		writeErr(w, http.StatusConflict, "not_held", "outbox row is not held for a person")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	s.resolveHeld(r.Context(), row.ID, "released")
	// One attempt now. A failed attempt stays queued for the worker.
	if row, err = s.outbox.SendNow(r.Context(), row.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"row": row, "added": added})
}

// addHeldContacts adds the outside recipients of a held row to the contacts
// of the agent that sent it. It writes the answer and returns false on a
// fault. The agent comes from the run of the row.
func (s *Server) addHeldContacts(ctx context.Context, w http.ResponseWriter, row outbox.Row) ([]string, bool) {
	fail := func(msg string) ([]string, bool) {
		writeErr(w, http.StatusBadRequest, "validation", msg)
		return nil, false
	}
	if row.RunID == "" {
		return fail("this send has no agent that can add the recipient to its contacts. Use scope=once.")
	}
	run, err := s.runs.Get(ctx, row.RunID)
	if err != nil {
		return fail("the run of this send is gone, so Trebi cannot find the agent. Use scope=once.")
	}
	jr, err := s.ws.JobByID(ctx, run.JobID)
	if err != nil {
		return fail("the agent of this send is gone. Use scope=once.")
	}
	agent := cmp.Or(job.OwnerOf(jr.Name), jr.Name)
	ws, err := s.ws.Resolve(ctx, row.WorkspaceID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return nil, false
	}
	targets := s.heldTargets(row)
	if len(targets) == 0 {
		return fail("this send names no recipient to add. Use scope=once.")
	}
	_, v, err := s.ws.CheckSend(ctx, ws, workspaces.Sender{Kind: workspaces.SenderAgent, Agent: agent}, targets)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return nil, false
	}
	entries := make([]contacts.Entry, len(v.Outside))
	added := make([]string, len(v.Outside))
	for i, t := range v.Outside {
		entries[i], added[i] = t.Entry(), targetLabel(t)
	}
	if err := s.addAgentContacts(ctx, ws, agent, entries); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return nil, false
	}
	return added, true
}

// heldTargets lists the recipients of a held row as gate targets.
func (s *Server) heldTargets(row outbox.Row) []contacts.Target {
	slug := s.connectors.SlugOf(row.Instance)
	var out []contacts.Target
	switch row.Kind {
	case outbox.KindChannel:
		out = append(out, contacts.Target{Via: slug, To: cmp.Or(row.Room, row.Recipients)})
	case outbox.KindOperation:
		var addr bool
		if r, err := s.connectors.Resolve(row.Instance, row.WorkspaceID); err == nil {
			if op, ok := r.Manifest.Operation(row.Subject); ok && op.Recipient != nil {
				addr = op.Recipient.Kind == manifest.RecipientAddress
			}
		}
		for _, to := range strings.Split(row.Recipients, ",") {
			if to = strings.TrimSpace(to); to != "" {
				out = append(out, contacts.Target{Via: slug, To: to, Addr: addr})
			}
		}
	case outbox.KindEmail:
		for _, addr := range strings.Split(row.Recipients, ",") {
			if addr = strings.TrimSpace(addr); addr != "" {
				out = append(out, contacts.Email(addr))
			}
		}
	}
	return out
}

// resolveHeld closes the inbox item of a held send.
func (s *Server) resolveHeld(ctx context.Context, outboxID, how string) {
	if s.alerts == nil {
		return
	}
	if err := s.alerts.ResolveSubject(ctx, "send/held/"+outboxID, how); err != nil {
		s.log.Warn("send.held.resolve", "outbox_id", outboxID, "err", err.Error())
	}
}

// outboxRowFor loads the row of the path and applies the caller scope.
func (s *Server) outboxRowFor(w http.ResponseWriter, r *http.Request) (outbox.Row, bool) {
	row, err := s.outbox.Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, outbox.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "not_found", "outbox row not found")
		return row, false
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return row, false
	}
	if scope, ok := scopeFrom(r.Context()); ok && !s.agentOwnsRow(r.Context(), scope, row) {
		writeForbidden(w, "agent may act only on the rows of its own conversations and runs")
		return row, false
	}
	if !s.assistantScoped(w, r, row.WorkspaceID) {
		return row, false
	}
	return row, true
}

// agentOwnsRow is true when the row belongs to a conversation the agent
// operates, or to a run of the agent.
func (s *Server) agentOwnsRow(ctx context.Context, scope agentScope, row outbox.Row) bool {
	if row.WorkspaceID != scope.workspaceID {
		return false
	}
	if row.ConversationID != "" {
		if c, err := s.conv.Get(ctx, row.ConversationID); err == nil && c.OperatorID == scope.agentID {
			return true
		}
	}
	if row.RunID != "" {
		if row.RunID == scope.runID {
			return true
		}
		if run, err := s.runs.Get(ctx, row.RunID); err == nil && run.JobID == scope.agentID {
			return true
		}
	}
	return false
}

func writeOutboxResult(w http.ResponseWriter, row outbox.Row, err error, conflict string) {
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, row)
	case errors.Is(err, outbox.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not_found", "outbox row not found")
	case errors.Is(err, outbox.ErrConflict):
		writeErr(w, http.StatusConflict, "conflict", conflict)
	default:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	}
}
