package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/tools"
)

func (s *Server) routeQueue(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/queue", s.handleQueueList)
	mux.HandleFunc("POST /v1/queue/{id}/requeue", s.handleQueueRequeue)
	mux.HandleFunc("POST /v1/queue/{id}/cancel", s.handleQueueCancel)
	mux.HandleFunc("POST /v1/queue/cancel", s.handleQueueCancelBulk)
}

func (s *Server) handleQueueList(w http.ResponseWriter, r *http.Request) {
	cursor, ok := parseULIDCursor(w, r, "queue")
	if !ok {
		return
	}
	limit := parseLimit(r)
	q := r.URL.Query()
	workspace := s.workspaceID(r.Context(), q.Get("workspace"))
	vis, ok := s.visibleTo(w, r, workspace)
	if !ok {
		return
	}
	items, err := s.queue.List(r.Context(), dispatch.ListOpts{
		Status:    q.Get("status"),
		Workspace: workspace,
		Cursor:    cursor,
		Limit:     limit,
		// Assistant rows have no job_index row, so they stay empty.
		DefaultHarness: job.DefaultHarness(),
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	next := ""
	if len(items) == limit {
		next = items[len(items)-1].ID
	}
	if vis != nil {
		self, _ := tools.ActorFrom(r.Context())
		items = slices.DeleteFunc(items, func(it dispatch.QueueItem) bool {
			return !s.queueItemCovered(r.Context(), vis, self.RunID, it)
		})
	}
	resp := map[string]any{"items": items}
	if next != "" {
		resp["next_cursor"] = next
	}
	writeJSON(w, http.StatusOK, resp)
}

// queueItemCovered is true when vis lets the reader see the prompt and the
// vars of a queue item: the audience of its run, else of its event, else
// of its conversation must pass. An item with none of these passes.
func (s *Server) queueItemCovered(ctx context.Context, vis *audience.Visibility, self string, it dispatch.QueueItem) bool {
	switch {
	case it.RunID != "":
		if it.RunID == self {
			return true
		}
		run, err := s.runs.Get(ctx, it.RunID)
		return err == nil && vis.Allows(run.AudienceID)
	case it.EventID != "":
		var aud string
		err := s.st.DB().QueryRowContext(ctx, `SELECT audience_id FROM events WHERE id=?`, it.EventID).Scan(&aud)
		if errors.Is(err, sql.ErrNoRows) {
			return true // an escalation or a schedule id names no stored event
		}
		return err == nil && (aud == "" || vis.Allows(aud))
	case it.ConversationKey != "":
		c, err := s.conv.GetByKey(ctx, it.WorkspaceID, it.ConversationKey)
		if errors.Is(err, conversations.ErrNotFound) {
			return true // a lane key with no conversation, for example a batch lane
		}
		return err == nil && vis.Allows(c.AudienceID)
	}
	return true
}

func (s *Server) handleQueueRequeue(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentQueueScope(w, r, r.PathValue("id")) {
		return
	}
	id := r.PathValue("id")
	if err := s.queue.Requeue(r.Context(), id); err != nil {
		writeQueueErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "status": "pending"})
}

func (s *Server) handleQueueCancel(w http.ResponseWriter, r *http.Request) {
	if !s.requireAgentQueueScope(w, r, r.PathValue("id")) {
		return
	}
	id := r.PathValue("id")
	if err := s.queue.Cancel(r.Context(), id); err != nil {
		writeQueueErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id": id, "status": string(dispatch.QueueDone), "result": string(dispatch.ResultSkipped),
	})
}

// handleQueueCancelBulk cancels every queue item named in ids.
func (s *Server) handleQueueCancelBulk(w http.ResponseWriter, r *http.Request) {
	ids, ok := bulkIDs(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, applyBulk(r.Context(), ids, s.queue.Cancel))
}

// writeQueueErr maps dispatch queue errors to HTTP codes.
func writeQueueErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, dispatch.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, dispatch.ErrDone):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	}
}
