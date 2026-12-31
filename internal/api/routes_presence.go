package api

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/mobile"
	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/tools"
)

func (s *Server) routePresence(mux *http.ServeMux) {
	mux.HandleFunc("PUT /v1/presence", s.withDevice(s.handlePresence))
	mux.HandleFunc("GET /v1/notices", s.withDevice(s.handleNotices))
	mux.HandleFunc("GET /v1/notify/settings", s.handleNotifySettings)
	mux.HandleFunc("PATCH /v1/notify/settings", s.handleNotifySettingsPatch)
	mux.HandleFunc("PUT /v1/workspaces/{id}/agents/{name}/notify", s.handleAgentNotify)
}

// callerPerson is the person who makes a call: that of a paired device, else
// the owner of this machine.
func callerPerson(ctx context.Context) string {
	if a, _ := tools.ActorFrom(ctx); a.Kind == tools.ActorMobile && a.Person != "" {
		return a.Person
	}
	return config.OwnerName()
}

// deviceOf is the device that makes a call: a paired device, or this
// machine. A run, the assistant, and a remote client are none.
func deviceOf(r *http.Request) string {
	a, ok := tools.ActorFrom(r.Context())
	switch {
	case ok && a.Kind == tools.ActorMobile && a.Person != "":
		return a.ClientID
	case !ok && onThisMachine(r):
		return alerts.DeviceLocal
	}
	return ""
}

// withDevice gives a handler the device of the caller and refuses each
// other caller.
func (s *Server) withDevice(next func(w http.ResponseWriter, r *http.Request, device string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		device := deviceOf(r)
		if device == "" {
			writeForbidden(w, "only an app on a device of a person can do this")
			return
		}
		if !s.alertsOff(w) {
			next(w, r, device)
		}
	}
}

func (s *Server) alertsOff(w http.ResponseWriter) bool {
	if s.alerts != nil {
		return false
	}
	writeErr(w, http.StatusServiceUnavailable, "internal", "alerts are not running")
	return true
}

// handlePresence takes the report of a device: whether Trebi is in front,
// the chat on its screen, and how long nobody used it.
func (s *Server) handlePresence(w http.ResponseWriter, r *http.Request, device string) {
	var body struct {
		Front        *bool    `json:"front"`
		Conversation *string  `json:"conversation_id"`
		IdleS        *float64 `json:"idle_s"`
		CanNotify    *bool    `json:"can_notify"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	report := alerts.Report{Front: body.Front, Conversation: body.Conversation, CanNotify: body.CanNotify}
	if body.IdleS != nil {
		idle := time.Duration(*body.IdleS * float64(time.Second))
		report.Idle = &idle
	}
	if err := s.alerts.Presence(r.Context(), callerPerson(r.Context()), device, report); err != nil {
		writeInboxErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleNotices lists the notices that show on the device of the caller now.
func (s *Server) handleNotices(w http.ResponseWriter, r *http.Request, device string) {
	list, err := s.alerts.Notices(r.Context(), callerPerson(r.Context()), device)
	if err != nil {
		writeInboxErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// notifyDevice is one device in the notify settings. This is the device of
// the caller.
type notifyDevice struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	Platform string     `json:"platform"`
	This     bool       `json:"this"`
	InUse    bool       `json:"in_use"`
	UsedAt   *time.Time `json:"used_at"`
	Notify   bool       `json:"notify"`
}

type notifySettings struct {
	alerts.NotifySettings
	Devices []notifyDevice `json:"devices"`
}

func (s *Server) handleNotifySettings(w http.ResponseWriter, r *http.Request) {
	if person, ok := s.notifyPerson(w, r, r.URL.Query().Get("person")); ok {
		s.writeNotifySettings(w, r, person)
	}
}

// handleNotifySettingsPatch changes what a person gets on the own devices. A
// quiet of null turns the quiet hours off.
func (s *Server) handleNotifySettingsPatch(w http.ResponseWriter, r *http.Request) {
	var body request.NotifySettingsPatch
	if rejectAnyRunToken(w, r, "change the notifications of a person") || !decodeBody(w, r, &body) {
		return
	}
	person, ok := s.notifyPerson(w, r, body.Person)
	if !ok {
		return
	}
	var quiet *notify.Quiet
	if len(body.Quiet) > 0 {
		quiet = &notify.Quiet{}
		if err := json.Unmarshal(body.Quiet, quiet); err != nil {
			writeErr(w, http.StatusBadRequest, "validation", err.Error())
			return
		}
	}
	own, err := s.alerts.Devices(r.Context(), person)
	if err != nil {
		writeInboxErr(w, err)
		return
	}
	for _, d := range body.Devices {
		if !slices.ContainsFunc(own, func(o alerts.PersonDevice) bool { return o.ID == d.ID }) {
			writeErr(w, http.StatusNotFound, "not_found", "device not found")
			return
		}
	}
	if err := s.alerts.SetNotifySettings(r.Context(), person, body.Answers, quiet); err != nil {
		writeInboxErr(w, err)
		return
	}
	for _, d := range body.Devices {
		if d.ID == alerts.DeviceLocal {
			err = s.setLocalNotify(r.Context(), d.Notify)
		} else {
			_, err = s.mobile.Update(r.Context(), d.ID, mobile.UpdateInput{Notify: &d.Notify})
		}
		if err != nil {
			writeMobileErr(w, err)
			return
		}
	}
	s.writeNotifySettings(w, r, person)
}

// notifyPerson is the person whose settings a call names, or the caller. A
// member names only the own.
func (s *Server) notifyPerson(w http.ResponseWriter, r *http.Request, name string) (string, bool) {
	own := callerPerson(r.Context())
	if s.memberIn(r, "") && name != "" && !strings.EqualFold(name, own) {
		writeForbidden(w, memberMessage)
		return "", false
	}
	return cmp.Or(name, own), !s.alertsOff(w)
}

func (s *Server) writeNotifySettings(w http.ResponseWriter, r *http.Request, person string) {
	settings, err := s.alerts.NotifySettings(r.Context(), person)
	if err != nil {
		writeInboxErr(w, err)
		return
	}
	devices, err := s.alerts.Devices(r.Context(), person)
	if err != nil {
		writeInboxErr(w, err)
		return
	}
	out, now, this := notifySettings{NotifySettings: settings, Devices: []notifyDevice{}}, time.Now(), deviceOf(r)
	for _, d := range devices {
		row := notifyDevice{ID: d.ID, Name: d.Name, Platform: d.Platform, This: d.ID == this, InUse: d.InUse(now), Notify: d.On}
		if d.ID == alerts.DeviceLocal {
			row.Name = computerName()
		}
		if !d.UsedAt.IsZero() {
			row.UsedAt = &d.UsedAt
		}
		out.Devices = append(out.Devices, row)
	}
	writeJSON(w, http.StatusOK, out)
}

// setLocalNotify is the switch for notifications on this machine.
func (s *Server) setLocalNotify(ctx context.Context, on bool) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	cfg.Notify.ThisMachine = &on
	if err := cfg.Save(); err != nil {
		return err
	}
	s.appendBus(ctx, store.BusEvent{Topic: "config.updated", Action: "updated"})
	return nil
}

// handleAgentNotify turns the notices of the answers of an agent on or off
// for the caller.
func (s *Server) handleAgentNotify(w http.ResponseWriter, r *http.Request) {
	if rejectAnyRunToken(w, r, "change the notifications of a person") || s.alertsOff(w) {
		return
	}
	ws, ok := s.pathWorkspace(w, r)
	if !ok {
		return
	}
	seen, ok := s.viewFor(w, r)
	if !ok {
		return
	}
	row, err := s.findAgentRow(r.Context(), ws.ID, r.PathValue("name"))
	if err != nil {
		writeResolveErr(w, err, "agent")
		return
	}
	if !seen.agent(row) {
		writeErr(w, http.StatusNotFound, "not_found", "agent not found")
		return
	}
	var body struct {
		Answers *bool `json:"answers"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if body.Answers == nil {
		writeErr(w, http.StatusBadRequest, "validation", "answers is required")
		return
	}
	if err := s.alerts.SetAnswersOf(r.Context(), callerPerson(r.Context()), row.ID, *body.Answers); err != nil {
		writeInboxErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"name": row.Name, "answers": *body.Answers})
}
