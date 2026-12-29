package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/oklog/ulid/v2"
	agentwire "github.com/trebi-ai/agent-wire"
	"github.com/trebi-ai/trebi/internal/agentcli"
	"github.com/trebi-ai/trebi/internal/assistant"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/channels"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/mobile"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/uploads"
)

func (s *Server) routeConversations(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/conversations", s.handleConversations)
	mux.HandleFunc("GET /v1/workspaces/{id}/agents/{name}/conversations", s.handleAgentConversations)
	mux.HandleFunc("POST /v1/conversations", s.handleConversationCreate)
	mux.HandleFunc("GET /v1/conversations/{id}", s.handleConversationGet)
	mux.HandleFunc("PATCH /v1/conversations/{id}", s.handleConversationPatch)
	mux.HandleFunc("DELETE /v1/conversations/{id}", s.handleConversationDelete)
	mux.HandleFunc("GET /v1/conversations/{id}/messages", s.handleConversationMessages)
	mux.HandleFunc("POST /v1/conversations/{id}/messages", s.handleConversationSend)
	mux.HandleFunc("GET /v1/conversations/{id}/messages/{message}/media/{media}", s.handleMessageMedia)
	mux.HandleFunc("PUT /v1/conversations/{id}/messages/{message}/reaction", s.handleMessageReact)
	mux.HandleFunc("DELETE /v1/conversations/{id}/messages/{message}/reaction", s.handleMessageUnreact)
	mux.HandleFunc("GET /v1/conversations/{id}/events", s.handleConversationEvents)
	mux.HandleFunc("GET /v1/conversations/{id}/activity", s.handleConversationActivity)
	mux.HandleFunc("POST /v1/conversations/{id}/interrupt", s.handleConversationInterrupt)
	mux.HandleFunc("POST /v1/conversations/{id}/read-now", s.handleConversationReadNow)
	mux.HandleFunc("POST /v1/conversations/{id}/permissions/{pid}", s.handleConversationPermission)
	mux.HandleFunc("POST /v1/conversations/{id}/mode", s.handleConversationMode)
	mux.HandleFunc("POST /v1/conversations/{id}/close", s.handleConversationClose)
	mux.HandleFunc("POST /v1/conversations/{id}/revert", s.handleConversationRevert)
	mux.HandleFunc("GET /v1/conversations/{id}/outbox", s.handleConversationOutbox)
	mux.HandleFunc("POST /v1/conversations/{id}/outbox/{row}/retry", s.handleConversationOutboxRetry)
	s.routeConversationView(mux)
	mux.HandleFunc("GET /v1/channel-pointers/{connector}/{room}", s.handlePointerGet)
	mux.HandleFunc("PUT /v1/channel-pointers/{connector}/{room}", s.handlePointerPut)
}

func (s *Server) handleConversations(w http.ResponseWriter, r *http.Request) {
	cursor, ok := parseULIDCursor(w, r, "conversation")
	if !ok {
		return
	}
	q := r.URL.Query()
	// The threads of an app chat are private to their viewers.
	if q.Get("channel") == conversations.ChannelApp && rejectAnyRunToken(w, r, "list the chats of an app") {
		return
	}
	wsID := s.workspaceID(r.Context(), q.Get("workspace"))
	operatorID := q.Get("operator")
	if operatorID != "" && !job.LooksLikeID(operatorID) {
		row, err := s.findAgentRow(r.Context(), wsID, operatorID)
		if err != nil {
			writeResolveErr(w, err, "agent")
			return
		}
		operatorID = row.ID
	}
	vis, ok := s.visibleTo(w, r, wsID)
	if !ok {
		return
	}
	reach, ok := s.chatReach(w, r)
	if !ok {
		return
	}
	var marks *conversations.Marks
	if reader, ok := marksOf(r); ok {
		archived, _ := strconv.ParseBool(q.Get("archived"))
		marks = &conversations.Marks{Person: reader, Archived: archived}
	}
	list, err := s.conv.List(r.Context(), conversations.ListOpts{
		Marks:      marks,
		Reach:      reach,
		Query:      strings.TrimSpace(q.Get("q")),
		Workspace:  wsID,
		Channel:    q.Get("channel"),
		OperatorID: operatorID,
		Limit:      parseLimit(r),
		Cursor:     cursor,
		Visible:    vis,
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	s.writeConversations(r.Context(), w, list, len(list) == parseLimit(r))
}

// writeConversations renders the list payload with sessions attached.
func (s *Server) writeConversations(ctx context.Context, w http.ResponseWriter, list []conversations.Conversation, truncated bool) {
	rows := make([]conversationRow, len(list))
	busy := s.working(ctx, list)
	for i := range list {
		rows[i] = s.assistantRow(ctx, &list[i])
		if state, ok := busy[list[i].ID]; ok {
			rows[i].Working = state
		}
	}
	resp := map[string]any{"conversations": rows}
	if truncated {
		resp["next_cursor"] = list[len(list)-1].ID
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleConversationGet(w http.ResponseWriter, r *http.Request) {
	c, err := s.conv.Get(r.Context(), r.PathValue("id"))
	if s.convErr(w, err, "conversation not found") || !s.requireConversationCovered(w, r, c) {
		return
	}
	if !s.loadMarks(w, r, c) {
		return
	}
	row := s.assistantRow(r.Context(), c)
	if state, ok := s.working(r.Context(), []conversations.Conversation{*c})[c.ID]; ok {
		row.Working = state
	}
	writeJSON(w, http.StatusOK, row)
}

// working gives the busy agent chats of list. A read that fails only drops the
// marks: the chats still show.
func (s *Server) working(ctx context.Context, list []conversations.Conversation) map[string]runs.WorkState {
	busy, err := s.conv.Working(ctx, list)
	if err != nil {
		s.log.Warn("busy chats", "error", err)
	}
	return busy
}

// handleConversationActivity gives the works of a chat, oldest first.
func (s *Server) handleConversationActivity(w http.ResponseWriter, r *http.Request) {
	c, err := s.conv.Get(r.Context(), r.PathValue("id"))
	if s.convErr(w, err, "conversation not found") || !s.requireConversationCovered(w, r, c) {
		return
	}
	var works []runs.Work
	if c.OperatorID == "" {
		works, err = s.assistantWorks(r.Context(), c.ID)
	} else {
		vis, ok := s.visibleTo(w, r, c.Workspace)
		if !ok {
			return
		}
		works, err = s.agentWorks(r.Context(), c, vis)
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"works": works[max(0, len(works)-runs.MaxWorks):]})
}

// agentWorks joins the works of the runs of an agent chat that vis allows, and
// adds the queued wake.
func (s *Server) agentWorks(ctx context.Context, c *conversations.Conversation, vis *audience.Visibility) ([]runs.Work, error) {
	list, err := s.runs.ConversationRuns(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	works := []runs.Work{}
	for _, run := range list { // newest first
		if len(works) >= runs.MaxWorks {
			break
		}
		if vis != nil && !vis.Allows(run.AudienceID) {
			continue
		}
		got, err := s.runs.Works(ctx, run)
		if err != nil {
			return nil, err
		}
		works = append(got, works...)
	}
	wakes, err := s.conv.PendingWakes(ctx, []conversations.Conversation{*c})
	if err != nil {
		return nil, err
	}
	if q := wakes[c.ID]; len(q) > 0 {
		works = append(works, runs.Work{State: runs.WorkQueued, StartedAt: q[len(q)-1].CreatedAt, Items: []runs.WorkItem{}})
	}
	return works, nil
}

// assistantWorks builds the works of an assistant chat from its events.
func (s *Server) assistantWorks(ctx context.Context, convID string) ([]runs.Work, error) {
	if s.asst == nil {
		return []runs.Work{}, nil
	}
	const page = 2000
	var events []assistant.Event
	for after := int64(0); ; {
		got, err := s.asst.Events(ctx, convID, after, page)
		if err != nil {
			return nil, err
		}
		events = append(events, got...)
		if len(got) < page {
			break
		}
		after = got[len(got)-1].Seq
	}
	works := runs.BuildWorks(assistantTurns(events), nil)
	if len(works) > 0 {
		state := runs.WorkDone
		if rec, err := s.asst.Session(ctx, convID); err == nil {
			state = assistantState(rec.Status)
		}
		works[len(works)-1].Settle(state)
	}
	return works, nil
}

// assistantTurns gives the events of an assistant chat as transcript turns.
func assistantTurns(events []assistant.Event) []agentcli.Turn { //nolint:gocyclo // one switch over the event types
	turns := []agentcli.Turn{}
	calls := map[string]int{} // tool id to turn index
	held := false
	joined := map[string]bool{} // the messages that joined a turn, not read
	for _, e := range events {
		switch e.Type {
		case "user":
			held = held || e.Delivery == string(agentwire.DeliveryHeld)
			if e.Unread && e.Delivery == string(agentwire.DeliverySteered) {
				joined[e.MessageID] = true
			}
			turns = append(turns, agentcli.Turn{Role: "user", At: e.At, Delivery: e.Delivery, Origin: runs.OriginMessage, MessageID: e.MessageID, Unread: e.Unread})
		case "read":
			delete(joined, e.MessageID)
			turns = append(turns, agentcli.Turn{Role: runs.RoleRead, At: e.At, MessageID: e.MessageID})
		case "dropped":
			delete(joined, e.MessageID)
			turns = append(turns, agentcli.Turn{Role: runs.RoleGone, At: e.At, MessageID: e.MessageID})
		case "assistant":
			turns = append(turns, agentcli.Turn{Role: "assistant", At: e.At, Text: e.Text})
		case "tool":
			if e.Tool == nil || e.Tool.ID == "" {
				continue
			}
			i, seen := calls[e.Tool.ID]
			if !seen {
				if e.Tool.Name == "" {
					continue
				}
				i = len(turns)
				calls[e.Tool.ID] = i
				turns = append(turns, agentcli.Turn{Role: "tools", At: e.At, Tools: []agentcli.ToolCall{{Running: true}}})
			}
			call := &turns[i].Tools[0]
			if e.Tool.Name != "" && (!seen || e.Tool.Input != "") {
				kind := cmp.Or(agentwire.ToolKind(e.Tool.Kind), agentwire.ClassifyTool(e.Tool.Name))
				verb, subject := agentcli.ActionOf(e.Tool.Name, kind, e.Tool.Input)
				if !seen || verb != agentcli.VerbStep || call.Verb == agentcli.VerbStep {
					call.Verb, call.Subject = verb, subject
				}
			}
			if e.Tool.Status == "completed" || e.Tool.Status == "failed" {
				call.Running = false
			}
		case "result":
			// A held or a joined message starts the next turn with no prompt of
			// its own.
			if held || len(joined) > 0 {
				held = false
				turns = append(turns, agentcli.Turn{Role: "user", At: e.At, Delivery: string(agentwire.DeliveryPrompted)})
			}
		}
	}
	return turns
}

// marksOf returns the person whose pins and archive the caller reads and
// changes: the person of a phone, or "" for this machine. Others have none.
func marksOf(r *http.Request) (string, bool) {
	if person, ok := personOf(r); ok {
		return person, true
	}
	return "", onThisMachine(r)
}

func (s *Server) loadMarks(w http.ResponseWriter, r *http.Request, c *conversations.Conversation) bool {
	person, ok := marksOf(r)
	return !ok || !s.convErr(w, s.conv.LoadMarks(r.Context(), person, c), "conversation not found")
}

func (s *Server) handleConversationCreate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Workspace     string                 `json:"workspace"`
		Operator      string                 `json:"operator"`
		Title         string                 `json:"title"`
		OriginChannel string                 `json:"origin_channel"`
		Harness       string                 `json:"harness"`
		Mode          string                 `json:"mode"`
		Model         string                 `json:"model"`
		Effort        string                 `json:"effort"`
		Power         bool                   `json:"power"`
		Activate      *conversations.Address `json:"activate"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && err != io.EOF {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if s.memberIn(r, s.workspaceID(r.Context(), body.Workspace)) {
		if body.Operator == "" {
			writeForbidden(w, assistantMessage)
			return
		}
		if body.Activate != nil && !ownScreen(*body.Activate) {
			writeForbidden(w, memberMessage)
			return
		}
	}
	// The key of a thread that a person starts in the app names the person.
	var key string
	if prefix := chatPrefix(r); prefix != "" {
		key = prefix + ulid.Make().String()
	}
	operator := body.Operator
	if operator != "" {
		// The pins apply to the first assistant prompt only (plan F.2).
		if body.Harness != "" || body.Mode != "" || body.Model != "" || body.Effort != "" {
			writeErr(w, http.StatusBadRequest, "validation", "harness, mode, model, and effort apply only to assistant conversations")
			return
		}
		row, err := s.findAgentRow(r.Context(), body.Workspace, operator)
		if err != nil {
			writeResolveErr(w, err, "agent")
			return
		}
		seen, ok := s.viewFor(w, r)
		if !ok {
			return
		}
		if !seen.agent(row) {
			writeResolveErr(w, errJobNotFound, "agent")
			return
		}
		operator = row.ID
	} else {
		if body.Harness != "" && !assistant.KnownHarness(body.Harness) {
			writeErr(w, http.StatusBadRequest, "validation", fmt.Sprintf("unknown harness %q", body.Harness))
			return
		}
		switch body.Mode {
		case "", assistant.ModeAsk, assistant.ModeAutoEdit, assistant.ModeAuto:
		default:
			writeErr(w, http.StatusBadRequest, "validation", fmt.Sprintf("mode %q not in [ask, auto_edit, auto]", body.Mode))
			return
		}
		if body.Effort != "" {
			harness := body.Harness
			if harness == "" {
				eff, err := s.asstResolve.Effective(r.Context(), body.Workspace)
				if err != nil {
					writeErr(w, http.StatusBadRequest, "validation", err.Error())
					return
				}
				harness = eff.Resolved
			}
			if err := assistant.CheckEffort(harness, body.Effort); err != nil {
				writeErr(w, http.StatusBadRequest, "validation", err.Error())
				return
			}
		}
	}
	c, err := s.conv.Create(r.Context(), conversations.CreateOpts{
		Workspace: body.Workspace, Title: body.Title, Key: key,
		OperatorID: operator, OriginChannel: body.OriginChannel, Activate: body.Activate, Power: body.Power,
	})
	if s.convErr(w, err, "workspace not found") {
		return
	}
	// The picked harness, mode, model, and effort sit on the session row, so the manager
	// reads them at the first prompt (plan F.2: the process starts then).
	// An empty mode keeps the effective setting.
	if operator == "" && (body.Harness != "" || body.Mode != "" || body.Model != "" || body.Effort != "") {
		rec := assistant.Record{
			ConversationID: c.ID, WorkspaceID: c.Workspace,
			Harness: body.Harness, Mode: body.Mode, Model: body.Model, Effort: body.Effort,
			Status: assistant.StatusClosed,
		}
		if err := s.asstStore.Create(r.Context(), rec); err != nil && !errors.Is(err, assistant.ErrNoSession) {
			s.log.Warn("assistant session pin", "conversation", c.ID, "error", err)
		}
	}
	writeJSON(w, http.StatusCreated, s.assistantRow(r.Context(), c))
}

func (s *Server) handleAgentConversations(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.pathWorkspace(w, r)
	if !ok {
		return
	}
	row, err := s.findAgentRow(r.Context(), ws.ID, r.PathValue("name"))
	if err != nil {
		writeResolveErr(w, err, "agent")
		return
	}
	cursor, ok := parseULIDCursor(w, r, "conversation")
	if !ok {
		return
	}
	vis, ok := s.visibleTo(w, r, ws.ID)
	if !ok {
		return
	}
	reach, ok := s.chatReach(w, r)
	if !ok {
		return
	}
	list, err := s.conv.List(r.Context(), conversations.ListOpts{
		Reach: reach, Workspace: ws.ID, OperatorID: row.ID,
		Limit: parseLimit(r), Cursor: cursor, Visible: vis,
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	resp := map[string]any{"conversations": list}
	if len(list) == parseLimit(r) {
		resp["next_cursor"] = list[len(list)-1].ID
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleConversationPatch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Title    *string `json:"title"`
		Summary  *string `json:"summary"`
		Power    *bool   `json:"power"`
		Revision int64   `json:"revision"`
		Pinned   *bool   `json:"pinned"`
		Archived *bool   `json:"archived"`
		Unread   *bool   `json:"unread"`
		People   *struct {
			Add    []string `json:"add"`
			Remove []string `json:"remove"`
		} `json:"people"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	ctx, id := r.Context(), r.PathValue("id")
	marked := body.Pinned != nil || body.Archived != nil || body.Unread != nil
	person, known := marksOf(r)
	if (marked || body.People != nil) && !known {
		writeForbidden(w, "only a person can mark or share a chat")
		return
	}
	// The person who can send can switch Power.
	if (marked || body.People != nil || body.Power != nil) && !s.conversationOwned(w, r) {
		return
	}
	if body.People != nil && !s.threadOwned(w, r, r.PathValue("id")) {
		return
	}
	var err error
	if body.Title != nil || body.Summary != nil || body.Power != nil || (!marked && body.People == nil) {
		_, err = s.conv.Patch(ctx, id, conversations.PatchOpts{
			Title: body.Title, Summary: body.Summary, Power: body.Power, Revision: body.Revision,
		})
	}
	if err == nil && body.People != nil {
		err = s.conv.SetPeople(ctx, id, body.People.Add, body.People.Remove, person)
	}
	if err == nil && marked {
		err = s.conv.Mark(ctx, id, person, conversations.MarkInput{Pinned: body.Pinned, Archived: body.Archived, Unread: body.Unread})
	}
	if s.convErr(w, err, "conversation not found") {
		return
	}
	c, err := s.conv.Get(ctx, id)
	if s.convErr(w, err, "conversation not found") || !s.loadMarks(w, r, c) {
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) handleConversationMessages(w http.ResponseWriter, r *http.Request) {
	cursor, ok := parseULIDCursor(w, r, "message")
	if !ok {
		return
	}
	limit := parseLimit(r)
	latest := r.URL.Query().Get("latest") == "true"
	c, err := s.conv.Get(r.Context(), r.PathValue("id"))
	if s.convErr(w, err, "conversation not found") || !s.requireConversationCovered(w, r, c) {
		return
	}
	vis, ok := s.visibleTo(w, r, c.Workspace)
	if !ok {
		return
	}
	list, err := s.conv.ListMessages(r.Context(), c.ID, conversations.MessageListOpts{
		Limit: limit, Cursor: cursor, Latest: latest, Visible: vis, Who: s.reactor(r).Who,
	})
	if s.convErr(w, err, "conversation not found") {
		return
	}
	s.email.Decorate(r.Context(), list)
	for i := range list {
		if list[i].Sender != "" {
			list[i].Channel = s.connectors.Title(list[i].Instance)
		}
	}
	resp := map[string]any{"messages": list}
	// The newest page has no next page.
	if len(list) == limit && !latest {
		resp["next_cursor"] = list[len(list)-1].ID
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleMessageReact(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Emoji string `json:"emoji"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Emoji == "" {
		writeErr(w, http.StatusBadRequest, "validation", "emoji is required")
		return
	}
	s.react(w, r, body.Emoji)
}

func (s *Server) handleMessageUnreact(w http.ResponseWriter, r *http.Request) {
	s.react(w, r, "")
}

// react sets the reaction of the caller on one message, or removes it with an
// empty emoji. It tells the agent of the chat, and the channel of the message.
// A run reacts on the connector route instead.
func (s *Server) react(w http.ResponseWriter, r *http.Request, emoji string) {
	if rejectAnyRunToken(w, r, "react to a chat message") {
		return
	}
	ctx := r.Context()
	c, err := s.conv.Get(ctx, r.PathValue("id"))
	if s.convErr(w, err, "conversation not found") || !s.assistantScoped(w, r, c.Workspace) {
		return
	}
	member := s.memberIn(r, c.Workspace)
	by := s.reactor(r)
	by.OnChannel = !member
	res, err := s.conv.React(ctx, c.ID, r.PathValue("message"), by, emoji)
	if s.convErr(w, err, "message not found") {
		return
	}
	a, _ := tools.ActorFrom(ctx)
	if res.Added != "" && a.Kind != "assistant" && (!member || c.OperatorID != "") {
		if err := s.conv.TellAgent(ctx, c.ID, res.Added); err != nil {
			s.log.WarnContext(ctx, "tell the agent of a reaction", "conversation", c.ID, "error", err)
		}
	}
	channel := ""
	if !member {
		channel = s.syncReaction(ctx, c.Workspace, res)
	}
	writeJSON(w, http.StatusOK, map[string]any{"message": res.Message, "channel": channel})
}

// syncReaction shows a reaction on the channel of its message. It gives "" for
// a message that no channel has. An error does not undo the reaction.
func (s *Server) syncReaction(ctx context.Context, workspaceID string, res conversations.ReactResult) string {
	addr, source, ok, err := s.conv.ChannelRef(ctx, res.Message.ID)
	if err == nil && !ok {
		return ""
	}
	if err == nil {
		err = s.channels.SyncReaction(ctx, channels.RoomOpts{
			WorkspaceID: workspaceID, Connection: addr.Instance, Room: addr.Room, Thread: addr.Thread, MessageID: source,
		}, res.Account)
	}
	switch {
	case err == nil:
		return "sent"
	case errors.Is(err, channels.ErrFeature):
		return "unsupported"
	}
	s.log.WarnContext(ctx, "reaction on the channel", "message", res.Message.ID, "error", err)
	return "failed"
}

// inlineMedia is the types that a browser shows or plays. The sender picks the
// type of a file, so all other types are a download.
var inlineMedia = map[string]bool{ //nolint:gochecknoglobals // static allowlist, never mutated
	"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true,
	"audio/aac": true, "audio/amr": true, "audio/flac": true, "audio/m4a": true, "audio/mp3": true, "audio/mp4": true, "audio/mpeg": true, "audio/ogg": true,
	"audio/opus": true, "audio/wav": true, "audio/webm": true, "audio/x-m4a": true, "audio/x-wav": true,
	"video/3gpp": true, "video/mp4": true, "video/ogg": true, "video/quicktime": true, "video/webm": true,
}

// handleMessageMedia serves one file of a channel message, with ranges, to a
// caller that can read the message.
func (s *Server) handleMessageMedia(w http.ResponseWriter, r *http.Request) {
	c, err := s.conv.Get(r.Context(), r.PathValue("id"))
	if s.convErr(w, err, "conversation not found") || !s.requireConversationCovered(w, r, c) {
		return
	}
	vis, ok := s.visibleTo(w, r, c.Workspace)
	if !ok {
		return
	}
	f, media, err := s.conv.MessageMedia(r.Context(), c.ID, r.PathValue("message"), r.PathValue("media"), vis)
	if s.convErr(w, err, "file not found") {
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	h := w.Header()
	h.Set("Content-Type", media.Mime)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private")
	h.Set("Content-Security-Policy", "sandbox")
	if !inlineMedia[media.Mime] {
		downloadAs(h, media.Name)
	}
	http.ServeContent(w, r, "", info.ModTime(), f)
}

// requireConversationCovered writes 404 when a run caller may not read the
// conversation. The conversation of the run of the caller passes.
func (s *Server) requireConversationCovered(w http.ResponseWriter, r *http.Request, c *conversations.Conversation) bool {
	if a, ok := tools.ActorFrom(r.Context()); ok && a.RunID != "" && a.Kind != "assistant" {
		if run, err := s.runs.Get(r.Context(), a.RunID); err == nil && run.ConversationID == c.ID {
			return true
		}
		if c.OriginChannel == conversations.ChannelApp {
			writeErr(w, http.StatusNotFound, "not_found", "conversation not found")
			return false
		}
	}
	return s.requireCovered(w, r, c.Workspace, c.AudienceID, "", "conversation")
}

// requireThreadUse guards a call that names a thread in its body and gets its
// recap. A person of the app needs the thread in their reach. A run needs a
// thread of its audience.
func (s *Server) requireThreadUse(w http.ResponseWriter, r *http.Request, c *conversations.Conversation) bool {
	return s.personReads(w, r, c) && s.requireConversationCovered(w, r, c)
}

// conversationOwned rejects an agent caller on a conversation it does not
// operate, and an assistant caller on another workspace. It reports true
// when the handler may go on.
func (s *Server) conversationOwned(w http.ResponseWriter, r *http.Request) bool {
	if scope, ok := scopeFrom(r.Context()); ok {
		c, err := s.conv.Get(r.Context(), r.PathValue("id"))
		if err != nil || c.Workspace != scope.workspaceID || c.OperatorID != scope.agentID {
			writeForbidden(w, "agent may act only on its own conversation")
			return false
		}
		return true
	}
	if c, err := s.conv.Get(r.Context(), r.PathValue("id")); err == nil {
		return s.assistantScoped(w, r, c.Workspace)
	}
	return true
}

func (s *Server) handleConversationSend(w http.ResponseWriter, r *http.Request) {
	if !s.conversationOwned(w, r) {
		return
	}
	var body struct {
		Text string `json:"text"`
		conversations.Address
		IdempotencyKey string   `json:"idempotency_key"`
		Attachments    []string `json:"attachments"`
		// ViewID is the window of the app that sends the message.
		ViewID string `json:"view_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && err != io.EOF {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	// A member cannot send the chat to a channel, or attach a workspace file.
	if _, phone := personOf(r); phone {
		conv, err := s.conv.Get(r.Context(), r.PathValue("id"))
		if s.convErr(w, err, "conversation not found") {
			return
		}
		if s.memberIn(r, conv.Workspace) && (!ownScreen(body.Address) || slices.ContainsFunc(body.Attachments, isFilePath)) {
			writeForbidden(w, memberMessage)
			return
		}
	}
	var atts uploads.Attachments
	if len(body.Attachments) > 0 {
		conv, err := s.conv.Get(r.Context(), r.PathValue("id"))
		if s.convErr(w, err, "conversation not found") {
			return
		}
		var ok bool
		if atts, ok = s.attachUploads(r.Context(), w, conv.Workspace, body.Attachments); !ok {
			return
		}
	}
	opts := conversations.SendOpts{Text: body.Text, Address: body.Address, IdempotencyKey: body.IdempotencyKey, Attachments: atts}
	id := r.PathValue("id")
	var window screenBinding
	if person, ok := s.screenPerson(r); ok && body.ViewID != "" && len(body.ViewID) <= maxViewID && body.IdempotencyKey != "" {
		window = screenBinding{key: screenKey(id, person, body.ViewID), idem: body.IdempotencyKey}
		opts.Note = s.screens.note(id, window.key)
	}
	out, err := s.conv.Send(r.Context(), id, opts)
	if s.convErr(w, err, "conversation not found") {
		return
	}
	// A repeat of an earlier message has no delivery, and moves nothing.
	if window.key != "" && out.Delivery != "" {
		s.screens.bind(id, window)
	}
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) handlePointerGet(w http.ResponseWriter, r *http.Request) {
	workspace := r.URL.Query().Get("workspace")
	if workspace == "" {
		writeErr(w, http.StatusBadRequest, "validation", "workspace is required")
		return
	}
	q := r.URL.Query()
	p, err := s.conv.GetPointer(r.Context(), workspace, conversations.Address{
		Connector: r.PathValue("connector"), Instance: q.Get("instance"), Room: r.PathValue("room"), Thread: q.Get("thread"),
	})
	if s.convErr(w, err, "pointer not found") {
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) handlePointerPut(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Workspace      string `json:"workspace"`
		ConversationID string `json:"conversation_id"`
		Instance       string `json:"instance"`
		Thread         string `json:"thread"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && err != io.EOF {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if body.ConversationID == "" {
		writeErr(w, http.StatusBadRequest, "validation", "conversation_id is required")
		return
	}
	c, err := s.conv.Get(r.Context(), body.ConversationID)
	if s.convErr(w, err, "conversation not found") || !s.requireThreadUse(w, r, c) {
		return
	}
	p, err := s.conv.PutPointer(r.Context(), body.Workspace, conversations.Address{
		Connector: r.PathValue("connector"), Instance: body.Instance, Room: r.PathValue("room"), Thread: body.Thread,
	}, body.ConversationID)
	if s.convErr(w, err, "conversation not found") {
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) convErr(w http.ResponseWriter, err error, notFoundMsg string) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, conversations.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not_found", notFoundMsg)
	case errors.Is(err, conversations.ErrOperatorConflict):
		writeErr(w, http.StatusConflict, "conflict", "channel belongs to a different operator")
	case errors.Is(err, conversations.ErrConflict):
		// A stale revision reads like every other document: 412.
		writeErr(w, http.StatusPreconditionFailed, "precondition_failed", "revision conflict")
	case errors.Is(err, mobile.ErrPersonUnknown):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	case errors.Is(err, conversations.ErrValidation):
		writeErr(w, http.StatusBadRequest, "validation", strings.TrimPrefix(err.Error(), "validation: "))
	case errors.Is(err, dispatch.ErrLaneFull):
		writeQueueFull(w)
	default:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	}
	return true
}

// handleConversationOutbox lists the outbox rows of one conversation, newest
// first. This is a support read.
func (s *Server) handleConversationOutbox(w http.ResponseWriter, r *http.Request) {
	if !s.conversationOwned(w, r) {
		return
	}
	if c, err := s.conv.Get(r.Context(), r.PathValue("id")); s.convErr(w, err, "conversation not found") || !s.requireConversationCovered(w, r, c) {
		return
	}
	rows, _, err := s.outbox.List(r.Context(), outbox.Filter{ConversationID: r.PathValue("id"), Limit: 500})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"outbox": rows})
}

// handleConversationOutboxRetry sets one failed row of a conversation back
// to pending.
func (s *Server) handleConversationOutboxRetry(w http.ResponseWriter, r *http.Request) {
	if !s.conversationOwned(w, r) {
		return
	}
	row, err := s.outbox.Get(r.Context(), r.PathValue("row"))
	if err == nil && row.ConversationID != r.PathValue("id") {
		err = outbox.ErrNotFound
	}
	if err == nil {
		row, err = s.outbox.Retry(r.Context(), row.ID)
	}
	writeOutboxResult(w, row, err, "outbox row is not failed")
}
