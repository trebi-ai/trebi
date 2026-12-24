// The password of a person, and the browsers that are signed in to the apps as that person.
package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/signin"
	"github.com/trebi-ai/trebi/internal/tools"
)

func (s *Server) routeSignIn(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/people/{name}/sign-in", s.handleSignInGet)
	mux.HandleFunc("PUT /v1/people/{name}/password", s.handlePasswordSet)
	mux.HandleFunc("DELETE /v1/people/{name}/password", s.handlePasswordRemove)
	mux.HandleFunc("DELETE /v1/people/{name}/browsers", s.handleBrowserSignOut)
	mux.HandleFunc("DELETE /v1/people/{name}/browsers/{id}", s.handleBrowserSignOut)
}

// BindSignIn swaps in the daemon's sign-in service.
func (s *Server) BindSignIn(svc *signin.Service) { bind(&s.signIn, svc) }

// signInGate lets a person on this machine and the assistant pass for each
// name. A phone passes for its own person, and the phone of an admin of each
// workspace for each name, as for the pairing of a phone.
func (s *Server) signInGate(w http.ResponseWriter, r *http.Request, name string) bool {
	if rejectAnyRunToken(w, r, "read or change the sign-in of a person") {
		return false
	}
	a, ok := tools.ActorFrom(r.Context())
	if !ok || a.Kind != tools.ActorMobile || strings.EqualFold(a.Person, name) {
		return true
	}
	v, err := s.personView(r.Context(), a.Person)
	switch {
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	case a.Person == "" || !v.machineAdmin():
		writeForbidden(w, "Only an admin of each workspace can read or change the sign-in of another person. Use the Trebi app on this machine.")
	default:
		return true
	}
	return false
}

func (s *Server) handleSignInGet(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if s.signInGate(w, r, name) {
		s.writeSignIn(w, r, name, "")
	}
}

// handlePasswordSet sets the password of a person. With no password, Trebi makes one and gives it one time.
func (s *Server) handlePasswordSet(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !s.signInGate(w, r, name) {
		return
	}
	by, ok := passwordBy(w, r)
	if !ok {
		return
	}
	var body request.PasswordBody
	r.Body = http.MaxBytesReader(w, r.Body, artifactSmallBody)
	if !decodeBody(w, r, &body) {
		return
	}
	generated, err := s.signIn.SetPassword(r.Context(), name, body.Password, by)
	if err != nil {
		writeSignInErr(w, err)
		return
	}
	s.endViews()
	s.writeSignIn(w, r, name, generated)
}

func (s *Server) handlePasswordRemove(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !s.signInGate(w, r, name) {
		return
	}
	if err := s.signIn.RemovePassword(r.Context(), name); err != nil {
		writeSignInErr(w, err)
		return
	}
	s.endViews()
	s.writeSignIn(w, r, name, "")
}

// handleBrowserSignOut signs out one browser of a person, or all of them.
func (s *Server) handleBrowserSignOut(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !s.signInGate(w, r, name) {
		return
	}
	if err := s.signIn.SignOut(r.Context(), name, r.PathValue("id")); err != nil {
		writeSignInErr(w, err)
		return
	}
	s.endViews()
	s.writeSignIn(w, r, name, "")
}

// writeSignIn answers the sign-in of a person. generated is a password that Trebi made now.
func (s *Server) writeSignIn(w http.ResponseWriter, r *http.Request, name, generated string) {
	state, err := s.signIn.State(r.Context(), name)
	if err != nil {
		writeSignInErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		signin.State
		Generated string `json:"generated,omitempty"`
	}{state, generated})
}

// endViews closes what the browsers hold open on the apps, so that each one gets the new access.
func (s *Server) endViews() {
	if l := s.appsListener.Load(); l != nil {
		l.EndViews()
	}
}

// passwordBy names who sets a password. It refuses the assistant, which must not read a password.
func passwordBy(w http.ResponseWriter, r *http.Request) (string, bool) {
	a, ok := tools.ActorFrom(r.Context())
	switch {
	case ok && a.Kind == artifacts.OwnerAssistant:
		writeForbidden(w, "The assistant cannot set a password. Ask the user to set it in Trebi.")
		return "", false
	case ok && a.Person != "":
		return a.Person, true
	}
	return artifacts.OriginUser, true
}

func writeSignInErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, signin.ErrPersonUnknown), errors.Is(err, signin.ErrNoSession):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	default:
		writeArtifactErr(w, err)
	}
}
