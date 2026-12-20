package api

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/channels"
	"github.com/trebi-ai/trebi/internal/connectors"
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
		ConversationID: q.Get("conversation"), InboxID: q.Get("inbox"), Batch: q.Get("batch"),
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
	vis, ok := s.visibleTo(w, r, f.WorkspaceID)
	if !ok {
		return
	}
	rows, next, err := s.outbox.List(r.Context(), f)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	self, _ := tools.ActorFrom(r.Context())
	kept := rows[:0]
	for _, row := range rows {
		if (!scoped || s.agentOwnsRow(r.Context(), scope, row)) && s.outboxRowCovered(r.Context(), vis, self.RunID, row) {
			kept = append(kept, row)
		}
	}
	rows = kept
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
	if row.Agent != "" && row.Status == outbox.StatusPending && row.HoldReason == outbox.HoldNotInContacts {
		if n, err := s.outbox.CountHeld(r.Context(), row.WorkspaceID, row.Agent); err == nil {
			row.Waiting = max(n-1, 0)
		}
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

// handleOutboxRelease sends a held row. With a scope other than once it
// first adds the entry of that level to the contacts of the sending agent,
// then it sends the other held rows of the agent that the new entry allows.
func (s *Server) handleOutboxRelease(w http.ResponseWriter, r *http.Request) {
	if personOnly(w, r, "only a person can release a held send") {
		return
	}
	scope, err := contacts.ParseScope(r.URL.Query().Get("scope"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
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
	var agent string
	added := []string{}
	if scope != contacts.ScopeOnce {
		if agent, added, ok = s.addHeldContacts(r.Context(), w, cur, scope); !ok {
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
	also := []releasedRow{}
	if len(added) > 0 && agent != "" {
		if ws, err := s.ws.Resolve(r.Context(), row.WorkspaceID); err == nil {
			also = s.releaseAllowed(r.Context(), ws, agent, row.ID)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"row": row, "added": added, "also_sent": also})
}

// addHeldContacts adds the entry of one level of a held row to the contacts
// of the agent that sent it. It writes the answer and returns false on a
// fault. The agent is the owner of the row, else the agent of its run.
func (s *Server) addHeldContacts(ctx context.Context, w http.ResponseWriter, row outbox.Row, scope contacts.Scope) (agent string, added []string, ok bool) {
	fail := func(msg string) (string, []string, bool) {
		writeErr(w, http.StatusBadRequest, "validation", msg)
		return "", nil, false
	}
	agent = row.Agent
	if agent == "" {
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
		agent = cmp.Or(job.OwnerOf(jr.Name), jr.Name)
	}
	ws, err := s.ws.Resolve(ctx, row.WorkspaceID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return "", nil, false
	}
	targets := s.heldTargets(row)
	if len(targets) == 0 {
		return fail("this send names no recipient to add. Use scope=once.")
	}
	_, v, err := s.ws.CheckSend(ctx, ws, workspaces.Sender{Kind: workspaces.SenderAgent, Agent: agent}, targets)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return "", nil, false
	}
	added = []string{}
	if len(v.Outside) == 0 {
		return agent, added, true
	}
	levels := contacts.Levels(v.Outside)
	i := slices.IndexFunc(levels, func(l contacts.Level) bool { return l.Scope == scope })
	if i < 0 {
		return fail("this send cannot allow " + string(scope) + "; choose once or contact")
	}
	level := levels[i]
	for _, e := range level.Entries {
		added = append(added, e.String())
	}
	if err := s.addAgentContacts(ctx, ws, agent, level.Entries); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return "", nil, false
	}
	return agent, added, true
}

// releasedRow is a held row that a release sent too.
type releasedRow struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

// maxAlsoSent bounds the held rows that one release re-checks.
const maxAlsoSent = 20

// releaseAllowed re-checks the other held rows of an agent after a release
// added an entry, oldest first. It sends each row that the new list allows,
// closes its inbox item, and returns the ids with the new status. A row that
// the list still holds stays held. A send that fails stays queued for the
// worker. A row of an old daemon has no agent and is never listed.
func (s *Server) releaseAllowed(ctx context.Context, ws *workspaces.Workspace, agent, skip string) []releasedRow {
	rows, _, err := s.outbox.List(ctx, outbox.Filter{WorkspaceID: ws.ID, Agent: agent, Held: true, Oldest: true, Limit: maxAlsoSent + 1})
	if err != nil {
		s.log.Warn("send.held.recheck", "agent", agent, "err", err.Error())
		return []releasedRow{}
	}
	sender := workspaces.Sender{Kind: workspaces.SenderAgent, Agent: agent}
	out := []releasedRow{}
	for _, row := range rows[:min(len(rows), maxAlsoSent)] {
		if row.ID == skip {
			continue
		}
		targets := s.heldTargets(row)
		if len(targets) == 0 {
			continue
		}
		if _, v, err := s.ws.CheckSend(ctx, ws, sender, targets); err != nil || v.Decision != contacts.DecisionSend {
			continue
		}
		released, err := s.outbox.ReleaseHeld(ctx, row.ID)
		if err != nil {
			continue // a person decided in the meantime
		}
		s.resolveHeld(ctx, row.ID, "released")
		sent, err := s.outbox.SendNow(ctx, released.ID)
		if err != nil {
			s.log.Warn("send.held.recheck", "outbox_id", row.ID, "err", err.Error())
			sent = released
		}
		out = append(out, releasedRow{ID: sent.ID, Status: string(sent.Status)})
	}
	return out
}

// heldTargets lists the recipients of a held row as gate targets. A channel
// target carries the room kind, the parent, and the name of the hold time.
func (s *Server) heldTargets(row outbox.Row) []contacts.Target {
	slug := s.connectors.SlugOf(row.Instance)
	var out []contacts.Target
	switch row.Kind {
	case outbox.KindChannel:
		t := contacts.Target{Via: slug, To: cmp.Or(row.Room, row.Recipients), Bot: s.connectors.ChannelInfo(row.Instance).Bot}
		switch {
		case row.Room == "":
			t.RoomKind = contacts.RoomDM
		case row.Place != nil:
			t.RoomKind, t.Parent, t.Name = row.Place.RoomKind, row.Place.ParentID, row.Place.RoomName
		}
		out = append(out, t)
	case outbox.KindOperation:
		var addr bool
		recipients := strings.Split(row.Recipients, ",")
		if r, err := s.connectors.Resolve(row.Instance, row.WorkspaceID); err == nil {
			if op, ok := r.Manifest.Operation(row.Subject); ok && op.Recipient != nil {
				addr = op.Recipient.Kind == manifest.RecipientAddress
				recipients = connectors.HeldRecipients(row, op)
			}
		}
		for _, to := range recipients {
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
	vis, ok := s.visibleTo(w, r, row.WorkspaceID)
	if !ok {
		return row, false
	}
	if self, _ := tools.ActorFrom(r.Context()); !s.outboxRowCovered(r.Context(), vis, self.RunID, row) {
		writeErr(w, http.StatusNotFound, "not_found", "outbox row not found")
		return row, false
	}
	if !s.assistantScoped(w, r, row.WorkspaceID) {
		return row, false
	}
	return row, true
}

// outboxRowCovered is true when vis lets the reader see the row: the
// audience of its conversation, else of its run, must pass. The rows of the
// own run of the reader pass, and so does a row with neither. A nil vis
// passes all.
func (s *Server) outboxRowCovered(ctx context.Context, vis *audience.Visibility, self string, row outbox.Row) bool {
	switch {
	case vis == nil:
		return true
	case row.ConversationID != "":
		c, err := s.conv.Get(ctx, row.ConversationID)
		return err == nil && vis.Allows(c.AudienceID)
	case row.RunID != "":
		if row.RunID == self {
			return true
		}
		run, err := s.runs.Get(ctx, row.RunID)
		return err == nil && vis.Allows(run.AudienceID)
	}
	return true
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
