package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/tools"
)

func (s *Server) routeInbox(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/inbox", s.handleInbox)
	mux.HandleFunc("GET /v1/inbox/{id}", s.handleInboxGet)
	mux.HandleFunc("POST /v1/inbox/apply", s.handleInboxApply)
	mux.HandleFunc("GET /v1/alerts", s.handleAlerts)
}

// inboxPerson is the person of a phone on the request. Only a phone has a
// person. A person at the UI, a run, and a linked machine have none and
// keep the view of all items.
func inboxPerson(ctx context.Context) string {
	a, _ := tools.ActorFrom(ctx)
	return a.Person
}

func (s *Server) handleInbox(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	cursor, ok := parseULIDCursor(w, r, "inbox")
	if !ok {
		return
	}
	f := alerts.InboxFilter{
		View: alerts.InboxView(q.Get("view")), Kind: alerts.InboxKind(q.Get("kind")),
		Workspace: s.workspaceID(r.Context(), q.Get("workspace")),
		Unread:    q.Get("unread") == "1" || q.Get("unread") == "true", Query: q.Get("q"),
		AlertKind: q.Get("alert_kind"), Connector: q.Get("connector"), Person: q.Get("person"),
	}
	// A phone always lists the items of its own person.
	if person := inboxPerson(r.Context()); person != "" {
		f.Person = person
	}
	if err := f.Check(); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	page, err := s.alerts.List(r.Context(), alerts.ListOpts{InboxFilter: f, Limit: parseLimit(r), Cursor: cursor})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) handleInboxGet(w http.ResponseWriter, r *http.Request) {
	item, err := s.alerts.Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, alerts.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "not_found", "inbox item not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	// A phone reads only the items that name its person.
	if person := inboxPerson(r.Context()); person != "" && !slices.ContainsFunc(item.People, func(p alerts.ItemPerson) bool { return strings.EqualFold(p.Name, person) }) {
		writeErr(w, http.StatusNotFound, "not_found", "inbox item not found")
		return
	}
	writeJSON(w, http.StatusOK, item)
}

// inboxApplyBody is the body of POST /v1/inbox/apply.
type inboxApplyBody struct {
	Op      alerts.InboxOp      `json:"op"`
	IDs     []string            `json:"ids"`
	Filter  *alerts.InboxFilter `json:"filter"`
	Confirm bool                `json:"confirm"`
}

// handleInboxApply changes the read or Done state of ids or of a filter. An
// archive that would hide an open approval or request needs confirm. A read
// marks the people of the items as seen.
func (s *Server) handleInboxApply(w http.ResponseWriter, r *http.Request) {
	var body inboxApplyBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", "malformed body: "+err.Error())
		return
	}
	person := inboxPerson(r.Context())
	if body.Filter != nil {
		body.Filter.Workspace = s.workspaceID(r.Context(), body.Filter.Workspace)
		if person != "" {
			body.Filter.Person = person
		}
	}
	res, err := s.alerts.Apply(r.Context(), body.Op, alerts.InboxSelector{
		IDs: body.IDs, Filter: body.Filter, Confirm: body.Confirm || confirmed(r), Person: person,
	})
	switch {
	case errors.Is(err, alerts.ErrInvalid):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	case errors.Is(err, alerts.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if len(res.Pending) > 0 {
		n := len(res.Pending)
		msg := fmt.Sprintf("%d items still wait for your answer. Archive them anyway?", n)
		if n == 1 {
			msg = "1 item still waits for your answer. Archive it anyway?"
		}
		writeErrDetails(w, http.StatusBadRequest, "validation", msg, map[string]any{
			"confirm_required": true, "count": n, "pending": res.Pending,
		})
		return
	}
	if body.Op == alerts.OpRead {
		s.markInboxSeen(r, res.Updated)
	}
	writeJSON(w, http.StatusOK, map[string]any{"updated": res.Updated})
}

// markInboxSeen marks the people of the read items as seen, so their order
// stops. A phone is one person, who saw the item in the app. A person at
// the UI or the CLI of this machine is an admin: the order of each admin of
// the item stops.
func (s *Server) markInboxSeen(r *http.Request, ids []string) {
	if len(ids) == 0 {
		return
	}
	var err error
	if person := inboxPerson(r.Context()); person != "" {
		err = s.alerts.MarkSeenAll(r.Context(), ids, person, notify.ViaApp)
	} else {
		err = s.alerts.MarkSeenByAdminsAll(r.Context(), ids, alerts.ViaMachine)
	}
	if err != nil {
		s.log.Warn("inbox seen", "error", err)
	}
}

func (s *Server) handleAlerts(w http.ResponseWriter, r *http.Request) {
	var since time.Time
	if raw := r.URL.Query().Get("since"); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			t, err = time.Parse(time.RFC3339Nano, raw)
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, "validation", "malformed since: want RFC3339")
			return
		}
		since = t
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	events, err := s.alerts.ListAlerts(r.Context(), since, limit, s.workspaceID(r.Context(), r.URL.Query().Get("workspace")))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if events == nil {
		events = []store.StreamEvent{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"alerts": events})
}
