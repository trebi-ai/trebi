package api

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/channels"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/email"
	"github.com/trebi-ai/trebi/internal/files"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// callerOf maps the actor of a request to the sender that the contact gate
// checks. No actor and a paired phone are a person: no check.
func callerOf(actor tools.Actor, ok bool) *connectors.Caller {
	if !ok || actor.Kind == tools.ActorMobile {
		return nil
	}
	return &connectors.Caller{Sender: senderOf(actor), RunID: actor.RunID}
}

// refuseOutsideKit writes 403 when a run calls a connection that its kit
// does not name, or that its workspace cannot see.
func (s *Server) refuseOutsideKit(w http.ResponseWriter, r *http.Request, inst string) bool {
	a, ok := tools.ActorFrom(r.Context())
	if !ok || a.RunID == "" || (a.Kind != "agent" && a.Kind != "job") {
		return false
	}
	slug := s.connectors.SlugOf(inst)
	inKit, visible := s.runs.RunAccess(r.Context(), a.RunID).InKit(inst, slug), s.connectors.ConnectionFor(inst, a.WorkspaceID) != ""
	if inKit && visible {
		return false
	}
	if visible && !connectors.Native(inst) {
		s.runs.RecordRefused(r.Context(), a.RunID, runs.AccessEntry{ID: inst, Slug: slug, Title: cmp.Or(s.connectors.Title(inst), slug)})
	}
	writeForbidden(w, "the run has no access to this connection: "+slug+". Add "+slug+" to the connectors of the job or agent")
	return true
}

// sendActor checks the actor rules of a send in the workspace. It writes
// the refusal and returns false when the actor may not send.
func sendActor(w http.ResponseWriter, actor tools.Actor, ok bool, ws *workspaces.Workspace) bool {
	if !ok {
		return true
	}
	switch actor.Kind {
	case "agent", "job", "assistant":
		if actor.WorkspaceID != ws.ID {
			writeForbidden(w, actor.Kind+" may send only from its own workspace")
			return false
		}
	}
	if actor.Kind == "job" && job.OwnerOf(actor.Job) == "" {
		writeForbidden(w, "job "+actor.Job+" is not in an agent; move it to an agent to send messages")
		return false
	}
	return true
}

// channelFiles resolves the files of one send. A path reads a file inside
// the workspace; otherwise the content is base64.
func (s *Server) channelFiles(r *http.Request, ws *workspaces.Workspace, in []request.EmailFile) ([]channels.File, error) {
	if len(in) > email.MaxAttachments {
		return nil, fmt.Errorf("at most %d files", email.MaxAttachments)
	}
	out := make([]channels.File, 0, len(in))
	for _, f := range in {
		if f.Path == "" {
			data, err := base64.StdEncoding.DecodeString(f.Content)
			if err != nil {
				return nil, fmt.Errorf("file %q content is not valid base64", f.Name)
			}
			out = append(out, channels.File{Name: f.Name, Mime: f.Type, Content: data})
			continue
		}
		data, info, err := s.files.Read(r.Context(), ws.Path, f.Path)
		if errors.Is(err, files.ErrEscapesRoot) {
			return nil, errors.New("attachment path is outside the workspace")
		}
		if err != nil {
			return nil, fmt.Errorf("workspace file %s: %w", f.Path, err)
		}
		out = append(out, channels.File{Name: cmp.Or(f.Name, path.Base(info.Path)), Mime: f.Type, Content: data})
	}
	return out, nil
}

// handleConnectorSend sends one message through a connection. The contact
// gate checks a run, the assistant, and a remote client.
func (s *Server) handleConnectorSend(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Workspace   string              `json:"workspace"`
		Room        string              `json:"room"`
		Person      string              `json:"person"`
		Thread      string              `json:"thread"`
		Text        string              `json:"text"`
		Format      string              `json:"format"`
		Attachments []request.EmailFile `json:"attachments"`
		Key         string              `json:"key"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, emailSendBodyCap)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	actor, hasActor := tools.ActorFrom(r.Context())
	ref := cmp.Or(body.Workspace, actor.WorkspaceID)
	if strings.TrimSpace(ref) == "" {
		writeErr(w, http.StatusBadRequest, "validation", "workspace is required")
		return
	}
	ws, ok := s.findWorkspace(r.Context(), w, ref)
	if !ok || !sendActor(w, actor, hasActor, ws) {
		return
	}
	if inst := s.connectors.IDOf(r.PathValue("ref")); inst != "" && s.refuseOutsideKit(w, r, inst) {
		return
	}
	attach, err := s.channelFiles(r, ws, body.Attachments)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	res, err := s.channels.Send(r.Context(), channels.SendOpts{
		WorkspaceID: ws.ID, Connection: r.PathValue("ref"),
		Room: body.Room, Person: body.Person, Thread: body.Thread, Text: body.Text, Format: body.Format,
		Attachments: attach, RunID: actor.RunID, Key: body.Key, Caller: callerOf(actor, hasActor),
	})
	if err != nil {
		s.writeSendErr(w, r, ws, err)
		return
	}
	if res.Held {
		held := heldBody(res.OutboxID, res.InboxID, res.Outside)
		held["status"] = "held"
		writeJSON(w, http.StatusAccepted, held)
		return
	}
	resp := map[string]any{
		"outbox_id": res.OutboxID, "status": res.Status, "sent": res.Sent, "message_ids": nonNil(res.MessageIDs),
	}
	if res.Error != "" {
		resp["error"] = res.Error
	}
	writeJSON(w, http.StatusOK, resp)
}

// writeSendErr writes the error of a send. A refusal names the fix.
func (s *Server) writeSendErr(w http.ResponseWriter, r *http.Request, ws *workspaces.Workspace, err error) {
	var refused *connectors.RecipientError
	switch {
	case errors.As(err, &refused):
		f := s.newRecipientRefusal(ws, refused.Caller.Sender, refused.Caller.RunID, refused.Policy, refused.Outside)
		f.Channel = true
		f.HeldThread = refused.Held && refused.Thread
		s.alerts.RaiseRecipientRefused(r.Context(), f.RecipientRefused)
		f.write(w)
	case errors.Is(err, channels.ErrNotChannel):
		writeErr(w, http.StatusBadRequest, "not_channel", err.Error())
	case errors.Is(err, channels.ErrFeature):
		writeErr(w, http.StatusBadRequest, "feature", err.Error())
	case errors.Is(err, channels.ErrInvalid):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	default:
		if !s.writeConnectorErr(w, err) {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		}
	}
}

// handleConnectorHistory reads the messages of a room, newest first. An
// adapter page is oldest first. The connection must have the history feature.
func (s *Server) handleConnectorHistory(w http.ResponseWriter, r *http.Request) {
	inst, err := s.connectionID(r)
	if err != nil {
		s.writeAnyConnectorErr(w, err)
		return
	}
	if s.refuseOutsideKit(w, r, inst) || !s.requireRoomCovered(w, r, "", inst, r.PathValue("room")) {
		return
	}
	if !slices.Contains(s.connectors.Features(inst), manifest.FeatureHistory) {
		writeErr(w, http.StatusBadRequest, "feature", s.connectors.SlugOf(inst)+" cannot read history")
		return
	}
	q := r.URL.Query()
	params := protocol.HistoryParams{Room: r.PathValue("room"), Thread: q.Get("thread"), Before: q.Get("before"), Limit: parseLimit(r)}
	var page protocol.EventPage
	if err := s.connectors.Call(r.Context(), inst, protocol.MethodMessagesHistory, params, &page); err != nil {
		s.writeAnyConnectorErr(w, err)
		return
	}
	slices.Reverse(page.Events)
	resp := map[string]any{"id": inst, "events": nonNil(page.Events)}
	if page.Next != "" {
		resp["next_cursor"] = page.Next
	}
	writeJSON(w, http.StatusOK, resp)
}

// requireRoomCovered writes 404 when a run caller may not read the room:
// the current audience of the room must cover the viewer of the run. A room
// with no audience reads as missing.
func (s *Server) requireRoomCovered(w http.ResponseWriter, r *http.Request, workspaceID, inst, room string) bool {
	vis, ok := s.visibleTo(w, r, workspaceID)
	if !ok || vis == nil {
		return ok
	}
	cur, err := s.aud.Current(r.Context(), audience.Place{Instance: inst, Room: room})
	if err != nil && !errors.Is(err, audience.ErrNotFound) {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return false
	}
	if err != nil || !vis.Allows(cur.ID) {
		writeErr(w, http.StatusNotFound, "not_found", "room not found")
		return false
	}
	return true
}

// roomAction decodes the body of a room action into v, resolves the
// workspace, and checks the actor and the kit. It writes the refusal and
// returns false when the action may not run.
func (s *Server) roomAction(w http.ResponseWriter, r *http.Request, v any) (channels.RoomOpts, bool) {
	var head struct {
		Workspace string `json:"workspace"`
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<16))
	if err == nil && len(raw) > 0 {
		err = errors.Join(json.Unmarshal(raw, &head), json.Unmarshal(raw, v))
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return channels.RoomOpts{}, false
	}
	actor, hasActor := tools.ActorFrom(r.Context())
	ref := cmp.Or(head.Workspace, actor.WorkspaceID)
	if strings.TrimSpace(ref) == "" {
		writeErr(w, http.StatusBadRequest, "validation", "workspace is required")
		return channels.RoomOpts{}, false
	}
	ws, ok := s.findWorkspace(r.Context(), w, ref)
	if !ok || !sendActor(w, actor, hasActor, ws) {
		return channels.RoomOpts{}, false
	}
	if inst := s.connectors.IDOf(r.PathValue("ref")); inst != "" && s.refuseOutsideKit(w, r, inst) {
		return channels.RoomOpts{}, false
	}
	return channels.RoomOpts{
		WorkspaceID: ws.ID, Connection: r.PathValue("ref"), Room: r.PathValue("room"),
		Thread: r.PathValue("thread"), MessageID: r.PathValue("message"), AttachmentID: r.PathValue("attachment"),
		Caller: callerOf(actor, hasActor),
	}, true
}

// handleConnectorReact adds a reaction to a message.
func (s *Server) handleConnectorReact(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Emoji string `json:"emoji"`
	}
	o, ok := s.roomAction(w, r, &body)
	if !ok {
		return
	}
	o.Emoji = body.Emoji
	if err := s.channels.React(r.Context(), o); err != nil {
		s.writeRoomErr(w, r, o, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleConnectorThreadStart makes a thread in a room. The contact gate
// checks the room.
func (s *Server) handleConnectorThreadStart(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Title       string `json:"title"`
		FromMessage string `json:"from_message"`
	}
	o, ok := s.roomAction(w, r, &body)
	if !ok {
		return
	}
	o.Title, o.MessageID = body.Title, body.FromMessage
	th, err := s.channels.StartThread(r.Context(), o)
	if err != nil {
		s.writeRoomErr(w, r, o, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"thread": th})
}

// handleConnectorThreadArchive archives a thread of a room.
func (s *Server) handleConnectorThreadArchive(w http.ResponseWriter, r *http.Request) {
	var body struct{}
	o, ok := s.roomAction(w, r, &body)
	if !ok {
		return
	}
	if err := s.channels.ArchiveThread(r.Context(), o); err != nil {
		s.writeRoomErr(w, r, o, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleConnectorDownload saves one file of a message in the workspace,
// at path or at downloads/<connection>/<message>/<name>.
func (s *Server) handleConnectorDownload(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Thread string `json:"thread"`
		Path   string `json:"path"`
	}
	o, ok := s.roomAction(w, r, &body)
	if !ok || !s.requireRoomCovered(w, r, o.WorkspaceID, s.connectors.IDOf(o.Connection), o.Room) {
		return
	}
	o.Thread = body.Thread
	at, err := s.channels.Attachment(r.Context(), o)
	if err != nil {
		s.writeRoomErr(w, r, o, err)
		return
	}
	data, err := os.ReadFile(at.Path)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "read the file: "+err.Error())
		return
	}
	ws, err := s.ws.Get(r.Context(), o.WorkspaceID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	name := safeFileName(cmp.Or(at.Name, filepath.Base(at.Path)))
	rel := cmp.Or(body.Path, path.Join("downloads", safeFileName(s.connectors.SlugOf(s.connectors.IDOf(o.Connection))), safeFileName(o.MessageID), name))
	info, _, err := s.files.Write(r.Context(), ws.Path, rel, data, "")
	switch {
	case errors.Is(err, files.ErrEscapesRoot):
		writeErr(w, http.StatusBadRequest, "validation", "path is outside the workspace")
		return
	case errors.Is(err, files.ErrTooLarge):
		writeErr(w, http.StatusRequestEntityTooLarge, "validation", "the file is larger than the workspace file limit")
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path": info.Path, "abs_path": filepath.Join(ws.Path, filepath.FromSlash(info.Path)),
		"name": name, "mime": at.Mime, "size": info.SizeBytes,
	})
}

// writeRoomErr writes the error of a room action.
func (s *Server) writeRoomErr(w http.ResponseWriter, r *http.Request, o channels.RoomOpts, err error) {
	ws, werr := s.ws.Get(r.Context(), o.WorkspaceID)
	if werr != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	s.writeSendErr(w, r, ws, err)
}

// safeFileName keeps one path element: no separators, no dot names.
func safeFileName(name string) string {
	name = strings.Map(func(c rune) rune {
		if c == '/' || c == '\\' || c < ' ' {
			return '_'
		}
		return c
	}, name)
	if name == "" || name == "." || name == ".." {
		return "file"
	}
	return name
}

// roomWire is one room of GET /v1/workspaces/{id}/rooms.
type roomWire struct {
	Instance   string `json:"instance"`
	Connection string `json:"connection"`
	Room       string `json:"room"`
	Name       string `json:"name"`
	Kind       string `json:"kind"`
	// ConversationID is the chat of the room: the UI conversation, or the
	// conversation of its channel pointer. "" when the room has none.
	ConversationID string       `json:"conversation_id,omitempty"`
	Members        []roomMember `json:"members"`
	Shared         bool         `json:"shared"`
	SharedBy       string       `json:"shared_by,omitempty"`
	SharedAt       *time.Time   `json:"shared_at,omitempty"`
}

// roomMember is one member of a room. Person and Name are the linked person
// name; Name is "" when the member is not a person.
type roomMember struct {
	ID     string `json:"id"`
	Person string `json:"person,omitempty"`
	Name   string `json:"name,omitempty"`
}

// handleWorkspaceRooms lists the rooms of a workspace with their people and
// the shared setting.
func (s *Server) handleWorkspaceRooms(w http.ResponseWriter, r *http.Request) {
	ws, ok := s.pathWorkspace(w, r)
	if !ok || !s.assistantScoped(w, r, ws.ID) {
		return
	}
	rooms, err := s.aud.Rooms(r.Context(), ws.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	people, err := s.aud.People(r.Context(), ws.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	out := make([]roomWire, 0, len(rooms))
	for _, rm := range rooms {
		rw := roomWire{Instance: rm.Instance, Connection: rm.Instance, Room: rm.Room, Name: s.jr.PlaceLabel(r.Context(), rm.Place), Kind: rm.Kind, ConversationID: rm.ConversationID, Members: []roomMember{}}
		if rm.Instance != audience.InstanceUI {
			rw.Connection = cmp.Or(s.connectors.SlugOf(rm.Instance), rm.Instance)
		}
		if rm.Share != nil {
			at := rm.Share.At
			rw.Shared, rw.SharedBy, rw.SharedAt = true, rm.Share.By, &at
		}
		if rm.Audience != nil {
			for _, m := range rm.Audience.Members {
				name := people.Name(m)
				rw.Members = append(rw.Members, roomMember{ID: string(m), Person: name, Name: name})
			}
		}
		out = append(out, rw)
	}
	writeJSON(w, http.StatusOK, map[string]any{"rooms": out})
}

// handleRoomPatch shares a room with the household, or makes it private
// again. A run gets 403. Sharing needs confirm=1: it also opens the earlier
// messages. The connection ui takes a conversation id as the room.
func (s *Server) handleRoomPatch(w http.ResponseWriter, r *http.Request) {
	if rejectAnyRunToken(w, r, "share a chat with the household") {
		return
	}
	ws, ok := s.pathWorkspace(w, r)
	if !ok || !s.assistantScoped(w, r, ws.ID) {
		return
	}
	var body struct {
		Shared *bool `json:"shared"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body); err != nil || body.Shared == nil {
		writeErrDetails(w, http.StatusBadRequest, "validation", "shared is required: true or false", map[string]any{"field": "shared"})
		return
	}
	place := audience.Place{Instance: r.PathValue("connection"), Room: r.PathValue("room")}
	if place.Instance == audience.InstanceUI {
		conv, err := s.conv.Get(r.Context(), place.Room)
		if err != nil || conv.Workspace != ws.ID {
			writeErr(w, http.StatusNotFound, "not_found", "conversation not found")
			return
		}
	} else if place.Instance = s.connectors.IDOf(place.Instance); place.Instance == "" {
		writeErrDetails(w, http.StatusBadRequest, "validation", "unknown connection: "+r.PathValue("connection"), map[string]any{"field": "connection"})
		return
	}
	if *body.Shared && !confirmed(r) {
		writeConfirmRequired(w, "shares the chat "+s.jr.PlaceLabel(r.Context(), place)+
			" with the household; each session of the agents of this workspace can then read what was said in it, also earlier messages")
		return
	}
	by := "admins"
	if a, ok := tools.ActorFrom(r.Context()); ok {
		by = a.Kind
	}
	if err := s.aud.SetShared(r.Context(), ws.ID, place, *body.Shared, by); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"workspace": ws.ID, "instance": place.Instance, "room": place.Room, "shared": *body.Shared})
}
