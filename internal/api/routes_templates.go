package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/templates"
	"github.com/trebi-ai/trebi/internal/workspaces"
	"gopkg.in/yaml.v3"
)

func (s *Server) routeTemplates(mux *http.ServeMux) {
	for _, r := range []struct {
		pattern string
		handler http.HandlerFunc
	}{
		{"GET /v1/templates", s.handleTemplatesList},
		{"POST /v1/templates", s.handleTemplateCreate},
		{"GET /v1/templates/catalog", s.handleTemplateCatalog},
		{"POST /v1/templates/sources/check", s.handleTemplateCheck},
		{"GET /v1/templates/sources/check/{id}", s.handleTemplateCheckGet},
		{"POST /v1/templates/import", s.handleTemplateImport},
		{"POST /v1/templates/check-updates", s.handleTemplateCheckUpdates},
		{"GET /v1/templates/{name}", s.handleTemplateGet},
		{"PUT /v1/templates/{name}", s.handleTemplatePut},
		{"PATCH /v1/templates/{name}", s.handleTemplatePatch},
		{"DELETE /v1/templates/{name}", s.handleTemplateDelete},
		{"POST /v1/templates/{name}/copy", s.handleTemplateCopy},
		{"GET /v1/templates/{name}/export", s.handleTemplateExport},
		{"POST /v1/templates/{name}/export", s.handleTemplateExportTo},
		{"GET /v1/templates/{name}/update", s.handleTemplateUpdatePreview},
		{"POST /v1/templates/{name}/update", s.handleTemplateUpdateApply},
		{"POST /v1/templates/{name}/jobs", s.handleTemplateJobAdd},
		{"PUT /v1/templates/{name}/jobs/{job}", s.handleTemplateJobPut},
		{"PATCH /v1/templates/{name}/jobs/{job}", s.handleTemplateJobPatch},
		{"DELETE /v1/templates/{name}/jobs/{job}", s.handleTemplateJobDelete},
	} {
		mux.HandleFunc(r.pattern, r.handler)
	}
}

// writeTemplateErr maps the errors of the templates service.
func writeTemplateErr(w http.ResponseWriter, err error) {
	switch {
	case writeSourceErr(w, err), writeTemplateCheckErr(w, err), writeTemplateInputErr(w, err), writeTemplateStateErr(w, err):
	default:
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

// writeTemplateCheckErr writes the errors of field, bundle, and check results.
func writeTemplateCheckErr(w http.ResponseWriter, err error) bool {
	var bundle *templates.BundleError
	var failed *templates.CheckFailedError
	var clash *templates.ConflictError
	var ve *connectors.ValidationError
	switch {
	case errors.As(err, &ve):
		writeErrDetails(w, http.StatusBadRequest, "validation", err.Error(), map[string]any{"fields": ve.Fields})
	case errors.As(err, &bundle):
		writeErrDetails(w, http.StatusUnprocessableEntity, "validation", err.Error(), map[string]any{"results": []templates.CheckResult{bundle.Result()}})
	case errors.As(err, &failed):
		writeErrDetails(w, http.StatusUnprocessableEntity, "validation", err.Error(), map[string]any{"results": failed.Results})
	case errors.Is(err, templates.ErrCheckExpired):
		writeErr(w, http.StatusNotFound, "not_found", "The check expired. Check the template again.")
	case errors.Is(err, templates.ErrTooLarge):
		writeErr(w, http.StatusRequestEntityTooLarge, "too_large", err.Error())
	case errors.As(err, &clash):
		writeErrDetails(w, http.StatusConflict, "conflict", err.Error(), map[string]any{"conflict": clash.Conflict})
	default:
		return false
	}
	return true
}

// writeTemplateInputErr writes the errors of a bad request.
func writeTemplateInputErr(w http.ResponseWriter, err error) bool {
	var secret *templates.SecretInFileError
	switch {
	case errors.Is(err, templates.ErrNoUpdate):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, templates.ErrBuiltIn):
		writeErrDetails(w, http.StatusConflict, "conflict", "This template comes with Trebi. Use it directly.", map[string]any{"built_in": true})
	case errors.Is(err, templates.ErrCatalogUnavailable):
		writeErr(w, http.StatusBadGateway, "upstream", err.Error())
	case errors.Is(err, templates.ErrBadRequest), errors.Is(err, templates.ErrBadScope), errors.Is(err, templates.ErrNotInstalled):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	case errors.As(err, &secret):
		writeErrDetails(w, http.StatusUnprocessableEntity, "validation", err.Error(), map[string]any{"path": secret.Path})
	case errors.Is(err, templates.ErrBadVersion):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	case errors.Is(err, templates.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not_found", "template not found")
	default:
		return false
	}
	return true
}

// writeTemplateStateErr writes the errors of the state of a template.
func writeTemplateStateErr(w http.ResponseWriter, err error) bool {
	var inv *templates.InvalidError
	switch {
	case errors.Is(err, templates.ErrExists):
		writeErr(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, templates.ErrReadOnly):
		writeReadOnlyTemplate(w)
	case errors.Is(err, templates.ErrPrecondition), errors.Is(err, workspaces.ErrPrecondition):
		writeErr(w, http.StatusPreconditionFailed, "precondition_failed", err.Error())
	case errors.As(err, &inv):
		writeErrDetails(w, http.StatusBadRequest, "validation", err.Error(), map[string]any{"issues": inv.Issues})
	case errors.Is(err, templates.ErrBadName), errors.Is(err, templates.ErrBadPath), errors.Is(err, templates.ErrBadSource):
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
	default:
		return false
	}
	return true
}

func writeReadOnlyTemplate(w http.ResponseWriter) {
	writeErrDetails(w, http.StatusConflict, "conflict", "the template is read-only; copy it to change it", map[string]any{"read_only": true})
}

// templateScope reads ?workspace= and ?scope= of a template call.
func (s *Server) templateScope(r *http.Request) (workspaceID string, source templates.Source) {
	q := r.URL.Query()
	return s.workspaceID(r.Context(), q.Get("workspace")), templates.Source(strings.TrimSpace(q.Get("scope")))
}

// findTemplate resolves the template that a call names: the narrowest one,
// or the one in ?scope=. A template with errors in its files still returns,
// with its issues. A write needs a template that is not read-only.
func (s *Server) findTemplate(w http.ResponseWriter, r *http.Request, write bool) (*templates.Template, bool) {
	if write && rejectAnyAgentScope(w, r) {
		return nil, false
	}
	wsID, source := s.templateScope(r)
	return s.lookupTemplate(w, r, wsID, source, write)
}

func (s *Server) lookupTemplate(w http.ResponseWriter, r *http.Request, wsID string, source templates.Source, write bool) (*templates.Template, bool) {
	if source == templates.SourceWorkspace && wsID == "" {
		writeErr(w, http.StatusBadRequest, "validation", "scope workspace needs a workspace")
		return nil, false
	}
	var t *templates.Template
	var err error
	if source == "" {
		t, err = s.ws.Templates().Resolve(r.Context(), wsID, r.PathValue("name"))
	} else {
		t, err = s.ws.Templates().Get(r.Context(), wsID, source, r.PathValue("name"))
	}
	var inv *templates.InvalidError
	if err != nil && (!errors.As(err, &inv) || t == nil) {
		writeTemplateErr(w, err)
		return nil, false
	}
	if write && t.ReadOnly {
		writeReadOnlyTemplate(w)
		return nil, false
	}
	return t, true
}

func targetOf(t *templates.Template) templates.Target {
	return templates.Target{Source: t.Source, WorkspaceID: t.WorkspaceID, Name: t.Name}
}

// templateView is the wire form of a template. The list form drops the
// texts.
func (s *Server) templateView(r *http.Request, t *templates.Template, full bool) map[string]any {
	b, _ := json.Marshal(t.View())
	out := map[string]any{}
	_ = json.Unmarshal(b, &out)
	if !full {
		delete(out, "instructions")
		delete(out, "markdown")
		if jobs, ok := out["jobs"].([]any); ok {
			for _, j := range jobs {
				if m, ok := j.(map[string]any); ok {
					delete(m, "prompt")
					delete(m, "steps")
				}
			}
		}
	}
	out["publish_version"] = t.PublishVersion()
	if users, err := s.ws.TemplateUsers(r.Context(), t.ID); err == nil {
		out["used_by"] = users
	}
	return out
}

func (s *Server) templateReply(w http.ResponseWriter, r *http.Request, code int, t *templates.Template) {
	setETagHash(w, t.Hash)
	writeJSON(w, code, s.templateView(r, t, true))
}

func (s *Server) handleTemplatesList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	list, err := s.ws.Templates().List(r.Context(), templates.ListOpts{
		WorkspaceID: s.workspaceID(r.Context(), q.Get("workspace")),
		Source:      templates.Source(strings.TrimSpace(q.Get("source"))),
		Q:           q.Get("q"),
	})
	if err != nil {
		writeTemplateErr(w, err)
		return
	}
	out := make([]map[string]any, 0, len(list))
	for _, t := range list {
		out = append(out, s.templateView(r, t, false))
	}
	writeJSON(w, http.StatusOK, map[string]any{"templates": out})
}

func (s *Server) handleTemplateGet(w http.ResponseWriter, r *http.Request) {
	t, ok := s.findTemplate(w, r, false)
	if !ok {
		return
	}
	s.templateReply(w, r, http.StatusOK, t)
}

type templateCreateRequest struct {
	Scope       string `json:"scope"`
	Workspace   string `json:"workspace"`
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Content     string `json:"content"`
}

func (s *Server) handleTemplateCreate(w http.ResponseWriter, r *http.Request) {
	if rejectAnyAgentScope(w, r) {
		return
	}
	var body templateCreateRequest
	if !decodeBody(w, r, &body) {
		return
	}
	src, wsID, ok := s.userTemplateScope(w, r, body.Scope, body.Workspace)
	if !ok {
		return
	}
	t, err := s.ws.Templates().Create(r.Context(), templates.CreateOpts{
		Source: src, WorkspaceID: wsID, Name: body.Name, Title: body.Title, Description: body.Description, Content: body.Content,
	})
	if err != nil {
		writeTemplateErr(w, err)
		return
	}
	s.templateReply(w, r, http.StatusCreated, t)
}

// userTemplateScope reads the scope and workspace of a template that the
// user can own: workspace or global.
func (s *Server) userTemplateScope(w http.ResponseWriter, r *http.Request, scope, workspace string) (templates.Source, string, bool) {
	wsID := s.workspaceID(r.Context(), workspace)
	switch templates.Source(scope) {
	case templates.SourceWorkspace:
		if wsID == "" {
			writeErr(w, http.StatusBadRequest, "validation", "scope workspace needs a workspace")
			return "", "", false
		}
		return templates.SourceWorkspace, wsID, true
	case templates.SourceGlobal:
		return templates.SourceGlobal, "", true
	}
	writeErr(w, http.StatusBadRequest, "validation", "scope must be workspace or global")
	return "", "", false
}

type templatePutRequest struct {
	Content *string            `json:"content"`
	Jobs    map[string]*string `json:"jobs"`
	Confirm bool               `json:"confirm"`
}

// handleTemplatePut saves TEMPLATE.md and many JOB.md files in one step.
func (s *Server) handleTemplatePut(w http.ResponseWriter, r *http.Request) {
	t, ok := s.findTemplate(w, r, true)
	if !ok {
		return
	}
	var body templatePutRequest
	if !decodeBody(w, r, &body) {
		return
	}
	var gone []string
	for name, text := range body.Jobs {
		if text == nil && t.JobNamed(name) != nil {
			gone = append(gone, name)
		}
	}
	slices.Sort(gone)
	if len(gone) > 0 && !body.Confirm && !confirmed(r) {
		s.writeJobsConfirm(w, r, t, gone)
		return
	}
	saved, err := s.ws.Templates().Save(r.Context(), targetOf(t), templates.SaveOpts{Content: body.Content, Jobs: body.Jobs, IfMatch: ifMatchHeader(r)})
	s.afterTemplateWrite(w, r, saved, err, http.StatusOK)
}

// afterTemplateWrite follows a change of a template and answers with it.
func (s *Server) afterTemplateWrite(w http.ResponseWriter, r *http.Request, t *templates.Template, err error, code int) {
	if err != nil {
		writeTemplateErr(w, err)
		return
	}
	if err := s.ws.TemplateChanged(r.Context(), t.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	s.templateReply(w, r, code, t)
}

// writeJobsConfirm asks for confirm before a template drops jobs. It lists
// the jobs that become unlinked copies.
func (s *Server) writeJobsConfirm(w http.ResponseWriter, r *http.Request, t *templates.Template, gone []string) {
	var unlinked []string
	if users, err := s.ws.TemplateUsers(r.Context(), t.ID); err == nil {
		for _, row := range users.Jobs {
			if _, name, _ := strings.Cut(row.TemplateRef, "/"); slices.Contains(gone, name) {
				unlinked = append(unlinked, row.WorkspaceID+":"+row.Name)
			}
		}
	}
	writeErrDetails(w, http.StatusBadRequest, "validation",
		fmt.Sprintf("this call removes job %s from template %s; %d linked jobs become unlinked copies; repeat it with confirm=1 once the user agrees",
			strings.Join(gone, ", "), t.Name, len(unlinked)),
		map[string]any{"confirm_required": true, "unlinked_jobs": unlinked})
}

// templatePatchKeys are the keys of PATCH /v1/templates/{name}.
var templatePatchKeys = []string{"title", "description", "agent_description", "icon", "tags", "inputs", "defaults", "memory", "instructions"} //nolint:gochecknoglobals // static key list

func (s *Server) handleTemplatePatch(w http.ResponseWriter, r *http.Request) {
	t, ok := s.findTemplate(w, r, true)
	if !ok {
		return
	}
	var body map[string]any
	if !decodeBody(w, r, &body) {
		return
	}
	opts := templates.PatchOpts{Fields: map[string]any{}, IfMatch: ifMatchHeader(r)}
	for k, v := range body {
		switch {
		case k == "instructions":
			text, isStr := v.(string)
			if !isStr {
				writeErr(w, http.StatusBadRequest, "validation", "instructions must be a string")
				return
			}
			opts.Instructions = &text
		case slices.Contains(templatePatchKeys, k):
			opts.Fields[k] = v
		default:
			writeErr(w, http.StatusBadRequest, "validation", fmt.Sprintf("unknown field %q; use one of %s", k, strings.Join(templatePatchKeys, ", ")))
			return
		}
	}
	saved, err := s.ws.Templates().Patch(r.Context(), targetOf(t), opts)
	s.afterTemplateWrite(w, r, saved, err, http.StatusOK)
}

func (s *Server) handleTemplateDelete(w http.ResponseWriter, r *http.Request) {
	if rejectAnyAgentScope(w, r) {
		return
	}
	t, ok := s.findTemplate(w, r, false)
	if !ok {
		return
	}
	if t.ReadOnly && t.Source != templates.SourceInstalled {
		writeReadOnlyTemplate(w)
		return
	}
	if !confirmed(r) {
		users, _ := s.ws.TemplateUsers(r.Context(), t.ID)
		msg := "this call deletes template " + t.Name + " and its folder"
		if t.Source == templates.SourceInstalled {
			msg = "this call uninstalls template " + t.Name + " and removes its files"
		}
		if users != nil {
			msg += fmt.Sprintf("; %d agents and %d jobs use it and become unlinked copies", len(users.Agents), len(users.Jobs))
		}
		writeErrDetails(w, http.StatusBadRequest, "validation", msg+"; repeat it with confirm=1 once the user agrees",
			map[string]any{"confirm_required": true, "used_by": users})
		return
	}
	if err := s.ws.TemplateDeleted(r.Context(), t.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	if err := s.ws.Templates().Delete(r.Context(), targetOf(t)); err != nil {
		writeTemplateErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type templateCopyRequest struct {
	To        string `json:"to"`
	Workspace string `json:"workspace"`
	NewName   string `json:"new_name"`
}

func (s *Server) handleTemplateCopy(w http.ResponseWriter, r *http.Request) {
	if rejectAnyAgentScope(w, r) {
		return
	}
	from, ok := s.findTemplate(w, r, false)
	if !ok {
		return
	}
	var body templateCopyRequest
	if !decodeBody(w, r, &body) {
		return
	}
	src, wsID, ok := s.userTemplateScope(w, r, body.To, body.Workspace)
	if !ok {
		return
	}
	t, err := s.ws.Templates().Copy(r.Context(), templates.CopyOpts{
		FromSource: from.Source, FromWorkspaceID: from.WorkspaceID, Name: from.Name,
		To: src, ToWorkspaceID: wsID, NewName: body.NewName,
	})
	if err != nil {
		writeTemplateErr(w, err)
		return
	}
	s.templateReply(w, r, http.StatusCreated, t)
}

// handleTemplateExport sends the bundle of a template as a download.
func (s *Server) handleTemplateExport(w http.ResponseWriter, r *http.Request) {
	t, ok := s.findTemplate(w, r, false)
	if !ok {
		return
	}
	data, m, err := s.ws.Templates().Export(r.Context(), targetOf(t), templates.ExportOpts{Version: r.URL.Query().Get("version")})
	if err != nil {
		writeTemplateErr(w, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/gzip")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": m.Name + "-" + m.Version + ".trebi-template"}))
	_, _ = w.Write(data)
}

type templateExportRequest struct {
	Scope     string `json:"scope"`
	Workspace string `json:"workspace"`
	Path      string `json:"path"`
	Version   string `json:"version"`
}

// handleTemplateExportTo writes the bundle of a template into a workspace.
func (s *Server) handleTemplateExportTo(w http.ResponseWriter, r *http.Request) {
	if rejectAnyAgentScope(w, r) {
		return
	}
	var body templateExportRequest
	if !decodeBody(w, r, &body) {
		return
	}
	wsID := s.workspaceID(r.Context(), body.Workspace)
	if wsID == "" || strings.TrimSpace(body.Path) == "" {
		writeErr(w, http.StatusBadRequest, "validation", "workspace and path are required")
		return
	}
	t, ok := s.lookupTemplate(w, r, wsID, templates.Source(strings.TrimSpace(body.Scope)), false)
	if !ok {
		return
	}
	res, err := s.ws.Templates().ExportTo(r.Context(), targetOf(t), templates.ExportOpts{Version: body.Version}, wsID, body.Path)
	if err != nil {
		writeTemplateErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

type templateJobAddRequest struct {
	Name              string `json:"name"`
	Title             string `json:"title"`
	Description       string `json:"description"`
	Prompt            string `json:"prompt"`
	SuggestedTriggers []any  `json:"suggested_triggers"`
	Steps             any    `json:"steps"`
	Outputs           any    `json:"outputs"`
	OnFail            string `json:"on_fail"`
	Harness           any    `json:"harness"`
	Connectors        any    `json:"connectors"`
	Skills            any    `json:"skills"`
	Memory            any    `json:"memory"`
}

// jobFile writes the JOB.md text of a template job.
func (b templateJobAddRequest) jobFile() (string, error) {
	fm := struct {
		Title             string `yaml:"title,omitempty"`
		Description       string `yaml:"description,omitempty"`
		SuggestedTriggers []any  `yaml:"suggested_triggers,omitempty"`
		Steps             any    `yaml:"steps,omitempty"`
		Outputs           any    `yaml:"outputs,omitempty"`
		OnFail            string `yaml:"on_fail,omitempty"`
		Harness           any    `yaml:"harness,omitempty"`
		Connectors        any    `yaml:"connectors,omitempty"`
		Skills            any    `yaml:"skills,omitempty"`
		Memory            any    `yaml:"memory,omitempty"`
	}{b.Title, b.Description, b.SuggestedTriggers, b.Steps, b.Outputs, b.OnFail, b.Harness, b.Connectors, b.Skills, b.Memory}
	data, err := yaml.Marshal(fm)
	if err != nil {
		return "", err
	}
	return "---\n" + string(data) + "---\n\n" + strings.TrimSpace(b.Prompt) + "\n", nil
}

func (s *Server) handleTemplateJobAdd(w http.ResponseWriter, r *http.Request) {
	t, ok := s.findTemplate(w, r, true)
	if !ok {
		return
	}
	var body templateJobAddRequest
	if !decodeBody(w, r, &body) {
		return
	}
	if err := templates.ValidName(body.Name); err != nil {
		writeTemplateErr(w, err)
		return
	}
	if strings.TrimSpace(body.Prompt) == "" && body.Steps == nil {
		writeErr(w, http.StatusBadRequest, "validation", "prompt or steps is required")
		return
	}
	if t.JobNamed(body.Name) != nil {
		writeErr(w, http.StatusConflict, "conflict", "template job exists")
		return
	}
	text, err := body.jobFile()
	if err != nil {
		writeErr(w, http.StatusBadRequest, "validation", err.Error())
		return
	}
	saved, err := s.ws.Templates().Save(r.Context(), targetOf(t), templates.SaveOpts{Jobs: map[string]*string{body.Name: &text}, IfMatch: ifMatchHeader(r)})
	s.afterTemplateWrite(w, r, saved, err, http.StatusCreated)
}

type templateJobPutRequest struct {
	Content string `json:"content"`
}

func (s *Server) handleTemplateJobPut(w http.ResponseWriter, r *http.Request) {
	t, ok := s.findTemplate(w, r, true)
	if !ok {
		return
	}
	var body templateJobPutRequest
	if !decodeBody(w, r, &body) {
		return
	}
	if strings.TrimSpace(body.Content) == "" {
		writeErr(w, http.StatusBadRequest, "validation", "content is required")
		return
	}
	text := body.Content
	saved, err := s.ws.Templates().Save(r.Context(), targetOf(t), templates.SaveOpts{Jobs: map[string]*string{r.PathValue("job"): &text}, IfMatch: ifMatchHeader(r)})
	s.afterTemplateWrite(w, r, saved, err, http.StatusOK)
}

// templateJobPatchKeys are the keys of PATCH /v1/templates/{name}/jobs/{job}.
var templateJobPatchKeys = []string{"title", "description", "suggested_triggers", "steps", "outputs", "on_fail", "harness", "connectors", "skills", "memory", "prompt"} //nolint:gochecknoglobals // static key list

func (s *Server) handleTemplateJobPatch(w http.ResponseWriter, r *http.Request) {
	t, ok := s.findTemplate(w, r, true)
	if !ok {
		return
	}
	name := r.PathValue("job")
	if t.JobNamed(name) == nil {
		writeErr(w, http.StatusNotFound, "not_found", "template job not found")
		return
	}
	var body map[string]any
	if !decodeBody(w, r, &body) {
		return
	}
	opts := templates.JobPatchOpts{Fields: map[string]any{}, IfMatch: ifMatchHeader(r)}
	for k, v := range body {
		switch {
		case k == "prompt":
			text, isStr := v.(string)
			if !isStr {
				writeErr(w, http.StatusBadRequest, "validation", "prompt must be a string")
				return
			}
			opts.Prompt = &text
		case slices.Contains(templateJobPatchKeys, k):
			opts.Fields[k] = v
		default:
			writeErr(w, http.StatusBadRequest, "validation", fmt.Sprintf("unknown field %q; use one of %s", k, strings.Join(templateJobPatchKeys, ", ")))
			return
		}
	}
	saved, err := s.ws.Templates().PatchJob(r.Context(), targetOf(t), name, opts)
	s.afterTemplateWrite(w, r, saved, err, http.StatusOK)
}

func (s *Server) handleTemplateJobDelete(w http.ResponseWriter, r *http.Request) {
	t, ok := s.findTemplate(w, r, true)
	if !ok {
		return
	}
	name := r.PathValue("job")
	if t.JobNamed(name) == nil {
		writeErr(w, http.StatusNotFound, "not_found", "template job not found")
		return
	}
	if !confirmed(r) {
		s.writeJobsConfirm(w, r, t, []string{name})
		return
	}
	saved, err := s.ws.Templates().Save(r.Context(), targetOf(t), templates.SaveOpts{Jobs: map[string]*string{name: nil}, IfMatch: ifMatchHeader(r)})
	if err != nil {
		writeTemplateErr(w, err)
		return
	}
	s.afterTemplateWrite(w, r, saved, nil, http.StatusOK)
}

// linkState names how a job or an agent relates to a template.
func linkState(j *job.Job) string {
	switch {
	case j == nil:
		return "own"
	case j.Link != nil:
		return "linked"
	case j.UnlinkedFrom != nil:
		return "unlinked"
	}
	return "own"
}

// templateFileScope jails a write to the folder of a template that the user
// owns. A change syncs the template and follows it.
func (s *Server) templateFileScope(w http.ResponseWriter, r *http.Request) (fileScope, bool) {
	t, ok := s.findTemplate(w, r, true)
	if !ok {
		return fileScope{}, false
	}
	return fileScope{
		root: t.Dir, noun: "template " + t.Name,
		emit: func(ctx context.Context, _, _ string) { _ = s.ws.TemplateChanged(ctx, t.ID) },
	}, true
}

func (s *Server) handleTemplateFilesList(w http.ResponseWriter, r *http.Request) {
	t, ok := s.findTemplate(w, r, false)
	if !ok {
		return
	}
	if t.Dir != "" {
		s.filesList(fileScope{root: t.Dir}, w, r)
		return
	}
	fsys, err := s.ws.Templates().Files(r.Context(), targetOf(t))
	if err != nil {
		writeTemplateErr(w, err)
		return
	}
	prefix := strings.Trim(r.URL.Query().Get("prefix"), "/")
	items := []map[string]any{}
	_ = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasPrefix(p, prefix) {
			return err
		}
		if info, e := d.Info(); e == nil {
			items = append(items, map[string]any{"path": p, "size_bytes": info.Size()})
		}
		return nil
	})
	writeJSON(w, http.StatusOK, map[string]any{"files": items, "truncated": false})
}

func (s *Server) handleTemplateFilesGet(w http.ResponseWriter, r *http.Request) {
	t, ok := s.findTemplate(w, r, false)
	if !ok {
		return
	}
	if t.Dir != "" {
		s.filesGet(fileScope{root: t.Dir}, w, r)
		return
	}
	fsys, err := s.ws.Templates().Files(r.Context(), targetOf(t))
	if err != nil {
		writeTemplateErr(w, err)
		return
	}
	rel := r.PathValue("path")
	data, err := fs.ReadFile(fsys, path.Clean(rel))
	if err != nil || !fs.ValidPath(path.Clean(rel)) {
		writeErr(w, http.StatusNotFound, "not_found", "file not found")
		return
	}
	w.Header().Set("Content-Type", contentTypeFor(rel))
	_, _ = w.Write(data)
}

// handleTemplateFilesPut writes one file through the templates service, so
// the check of TEMPLATE.md and JOB.md runs.
func (s *Server) handleTemplateFilesPut(w http.ResponseWriter, r *http.Request) {
	t, ok := s.findTemplate(w, r, true)
	if !ok {
		return
	}
	rel := r.PathValue("path")
	if !s.requireIfMatch(w, r, t.Dir, rel) {
		return
	}
	data, ok := s.readFileBody(w, r)
	if !ok {
		return
	}
	if r.URL.Query().Get("encoding") == "base64" {
		decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(data)))
		if err != nil {
			writeErr(w, http.StatusBadRequest, "validation", "body is not valid base64: "+err.Error())
			return
		}
		data = decoded
	}
	_, statErr := s.files.Stat(r.Context(), t.Dir, rel)
	saved, err := s.ws.Templates().Write(r.Context(), targetOf(t), rel, data, "")
	if err != nil {
		writeTemplateErr(w, err)
		return
	}
	if err := s.ws.TemplateChanged(r.Context(), saved.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	info, err := s.files.Stat(r.Context(), t.Dir, rel)
	if err != nil {
		writeFilesErr(w, err)
		return
	}
	setETagHash(w, info.Hash)
	code, created := http.StatusOK, statErr != nil
	if created {
		code = http.StatusCreated
	}
	writeJSON(w, code, map[string]any{"path": info.Path, "hash": info.Hash, "size_bytes": info.SizeBytes, "created": created})
}

func (s *Server) handleTemplateFilesDelete(w http.ResponseWriter, r *http.Request) {
	t, ok := s.findTemplate(w, r, true)
	if !ok {
		return
	}
	rel := r.PathValue("path")
	if !s.requireIfMatch(w, r, t.Dir, rel) {
		return
	}
	saved, err := s.ws.Templates().Remove(r.Context(), targetOf(t), rel)
	if err != nil {
		writeTemplateErr(w, err)
		return
	}
	if err := s.ws.TemplateChanged(r.Context(), saved.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": rel})
}

type templateCheckRequest struct {
	URL       string `json:"url"`
	Path      string `json:"path"`
	Catalog   string `json:"catalog"`
	Version   string `json:"version"`
	Workspace string `json:"workspace"`
}

// handleTemplateCheck checks a link, a workspace file, a catalog template, or
// the bytes of a file in the body. It starts nothing and writes only the staging folder.
func (s *Server) handleTemplateCheck(w http.ResponseWriter, r *http.Request) {
	if rejectAnyAgentScope(w, r) {
		return
	}
	var req templates.CheckRequest
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt == "application/json" {
		var body templateCheckRequest
		if !decodeBody(w, r, &body) {
			return
		}
		req = templates.CheckRequest{
			URL: strings.TrimSpace(body.URL), Path: strings.TrimSpace(body.Path), WorkspaceID: s.workspaceID(r.Context(), body.Workspace),
			Catalog: strings.TrimSpace(body.Catalog), Version: strings.TrimSpace(body.Version),
		}
	} else {
		data, err := io.ReadAll(io.LimitReader(r.Body, templates.BundleLimits.Archive+1))
		switch {
		case err != nil:
			writeErr(w, http.StatusBadRequest, "validation", err.Error())
			return
		case int64(len(data)) > templates.BundleLimits.Archive:
			writeTemplateErr(w, fmt.Errorf("%w: the file is larger than %d MiB", templates.ErrTooLarge, templates.BundleLimits.Archive>>20))
			return
		}
		q := r.URL.Query()
		req = templates.CheckRequest{Data: append([]byte{}, data...), FileName: path.Base(q.Get("filename")), WorkspaceID: s.workspaceID(r.Context(), q.Get("workspace"))}
		if req.FileName == "." || req.FileName == "/" {
			req.FileName = ""
		}
	}
	chk, err := s.ws.Templates().CheckSource(r.Context(), req)
	if err != nil {
		writeTemplateErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, chk)
}

func (s *Server) handleTemplateCheckGet(w http.ResponseWriter, r *http.Request) {
	chk, err := s.ws.Templates().GetCheck(r.Context(), r.PathValue("id"))
	if err != nil {
		writeTemplateErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, chk)
}

type templateImportRequest struct {
	Source struct {
		CheckID string `json:"check_id"`
		URL     string `json:"url"`
		Catalog string `json:"catalog"`
		Version string `json:"version"`
	} `json:"source"`
	Scope     string `json:"scope"`
	Workspace string `json:"workspace"`
	Name      string `json:"name"`
}

// handleTemplateImport installs a template that a check or a link names.
func (s *Server) handleTemplateImport(w http.ResponseWriter, r *http.Request) {
	if rejectAnyAgentScope(w, r) {
		return
	}
	var body templateImportRequest
	if !decodeBody(w, r, &body) {
		return
	}
	scope := templates.Source(strings.TrimSpace(body.Scope))
	wsID := s.workspaceID(r.Context(), body.Workspace)
	if scope == templates.SourceGlobal {
		wsID = ""
	}
	t, err := s.ws.Templates().Import(r.Context(), templates.ImportOpts{
		CheckID: strings.TrimSpace(body.Source.CheckID), URL: strings.TrimSpace(body.Source.URL), Scope: scope, WorkspaceID: wsID, Name: strings.TrimSpace(body.Name),
		Catalog: strings.TrimSpace(body.Source.Catalog), Version: strings.TrimSpace(body.Source.Version),
	})
	if err != nil {
		writeTemplateErr(w, err)
		return
	}
	s.templateReply(w, r, http.StatusCreated, t)
}

// handleTemplateCatalog searches the public template catalog. With no
// network it lists the official templates of the build.
func (s *Server) handleTemplateCatalog(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var tags []string
	for _, v := range q["tag"] {
		for t := range strings.SplitSeq(v, ",") {
			if t = strings.TrimSpace(t); t != "" {
				tags = append(tags, t)
			}
		}
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	featured, _ := strconv.ParseBool(q.Get("featured"))
	worksWith, _ := strconv.ParseBool(q.Get("works_with"))
	res, err := s.ws.Templates().Search(r.Context(), templates.SearchOpts{
		WorkspaceID: s.workspaceID(r.Context(), q.Get("workspace")), Q: strings.TrimSpace(q.Get("q")), Publisher: strings.TrimSpace(q.Get("publisher")),
		Tags: tags, Featured: featured, WorksWith: worksWith, Limit: limit, Cursor: strings.TrimSpace(q.Get("cursor")),
	})
	if err != nil {
		writeTemplateErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

type templateCheckUpdatesRequest struct {
	Name      string `json:"name"`
	Workspace string `json:"workspace"`
}

// handleTemplateCheckUpdates looks for new versions now. An empty name checks
// each install. A name checks one install: the workspace install, or the one
// for all workspaces when no workspace is given.
func (s *Server) handleTemplateCheckUpdates(w http.ResponseWriter, r *http.Request) {
	if rejectAnyAgentScope(w, r) {
		return
	}
	var body templateCheckUpdatesRequest
	if !decodeBody(w, r, &body) {
		return
	}
	res, err := s.ws.Templates().CheckUpdates(r.Context(), templates.Target{
		Source: templates.SourceInstalled, WorkspaceID: s.workspaceID(r.Context(), body.Workspace), Name: strings.TrimSpace(body.Name),
	})
	if err != nil {
		writeTemplateErr(w, err)
		return
	}
	if res == nil {
		res = []templates.UpdateResult{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"updates": res})
}

// installTarget is the installed template that an update call names.
func (s *Server) installTarget(r *http.Request, workspace string) templates.Target {
	return templates.Target{Source: templates.SourceInstalled, WorkspaceID: s.workspaceID(r.Context(), workspace), Name: r.PathValue("name")}
}

// handleTemplateUpdatePreview stages the pending version and lists what it
// changes. It changes nothing else.
func (s *Server) handleTemplateUpdatePreview(w http.ResponseWriter, r *http.Request) {
	if rejectAnyAgentScope(w, r) {
		return
	}
	u, err := s.ws.TemplateUpdatePreview(r.Context(), s.installTarget(r, r.URL.Query().Get("workspace")))
	if err != nil {
		writeTemplateErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

type templateUpdateRequest struct {
	CheckID   string                       `json:"check_id"`
	Workspace string                       `json:"workspace"`
	Values    map[string]map[string]string `json:"values"`
}

// handleTemplateUpdateApply installs the version of a preview. Values are the
// input values for each agent, keyed <workspace_id>/<agent>.
func (s *Server) handleTemplateUpdateApply(w http.ResponseWriter, r *http.Request) {
	if rejectAnyAgentScope(w, r) {
		return
	}
	var body templateUpdateRequest
	if !decodeBody(w, r, &body) {
		return
	}
	if strings.TrimSpace(body.CheckID) == "" {
		writeErr(w, http.StatusBadRequest, "validation", "check_id is required: preview the update first")
		return
	}
	t, bad, err := s.ws.ApplyTemplateUpdate(r.Context(), s.installTarget(r, body.Workspace), strings.TrimSpace(body.CheckID), body.Values)
	if err != nil {
		if t != nil {
			writeErr(w, http.StatusInternalServerError, "internal", "the template updated, but Trebi could not follow the change: "+err.Error())
			return
		}
		writeTemplateErr(w, err)
		return
	}
	view := s.templateView(r, t, true)
	if bad == nil {
		bad = []workspaces.ValueError{}
	}
	view["value_errors"] = bad
	setETagHash(w, t.Hash)
	writeJSON(w, http.StatusOK, view)
}
