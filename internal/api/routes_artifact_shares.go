package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/entitle"
	"github.com/trebi-ai/trebi/internal/tools"
)

// BindShares swaps in the share service of the daemon.
func (s *Server) BindShares(sh *artifacts.Shares) { bind(&s.shares, sh) }

// BindSharePasswords swaps in the saved passwords of the daemon.
func (s *Server) BindSharePasswords(p *artifacts.SharePasswords) { bind(&s.sharePws, p) }

// shareBody is the body of PUT and PATCH /v1/artifacts/{id}/share. A nil
// field keeps its value on a PATCH. ExpiresAt "" means that the link has no end.
type shareBody struct {
	Password      *string                `json:"password"`
	Follow        *artifacts.ShareFollow `json:"follow"`
	Version       *int                   `json:"version"`
	Data          *artifacts.ShareData   `json:"data"`
	Actions       *[]string              `json:"actions"`
	ExpiresAt     *string                `json:"expires_at"`
	Access        *artifacts.ShareAccess `json:"access"`
	SavedPassword *string                `json:"saved_password"`
}

// shareFor resolves the artifact of a share route. It answers and returns
// false for a run token, a missing share service, or an unknown artifact.
func (s *Server) shareFor(w http.ResponseWriter, r *http.Request) (artifacts.Artifact, bool) {
	if rejectAnyRunToken(w, r, "share an artifact") {
		return artifacts.Artifact{}, false
	}
	if s.shares == nil {
		writeErr(w, http.StatusServiceUnavailable, "unavailable", "Sharing is not set up on this machine.")
		return artifacts.Artifact{}, false
	}
	return s.artifactFor(w, r)
}

// shareConfirm asks an assistant or a remote client to repeat a change of a
// share with confirm=1. A person at the UI or the phone needs no confirm.
func shareConfirm(w http.ResponseWriter, r *http.Request, name, what string, access artifacts.ShareAccess) bool {
	who := "anyone with the link and the password"
	if access == artifacts.AccessPublic {
		who = "anyone with the link"
	}
	return agentConfirm(w, r, what+" for artifact "+name+"; "+who+" can then read it")
}

// agentConfirm asks an assistant or a remote client to repeat a call with confirm=1.
func agentConfirm(w http.ResponseWriter, r *http.Request, what string) bool {
	if act := artifactActor(r); act != nil && act.Kind != tools.ActorMobile && !confirmed(r) {
		writeConfirmRequired(w, what)
		return true
	}
	return false
}

// ifMatchRevision reads the revision of If-Match. An absent header is 0.
func ifMatchRevision(w http.ResponseWriter, r *http.Request, what string) (int64, bool) {
	m := strings.Trim(strings.TrimSpace(r.Header.Get("If-Match")), `"`)
	if m == "" {
		return 0, true
	}
	rev, err := strconv.ParseInt(m, 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "validation", "If-Match must be the "+what+" revision")
		return 0, false
	}
	return rev, true
}

func (s *Server) handleShareGet(w http.ResponseWriter, r *http.Request) {
	a, ok := s.shareFor(w, r)
	if !ok {
		return
	}
	sh, err := s.shares.Get(r.Context(), a.ID)
	if err != nil {
		writeShareErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sh)
}

func (s *Server) handleSharePut(w http.ResponseWriter, r *http.Request) {
	a, ok := s.shareFor(w, r)
	if !ok {
		return
	}
	var body shareBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, artifactSmallBody)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	o := artifacts.ShareOpts{ArtifactID: a.ID}
	if body.Access != nil {
		o.Access = *body.Access
	}
	if body.Password != nil {
		o.Password = *body.Password
	}
	if body.SavedPassword != nil {
		o.SavedPassword = *body.SavedPassword
	}
	if body.Follow != nil {
		o.Follow = *body.Follow
	}
	if body.Version != nil {
		o.Version = *body.Version
	}
	if body.Data != nil {
		o.Data = *body.Data
	}
	if body.Actions != nil {
		o.Actions = *body.Actions
	}
	if body.ExpiresAt != nil && *body.ExpiresAt != "" {
		t, err := time.Parse(time.RFC3339, *body.ExpiresAt)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "validation", "expires_at must be a time such as 2027-01-05T12:00:00Z, or empty")
			return
		}
		o.ExpiresAt = &t
	}
	if shareConfirm(w, r, a.Name, "puts the artifact on a public link", o.Access) {
		return
	}
	sh, err := s.shares.Share(r.Context(), o)
	if err != nil {
		writeShareErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, sh)
}

func (s *Server) handleSharePatch(w http.ResponseWriter, r *http.Request) {
	a, ok := s.shareFor(w, r)
	if !ok {
		return
	}
	var body shareBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, artifactSmallBody)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	rev, ok := ifMatchRevision(w, r, "share")
	if !ok {
		return
	}
	access := artifacts.AccessPassword
	if body.Access != nil {
		access = *body.Access
	} else if cur, err := s.shares.Get(r.Context(), a.ID); err == nil {
		access = cur.Access
	}
	if shareConfirm(w, r, a.Name, "changes the link of the artifact", access) {
		return
	}
	sh, err := s.shares.Update(r.Context(), a.ID, artifacts.SharePatch(body), rev)
	if err != nil {
		writeShareErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sh)
}

// handleShareDelete ends the share. It answers 204 when the cloud ended it,
// and 202 with the share while the cloud does not answer.
func (s *Server) handleShareDelete(w http.ResponseWriter, r *http.Request) {
	a, ok := s.shareFor(w, r)
	if !ok {
		return
	}
	if err := s.shares.Stop(r.Context(), a.ID); err != nil {
		writeShareErr(w, err)
		return
	}
	sh, err := s.shares.Get(r.Context(), a.ID)
	if errors.Is(err, artifacts.ErrNotFound) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err != nil {
		writeShareErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, sh)
}

func (s *Server) handleShareSync(w http.ResponseWriter, r *http.Request) {
	a, ok := s.shareFor(w, r)
	if !ok {
		return
	}
	ctx, cancel := s.shares.Detach(r.Context())
	defer cancel()
	if err := s.shares.Sync(ctx, a.ID); err != nil {
		writeShareErr(w, err)
		return
	}
	sh, err := s.shares.Get(r.Context(), a.ID)
	if err != nil {
		writeShareErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sh)
}

// sharePasswordsOK answers and returns false for a run token or a missing service.
func (s *Server) sharePasswordsOK(w http.ResponseWriter, r *http.Request) bool {
	if rejectAnyRunToken(w, r, "change saved share passwords") {
		return false
	}
	if s.sharePws == nil {
		writeErr(w, http.StatusServiceUnavailable, "unavailable", "Sharing is not set up on this machine.")
		return false
	}
	return true
}

// sharePasswordBody is the body of POST and PATCH /v1/share-passwords. A POST
// with no password makes Trebi generate one. A nil field keeps its value on a PATCH.
type sharePasswordBody struct {
	Name     *string `json:"name"`
	Password *string `json:"password"`
}

func (s *Server) handleSharePasswordList(w http.ResponseWriter, r *http.Request) {
	if !s.sharePasswordsOK(w, r) {
		return
	}
	list, err := s.sharePws.List(r.Context())
	if err != nil {
		writeShareErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

func (s *Server) handleSharePasswordAdd(w http.ResponseWriter, r *http.Request) {
	if !s.sharePasswordsOK(w, r) {
		return
	}
	var body sharePasswordBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, artifactSmallBody)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	var name, password string
	if body.Name != nil {
		name = *body.Name
	}
	if body.Password != nil {
		password = *body.Password
	}
	pw, err := s.sharePws.Add(r.Context(), name, password)
	if err != nil {
		writeShareErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, pw)
}

func (s *Server) handleSharePasswordPatch(w http.ResponseWriter, r *http.Request) {
	if !s.sharePasswordsOK(w, r) {
		return
	}
	var body sharePasswordBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, artifactSmallBody)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	rev, ok := ifMatchRevision(w, r, "saved password")
	if !ok {
		return
	}
	ref := r.PathValue("ref")
	if body.Password != nil {
		pw, err := s.sharePws.Get(r.Context(), ref)
		if err != nil {
			writeShareErr(w, err)
			return
		}
		if agentConfirm(w, r, "changes the password of "+strconv.Itoa(pw.UsedBy)+" shares that use saved password "+pw.Name+
			"; viewers must type the new password") {
			return
		}
	}
	ctx, cancel := s.shares.Detach(r.Context())
	defer cancel()
	pw, err := s.sharePws.Change(ctx, ref, artifacts.SharePasswordPatch(body), rev)
	if err != nil {
		writeShareErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, pw)
}

func (s *Server) handleSharePasswordDelete(w http.ResponseWriter, r *http.Request) {
	if !s.sharePasswordsOK(w, r) {
		return
	}
	ref := r.PathValue("ref")
	err := s.sharePws.Delete(r.Context(), ref)
	if errors.Is(err, artifacts.ErrPasswordInUse) {
		details := map[string]any{}
		if pw, gerr := s.sharePws.Get(r.Context(), ref); gerr == nil {
			details["used_by"] = pw.UsedBy
		}
		writeErrDetails(w, http.StatusConflict, "in_use", "A share uses this saved password. Change or stop the share first.", details)
		return
	}
	if err != nil {
		writeShareErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleSharePasswordReveal gives the value of a saved password to a person
// who copies it. An assistant, an agent, and a remote client cannot read it:
// they share with a saved password by its name.
func (s *Server) handleSharePasswordReveal(w http.ResponseWriter, r *http.Request) {
	if !s.sharePasswordsOK(w, r) {
		return
	}
	if act := artifactActor(r); act != nil && act.Kind != tools.ActorMobile {
		writeForbidden(w, "only a person can read a saved password; share with it by its name")
		return
	}
	v, err := s.sharePws.Reveal(r.Context(), r.PathValue("ref"))
	if err != nil {
		writeShareErr(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"password": string(v)})
}

func (s *Server) handleSharePasswordGenerate(w http.ResponseWriter, r *http.Request) {
	if !s.sharePasswordsOK(w, r) {
		return
	}
	v, err := artifacts.GeneratePassword()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"password": v})
}

var errShareLive = errors.New("the share is still on the cloud. Try again when this machine is online")

// stopShareBeforeDelete ends the share of an artifact that the caller deletes.
// It returns an error when the cloud still serves the share.
func (s *Server) stopShareBeforeDelete(ctx context.Context, id string) error {
	if s.shares == nil {
		return nil
	}
	if _, err := s.shares.Get(ctx, id); err != nil {
		return nil //nolint:nilerr // no share
	}
	if err := s.shares.Stop(ctx, id); err != nil {
		return err
	}
	if _, err := s.shares.Get(ctx, id); err == nil {
		return errShareLive
	}
	return nil
}

// writeShareErr writes the answer for a share error.
func writeShareErr(w http.ResponseWriter, err error) {
	var api *cloudlink.APIError
	var retry *cloudlink.RetryAfterError
	var held *artifacts.NotReviewedError
	switch {
	case errors.As(err, &held):
		writeErrDetails(w, http.StatusConflict, "review_required", err.Error(),
			map[string]any{"version": held.Version, "state": held.State, "reason": held.Reason, "high": held.High})
	case errors.Is(err, artifacts.ErrNotGranted):
		writeErrDetails(w, http.StatusPaymentRequired, "plan_required", err.Error(),
			map[string]string{"feature": string(entitle.HostedShares), "link": "/settings/cloud"})
	case errors.Is(err, cloudlink.ErrNotLinked):
		writeErr(w, http.StatusConflict, "not_linked", "Link this machine to Trebi Cloud first.")
	case errors.Is(err, errShareLive):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, artifacts.ErrShareExists):
		writeErr(w, http.StatusConflict, "exists", err.Error())
	case errors.Is(err, artifacts.ErrPasswordInUse):
		writeErr(w, http.StatusConflict, "in_use", err.Error())
	case errors.Is(err, artifacts.ErrPasswordNameTaken):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	case errors.As(err, &retry):
		w.Header().Set("Retry-After", strconv.Itoa(int(retry.After.Seconds())+1))
		writeErrDetails(w, http.StatusTooManyRequests, "rate_limited", "The cloud is busy. Try again soon.",
			map[string]any{"retry_after_ms": retry.After.Milliseconds()})
	case errors.As(err, &api):
		switch api.Status {
		case http.StatusRequestEntityTooLarge:
			writeErr(w, http.StatusRequestEntityTooLarge, "too_large", api.Message)
		case http.StatusBadRequest, http.StatusUnprocessableEntity:
			writeErr(w, http.StatusUnprocessableEntity, "invalid", api.Message)
		default:
			writeErr(w, http.StatusBadGateway, "unavailable", api.Message)
		}
	default:
		if !tryWriteArtifactErr(w, err) {
			writeErr(w, http.StatusBadGateway, "unavailable", err.Error())
		}
	}
}

// ServeShareCall answers one live call of a viewer of a hosted share. A
// failure of the call is an ok result with a trebi-artifact/1 error frame.
// A refusal of the share itself, such as an expired share, is a refused result.
func (s *Server) ServeShareCall(ctx context.Context, f cloudlink.ShareCall) cloudlink.ShareResult {
	refuse := func(status, code, msg string) cloudlink.ShareResult {
		return cloudlink.ShareResult{Status: status, Error: &cloudlink.ShareError{Code: code, Message: msg}}
	}
	if s.shares == nil || s.artifacts == nil {
		return refuse(cloudlink.ShareRefused, "off", "Sharing is off on this machine.")
	}
	ctx = tools.WithActor(ctx, tools.Actor{Kind: tools.ActorShare, Name: "share:" + f.ShareID})
	sh, err := s.shares.Authorize(ctx, f.ShareID, f.ArtifactID, f.Version)
	var refused *artifacts.ShareRefusedError
	switch {
	case errors.As(err, &refused):
		return refuse(cloudlink.ShareRefused, refused.Code, refused.Message)
	case err != nil:
		return refuse(cloudlink.ShareFailed, "internal", err.Error())
	}
	var req artifacts.Request
	if err := json.Unmarshal(f.Call, &req); err != nil {
		return refuse(cloudlink.ShareFailed, "invalid", "The request is not a trebi-artifact/1 request.")
	}
	resp, err := s.artifacts.Bridge(s.operations(), s.artModel).ShareCall(ctx, sh, &req)
	switch {
	case errors.As(err, &refused):
		return refuse(cloudlink.ShareRefused, refused.Code, refused.Message)
	case err != nil:
		return shareFrame(s.errorFrame(req.ID, err))
	}
	return shareFrame(resp)
}

// shareFrame wraps a response or an error frame in an ok result.
func shareFrame(frame any) cloudlink.ShareResult {
	raw, err := json.Marshal(frame)
	if err != nil {
		return cloudlink.ShareResult{Status: cloudlink.ShareFailed, Error: &cloudlink.ShareError{Code: "internal", Message: err.Error()}}
	}
	return cloudlink.ShareResult{Status: cloudlink.ShareOK, Result: raw}
}

// errorFrame makes the trebi-artifact/1 error frame of a bridge error. It
// writes the /v1 answer to a buffer and reads the envelope back, so the
// frame has the same code and details as the HTTP answer.
func (s *Server) errorFrame(id string, err error) artifacts.ErrorFrame {
	bw := &bufferWriter{h: http.Header{}}
	s.writeBridgeErr(bw, err)
	var env struct {
		Error artifacts.BridgeError `json:"error"`
	}
	if json.Unmarshal(bw.buf.Bytes(), &env) != nil || env.Error.Code == "" {
		env.Error = artifacts.BridgeError{Code: artifacts.CodeOperationError, Message: err.Error()}
	}
	switch env.Error.Code {
	case "validation", "not_found":
		env.Error.Code = artifacts.CodeInvalid
	case "precondition_failed":
		env.Error.Code = artifacts.CodeConflict
	default:
		if !slices.Contains(artifacts.ErrorCodes(), env.Error.Code) {
			env.Error.Code = artifacts.CodeOperationError
		}
	}
	return artifacts.ErrorFrame{V: artifacts.Protocol, Type: artifacts.FrameError, ID: id, Error: env.Error}
}

// bufferWriter is a ResponseWriter that keeps the body in memory.
type bufferWriter struct {
	h   http.Header
	buf bytes.Buffer
}

func (b *bufferWriter) Header() http.Header         { return b.h }
func (b *bufferWriter) WriteHeader(int)             {}
func (b *bufferWriter) Write(p []byte) (int, error) { return b.buf.Write(p) }
