package tools

import (
	"errors"
	"fmt"
	"strings"

	"github.com/trebi-ai/trebi/internal/request"
)

// templateRef reads name, scope, and workspace of one template.
func (r *reader) templateRef() request.TemplateRef {
	return request.TemplateRef{Name: r.reqStr("name"), Scope: r.str("scope"), Workspace: r.str("workspace")}
}

// jobFiles reads the jobs map of template.set: a string sets the JOB.md of
// a job, null removes the job.
func (r *reader) jobFiles() map[string]*string {
	m := r.obj("jobs")
	if m == nil {
		return nil
	}
	out := make(map[string]*string, len(m))
	for k, v := range m {
		switch t := v.(type) {
		case nil:
			out[k] = nil
		case string:
			out[k] = &t
		default:
			r.fail(fmt.Errorf("input field %q must map job names to text or null", "jobs"))
			return nil
		}
	}
	return out
}

// templateActions are the actions of the template tool.
func templateActions() map[string]Action {
	return map[string]Action{
		"list":           act("GET /v1/templates", Input{"workspace": "ws1", "source": "official", "q": "sales"}, (*reader).templateList),
		"show":           act("GET /v1/templates/{name}", Input{"name": "sales-rep", "scope": "global"}, (*reader).templateShow),
		"create":         act("POST /v1/templates", Input{"scope": "workspace", "workspace": "ws1", "name": "sales-rep", "title": "Sales rep", "description": "Follows up leads.", "content": "---\ntitle: Sales rep\n---\n\nFollow up leads.\n"}, (*reader).templateCreate),
		"copy":           act("POST /v1/templates/{name}/copy", Input{"name": "sales-rep", "scope": "official", "workspace": "ws1", "to": "workspace", "new_name": "my-sales-rep"}, (*reader).templateCopy),
		"export":         act("POST /v1/templates/{name}/export", Input{"name": "sales-rep", "scope": "workspace", "workspace": "ws1", "path": "share/sales-rep.trebi-template", "version": "1.0.0"}, (*reader).templateExport),
		"search":         act("GET /v1/templates/catalog", Input{"q": "sales", "tag": "work", "publisher": "trebi", "featured": true, "works_with": true, "workspace": "ws1", "limit": float64(20), "cursor": "20"}, (*reader).templateSearch),
		"install":        act("POST /v1/templates/import", Input{"name": "sales-helper", "version": "1.2.0", "scope": "workspace", "workspace": "ws1", "as": "my-sales-helper"}, (*reader).templateInstall),
		"check":          actSamples("POST /v1/templates/sources/check", Input{"url": "https://github.com/acme/templates/tree/main/sales-rep"}, []Input{{"path": "share/sales-rep.trebi-template", "workspace": "ws1"}, {"catalog": "sales-helper", "version": "1.2.0", "workspace": "ws1"}}, (*reader).templateCheck),
		"check_get":      act("GET /v1/templates/sources/check/{id}", Input{"check_id": "chk_01j9z8x7q6"}, (*reader).templateCheckGet),
		"import":         actSamples("POST /v1/templates/import", Input{"check_id": "chk_01j9z8x7q6", "scope": "workspace", "workspace": "ws1", "name": "sales-rep"}, []Input{{"url": "https://github.com/acme/templates/tree/main/sales-rep", "scope": "global"}}, (*reader).templateImport),
		"check_updates":  act("POST /v1/templates/check-updates", Input{"name": "sales-rep", "workspace": "ws1"}, (*reader).templateCheckUpdates),
		"update_preview": act("GET /v1/templates/{name}/update", Input{"name": "sales-rep", "workspace": "ws1"}, (*reader).templateUpdatePreview),
		"update":         act("POST /v1/templates/{name}/update", Input{"name": "sales-rep", "workspace": "ws1", "check_id": "chk_01j9z8x7q6", "values": map[string]any{"ws1/cmo": map[string]any{"tone": "warm"}}}, (*reader).templateUpdate),
		"set":            act("PUT /v1/templates/{name}", Input{"name": "sales-rep", "workspace": "ws1", "content": "---\ntitle: Sales rep\n---\n\nFollow up leads.\n", "jobs": map[string]any{"weekly": "---\ntitle: Weekly\n---\n\nSend the report.\n", "old": nil}, "confirm": true}, (*reader).templateSet),
		"patch":          act("PATCH /v1/templates/{name}", Input{"name": "sales-rep", "workspace": "ws1", "title": "Sales rep"}, (*reader).templatePatch),
		"delete":         del("DELETE /v1/templates/{name}", Input{"name": "sales-rep", "scope": "workspace", "workspace": "ws1", "confirm": true}, (*reader).templateDelete),
		"job_add":        actSamples("POST /v1/templates/{name}/jobs", Input{"name": "sales-rep", "workspace": "ws1", "job": "weekly", "prompt": "Send the report.", "title": "Weekly", "description": "Weekly report.", "harness": "claude", "memory": true, "suggested_triggers": []any{map[string]any{"cron": "0 9 * * 1"}}}, []Input{{"name": "sales-rep", "workspace": "ws1", "job": "leads", "steps": []any{map[string]any{"id": "count", "run": "wc -l leads.csv", "outputs": map[string]any{"leads": map[string]any{"type": "integer"}}}}, "outputs": map[string]any{"leads": map[string]any{"type": "integer"}}, "on_fail": "agent"}}, (*reader).templateJobAdd),
		"job_patch":      actSamples("PATCH /v1/templates/{name}/jobs/{job}", Input{"name": "sales-rep", "workspace": "ws1", "job": "weekly", "harness": map[string]any{"name": "claude", "model": "opus"}, "memory": true}, []Input{{"name": "sales-rep", "workspace": "ws1", "job": "leads", "steps": []any{map[string]any{"id": "count", "run": "wc -l leads.csv"}}, "outputs": nil, "on_fail": "alert"}}, (*reader).templateJobPatch),
		"job_set":        act("PUT /v1/templates/{name}/jobs/{job}", Input{"name": "sales-rep", "workspace": "ws1", "job": "weekly", "content": "---\ntitle: Weekly\n---\n\nSend the report.\n"}, (*reader).templateJobSet),
		"job_delete":     del("DELETE /v1/templates/{name}/jobs/{job}", Input{"name": "sales-rep", "workspace": "ws1", "job": "weekly", "confirm": true}, (*reader).templateJobDelete),
	}
}

// templatePatchFields are the keys that template.patch changes.
var templatePatchFields = []string{ //nolint:gochecknoglobals // static field list, never mutated
	"title", "description", "agent_description", "icon", "tags", "inputs", "defaults", "memory", "instructions",
}

// templateJobPatchFields are the keys that template.job_patch changes.
var templateJobPatchFields = []string{ //nolint:gochecknoglobals // static field list, never mutated
	"title", "description", "suggested_triggers", "steps", "outputs", "on_fail", "harness", "connectors", "skills", "memory", "prompt",
}

// linkActions are the agent actions that link an agent to a template.
func agentLinkActions() map[string]Action {
	return map[string]Action{
		"tools": act("GET /v1/workspaces/{id}/agents/{agent}/tools", Input{"workspace": "ws1", "agent": "cmo"}, func(r *reader) request.HTTPRequest {
			v := r.strs("workspace", "agent", "name")
			if v[0] == "" {
				return r.missing("workspace")
			}
			agent := v[1]
			if agent == "" {
				agent = v[2]
			}
			if agent == "" {
				return r.missing("agent")
			}
			return request.BuildAgentTools(v[0], agent)
		}),
		"tool_add": act("POST /v1/workspaces/{id}/agents/{agent}/tools", Input{"workspace": "ws1", "agent": "cmo", "name": "ffmpeg", "from": "github:owner/repo"}, func(r *reader) request.HTTPRequest {
			v := r.strs("workspace", "agent", "name", "tool", "from")
			if v[0] == "" {
				return r.missing("workspace")
			}
			agent, tool := v[1], v[3]
			if agent == "" {
				agent = v[2]
			}
			if tool == "" && v[1] != "" {
				tool = v[2]
			}
			if agent == "" || tool == "" {
				return r.fail(fmt.Errorf("input fields %q and %q are required", "agent", "name"))
			}
			return request.BuildAgentToolAdd(v[0], agent, request.ToolAddBody{Name: tool, From: v[4]})
		}),
		"tool_remove": del("DELETE /v1/workspaces/{id}/agents/{agent}/tools/{name}", Input{"workspace": "ws1", "agent": "cmo", "name": "ffmpeg"}, func(r *reader) request.HTTPRequest {
			v := r.strs("workspace", "agent", "name", "tool")
			if v[0] == "" {
				return r.missing("workspace")
			}
			agent, tool := v[1], v[3]
			if agent == "" {
				agent = v[2]
			}
			if tool == "" && v[1] != "" {
				tool = v[2]
			}
			if agent == "" || tool == "" {
				return r.fail(fmt.Errorf("input fields %q and %q are required", "agent", "name"))
			}
			return request.BuildAgentToolRemove(v[0], agent, tool)
		}),
		"link":       act("POST /v1/workspaces/{id}/agents/{name}/link", Input{"workspace": "ws1", "name": "cmo", "ref": "sales-rep", "inputs": map[string]any{"company": "Acme"}, "title": "CMO", "description": "Growth plans.", "contacts": []any{"admins"}, "contacts_other": "ask", "move_to_notes": true}, (*reader).agentLink),
		"unlink":     act("POST /v1/workspaces/{id}/agents/{name}/unlink", Input{"workspace": "ws1", "name": "cmo"}, (*reader).agentUnlink),
		"relink":     act("POST /v1/workspaces/{id}/agents/{name}/relink", Input{"workspace": "ws1", "name": "cmo", "ref": "sales-rep", "move_to_notes": true, "jobs": true}, (*reader).agentRelink),
		"template":   act("GET /v1/workspaces/{id}/agents/{name}/template", Input{"workspace": "ws1", "name": "cmo"}, (*reader).agentTemplate),
		"set_inputs": act("PATCH /v1/workspaces/{id}/agents/{name}/template", Input{"workspace": "ws1", "name": "cmo", "inputs": map[string]any{"company": "Acme", "old": nil}}, (*reader).agentTemplateInputs),
	}
}

// jobLinkActions are the job actions that unlink or relink a job and read
// its template.
func jobLinkActions() map[string]Action {
	return map[string]Action{
		"unlink": act("POST /v1/jobs/{name}/unlink", Input{"name": "cmo/weekly", "workspace": "ws1"}, func(r *reader) request.HTTPRequest {
			return request.JobUnlink(r.reqStr("name"), r.str("workspace"))
		}),
		"relink": act("POST /v1/jobs/{name}/relink", Input{"name": "cmo/weekly", "workspace": "ws1", "ref": "sales-rep/weekly", "move_to_notes": true}, func(r *reader) request.HTTPRequest {
			v := r.head("name", "workspace", "ref")
			return request.JobRelink(v[0], v[1], r.flag("move_to_notes"), v[2])
		}),
		"template": act("GET /v1/jobs/{name}/template", Input{"name": "cmo/weekly", "workspace": "ws1"}, func(r *reader) request.HTTPRequest {
			return request.JobTemplate(r.reqStr("name"), r.str("workspace"))
		}),
	}
}

// templateList builds the list request.
func (r *reader) templateList() request.HTTPRequest {
	return request.TemplateList(r.str("workspace"), r.str("source"), r.str("q"))
}

// templateShow builds the show request.
func (r *reader) templateShow() request.HTTPRequest {
	return request.TemplateGet(r.templateRef())
}

// templateCreate builds the create request.
func (r *reader) templateCreate() request.HTTPRequest {
	v := r.strs("scope", "workspace", "name", "title", "description", "content")
	for i, field := range []string{"scope", "", "name"} {
		if field != "" && v[i] == "" {
			return r.missing(field)
		}
	}
	return request.TemplateCreate(request.TemplateNew{
		Scope: v[0], Workspace: v[1], Name: v[2], Title: v[3], Description: v[4], Content: v[5],
	})
}

// templateCopy builds the copy request.
func (r *reader) templateCopy() request.HTTPRequest {
	ref := r.templateRef()
	v := r.strs("to", "new_name")
	if v[0] == "" {
		return r.missing("to")
	}
	return request.TemplateCopy(ref, v[0], v[1])
}

// templateExport builds the export request. The bundle goes to path in the
// workspace.
func (r *reader) templateExport() request.HTTPRequest {
	v := r.head("name", "scope", "workspace")
	w := r.strs("path", "version")
	for i, field := range []string{"workspace", "path"} {
		if []string{v[2], w[0]}[i] == "" {
			return r.missing(field)
		}
	}
	return request.TemplateExportTo(request.TemplateRef{Name: v[0], Scope: v[1], Workspace: v[2]}, w[1], v[2], w[0])
}

// templateCheck builds the check request: a link, or a bundle file in a
// workspace.
func (r *reader) templateCheck() request.HTTPRequest {
	v := r.strs("url", "path", "workspace", "catalog", "version")
	given := 0
	for _, i := range []int{0, 1, 3} {
		if v[i] != "" {
			given++
		}
	}
	switch {
	case given > 1:
		return r.fail(fmt.Errorf("give one of %q, %q or %q", "url", "path", "catalog"))
	case v[0] != "":
		return request.TemplateCheckURL(v[0])
	case v[3] != "":
		return request.TemplateCheckCatalog(v[3], v[4], v[2])
	case v[1] == "" || v[2] == "":
		return r.fail(fmt.Errorf("give %q, %q, or %q with %q", "url", "catalog", "path", "workspace"))
	}
	return request.TemplateCheckPath(v[2], v[1])
}

// templateSearch builds the search request.
func (r *reader) templateSearch() request.HTTPRequest {
	v := r.strs("q", "tag", "publisher", "workspace", "cursor")
	o := request.TemplateSearchOpts{
		Q: v[0], Publisher: v[2], Workspace: v[3], Cursor: v[4], Limit: r.int("limit"), Featured: r.flag("featured"),
		WorksWith: r.flag("works_with"),
	}
	for t := range strings.SplitSeq(v[1], ",") {
		if t = strings.TrimSpace(t); t != "" {
			o.Tags = append(o.Tags, t)
		}
	}
	return request.TemplateSearch(o)
}

// templateInstall builds the install request: a catalog template, checked
// and installed in one call.
func (r *reader) templateInstall() request.HTTPRequest {
	return request.TemplateImport(request.TemplateImportOpts{
		Catalog: r.reqStr("name"), Scope: r.reqStr("scope"), Version: r.str("version"), Workspace: r.str("workspace"),
		Name: r.str("as"),
	})
}

// templateCheckGet builds the check_get request.
func (r *reader) templateCheckGet() request.HTTPRequest {
	return request.TemplateCheckGet(r.reqStr("check_id"))
}

// templateImport builds the import request. The source is a check or a link.
func (r *reader) templateImport() request.HTTPRequest {
	v := r.strs("check_id", "url", "scope", "workspace", "name")
	if (v[0] == "") == (v[1] == "") {
		return r.fail(fmt.Errorf("give %q or %q", "check_id", "url"))
	}
	if v[2] == "" {
		return r.missing("scope")
	}
	return request.TemplateImport(request.TemplateImportOpts{CheckID: v[0], URL: v[1], Scope: v[2], Workspace: v[3], Name: v[4]})
}

// templateCheckUpdates builds the check_updates request. Without a name it
// checks each install.
func (r *reader) templateCheckUpdates() request.HTTPRequest {
	return request.TemplateCheckUpdates(r.str("name"), r.str("workspace"))
}

// templateUpdatePreview builds the update_preview request.
func (r *reader) templateUpdatePreview() request.HTTPRequest {
	return request.TemplateUpdatePreview(r.reqStr("name"), r.str("workspace"))
}

// templateUpdate builds the update request. values maps <workspace_id>/<agent>
// to the input values of that agent.
func (r *reader) templateUpdate() request.HTTPRequest {
	v := r.head("name", "workspace")
	checkID := r.reqStr("check_id")
	raw := r.obj("values")
	values := map[string]map[string]string{}
	for agent, one := range raw {
		m, ok := one.(map[string]any)
		if !ok {
			return r.fail(fmt.Errorf("input field %q must map agents to objects of input values", "values"))
		}
		values[agent] = map[string]string{}
		for k, val := range m {
			text, ok := val.(string)
			if !ok {
				return r.fail(fmt.Errorf("input field %q must hold text values", "values"))
			}
			values[agent][k] = text
		}
	}
	return request.TemplateUpdateApply(v[0], v[1], checkID, values)
}

// templateSet builds the set request.
func (r *reader) templateSet() request.HTTPRequest {
	ref := r.templateRef()
	content := r.optStr("content")
	jobs := r.jobFiles()
	if content == nil && jobs == nil {
		return r.fail(fmt.Errorf("give %q, %q, or both", "content", "jobs"))
	}
	return request.TemplatePut(ref, request.TemplateSave{
		Content: content, Jobs: jobs, Confirm: r.flag("confirm"), IfMatch: r.str("if_match"),
	})
}

// templatePatch builds the patch request.
func (r *reader) templatePatch() request.HTTPRequest {
	ref := r.templateRef()
	fields := r.pick(templatePatchFields...)
	if len(fields) == 0 {
		return r.fail(fmt.Errorf("give at least one of %v", templatePatchFields))
	}
	return request.TemplatePatch(ref, fields, r.str("if_match"))
}

// templateDelete builds the delete request.
func (r *reader) templateDelete() request.HTTPRequest {
	return request.TemplateDelete(r.templateRef(), r.flag("confirm"))
}

// templateJobAdd builds the job_add request. A job has a prompt or steps.
func (r *reader) templateJobAdd() request.HTTPRequest {
	ref := r.templateRef()
	v := r.strs("job", "prompt", "title", "description", "harness", "if_match", "on_fail")
	steps := r.in["steps"]
	switch {
	case v[0] == "":
		return r.missing("job")
	case v[1] == "" && steps == nil:
		return r.fail(errors.New("give prompt or steps"))
	}
	j := request.TemplateJobSpec{Name: v[0], Prompt: v[1], Title: v[2], Description: v[3], Steps: steps, Outputs: r.in["outputs"], OnFail: v[6]}
	if v[4] != "" {
		j.Harness = v[4]
	}
	if raw, ok := r.in["suggested_triggers"]; ok && raw != nil {
		list, isList := raw.([]any)
		if !isList {
			return r.fail(fmt.Errorf("input field %q must be an array", "suggested_triggers"))
		}
		j.SuggestedTriggers = list
	}
	if m := r.optBool("memory"); m != nil {
		j.Memory = *m
	}
	return request.TemplateJobAdd(ref, j, v[5])
}

// templateJobPatch builds the job_patch request. A null field removes its key.
func (r *reader) templateJobPatch() request.HTTPRequest {
	ref := r.templateRef()
	job := r.reqStr("job")
	fields := map[string]any{}
	for _, k := range templateJobPatchFields {
		if v, ok := r.in[k]; ok {
			fields[k] = v
		}
	}
	if len(fields) == 0 {
		return r.fail(fmt.Errorf("give at least one of %v", templateJobPatchFields))
	}
	return request.TemplateJobPatch(ref, job, fields, r.str("if_match"))
}

// templateJobSet builds the job_set request.
func (r *reader) templateJobSet() request.HTTPRequest {
	return request.TemplateJobPut(r.templateRef(), r.reqStr("job"), r.reqStr("content"), r.str("if_match"))
}

// templateJobDelete builds the job_delete request.
func (r *reader) templateJobDelete() request.HTTPRequest {
	return request.TemplateJobDelete(r.templateRef(), r.reqStr("job"), r.flag("confirm"), r.str("if_match"))
}

// agentLink builds the link request.
func (r *reader) agentLink() request.HTTPRequest {
	return request.AgentLink(r.reqStr("workspace"), r.reqStr("name"), request.AgentLinkSpec{
		Ref: r.reqStr("ref"), Title: r.str("title"), Description: r.str("description"), ContactsOther: r.str("contacts_other"),
		Inputs: r.strMap("inputs"), Contacts: r.strList("contacts"), MoveToNotes: r.flag("move_to_notes"),
	})
}

// agentUnlink builds the unlink request.
func (r *reader) agentUnlink() request.HTTPRequest {
	return request.AgentUnlink(r.reqStr("workspace"), r.reqStr("name"))
}

// agentRelink builds the relink request.
func (r *reader) agentRelink() request.HTTPRequest {
	v := r.reqStrs("workspace", "name")
	ref := r.str("ref")
	move := r.flag("move_to_notes")
	jobs := r.optBool("jobs")
	return request.AgentRelink(v[0], v[1], ref, move, jobs == nil || *jobs)
}

// agentTemplate builds the template request.
func (r *reader) agentTemplate() request.HTTPRequest {
	return request.AgentTemplateGet(r.reqStr("workspace"), r.reqStr("name"))
}

// agentTemplateInputs builds the set_inputs request.
func (r *reader) agentTemplateInputs() request.HTTPRequest {
	v := r.reqStrs("workspace", "name")
	m := r.obj("inputs")
	if len(m) == 0 {
		return r.missing("inputs")
	}
	inputs := make(map[string]*string, len(m))
	for k, raw := range m {
		switch t := raw.(type) {
		case nil:
			inputs[k] = nil
		case string:
			inputs[k] = &t
		default:
			return r.fail(fmt.Errorf("input field %q must map keys to text or null", "inputs"))
		}
	}
	return request.AgentTemplateInputs(v[0], v[1], inputs, r.str("if_match"))
}
