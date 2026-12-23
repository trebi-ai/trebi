package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/tools"
)

const (
	maxViewID   = 64
	maxViewLine = 200
	viewPing    = 15 * time.Second
)

// screens links each agent chat to the window of the app that shows it. A
// window is one person and one view id, so two persons or two windows never
// share a page.
type screens struct {
	pages *apps.PageLinks // the key is that of screenKey

	mu    sync.Mutex // guards bound
	bound map[string]screenBinding
}

// screenBinding is the window that sent the message with the idempotency key.
type screenBinding struct{ key, idem string }

func newScreens(wait time.Duration) *screens {
	return &screens{pages: apps.NewPageLinks(wait), bound: map[string]screenBinding{}}
}

func screenKey(convID, person, viewID string) string {
	return convID + "\x00" + person + "\x00" + viewID
}

// bind makes the window the one that the agent of the chat can move. A repeat
// of a message key keeps the first window.
func (s *screens) bind(convID string, b screenBinding) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bound[convID].idem != b.idem {
		s.bound[convID] = b
	}
}

func (s *screens) binding(convID string) screenBinding {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bound[convID]
}

// note tells the run what the window of the key shows, or is "".
func (s *screens) note(convID, key string) string {
	a, ok := s.pages.Open(key)
	if !ok {
		return ""
	}
	return fmt.Sprintf("[trebi] Open in the app now: %q (%s). Chat %s. To change what the person sees, use the conversation tool: view, then act. A move changes the view only.",
		oneLine(a.Title), oneLine(a.View), convID)
}

func oneLine(text string) string {
	r := []rune(strings.Join(strings.Fields(text), " "))
	return string(r[:min(len(r), maxViewLine)])
}

func (s *Server) routeConversationView(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/conversations/{id}/view/stream", s.handleViewStream)
	mux.HandleFunc("POST /v1/conversations/{id}/view", s.handleViewAttach)
	mux.HandleFunc("POST /v1/conversations/{id}/view/results", s.handleViewResult)
	mux.HandleFunc("GET /v1/conversations/{id}/view", s.handleViewGet)
	mux.HandleFunc("POST /v1/conversations/{id}/view/actions", s.handleViewAct)
}

// screenPerson is the person at a screen: the person of a phone, or "" for a
// caller with no token on this machine. A run is never a screen.
func (s *Server) screenPerson(r *http.Request) (string, bool) {
	if person, ok := personOf(r); ok {
		return person, true
	}
	_, token := tools.ActorFrom(r.Context())
	return "", !token && onThisMachine(r)
}

// screenWindow gives the page key of the window that calls a screen route. It
// answers the error and reports false.
func (s *Server) screenWindow(w http.ResponseWriter, r *http.Request, viewID string) (string, bool) {
	person, ok := s.screenPerson(r)
	if !ok {
		writeForbidden(w, "only the screen of a person can use this route")
		return "", false
	}
	if viewID == "" || len(viewID) > maxViewID {
		writeErr(w, http.StatusBadRequest, "validation", "view_id is required, with at most 64 characters")
		return "", false
	}
	c, err := s.conv.Get(r.Context(), r.PathValue("id"))
	if s.convErr(w, err, "conversation not found") {
		return "", false
	}
	return screenKey(c.ID, person, viewID), true
}

// viewAgent reports whether the caller is a run of the chat, or a caller with
// no token on this machine. It answers 403.
func (s *Server) viewAgent(w http.ResponseWriter, r *http.Request, c *conversations.Conversation) bool {
	if a, ok := tools.ActorFrom(r.Context()); ok {
		if a.RunID != "" && a.Kind != "assistant" {
			if run, err := s.runs.Get(r.Context(), a.RunID); err == nil && run.ConversationID == c.ID {
				return true
			}
		}
	} else if onThisMachine(r) {
		return true
	}
	writeForbidden(w, "only the agent of this chat can see and move the view")
	return false
}

// checkItem is artifacts.ErrNotFound when the run of the caller cannot use the
// artifact or the app that a window shows or opens. An unknown id is not found.
func (s *Server) checkItem(ctx context.Context, id string) error {
	actor, ok := tools.ActorFrom(ctx)
	if !ok {
		return nil
	}
	if _, reach, err := s.runReach(ctx, &actor); err != nil || reach == nil {
		return err
	}
	a, err := s.artifacts.Get(ctx, id)
	if err != nil {
		return err
	}
	uses, err := s.usesApp(ctx, &actor, a)
	if err == nil && !uses {
		err = artifacts.ErrNotFound
	}
	return err
}

// boundWindow gives the page key that the agent of the chat of the path can
// move now, or "": the newest user message names it. It answers the error and
// reports false.
func (s *Server) boundWindow(w http.ResponseWriter, r *http.Request) (string, bool) {
	c, err := s.conv.Get(r.Context(), r.PathValue("id"))
	if s.convErr(w, err, "conversation not found") || !s.viewAgent(w, r, c) {
		return "", false
	}
	last, err := s.conv.LastUserIdempotencyKey(r.Context(), c.ID)
	if s.convErr(w, err, "conversation not found") {
		return "", false
	}
	if b := s.screens.binding(c.ID); last != "" && b.idem == last {
		return b.key, true
	}
	return "", true
}

func (s *Server) handleViewStream(w http.ResponseWriter, r *http.Request) {
	key, ok := s.screenWindow(w, r, r.URL.Query().Get("view_id"))
	if !ok {
		return
	}
	frames, leave := s.screens.pages.Join(key)
	defer leave()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	write := func(text string) bool {
		_, err := io.WriteString(w, text)
		return err == nil && rc.Flush() == nil
	}
	ping := time.NewTicker(viewPing)
	defer ping.Stop()
	for alive := write(": open\n\n"); alive; {
		select {
		case <-r.Context().Done():
			return
		case <-s.ctx.Done():
			return
		case f := <-frames:
			raw, err := json.Marshal(f)
			alive = err == nil && write("event: chat\ndata: "+string(raw)+"\n\n")
		case <-ping.C:
			alive = write(": ping\n\n")
		}
	}
}

func (s *Server) handleViewAttach(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ViewID     string            `json:"view_id"`
		View       string            `json:"view"`
		Title      string            `json:"title"`
		Actions    []core.PageAction `json:"actions"`
		ArtifactID string            `json:"artifact_id"` // the artifact or app that the window shows
	}
	if !decodeBody(w, r, &body) {
		return
	}
	key, ok := s.screenWindow(w, r, body.ViewID)
	if !ok {
		return
	}
	id, err := s.screens.pages.Attach(key, apps.PageAttach{View: body.View, Title: body.Title, Actions: body.Actions, ArtifactID: body.ArtifactID})
	if err != nil {
		writeViewErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"attach_id": id})
}

func (s *Server) handleViewResult(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ViewID string          `json:"view_id"`
		CallID string          `json:"call_id"`
		OK     bool            `json:"ok"`
		Output json.RawMessage `json:"output"`
		Error  string          `json:"error"`
		Undo   bool            `json:"undo"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	key, ok := s.screenWindow(w, r, body.ViewID)
	if !ok {
		return
	}
	err := s.screens.pages.Result(key, core.ChatPageResultArgs{CallID: body.CallID, OK: body.OK, Output: body.Output, Error: body.Error, Undo: body.Undo})
	if err != nil {
		writeViewErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleViewGet(w http.ResponseWriter, r *http.Request) {
	key, ok := s.boundWindow(w, r)
	if !ok {
		return
	}
	a, open := s.screens.pages.Open(key)
	if a.ArtifactID != "" {
		switch err := s.checkItem(r.Context(), a.ArtifactID); {
		case errors.Is(err, artifacts.ErrNotFound):
			a, open = apps.PageAttach{}, false
		case err != nil:
			writeArtifactErr(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"open": open, "view": a.View, "title": a.Title, "actions": append([]core.PageAction{}, a.Actions...),
	})
}

func (s *Server) handleViewAct(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	key, ok := s.boundWindow(w, r)
	if !ok {
		return
	}
	// A run does no action on an item that it cannot use, and opens none.
	var items []string
	if a, _ := s.screens.pages.Open(key); a.ArtifactID != "" {
		items = append(items, a.ArtifactID)
	}
	if body.Name == "open_item" {
		var in struct {
			ArtifactID string `json:"artifact_id"`
		}
		_ = json.Unmarshal(body.Input, &in) // a bad input has no id, which a run cannot open
		items = append(items, in.ArtifactID)
	}
	for _, id := range items {
		if err := s.checkItem(r.Context(), id); err != nil {
			writeArtifactErr(w, err)
			return
		}
	}
	_, out, err := s.screens.pages.Call(r.Context(), key, body.Name, body.Input)
	if err != nil {
		writeViewErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": out.OK, "output": out.Output, "error": out.Error})
}

func writeViewErr(w http.ResponseWriter, err error) {
	var invalid *artifacts.InvalidError
	switch {
	case errors.As(err, &invalid):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	case errors.Is(err, artifacts.ErrTooLarge):
		writeErr(w, http.StatusRequestEntityTooLarge, "too_large", err.Error())
	case errors.Is(err, apps.ErrPageClosed):
		writeErr(w, http.StatusConflict, "page_closed", err.Error())
	case errors.Is(err, apps.ErrPageTimeout):
		writeErr(w, http.StatusGatewayTimeout, "page_timeout", err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	}
}
