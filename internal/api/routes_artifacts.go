package api

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi-artifacts/elements"
	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/email"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/tools"
)

func (s *Server) routeArtifacts(mux *http.ServeMux) { //nolint:dupl // a route table, not logic
	mux.HandleFunc("GET /v1/artifacts", s.handleArtifactList)
	mux.HandleFunc("POST /v1/artifacts", s.handleArtifactPut)
	mux.HandleFunc("GET /v1/artifacts/{id}", s.handleArtifactGet)
	mux.HandleFunc("PATCH /v1/artifacts/{id}", s.handleArtifactPatch)
	mux.HandleFunc("DELETE /v1/artifacts/{id}", s.handleArtifactDelete)
	mux.HandleFunc("GET /v1/artifacts/{id}/versions", s.handleArtifactVersions)
	mux.HandleFunc("GET /v1/artifacts/{id}/versions/{n}", s.handleArtifactVersion)
	mux.HandleFunc("GET /v1/artifacts/{id}/versions/{n}/content", s.handleArtifactContent)
	mux.HandleFunc("GET /v1/artifacts/{id}/versions/{n}/files", s.handleArtifactFiles)
	mux.HandleFunc("GET /v1/artifacts/{id}/versions/{n}/files/{path...}", s.handleArtifactFile)
	mux.HandleFunc("POST /v1/artifacts/{id}/edit", s.handleArtifactEdit)
	mux.HandleFunc("POST /v1/artifacts/{id}/fill", s.handleArtifactFill)
	mux.HandleFunc("POST /v1/artifacts/{id}/versions/{n}/render", s.handleArtifactRender)
	mux.HandleFunc("POST /v1/artifacts/{id}/versions/{n}/link", s.handleArtifactLink)
	mux.HandleFunc("POST /v1/artifacts/{id}/versions/{n}/pin", s.handleArtifactPin)
	mux.HandleFunc("DELETE /v1/artifacts/{id}/versions/{n}/pin", s.handleArtifactPin)
	mux.HandleFunc("POST /v1/artifacts/{id}/versions/{n}/send", s.handleArtifactSend)
	mux.HandleFunc("GET /v1/artifacts/{id}/deliveries", s.handleArtifactDeliveries)
	mux.HandleFunc("GET /v1/artifacts/{id}/comments", s.handleArtifactComments)
	mux.HandleFunc("POST /v1/artifacts/{id}/comments", s.handleArtifactCommentAdd)
	mux.HandleFunc("PATCH /v1/artifacts/{id}/comments/{cid}", s.handleArtifactCommentUpdate)
	mux.HandleFunc("DELETE /v1/artifacts/{id}/comments/{cid}", s.handleArtifactCommentDelete)
	mux.HandleFunc("POST /v1/artifacts/{id}/versions/{n}/export", s.handleArtifactExport)
	mux.HandleFunc("POST /v1/artifacts/{id}/ask", s.handleArtifactAsk)
	mux.HandleFunc("POST /v1/artifacts/{id}/chat", s.handleArtifactChat)
	mux.HandleFunc("POST /v1/artifacts/{id}/bridge", s.handleArtifactBridge)
	mux.HandleFunc("POST /v1/artifacts/{id}/bridge/confirm", s.handleArtifactBridgeConfirm)
	mux.HandleFunc("GET /v1/artifacts/{id}/access", s.handleArtifactAccess)
	mux.HandleFunc("POST /v1/artifacts/{id}/access/decide", s.handleArtifactAccessDecide)
	mux.HandleFunc("PATCH /v1/artifacts/{id}/access", s.handleArtifactAccessSet)
	mux.HandleFunc("GET /v1/artifacts/{id}/records", s.handleArtifactRecords)
	mux.HandleFunc("GET /v1/artifacts/{id}/datasets", s.handleArtifactDatasets)
	mux.HandleFunc("GET /v1/artifacts/{id}/datasets/{name}", s.handleArtifactDataset)
	mux.HandleFunc("GET /v1/artifacts/{id}/datasets/{name}/rows", s.handleArtifactDatasetRows)
	mux.HandleFunc("GET /v1/artifacts/{id}/datasets/{name}/versions", s.handleArtifactDatasetVersions)
	mux.HandleFunc("POST /v1/artifacts/{id}/datasets/{name}/rows", s.handleArtifactDatasetAppend)
	mux.HandleFunc("POST /v1/artifacts/{id}/refresh", s.handleArtifactRefresh)
	mux.HandleFunc("PUT /v1/artifacts/{id}/schedule", s.handleArtifactSchedule)
	mux.HandleFunc("DELETE /v1/artifacts/{id}/schedule", s.handleArtifactSchedule)
	mux.HandleFunc("GET /v1/artifacts/{id}/share", s.handleShareGet)
	mux.HandleFunc("PUT /v1/artifacts/{id}/share", s.handleSharePut)
	mux.HandleFunc("PATCH /v1/artifacts/{id}/share", s.handleSharePatch)
	mux.HandleFunc("DELETE /v1/artifacts/{id}/share", s.handleShareDelete)
	mux.HandleFunc("POST /v1/artifacts/{id}/share/sync", s.handleShareSync)
	mux.HandleFunc("GET /v1/share-passwords", s.handleSharePasswordList)
	mux.HandleFunc("POST /v1/share-passwords", s.handleSharePasswordAdd)
	mux.HandleFunc("GET /v1/share-passwords/generate", s.handleSharePasswordGenerate)
	mux.HandleFunc("PATCH /v1/share-passwords/{ref}", s.handleSharePasswordPatch)
	mux.HandleFunc("DELETE /v1/share-passwords/{ref}", s.handleSharePasswordDelete)
	mux.HandleFunc("POST /v1/share-passwords/{ref}/reveal", s.handleSharePasswordReveal)
	mux.HandleFunc("GET /v1/runs/{id}/artifacts", s.handleRunArtifacts)
}

// artifactBodyCap is the size of one save request. The CLI sends a larger
// version as several patch saves of at most 32 MiB. An app bundle goes in
// one request, because each save runs the check of the app as a whole.
const artifactBodyCap = 64 << 20

// inputError is a bad request that the handler finds after the decode.
type inputError string

func (e inputError) Error() string { return string(e) }

func writeArtifactErr(w http.ResponseWriter, err error) {
	if !tryWriteArtifactErr(w, err) {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

// tryWriteArtifactErr writes the answer for an artifact error. It returns
// false, and writes nothing, for any other error.
func tryWriteArtifactErr(w http.ResponseWriter, err error) bool {
	var stale *artifacts.StaleError
	var limit *artifacts.LimitError
	var inv *artifacts.InvalidError
	var chk *apps.CheckError
	var in inputError
	switch {
	case tryWriteAccessErr(w, err):
	case errors.As(err, &in):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	case errors.As(err, &stale):
		details := map[string]any{"latest": stale.Latest}
		if stale.Rev > 0 {
			details["rev"] = stale.Rev
		}
		writeErrDetails(w, http.StatusConflict, "stale", err.Error(), details)
	case errors.As(err, &chk):
		writeErrDetails(w, http.StatusUnprocessableEntity, "invalid", err.Error(), map[string]any{"fields": chk.Fields(), "checks": chk.Report})
	case errors.As(err, &inv):
		writeErrDetails(w, http.StatusUnprocessableEntity, "invalid", err.Error(), map[string]any{"fields": inv.Fields})
	case errors.As(err, &limit):
		writeErrDetails(w, http.StatusRequestEntityTooLarge, "too_large", err.Error(),
			map[string]any{"what": limit.What, "limit": limit.Limit})
	case errors.Is(err, artifacts.ErrTooLarge):
		writeErr(w, http.StatusRequestEntityTooLarge, "too_large", err.Error())
	case errors.Is(err, artifacts.ErrBadCap), errors.Is(err, artifacts.ErrReportLocked):
		writeErr(w, http.StatusForbidden, "forbidden", err.Error())
	case errors.Is(err, artifacts.ErrCapExpired):
		writeErr(w, http.StatusForbidden, "link_expired", err.Error())
	case errors.Is(err, artifacts.ErrNotFound), errors.Is(err, sql.ErrNoRows):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, artifacts.ErrAmbiguous):
		writeErr(w, http.StatusConflict, "ambiguous", err.Error())
	case errors.Is(err, artifacts.ErrShared):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, artifacts.ErrAppNameTaken), errors.Is(err, artifacts.ErrNameTaken):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, artifacts.ErrNoUV):
		writeErr(w, http.StatusServiceUnavailable, "unavailable", "uv is not on this machine; Trebi installs it with toolbed")
	case errors.Is(err, artifacts.ErrNoDeno):
		writeErr(w, http.StatusServiceUnavailable, "unavailable", "Deno is not on this machine; Trebi installs it with toolbed")
	case errors.Is(err, artifacts.ErrConflict):
		writeErr(w, http.StatusPreconditionFailed, "precondition_failed", err.Error())
	case errors.Is(err, artifacts.ErrBadCursor):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	default:
		return false
	}
	return true
}

// tryWriteAccessErr writes the errors of the access and the bridge of a page.
func tryWriteAccessErr(w http.ResponseWriter, err error) bool {
	var rate *artifacts.RateLimitError
	var undeclared *artifacts.NotDeclaredError
	var confirm *artifacts.ConfirmRequiredError
	var revision *artifacts.RevisionError
	var model *artifacts.ModelError
	var coded *artifacts.BridgeError
	switch {
	case errors.As(err, &coded): // in_use and needs_approval, from the records of an app
		status := http.StatusForbidden
		if coded.Code == artifacts.CodeInUse {
			status = http.StatusConflict
		}
		writeErrDetails(w, status, coded.Code, coded.Message, coded.Details)
	case errors.As(err, &model):
		writeErr(w, http.StatusBadGateway, "operation_failed", err.Error())
	case errors.As(err, &revision):
		writeErrDetails(w, http.StatusPreconditionFailed, "conflict", err.Error(), map[string]any{"revision": revision.Revision})
	case errors.As(err, &rate):
		w.Header().Set("Retry-After", strconv.Itoa(int(rate.RetryAfter.Seconds())+1))
		writeErrDetails(w, http.StatusTooManyRequests, "rate_limited", err.Error(),
			map[string]any{"retry_after_ms": rate.RetryAfter.Milliseconds()})
	case errors.Is(err, artifacts.ErrPendingAccess):
		writeErr(w, http.StatusConflict, "pending_access", err.Error())
	case errors.Is(err, artifacts.ErrAppAccess):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, artifacts.ErrNotAllowed):
		writeErr(w, http.StatusForbidden, "not_allowed", err.Error())
	case errors.Is(err, artifacts.ErrDenied):
		writeErr(w, http.StatusForbidden, "denied", err.Error())
	case errors.As(err, &undeclared):
		writeErrDetails(w, http.StatusForbidden, "not_declared", err.Error(),
			map[string]any{"capability": undeclared.Capability, "name": undeclared.Name})
	case errors.Is(err, artifacts.ErrUnauthorized):
		writeErr(w, http.StatusUnauthorized, "unauthorized", err.Error())
	case errors.Is(err, artifacts.ErrUnavailable):
		writeErr(w, http.StatusServiceUnavailable, "unavailable", err.Error())
	case errors.As(err, &confirm):
		writeErrDetails(w, http.StatusConflict, "confirm_required", err.Error(), confirm.Confirm)
	default:
		return false
	}
	return true
}

// artifactActor returns the caller, or nil for a person.
func artifactActor(r *http.Request) *tools.Actor {
	if a, ok := tools.ActorFrom(r.Context()); ok {
		return &a
	}
	return nil
}

// artifactWorkspace resolves the workspace of a call. A run or an assistant
// session uses only its own workspace.
func (s *Server) artifactWorkspace(w http.ResponseWriter, r *http.Request, ref string) (string, bool) {
	a := artifactActor(r)
	if strings.TrimSpace(ref) == "" {
		if a != nil && a.WorkspaceID != "" {
			return a.WorkspaceID, true
		}
		return "", true
	}
	ws, ok := s.findWorkspace(r.Context(), w, ref)
	if !ok {
		return "", false
	}
	if a != nil && a.WorkspaceID != "" && a.WorkspaceID != ws.ID {
		writeForbidden(w, "a run may use only the artifacts of its own workspace")
		return "", false
	}
	return ws.ID, true
}

// runReach limits the run of an agent, and of a job that an agent owns, to the
// artifacts of the agent and of its jobs. It gives the id of the agent. The
// reach is nil for each other caller.
func (s *Server) runReach(ctx context.Context, a *tools.Actor) (string, *artifacts.Reach, error) {
	if a == nil || a.JobID == "" || a.Kind != runs.KindAgent && a.Kind != runs.KindJob {
		return "", nil, nil
	}
	agent, owners, err := s.jr.FamilyOf(ctx, a.JobID)
	if err != nil {
		return "", nil, fmt.Errorf("reach of run %s: %w", a.RunID, err)
	}
	if a.Kind == runs.KindJob && agent == a.JobID {
		return "", nil, nil // the job has no owner agent
	}
	return agent, &artifacts.Reach{Owners: owners}, nil
}

// checkReach is artifacts.ErrNotFound when art is outside the reach of the run.
func (s *Server) checkReach(ctx context.Context, actor *tools.Actor, art artifacts.Artifact) error {
	_, reach, err := s.runReach(ctx, actor)
	if err == nil && reach != nil && !reach.Allows(art) {
		return artifacts.ErrNotFound
	}
	return err
}

// resolveName resolves ref as the caller names it. It does not check the reach.
// An ambiguous name is not found for a run with a reach: the error must not
// tell about the artifacts of other owners.
func (s *Server) resolveName(ctx context.Context, actor *tools.Actor, ws, ref string) (artifacts.Artifact, int, error) {
	owner, err := s.artifacts.OriginFor(ctx, actor, "", "")
	if err != nil {
		return artifacts.Artifact{}, 0, err
	}
	a, n, err := s.artifacts.Resolve(ctx, ws, owner, ref)
	if errors.Is(err, artifacts.ErrAmbiguous) {
		if _, reach, rerr := s.runReach(ctx, actor); rerr != nil || reach != nil {
			err = cmp.Or(rerr, artifacts.ErrNotFound)
		}
	}
	return a, n, err
}

// artifactRef resolves the {id} path value: an id, or a name in the workspace
// of the caller or of ?workspace=. The caller of artifactRef checks the reach.
func (s *Server) artifactRef(w http.ResponseWriter, r *http.Request) (artifacts.Artifact, bool) {
	ref := r.PathValue("id")
	var a artifacts.Artifact
	var err error
	if strings.HasPrefix(ref, "art_") {
		a, err = s.artifacts.Get(r.Context(), ref)
	} else {
		ws, ok := s.artifactWorkspace(w, r, r.URL.Query().Get("workspace"))
		if !ok {
			return a, false
		}
		if ws == "" {
			writeErr(w, http.StatusBadRequest, "validation", "workspace is required to find an artifact by name")
			return a, false
		}
		a, _, err = s.resolveName(r.Context(), artifactActor(r), ws, ref)
	}
	if err != nil {
		writeArtifactErr(w, err)
		return a, false
	}
	if act := artifactActor(r); act != nil && act.WorkspaceID != "" && act.WorkspaceID != a.Workspace {
		writeErr(w, http.StatusNotFound, "not_found", artifacts.ErrNotFound.Error())
		return a, false
	}
	return a, true
}

// artifactFor is artifactRef for an artifact in the reach of the caller.
func (s *Server) artifactFor(w http.ResponseWriter, r *http.Request) (artifacts.Artifact, bool) {
	a, ok := s.artifactRef(w, r)
	if !ok {
		return a, false
	}
	if err := s.checkReach(r.Context(), artifactActor(r), a); err != nil {
		writeArtifactErr(w, err)
		return a, false
	}
	return a, true
}

// listReach is the reach that filters a list: that of the person on a phone, or
// that of the run. It is nil for no limit.
func (s *Server) listReach(w http.ResponseWriter, r *http.Request) (*artifacts.Reach, bool) {
	seen, ok := s.viewFor(w, r)
	if !ok {
		return nil, false
	}
	if reach := seen.artifacts(); reach != nil {
		return reach, true
	}
	_, reach, err := s.runReach(r.Context(), artifactActor(r))
	if err != nil {
		writeArtifactErr(w, err)
		return nil, false
	}
	return reach, true
}

// versionFor reads {n}: a number, or "latest".
func versionFor(w http.ResponseWriter, r *http.Request, a artifacts.Artifact) (int, bool) {
	raw := r.PathValue("n")
	if raw == "latest" {
		return a.LatestVersion, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		writeErr(w, http.StatusBadRequest, "validation", "version must be a number from 1, or latest")
		return 0, false
	}
	return n, true
}

// parseOwner reads "assistant", "job:<ref>", or "agent:<ref>".
func (s *Server) parseOwner(r *http.Request, ws, owner string) (kind, id string, err error) {
	kind, ref, _ := strings.Cut(strings.TrimSpace(owner), ":")
	switch kind {
	case "":
		return "", "", nil
	case artifacts.OwnerAssistant:
		return kind, "", nil
	case artifacts.OwnerJob, artifacts.OwnerAgent:
		if ref == "" {
			return "", "", errors.New("owner must be assistant, job:<name>, or agent:<name>")
		}
		row, err := s.ws.ResolveJob(r.Context(), ws, ref)
		if err != nil {
			return "", "", errors.New("owner " + owner + " not found")
		}
		return kind, row.ID, nil
	}
	return "", "", errors.New("owner must be assistant, job:<name>, or agent:<name>")
}

func (s *Server) handleArtifactList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ws, ok := s.artifactWorkspace(w, r, q.Get("workspace"))
	if !ok {
		return
	}
	f := artifacts.ListFilter{Workspace: ws, Conversation: q.Get("conversation"), Kind: artifacts.Kind(q.Get("kind")),
		Query: q.Get("q"), Cursor: q.Get("cursor"), Limit: parseLimit(r)}
	if v := q.Get("data"); v != "" {
		data := v == "1" || v == "true"
		f.Data = &data
	}
	if o := q.Get("owner"); o != "" {
		var err error
		if f.OwnerKind, f.OwnerID, err = s.parseOwner(r, ws, o); err != nil {
			writeErr(w, http.StatusBadRequest, "validation", err.Error())
			return
		}
	}
	if f.Reach, ok = s.listReach(w, r); !ok {
		return
	}
	list, next, err := s.artifacts.List(r.Context(), f)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list, "next_cursor": next})
}

// fileBody is one file of a bundle save.
type fileBody struct {
	Path          string `json:"path"`
	Content       string `json:"content"`
	ContentBase64 string `json:"content_base64"`
	FromPath      string `json:"from_path"`
}

// artifactPutBody is a save. The fields content, content_base64, from_path
// and file_name are the one-file shorthand. Files, remove, mode and from_dir
// save a bundle.
type artifactPutBody struct {
	Workspace     string     `json:"workspace"`
	Name          string     `json:"name"`
	ArtifactID    string     `json:"artifact_id"`
	Title         string     `json:"title"`
	Kind          string     `json:"kind"`
	FileName      string     `json:"file_name"`
	Content       string     `json:"content"`
	ContentBase64 string     `json:"content_base64"`
	FromPath      string     `json:"from_path"`
	Files         []fileBody `json:"files"`
	Remove        []string   `json:"remove"`
	Mode          string     `json:"mode"`
	FromDir       string     `json:"from_dir"`
	Note          string     `json:"note"`
	Base          *int       `json:"base"`
	BaseRev       *int       `json:"base_rev"`
	Owner         string     `json:"owner"`
}

func (b artifactPutBody) isBundle() bool {
	return len(b.Files) > 0 || len(b.Remove) > 0 || b.Mode != "" || b.FromDir != ""
}

func (b artifactPutBody) hasShorthand() bool {
	return b.Content != "" || b.ContentBase64 != "" || b.FromPath != "" || b.FileName != ""
}

func (s *Server) handleArtifactPut(w http.ResponseWriter, r *http.Request) {
	var body artifactPutBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, artifactBodyCap)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	actor := artifactActor(r)
	ws, ok := s.artifactWorkspace(w, r, body.Workspace)
	if !ok {
		return
	}
	if ws == "" {
		writeErr(w, http.StatusBadRequest, "validation", "workspace is required")
		return
	}
	o, err := s.artifactPutOpts(r, ws, actor, body)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	// An admin of another workspace is a member in this one.
	if s.memberIn(r, ws) {
		writeForbidden(w, memberMessage)
		return
	}
	v, err := s.artifactSave(r, actor, o, body)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	a, err := s.artifacts.Get(r.Context(), v.ArtifactID)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"artifact": a, "version": v})
}

// artifactPutOpts finds the origin and the target artifact of a save.
func (s *Server) artifactPutOpts(r *http.Request, ws string, actor *tools.Actor, body artifactPutBody) (artifacts.PutOpts, error) {
	person := actor == nil || actor.RunID == ""
	var ownerKind, ownerID string
	if person {
		var err error
		if ownerKind, ownerID, err = s.parseOwner(r, ws, body.Owner); err != nil {
			return artifacts.PutOpts{}, inputError(err.Error())
		}
	}
	origin, err := s.artifacts.OriginFor(r.Context(), actor, ownerKind, ownerID)
	if err != nil {
		return artifacts.PutOpts{}, err
	}
	o := artifacts.PutOpts{Workspace: ws, ArtifactID: body.ArtifactID, Name: body.Name, Title: body.Title,
		Kind: artifacts.Kind(body.Kind), Note: body.Note, Base: body.Base, BaseRev: body.BaseRev, Origin: origin}
	if o.ArtifactID == "" && body.Owner == "" && person {
		// A person who saves by name saves to the artifact of that name.
		a, _, err := s.artifacts.Resolve(r.Context(), ws, artifacts.Origin{}, body.Name)
		switch {
		case err == nil:
			o.ArtifactID = a.ID
		case !errors.Is(err, artifacts.ErrNotFound):
			return o, err
		}
	}
	if o.ArtifactID != "" {
		a, err := s.artifacts.Get(r.Context(), o.ArtifactID)
		if err == nil && a.Workspace != ws {
			err = artifacts.ErrNotFound
		}
		if err == nil {
			err = s.checkReach(r.Context(), actor, a)
		}
		if err != nil {
			return o, err
		}
	}
	return o, nil
}

// runDir returns the working folder of the run that calls. Only a run has
// one; what names the field that needs it.
func (s *Server) runDir(r *http.Request, actor *tools.Actor, what string) (string, error) {
	if actor == nil || actor.RunID == "" {
		return "", inputError(what + " is accepted only from a run; send content")
	}
	run, err := s.runs.Get(r.Context(), actor.RunID)
	if err != nil {
		return "", err
	}
	return run.WorkingDir, nil
}

// artifactSave saves a bundle, or the one-file shorthand of the body.
func (s *Server) artifactSave(r *http.Request, actor *tools.Actor, o artifacts.PutOpts, body artifactPutBody) (artifacts.Version, error) {
	if body.isBundle() {
		if body.hasShorthand() {
			return artifacts.Version{}, inputError("send files, or content, not both")
		}
		if err := s.bundleOpts(r, actor, &o, body); err != nil {
			return artifacts.Version{}, err
		}
		return s.artifacts.Put(r.Context(), o)
	}
	o.Mode, o.OneFile = artifacts.SaveReplace, true
	var in artifacts.FileInput
	if body.FileName != "" {
		in.Path = path.Base(body.FileName)
	}
	if body.FromPath != "" {
		dir, err := s.runDir(r, actor, "from_path")
		if err != nil {
			return artifacts.Version{}, err
		}
		o.WorkingDir, in.FromPath = dir, body.FromPath
	} else {
		var err error
		if in.Data, err = fileData(body.Content, body.ContentBase64); err != nil {
			return artifacts.Version{}, err
		}
	}
	o.Files = []artifacts.FileInput{in}
	return s.artifacts.Put(r.Context(), o)
}

// bundleOpts fills the save options of a bundle save.
func (s *Server) bundleOpts(r *http.Request, actor *tools.Actor, o *artifacts.PutOpts, body artifactPutBody) error {
	switch body.Mode {
	case "", string(artifacts.SavePatch), string(artifacts.SaveReplace):
		o.Mode = artifacts.SaveMode(body.Mode)
	default:
		return &artifacts.InvalidError{Fields: []artifacts.FieldError{{Field: "mode", Message: "must be patch or replace"}}}
	}
	o.Remove, o.FromDir = body.Remove, body.FromDir
	needDir := body.FromDir != ""
	for i, f := range body.Files {
		field := "files[" + strconv.Itoa(i) + "]"
		in := artifacts.FileInput{Path: f.Path}
		switch {
		case f.FromPath != "":
			needDir = true
			in.FromPath = f.FromPath
			if in.Path == "" {
				in.Path = path.Base(f.FromPath)
			}
		case f.Path == "":
			return &artifacts.InvalidError{Fields: []artifacts.FieldError{{Field: field + ".path", Message: "is required"}}}
		default:
			var err error
			if in.Data, err = fileData(f.Content, f.ContentBase64); err != nil {
				return &artifacts.InvalidError{Fields: []artifacts.FieldError{{Field: field + ".content_base64", Message: "is not valid base64"}}}
			}
		}
		o.Files = append(o.Files, in)
	}
	if needDir {
		what := "from_path"
		if body.FromDir != "" {
			what = "from_dir"
		}
		dir, err := s.runDir(r, actor, what)
		if err != nil {
			return err
		}
		o.WorkingDir = dir
	}
	return nil
}

// fileData reads the text, or the base64 bytes, of a file body.
func fileData(content, b64 string) ([]byte, error) {
	if b64 == "" {
		return []byte(content), nil
	}
	data, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, inputError("content_base64 is not valid base64")
	}
	return data, nil
}

func (s *Server) handleArtifactEdit(w http.ResponseWriter, r *http.Request) {
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	var body struct {
		Base    int                  `json:"base"`
		BaseRev *int                 `json:"base_rev"`
		Path    string               `json:"path"`
		Note    string               `json:"note"`
		Edits   []artifacts.TextEdit `json:"edits"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, artifactBodyCap)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	origin, err := s.artifacts.OriginFor(r.Context(), artifactActor(r), "", "")
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	v, err := s.artifacts.Edit(r.Context(), artifacts.EditOpts{Workspace: a.Workspace, ArtifactID: a.ID, Base: body.Base,
		BaseRev: body.BaseRev, Path: body.Path, Note: body.Note, Edits: body.Edits, Origin: origin})
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	out, err := s.artifacts.Get(r.Context(), a.ID)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"artifact": out, "version": v})
}

// handleArtifactFill saves the data file of a report. A job run that finds
// no report learns who makes it.
func (s *Server) handleArtifactFill(w http.ResponseWriter, r *http.Request) {
	actor := artifactActor(r)
	a, ok := s.reportFor(w, r, actor)
	if !ok {
		return
	}
	var body struct {
		Data json.RawMessage `json:"data"`
		Note string          `json:"note"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, artifactBodyCap)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	origin, err := s.artifacts.OriginFor(r.Context(), actor, "", "")
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	v, err := s.artifacts.Fill(r.Context(), artifacts.FillOpts{ID: a.ID, Data: body.Data, Note: body.Note, Origin: origin})
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	out, err := s.artifacts.Get(r.Context(), a.ID)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"artifact": out, "version": v})
}

// reportFor resolves {id} for a fill. A job run that names a report that
// does not exist gets the agent that can make it.
func (s *Server) reportFor(w http.ResponseWriter, r *http.Request, actor *tools.Actor) (artifacts.Artifact, bool) {
	ref := r.PathValue("id")
	if actor == nil || actor.Kind != runs.KindJob || strings.HasPrefix(ref, "art_") {
		return s.artifactFor(w, r)
	}
	ws, ok := s.artifactWorkspace(w, r, r.URL.Query().Get("workspace"))
	if !ok {
		return artifacts.Artifact{}, false
	}
	a, _, err := s.resolveName(r.Context(), actor, ws, ref)
	if err == nil {
		err = s.checkReach(r.Context(), actor, a)
	}
	if errors.Is(err, artifacts.ErrNotFound) {
		msg := "report " + ref + " does not exist; ask the user to make it"
		if row, jerr := s.ws.JobByID(r.Context(), actor.JobID); jerr == nil && row.OwnerName != "" {
			msg = "report " + ref + " does not exist; ask the user or agent " + row.OwnerName + " to make it"
		}
		writeErr(w, http.StatusNotFound, "not_found", msg)
		return a, false
	}
	if err != nil {
		writeArtifactErr(w, err)
		return a, false
	}
	return a, true
}

// handleArtifactRender fills a saved version of a report with other data and
// saves nothing. format is md or html.
func (s *Server) handleArtifactRender(w http.ResponseWriter, r *http.Request) {
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	n, ok := versionFor(w, r, a)
	if !ok {
		return
	}
	var body struct {
		Data   json.RawMessage `json:"data"`
		Format string          `json:"format"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, artifactBodyCap)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	format := cmp.Or(body.Format, string(artifacts.ExportMarkdown))
	if !slices.Contains([]string{string(artifacts.ExportMarkdown), string(artifacts.ExportHTML), renderEmail}, format) {
		writeErr(w, http.StatusBadRequest, "validation", "format must be md, html, or email")
		return
	}
	out, v, err := s.artifacts.RenderReport(r.Context(), artifacts.RenderOpts{ID: a.ID, Version: n, Data: body.Data})
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	content, subject := string(out.Markdown), out.Subject
	switch format {
	case string(artifacts.ExportHTML):
		f, err := s.artifacts.ExportSource(r.Context(), a, v.N, out.Markdown, artifacts.ExportHTML, nil)
		if err != nil {
			writeArtifactErr(w, err)
			return
		}
		content = string(f.Body)
	case renderEmail:
		m, err := s.renderMail(r, a, v.N, out)
		if err != nil {
			if !tryWriteArtifactErr(w, err) {
				writeEmailErr(w, err)
			}
			return
		}
		content, subject = m.Preview(), m.Subject
	}
	to := out.To
	if to == nil {
		to = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"format": format, "version": v.N, "subject": subject, "to": to,
		"no_data": out.NoData, "content": content})
}

// renderEmail is the render format of the whole mail of a report.
const renderEmail = "email"

// renderMail makes the mail of a report fill as a send by the caller would
// make it, in the style of the owner agent. It queues nothing.
func (s *Server) renderMail(r *http.Request, a artifacts.Artifact, n int, out artifacts.ReportOutput) (email.ArtifactMail, error) {
	b, err := s.artifacts.MailBody(r.Context(), a, n, out.Markdown, &out)
	if err != nil {
		return email.ArtifactMail{}, err
	}
	ws, err := s.ws.Resolve(r.Context(), a.Workspace)
	if err != nil {
		return email.ArtifactMail{}, err
	}
	actor, _ := tools.ActorFrom(r.Context())
	agent := s.artifacts.OwnerAgent(r.Context(), &a)
	return s.email.RenderArtifact(r.Context(), email.SendOpts{
		WorkspaceID: ws.ID, Agent: agent, FromName: s.senderName(r.Context(), ws, agent),
		RunID: actor.RunID, ConversationID: actor.Conversation, By: mailSender(actor),
		Artifact: &email.ArtifactRef{ID: a.ID, Version: n},
	}, b)
}

func (s *Server) handleArtifactFiles(w http.ResponseWriter, r *http.Request) {
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	n, ok := versionFor(w, r, a)
	if !ok {
		return
	}
	v, err := s.artifacts.Version(r.Context(), a.ID, n)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	files, err := s.artifacts.Files(r.Context(), a.ID, n)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": files, "entry": v.Entry, "manifest": v.Manifest})
}

func (s *Server) handleArtifactFile(w http.ResponseWriter, r *http.Request) {
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	n, ok := versionFor(w, r, a)
	if !ok {
		return
	}
	p := r.PathValue("path")
	rc, f, err := s.artifacts.OpenFile(r.Context(), a.ID, n, p)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	defer rc.Close()
	if artifactHeaders(w, r, `"`+f.SHA256+`"`, path.Base(p)) {
		return
	}
	w.Header().Set("Content-Type", f.MIME)
	w.Header().Set("Content-Length", strconv.FormatInt(f.SizeBytes, 10))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = io.Copy(w, rc) // the client went away
	}
}

// handleArtifactLink makes a content link for a viewer of the UI.
func (s *Server) handleArtifactLink(w http.ResponseWriter, r *http.Request) {
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	n, ok := versionFor(w, r, a)
	if !ok {
		return
	}
	l, err := s.artifacts.Link(r.Context(), a.ID, n, "ui", 0)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, l)
}

// contentLinks serves file p of the content link token, from /a/<token>/<p>.
// It sits outside the /v1 chain: the signed cap in the path is the
// credential, and a page loads its own files with relative URLs.
func (s *Server) contentLinks(w http.ResponseWriter, r *http.Request, token, p string) {
	if rest, ok := strings.CutPrefix(p, "data/"); ok {
		s.contentData(w, r, token, rest)
		return
	}
	if err := s.artifacts.ServeContent(w, r, token, p); err != nil {
		writeArtifactErr(w, err)
	}
}

// hostPage serves /h/<cap>/: the public host page of the content link token.
// It sits outside the /v1 chain, as /a/ does: the signed cap is the
// credential. The host page frames the page and speaks the bridge for it;
// its CSP allows only the bridge routes of the artifact of the cap.
func (s *Server) hostPage(w http.ResponseWriter, r *http.Request, token string) {
	err := s.artifacts.ServeHost(w, r, token, artifacts.HostPageOptions{
		Bridge: "/v1/artifacts/{id}/bridge",
	})
	if err != nil {
		writeArtifactErr(w, err)
	}
}

// contentData serves data/<name>/<path> of a content link: the index of a
// dataset, or one of its Parquet files with range reads. The page runs in an
// opaque origin, so the answer allows any origin and exposes the range headers.
func (s *Server) contentData(w http.ResponseWriter, r *http.Request, token, rest string) {
	name, p, ok := strings.Cut(rest, "/")
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Expose-Headers", "Content-Range, Accept-Ranges, Content-Length, ETag")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	if !ok || name == "" || p == "" {
		writeErr(w, http.StatusNotFound, "not_found", artifacts.ErrNotFound.Error())
		return
	}
	rs, f, err := s.artifacts.OpenDataLink(r.Context(), token, name, p)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	defer rs.Close()
	h.Set("ETag", `"`+f.SHA256+`"`)
	h.Set("Accept-Ranges", "bytes")
	if p == artifacts.IndexPath {
		h.Set("Content-Type", "application/json")
		h.Set("Cache-Control", "no-cache")
	} else {
		h.Set("Content-Type", "application/vnd.apache.parquet")
		h.Set("Cache-Control", "private, max-age=31536000, immutable")
	}
	http.ServeContent(w, r, "", time.Time{}, rs)
}

// handleElementsAsset serves /_t/<lib>@<major>/<file> from the embedded
// trebi-elements builds. It sits outside the /v1 chain, as /a/ does.
func (s *Server) handleElementsAsset(w http.ResponseWriter, r *http.Request, rest string) {
	key, name, _ := strings.Cut(rest, "/")
	err := s.elements.Serve(w, r, key, name)
	switch {
	case err == nil:
	case errors.Is(err, elements.ErrNotFound):
		w.Header().Set("Access-Control-Allow-Origin", "*")
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
	default:
		s.log.Warn("elements.serve", "path", r.URL.Path, "err", err)
	}
}

// contentPreflight answers the CORS preflight of a read from a page. It
// carries no data, so it needs no token.
func contentPreflight(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
	h.Set("Access-Control-Allow-Headers", "Range, If-None-Match, If-Range")
	h.Set("Access-Control-Max-Age", "86400")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleArtifactGet(w http.ResponseWriter, r *http.Request) {
	if a, ok := s.artifactFor(w, r); ok {
		writeJSON(w, http.StatusOK, a)
	}
}

func (s *Server) handleArtifactPatch(w http.ResponseWriter, r *http.Request) {
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	var p artifacts.Patch
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	var rev int64
	if m := strings.Trim(strings.TrimSpace(r.Header.Get("If-Match")), `"`); m != "" {
		var err error
		if rev, err = strconv.ParseInt(m, 10, 64); err != nil {
			writeErr(w, http.StatusBadRequest, "validation", "If-Match must be the artifact revision")
			return
		}
	}
	out, err := s.artifacts.Update(r.Context(), a.ID, p, rev)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleArtifactDelete(w http.ResponseWriter, r *http.Request) {
	if rejectAnyAgentScope(w, r) {
		return
	}
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	if !confirmed(r) {
		writeConfirmRequired(w, s.artifactDeleteText(r.Context(), a, r.PathValue("id")))
		return
	}
	if err := s.stopShareBeforeDelete(r.Context(), a.ID); err != nil {
		writeShareErr(w, err)
		return
	}
	if err := s.artifacts.Delete(r.Context(), a.ID); err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": a.ID})
}

// artifactDeleteText names what a delete removes. The text needs the artifact,
// so the handler asks and not the confirm gate. An app also loses its install
// folders and its data.
func (s *Server) artifactDeleteText(ctx context.Context, a artifacts.Artifact, ref string) string {
	what := "deletes artifact " + ref + " and every version of it"
	if s.apps == nil {
		return what
	}
	if app, err := s.apps.Get(ctx, a.ID); err == nil {
		what += "; it also stops app " + app.Name + " and deletes all of its data"
	}
	return what
}

func (s *Server) handleArtifactVersions(w http.ResponseWriter, r *http.Request) {
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	list, err := s.artifacts.Versions(r.Context(), a.ID)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

func (s *Server) handleArtifactVersion(w http.ResponseWriter, r *http.Request) {
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	n, ok := versionFor(w, r, a)
	if !ok {
		return
	}
	v, err := s.artifacts.Version(r.Context(), a.ID, n)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleArtifactContent(w http.ResponseWriter, r *http.Request) {
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	n, ok := versionFor(w, r, a)
	if !ok {
		return
	}
	rc, f, v, err := s.artifacts.Open(r.Context(), a.ID, n)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	defer rc.Close()
	h := w.Header()
	etag := `"` + f.SHA256 + `"`
	if artifactHeaders(w, r, etag, v.FileName) {
		return
	}
	h.Set("Content-Type", f.MIME)
	h.Set("Content-Length", strconv.FormatInt(f.SizeBytes, 10))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = io.Copy(w, rc) // the client went away
	}
}

// artifactHeaders sets the D19 headers. It answers 304 and returns true
// when the client has etag.
func artifactHeaders(w http.ResponseWriter, r *http.Request, etag, fileName string) bool {
	h := w.Header()
	h.Set("ETag", etag)
	h.Set("Content-Security-Policy", core.ContentCSP("", false, false))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, max-age=0, must-revalidate")
	if r.URL.Query().Get("download") == "1" {
		h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": fileName}))
	}
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return true
	}
	return false
}

func (s *Server) handleArtifactPin(w http.ResponseWriter, r *http.Request) {
	if a := artifactActor(r); a != nil && a.RunID != "" {
		writeForbidden(w, "a run cannot pin a version")
		return
	}
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	n, ok := versionFor(w, r, a)
	if !ok {
		return
	}
	on := r.Method == http.MethodPost
	if err := s.artifacts.Pin(r.Context(), a.ID, n, on); err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"artifact_id": a.ID, "n": n, "pinned": on})
}

func (s *Server) handleArtifactDeliveries(w http.ResponseWriter, r *http.Request) {
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	list, err := s.artifacts.Deliveries(r.Context(), a.ID)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

func (s *Server) handleArtifactAsk(w http.ResponseWriter, r *http.Request) {
	if rejectAnyRunToken(w, r, "ask the chat of an artifact") {
		return
	}
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	var body struct {
		Text      string `json:"text"`
		Version   int    `json:"version"`
		Selection string `json:"selection"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	res, err := s.artifacts.Ask(r.Context(), artifacts.AskOpts{ID: a.ID, Version: body.Version, Text: body.Text, Selection: body.Selection})
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, res)
}

func (s *Server) handleArtifactChat(w http.ResponseWriter, r *http.Request) {
	if rejectAnyRunToken(w, r, "use the chat of an artifact") {
		return
	}
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	var body struct {
		Version int `json:"version"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	res, err := s.artifacts.Chat(r.Context(), a.ID, body.Version)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleArtifactComments(w http.ResponseWriter, r *http.Request) {
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	f := artifacts.CommentFilter{State: artifacts.CommentState(q.Get("state"))}
	if v := q.Get("version"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeErr(w, http.StatusBadRequest, "validation", "version must be a number from 1")
			return
		}
		f.Version = n
	}
	list, err := s.artifacts.Comments(r.Context(), a.ID, f)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

func (s *Server) handleArtifactCommentAdd(w http.ResponseWriter, r *http.Request) {
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	var body struct {
		Text     string           `json:"text"`
		Version  int              `json:"version"`
		ParentID string           `json:"parent_id"`
		Anchor   artifacts.Anchor `json:"anchor"`
		Send     bool             `json:"send"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	c, err := s.artifacts.AddComment(r.Context(), artifactActor(r), artifacts.CommentOpts{
		ID: a.ID, Version: body.Version, ParentID: body.ParentID, Anchor: body.Anchor, Text: body.Text, Send: body.Send,
	})
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, c)
}

func (s *Server) handleArtifactCommentUpdate(w http.ResponseWriter, r *http.Request) {
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	var p artifacts.CommentPatch
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	var rev int64
	if m := strings.Trim(strings.TrimSpace(r.Header.Get("If-Match")), `"`); m != "" {
		var err error
		if rev, err = strconv.ParseInt(m, 10, 64); err != nil {
			writeErr(w, http.StatusBadRequest, "validation", "If-Match must be the comment revision")
			return
		}
	}
	c, err := s.artifacts.UpdateComment(r.Context(), a.ID, r.PathValue("cid"), p, rev)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) handleArtifactCommentDelete(w http.ResponseWriter, r *http.Request) {
	if rejectAnyAgentScope(w, r) {
		return
	}
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	cid := r.PathValue("cid")
	if err := s.artifacts.DeleteComment(r.Context(), a.ID, cid); err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": cid})
}

// handleArtifactExport answers with the file. The doc viewer sends the
// pictures of its element blocks in images.
func (s *Server) handleArtifactExport(w http.ResponseWriter, r *http.Request) {
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	n, ok := versionFor(w, r, a)
	if !ok {
		return
	}
	var body struct {
		Format string                          `json:"format"`
		Images map[string]artifacts.BlockImage `json:"images"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, artifactBodyCap)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	f, err := s.artifacts.Export(r.Context(), artifacts.ExportOpts{
		ID: a.ID, Version: n, Format: artifacts.ExportFormat(body.Format), Images: body.Images,
	})
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", f.MIME)
	h.Set("Content-Length", strconv.Itoa(len(f.Body)))
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": f.Name}))
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(f.Body) // the client went away
}

func (s *Server) handleRunArtifacts(w http.ResponseWriter, r *http.Request) {
	run, err := s.runs.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "not_found", "run not found")
		return
	}
	if a := artifactActor(r); a != nil && a.WorkspaceID != "" && a.WorkspaceID != run.Workspace {
		writeErr(w, http.StatusNotFound, "not_found", "run not found")
		return
	}
	list, err := s.artifacts.ByRun(r.Context(), run.ID)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	reach, ok := s.listReach(w, r)
	if !ok {
		return
	}
	if reach != nil {
		list = slices.DeleteFunc(list, func(ref artifacts.VersionRef) bool {
			a, err := s.artifacts.Get(r.Context(), ref.ArtifactID)
			return err != nil || !reach.Allows(a)
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

// handleArtifactSend sends an email draft (C3): through the native channel
// for from: trebi, else through the send or draft operation of the
// mailbox connection.
func (s *Server) handleArtifactSend(w http.ResponseWriter, r *http.Request) {
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	n, ok := versionFor(w, r, a)
	if !ok {
		return
	}
	var body struct {
		Mode string `json:"mode"` // send | draft
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if body.Mode == "" {
		body.Mode = "send"
	}
	if body.Mode != "send" && body.Mode != "draft" {
		writeErr(w, http.StatusBadRequest, "validation", "mode must be send or draft")
		return
	}
	if a.Kind != artifacts.KindEmail {
		writeArtifactErr(w, &artifacts.InvalidError{Fields: []artifacts.FieldError{{Field: "kind",
			Message: "only an email draft can be sent; use trebi email send --artifact for a report"}}})
		return
	}
	data, _, v, err := s.artifacts.Read(r.Context(), a.ID, n)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	d, errs := artifacts.ParseDraft(data)
	if len(errs) > 0 {
		writeArtifactErr(w, &artifacts.InvalidError{Fields: errs})
		return
	}
	actor := artifactActor(r)
	byUser := actor == nil || actor.Kind == tools.ActorMobile
	ref := &email.ArtifactRef{ID: a.ID, Version: v.N}
	if d.From == artifacts.FromTrebi {
		s.sendDraftNative(w, r, a, d, ref, byUser)
		return
	}
	s.sendDraftConnection(w, r, a, d, ref, byUser, body.Mode)
}

// sendDraftConnection sends or saves a draft through the mailbox connection of d.From.
func (s *Server) sendDraftConnection(w http.ResponseWriter, r *http.Request, a artifacts.Artifact, d artifacts.Draft, ref *email.ArtifactRef, byUser bool, mode string) {
	draft := email.Draft{To: d.To, Cc: d.Cc, Subject: d.Subject, InReplyTo: d.InReplyTo, Text: d.Body}
	if actor := artifactActor(r); actor != nil && !byUser {
		draft.Trace = email.Trace{Sender: mailSender(*actor), RunID: actor.RunID, ConversationID: actor.Conversation, Artifact: ref}
	}
	mimeBytes, msgID, err := s.email.BuildMIME(draft)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	c := connectors.CallOpts{Workspace: a.Workspace, Connection: d.From, Operation: mode,
		Input: map[string]any{"mime_base64": base64.StdEncoding.EncodeToString(mimeBytes)}, Agent: !byUser}
	if actor := artifactActor(r); actor != nil {
		c.RunID = actor.RunID
	}
	res, err := s.operations().Call(r.Context(), c)
	if errors.Is(err, connectors.ErrOperationOff) && mode == "send" {
		writeErr(w, http.StatusConflict, "operation_off",
			"Sending from this account is off. Turn it on in the connection settings, or save it to your drafts.")
		return
	}
	if err != nil {
		writeOperationErr(w, s, err)
		return
	}
	out := map[string]any{"via": "connection", "connection": d.From, "mode": mode, "result": res}
	if mode == "send" {
		var sent struct {
			MessageID string `json:"message_id"`
		}
		_ = json.Unmarshal(res.Output, &sent) // a program that prints no id keeps the minted one
		rowID, err := s.email.RecordSent(r.Context(), email.SentByConnector{WorkspaceID: a.Workspace,
			MessageID: cmp.Or(sent.MessageID, msgID), InReplyTo: d.InReplyTo, To: append(slices.Clone(d.To), d.Cc...),
			Subject: d.Subject, RunID: c.RunID, Artifact: ref})
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
		out["email_id"] = rowID
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) sendDraftNative(w http.ResponseWriter, r *http.Request, a artifacts.Artifact, d artifacts.Draft, ref *email.ArtifactRef, byUser bool) {
	ws, ok := s.findWorkspace(r.Context(), w, a.Workspace)
	if !ok {
		return
	}
	if s.email.Configured() {
		if _, err := s.email.EnsureAddress(r.Context(), ws.ID, ws.Handle); err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", err.Error())
			return
		}
	}
	// The native channel has no Cc header; Cc joins To.
	to := append(slices.Clone(d.To), d.Cc...)
	// A person sends with no gate. A run sends under the gate of its sender.
	var verdict contacts.Verdict
	var policy contacts.Policy
	if !byUser {
		var ok bool
		if policy, verdict, ok = s.gateSend(r.Context(), w, ws, *artifactActor(r), to); !ok {
			return
		}
	}
	opts := email.SendOpts{WorkspaceID: ws.ID, To: to, Subject: d.Subject,
		InReplyTo: d.InReplyTo, Artifact: ref, Hold: holdReason(verdict), HoldAgent: policy.Agent}
	if actor := artifactActor(r); actor != nil {
		opts.RunID, opts.ConversationID = actor.RunID, actor.Conversation
		if !byUser {
			opts.By = mailSender(*actor)
		}
	}
	if a.OwnerKind == artifacts.OwnerAgent {
		if row, err := s.ws.JobByID(r.Context(), a.OwnerID); err == nil {
			opts.Agent = row.Name
			opts.FromName = opts.Agent
		}
	}
	q, err := s.email.Send(r.Context(), opts)
	if err != nil {
		writeEmailErr(w, err)
		return
	}
	if verdict.Decision == contacts.DecisionHold {
		s.holdSend(r.Context(), w, ws, *artifactActor(r), q.OutboxID, verdict)
		return
	}
	row, err := s.outbox.SendNow(r.Context(), q.OutboxID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"via": "trebi", "message_id": q.MessageID, "outbox_id": row.ID,
		"status": row.Status, "sent": row.Status == outbox.StatusSent})
}

// artContinuer reaches the conversations of the artifact chat. It moves
// no channel pointer, except the UI pointer of a sent message.
type artContinuer struct{ s *Server }

func (c artContinuer) ConversationExists(ctx context.Context, convID string) bool {
	_, err := c.s.conv.Get(ctx, convID)
	return err == nil
}

func (c artContinuer) NewConversation(ctx context.Context, workspace, operatorID, title string) (string, error) {
	conv, err := c.s.conv.Create(ctx, conversations.CreateOpts{Workspace: workspace, OperatorID: operatorID, Title: title,
		OriginChannel: conversations.ChannelUI})
	if err != nil {
		return "", err
	}
	return conv.ID, nil
}

func (c artContinuer) AppendSystem(ctx context.Context, convID, text string) error {
	return c.s.conv.AppendSystem(ctx, convID, text)
}

func (c artContinuer) SendToConversation(ctx context.Context, workspace, convID, text string) error {
	_, err := c.s.conv.Send(ctx, convID, conversations.SendOpts{Text: text,
		Address: conversations.Address{Connector: conversations.ChannelUI, Room: workspace}})
	return err
}

// personOnly refuses every agent caller: a run, a job, and the assistant.
// A paired phone is a person.
func personOnly(w http.ResponseWriter, r *http.Request, msg string) bool {
	if a := artifactActor(r); a != nil && a.Kind != tools.ActorMobile {
		writeForbidden(w, msg)
		return true
	}
	return false
}

// artifactSmallBody is the size of a small control request.
const artifactSmallBody = 1 << 20

// bridgeBodyCap is the size of one bridge request. A write can carry a mail with files.
const bridgeBodyCap = 16 << 20

// writeBridgeErr writes an artifact error, else the error of an operation. A
// refusal of a viewer, by a share or by the private network, is 403 with the
// code of the refusal.
func (s *Server) writeBridgeErr(w http.ResponseWriter, err error) {
	var refused *artifacts.ShareRefusedError
	switch {
	case errors.As(err, &refused):
		writeErr(w, http.StatusForbidden, refused.Code, refused.Message)
	case !tryWriteArtifactErr(w, err):
		writeOperationErr(w, s, err)
	}
}

// handleArtifactBridge answers the hello and the requests of the host shell
// of a page. The content link in the body is the credential for the page.
func (s *Server) handleArtifactBridge(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") == "null" {
		writeForbidden(w, "a sandboxed page has no origin")
		return
	}
	if rejectAnyRunToken(w, r, "open the page bridge") {
		return
	}
	var body artifacts.BridgeCall
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, bridgeBodyCap)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if (body.Hello == nil) == (body.Request == nil) {
		writeErr(w, http.StatusBadRequest, "validation", "send one of hello and request")
		return
	}
	b := s.artifacts.Bridge(s.operations(), s.artModel)
	var out any
	var err error
	if body.Hello != nil {
		out, err = b.Hello(r.Context(), r.PathValue("id"), body)
	} else {
		out, err = b.Call(r.Context(), r.PathValue("id"), body)
	}
	if err != nil {
		s.writeBridgeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleArtifactBridgeConfirm answers the decision of the person for a write
// that waits. A denial is a 200 with the decision; the host sends the error
// frame to the page.
func (s *Server) handleArtifactBridgeConfirm(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") == "null" {
		writeForbidden(w, "a sandboxed page has no origin")
		return
	}
	if rejectAnyRunToken(w, r, "confirm a page write") {
		return
	}
	var body artifacts.ConfirmCall
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, artifactSmallBody)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	res, err := s.artifacts.Bridge(s.operations(), s.artModel).Confirm(r.Context(), r.PathValue("id"), body)
	switch {
	case errors.Is(err, artifacts.ErrDenied):
		writeJSON(w, http.StatusOK, artifacts.ConfirmDenied{Decision: artifacts.DecisionDeny})
	case err != nil:
		s.writeBridgeErr(w, err)
	default:
		writeJSON(w, http.StatusOK, res)
	}
}

// handleArtifactRecords lists the documents that the page of an artifact
// keeps. A person or an agent of the workspace reads them; no write route
// exists, because a page writes through the bridge.
func (s *Server) handleArtifactRecords(w http.ResponseWriter, r *http.Request) {
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	o := artifacts.RecordListOpts{Collection: q.Get("collection"), After: q.Get("after")}
	if q.Has("viewer") {
		v := q.Get("viewer")
		o.Viewer = &v
	}
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			writeErr(w, http.StatusBadRequest, "validation", "limit must be a positive number")
			return
		}
		o.Limit = n
	}
	items, next, err := s.artifacts.RecordList(r.Context(), a.ID, o)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_after": next})
}

func (s *Server) handleArtifactAccess(w http.ResponseWriter, r *http.Request) {
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	items, err := s.artifacts.Access(r.Context(), a.ID)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleArtifactAccessDecide(w http.ResponseWriter, r *http.Request) {
	if personOnly(w, r, "only a person can allow an artifact to use a connection") {
		return
	}
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	var body struct {
		Decision   string            `json:"decision"` // allow | deny
		Operations []artifacts.OpRef `json:"operations"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	if body.Decision != "allow" && body.Decision != "deny" {
		writeErr(w, http.StatusBadRequest, "validation", "decision must be allow or deny")
		return
	}
	items, err := s.artifacts.DecideAccess(r.Context(), a.ID, artifacts.DecideAccessOpts{
		Allow: body.Decision == "allow", Ops: body.Operations, By: artifacts.OriginUser})
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleArtifactAccessSet(w http.ResponseWriter, r *http.Request) {
	if personOnly(w, r, "only a person can change the access of an artifact") {
		return
	}
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	var body struct {
		Connection string `json:"connection"`
		Operation  string `json:"operation"`
		State      string `json:"state"`
		Mode       string `json:"mode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Connection == "" || body.Operation == "" {
		writeErr(w, http.StatusBadRequest, "validation", "connection and operation are required")
		return
	}
	g, err := s.artifacts.SetAccess(r.Context(), a.ID, artifacts.SetAccessOpts{
		Connection: body.Connection, Operation: body.Operation, State: body.State, Mode: body.Mode, By: artifacts.OriginUser})
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, g)
}

// handleArtifactRefresh refreshes the datasets of an artifact: the one that
// the body names, else all datasets that have a source.
func (s *Server) handleArtifactRefresh(w http.ResponseWriter, r *http.Request) {
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	var body struct {
		Dataset string            `json:"dataset"`
		Inputs  map[string]string `json:"inputs"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	actor, agent := artifacts.OriginUser, false
	if act := artifactActor(r); act != nil && act.Kind != tools.ActorMobile {
		agent, actor = true, cmp.Or(act.Job, act.Kind)
	}
	items, err := s.artifacts.Refresh(r.Context(), artifacts.RefreshOpts{ID: a.ID, Dataset: body.Dataset,
		Inputs: body.Inputs, Reason: artifacts.ReasonRefresh, Actor: actor, Agent: agent})
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleArtifactDatasets(w http.ResponseWriter, r *http.Request) {
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	items, err := s.artifacts.Datasets(r.Context(), a.ID)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// numQuery reads a whole number of the query, at least floor. A missing key
// gives 0. It writes the error and returns false for any other value.
func numQuery(w http.ResponseWriter, r *http.Request, key string, floor int) (int, bool) {
	raw := r.URL.Query().Get(key)
	if raw == "" {
		return 0, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < floor {
		writeErr(w, http.StatusBadRequest, "validation", fmt.Sprintf("%s must be a number of %d or more", key, floor))
		return 0, false
	}
	return n, true
}

func (s *Server) handleArtifactDataset(w http.ResponseWriter, r *http.Request) {
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	n, ok := numQuery(w, r, "version", 1)
	if !ok {
		return
	}
	idx, err := s.artifacts.DatasetIndex(r.Context(), a.ID, r.PathValue("name"), n)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, idx)
}

func (s *Server) handleArtifactDatasetRows(w http.ResponseWriter, r *http.Request) {
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	o := artifacts.RowsOpts{}
	if o.Version, ok = numQuery(w, r, "version", 1); !ok {
		return
	}
	if o.Offset, ok = numQuery(w, r, "offset", 0); !ok {
		return
	}
	if o.Limit, ok = numQuery(w, r, "limit", 1); !ok {
		return
	}
	q := r.URL.Query()
	if raw := q.Get("columns"); raw != "" {
		o.Columns = strings.Split(raw, ",")
	}
	page, err := s.artifacts.DatasetRows(r.Context(), a.ID, r.PathValue("name"), o)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) handleArtifactDatasetVersions(w http.ResponseWriter, r *http.Request) {
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	items, err := s.artifacts.DatasetVersions(r.Context(), a.ID, r.PathValue("name"), parseLimit(r))
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleArtifactDatasetAppend(w http.ResponseWriter, r *http.Request) {
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	var body struct {
		Columns []string   `json:"columns"`
		Rows    [][]string `json:"rows"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, bridgeBodyCap)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	actor := artifacts.OriginUser
	if act := artifactActor(r); act != nil && act.Kind != tools.ActorMobile {
		actor = cmp.Or(act.Job, act.Kind)
	}
	dv, err := s.artifacts.Append(r.Context(), artifacts.AppendOpts{ID: a.ID, Dataset: r.PathValue("name"),
		Columns: body.Columns, Rows: body.Rows, Actor: actor})
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, dv)
}

// handleArtifactSchedule sets (PUT) or removes (DELETE) the scheduled send.
// Only a person sets it, because the delivery skips the recipient check.
func (s *Server) handleArtifactSchedule(w http.ResponseWriter, r *http.Request) {
	if personOnly(w, r, "only a person can schedule an artifact") {
		return
	}
	a, ok := s.artifactFor(w, r)
	if !ok {
		return
	}
	var o artifacts.ScheduleOpts
	if r.Method == http.MethodPut {
		var body struct {
			Schedule string             `json:"schedule"`
			Timezone string             `json:"timezone"`
			Deliver  *artifacts.Deliver `json:"deliver"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || strings.TrimSpace(body.Schedule) == "" {
			writeErr(w, http.StatusBadRequest, "validation", "schedule is required, such as \"@every 24h\" or \"0 9 * * 1\"")
			return
		}
		o = artifacts.ScheduleOpts{Spec: strings.TrimSpace(body.Schedule), Timezone: body.Timezone, Deliver: body.Deliver}
	}
	out, err := s.artifacts.SetSchedule(r.Context(), a.ID, o)
	if err != nil {
		writeArtifactErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
