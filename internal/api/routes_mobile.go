// Paired phones (plan 2026-10-09 B6): pairing offers and the phone list.
// The relay hub serves the phones; these routes only manage them.
package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/mobile"
	"github.com/trebi-ai/trebi/internal/tools"
)

func (s *Server) routeMobile(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/mobile/pairings", s.handleMobilePair)
	mux.HandleFunc("DELETE /v1/mobile/pairings/{id}", s.handleMobilePairCancel)
	mux.HandleFunc("GET /v1/mobile/pairings/pending", s.handleMobilePending)
	mux.HandleFunc("POST /v1/mobile/pairings/pending/{id}/approve", s.handleMobileApprove)
	mux.HandleFunc("POST /v1/mobile/pairings/pending/{id}/deny", s.handleMobileDeny)
	mux.HandleFunc("GET /v1/mobile/clients", s.handleMobileList)
	mux.HandleFunc("PATCH /v1/mobile/clients/{id}", s.handleMobileUpdate)
	mux.HandleFunc("DELETE /v1/mobile/clients/{id}", s.handleMobileRemove)
	mux.HandleFunc(phoneLogRoute, s.handleMobileLogAdd)
	mux.HandleFunc("GET /v1/mobile/clients/{id}/log", s.handleMobileLog)
}

// phoneLogRoute takes the log of the calling phone. It changes no object of the
// user, so each phone can use it.
const phoneLogRoute = "POST /v1/mobile/log"

// phoneLogBody is the largest body of one send of a log.
const phoneLogBody = 256 << 10

// handleMobileLogAdd takes the health log of the calling phone. A phone writes
// only its own log.
func (s *Server) handleMobileLogAdd(w http.ResponseWriter, r *http.Request) {
	if s.mobileOff(w) {
		return
	}
	const onlyPhone = "Only the Trebi app on a phone can send its log."
	a, _ := tools.ActorFrom(r.Context())
	if a.ClientID == "" {
		writeForbidden(w, onlyPhone)
		return
	}
	c, err := s.mobile.Get(r.Context(), a.ClientID)
	if err != nil {
		writeMobileErr(w, err)
		return
	}
	if c.Platform == mobile.PlatformMachine {
		writeForbidden(w, onlyPhone)
		return
	}
	var body struct {
		Entries []mobile.LogEntry `json:"entries"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, phoneLogBody)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeErr(w, http.StatusRequestEntityTooLarge, "too_large", "the log is over 256 KiB")
			return
		}
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if err := s.mobile.AppendLog(r.Context(), c.ID, body.Entries); err != nil {
		writeMobileErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleMobileLog gives the end of the log of one phone. It has the gate of the
// pairing routes, because the member gate lets an admin of one workspace pass.
func (s *Server) handleMobileLog(w http.ResponseWriter, r *http.Request) {
	if s.mobileOff(w) || !s.pairGate(w, r) {
		return
	}
	lines := 200
	if q := r.URL.Query().Get("lines"); q != "" {
		n, err := strconv.Atoi(q)
		if err != nil || n < 1 || n > 1000 {
			writeErr(w, http.StatusBadRequest, "validation", "lines must be from 1 to 1000")
			return
		}
		lines = n
	}
	items, err := s.mobile.Log(r.Context(), r.PathValue("id"), lines)
	if err != nil {
		writeMobileErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// handleMobilePair opens a pairing offer. The link carries the psk and the
// claim, so it is returned once and never listed. person names who uses the
// phone; a link for another machine leaves it.
func (s *Server) handleMobilePair(w http.ResponseWriter, r *http.Request) {
	if s.mobileOff(w) {
		return
	}
	var body struct {
		Name   string `json:"name"`
		Person string `json:"person"`
		TTL    string `json:"ttl"`
		Uses   int    `json:"uses"`
	}
	if !decodeBody(w, r, &body) || !s.pairGate(w, r) ||
		!assistantConfirmed(w, r, "makes a link that gives a new device access to this machine") {
		return
	}
	in := mobile.PairInput{Name: body.Name, Person: body.Person, Uses: body.Uses}
	if body.TTL != "" {
		d, err := time.ParseDuration(body.TTL)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "validation", "ttl must be a duration such as 10m or 24h")
			return
		}
		in.TTL = d
	}
	o, err := s.mobile.Pair(r.Context(), in)
	if err != nil {
		writeMobileErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, o)
}

func (s *Server) handleMobilePairCancel(w http.ResponseWriter, r *http.Request) {
	if s.mobileOff(w) || !s.pairGate(w, r) {
		return
	}
	if err := s.mobile.CancelOffer(r.PathValue("id")); err != nil {
		writeMobileErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleMobilePending(w http.ResponseWriter, r *http.Request) {
	if s.mobileOff(w) || !s.pairGate(w, r) {
		return
	}
	items, err := s.mobile.Pending(r.Context())
	if err != nil {
		writeMobileErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// handleMobileApprove gives a waiting device the access of a person. The
// assistant must confirm, so a text that it reads cannot pair a device.
func (s *Server) handleMobileApprove(w http.ResponseWriter, r *http.Request) {
	if s.mobileOff(w) {
		return
	}
	var body struct {
		Person string `json:"person"`
		Scope  string `json:"scope"`
		Name   string `json:"name"`
	}
	if !decodeBody(w, r, &body) || !s.pairGate(w, r) {
		return
	}
	if !assistantConfirmed(w, r, "gives a new device access to this machine; ask the user to compare the three words first") {
		return
	}
	c, err := s.mobile.Approve(r.Context(), r.PathValue("id"), mobile.ApproveInput{Person: body.Person, Scope: body.Scope, Name: body.Name})
	if err != nil {
		writeMobileErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, c)
}

func (s *Server) handleMobileDeny(w http.ResponseWriter, r *http.Request) {
	if s.mobileOff(w) || !s.pairGate(w, r) {
		return
	}
	if err := s.mobile.Deny(r.Context(), r.PathValue("id")); err != nil {
		writeMobileErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// assistantConfirmed makes the assistant ask the user first.
func assistantConfirmed(w http.ResponseWriter, r *http.Request, message string) bool {
	if a, ok := tools.ActorFrom(r.Context()); ok && a.Kind == "assistant" && !confirmed(r) {
		writeConfirmRequired(w, message)
		return false
	}
	return true
}

// pairGate lets only a person on this machine, the assistant, or the phone of
// an admin of each workspace pair, change, and read phones. A phone of another admin
// could else give itself the person of this admin.
func (s *Server) pairGate(w http.ResponseWriter, r *http.Request) bool {
	if rejectAnyRunToken(w, r, "pair, change, or read a phone") {
		return false
	}
	a, ok := tools.ActorFrom(r.Context())
	if !ok || a.Kind != tools.ActorMobile {
		return true
	}
	v, err := s.personView(r.Context(), a.Person)
	switch {
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	case a.Person == "" || !v.machineAdmin():
		writeForbidden(w, "Only an admin of each workspace can pair, change, or read a phone. Use the Trebi app on this machine.")
	default:
		return true
	}
	return false
}

func (s *Server) handleMobileList(w http.ResponseWriter, r *http.Request) {
	if s.mobileOff(w) {
		return
	}
	items, err := s.mobile.List(r.Context())
	if err != nil {
		writeMobileErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// handleMobileUpdate renames a phone, changes its scope, or sets who uses
// it. A scope change or a new person ends the live sessions of that phone.
func (s *Server) handleMobileUpdate(w http.ResponseWriter, r *http.Request) {
	if s.mobileOff(w) {
		return
	}
	var body struct {
		Name   *string `json:"name"`
		Scope  *string `json:"scope"`
		Person *string `json:"person"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if !s.pairGate(w, r) {
		return
	}
	if (body.Person != nil || body.Scope != nil) && !assistantConfirmed(w, r, "changes who uses a phone, or what it can do") {
		return
	}
	c, err := s.mobile.Update(r.Context(), r.PathValue("id"), mobile.UpdateInput{Name: body.Name, Scope: body.Scope, Person: body.Person})
	if err != nil {
		writeMobileErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// handleMobileRemove removes a phone here and in the cloud. The confirm gate wraps it.
func (s *Server) handleMobileRemove(w http.ResponseWriter, r *http.Request) {
	if s.mobileOff(w) || !s.pairGate(w, r) {
		return
	}
	if err := s.mobile.Remove(r.Context(), r.PathValue("id")); err != nil {
		writeMobileErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// mobileOff answers when the daemon has no phone service (a test server).
func (s *Server) mobileOff(w http.ResponseWriter) bool {
	if s.mobile != nil {
		return false
	}
	writeErr(w, http.StatusServiceUnavailable, "internal", "phone access is not available on this daemon")
	return true
}

func writeMobileErr(w http.ResponseWriter, err error) {
	var apiErr *cloudlink.APIError
	switch {
	case errors.Is(err, mobile.ErrNotLinked), errors.Is(err, cloudlink.ErrNotLinked):
		writeErr(w, http.StatusConflict, "not_linked", "Link this machine to Trebi Cloud first.")
	case errors.Is(err, mobile.ErrRemoteAccess):
		writeErr(w, http.StatusConflict, "remote_access_required", "Phone access needs Trebi Pro Cloud.")
	case errors.Is(err, mobile.ErrMobileOff):
		writeErr(w, http.StatusConflict, "mobile_off", "Phone access is off. Turn on Phones and tablets in Settings.")
	case errors.Is(err, mobile.ErrPersonRequired), errors.Is(err, mobile.ErrPersonUnknown):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	case errors.Is(err, mobile.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not_found", "phone or pairing not found")
	case errors.Is(err, mobile.ErrValidation):
		writeErr(w, http.StatusBadRequest, "validation", strings.TrimPrefix(err.Error(), mobile.ErrValidation.Error()+": "))
	case errors.As(err, &apiErr):
		switch apiErr.Status {
		case http.StatusForbidden:
			writeErr(w, http.StatusConflict, "remote_access_required", "Phone access needs Trebi Pro Cloud.")
		case http.StatusUnauthorized:
			writeErr(w, http.StatusUnauthorized, "unauthorized", "the cloud rejected this device")
		default:
			writeErr(w, http.StatusBadGateway, "internal", apiErr.Error())
		}
	default:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	}
}
