package tools

import (
	"fmt"
	"strings"

	"github.com/trebi-ai/trebi/internal/request"
)

// templateRef reads name, scope, and workspace of one template.
func (in Input) templateRef() (request.TemplateRef, error) {
	v, err := in.head("name", "scope", "workspace")
	if err != nil {
		return request.TemplateRef{}, err
	}
	return request.TemplateRef{Name: v[0], Scope: v[1], Workspace: v[2]}, nil
}

// jobFiles reads the jobs map of template.set: a string sets the JOB.md of
// a job, null removes the job.
func (in Input) jobFiles() (map[string]*string, error) {
	m, err := in.obj("jobs")
	if err != nil || m == nil {
		return nil, err
	}
	out := make(map[string]*string, len(m))
	for k, v := range m {
		switch t := v.(type) {
		case nil:
			out[k] = nil
		case string:
			out[k] = &t
		default:
			return nil, fmt.Errorf("input field %q must map job names to text or null", "jobs")
		}
	}
	return out, nil
}

// templateActions are the actions of the template tool.
func templateActions() map[string]Action {
	return map[string]Action{
		"list":           act("GET /v1/templates", Input{"workspace": "ws1", "source": "official", "q": "sales"}, Input.templateList),
		"show":           act("GET /v1/templates/{name}", Input{"name": "sales-rep", "scope": "global"}, Input.templateShow),
		"create":         act("POST /v1/templates", Input{"scope": "workspace", "workspace": "ws1", "name": "sales-rep", "title": "Sales rep", "description": "Follows up leads.", "content": "---\ntitle: Sales rep\n---\n\nFollow up leads.\n"}, Input.templateCreate),
		"copy":           act("POST /v1/templates/{name}/copy", Input{"name": "sales-rep", "scope": "official", "workspace": "ws1", "to": "workspace", "new_name": "my-sales-rep"}, Input.templateCopy),
		"export":         act("POST /v1/templates/{name}/export", Input{"name": "sales-rep", "scope": "workspace", "workspace": "ws1", "path": "share/sales-rep.trebi-template", "version": "1.0.0"}, Input.templateExport),
		"search":         act("GET /v1/templates/catalog", Input{"q": "sales", "tag": "work", "publisher": "trebi", "featured": true, "works_with": true, "workspace": "ws1", "limit": float64(20), "cursor": "20"}, Input.templateSearch),
		"install":        act("POST /v1/templates/import", Input{"name": "sales-helper", "version": "1.2.0", "scope": "workspace", "workspace": "ws1", "as": "my-sales-helper"}, Input.templateInstall),
		"check":          actSamples("POST /v1/templates/sources/check", Input{"url": "https://github.com/acme/templates/tree/main/sales-rep"}, []Input{{"path": "share/sales-rep.trebi-template", "workspace": "ws1"}, {"catalog": "sales-helper", "version": "1.2.0", "workspace": "ws1"}}, Input.templateCheck),
		"check_get":      act("GET /v1/templates/sources/check/{id}", Input{"check_id": "chk_01j9z8x7q6"}, Input.templateCheckGet),
		"import":         actSamples("POST /v1/templates/import", Input{"check_id": "chk_01j9z8x7q6", "scope": "workspace", "workspace": "ws1", "name": "sales-rep"}, []Input{{"url": "https://github.com/acme/templates/tree/main/sales-rep", "scope": "global"}}, Input.templateImport),
		"check_updates":  act("POST /v1/templates/check-updates", Input{"name": "sales-rep", "workspace": "ws1"}, Input.templateCheckUpdates),
		"update_preview": act("GET /v1/templates/{name}/update", Input{"name": "sales-rep", "workspace": "ws1"}, Input.templateUpdatePreview),
		"update":         act("POST /v1/templates/{name}/update", Input{"name": "sales-rep", "workspace": "ws1", "check_id": "chk_01j9z8x7q6", "values": map[string]any{"ws1/cmo": map[string]any{"tone": "warm"}}}, Input.templateUpdate),
		"set":            act("PUT /v1/templates/{name}", Input{"name": "sales-rep", "workspace": "ws1", "content": "---\ntitle: Sales rep\n---\n\nFollow up leads.\n", "jobs": map[string]any{"weekly": "---\ntitle: Weekly\n---\n\nSend the report.\n", "old": nil}, "confirm": true}, Input.templateSet),
		"patch":          act("PATCH /v1/templates/{name}", Input{"name": "sales-rep", "workspace": "ws1", "title": "Sales rep"}, Input.templatePatch),
		"delete":         del("DELETE /v1/templates/{name}", Input{"name": "sales-rep", "scope": "workspace", "workspace": "ws1", "confirm": true}, Input.templateDelete),
		"job_add":        act("POST /v1/templates/{name}/jobs", Input{"name": "sales-rep", "workspace": "ws1", "job": "weekly", "prompt": "Send the report.", "title": "Weekly", "description": "Weekly report.", "harness": "claude", "memory": true, "suggested_triggers": []any{map[string]any{"cron": "0 9 * * 1"}}}, Input.templateJobAdd),
		"job_patch":      act("PATCH /v1/templates/{name}/jobs/{job}", Input{"name": "sales-rep", "workspace": "ws1", "job": "weekly", "harness": map[string]any{"name": "claude", "model": "opus"}, "memory": true}, Input.templateJobPatch),
		"job_set":        act("PUT /v1/templates/{name}/jobs/{job}", Input{"name": "sales-rep", "workspace": "ws1", "job": "weekly", "content": "---\ntitle: Weekly\n---\n\nSend the report.\n"}, Input.templateJobSet),
		"job_delete":     del("DELETE /v1/templates/{name}/jobs/{job}", Input{"name": "sales-rep", "workspace": "ws1", "job": "weekly", "confirm": true}, Input.templateJobDelete),
	}
}

// templatePatchFields are the keys that template.patch changes.
var templatePatchFields = []string{ //nolint:gochecknoglobals // static field list, never mutated
	"title", "description", "agent_description", "icon", "tags", "inputs", "defaults", "memory", "instructions",
}

// templateJobPatchFields are the keys that template.job_patch changes.
var templateJobPatchFields = []string{ //nolint:gochecknoglobals // static field list, never mutated
	"title", "description", "suggested_triggers", "harness", "connectors", "skills", "memory", "prompt",
}

// linkActions are the agent actions that link an agent to a template.
func agentLinkActions() map[string]Action {
	return map[string]Action{
		"tools": act("GET /v1/workspaces/{id}/agents/{agent}/tools", Input{"workspace": "ws1", "agent": "cmo"}, func(in Input) (request.HTTPRequest, error) {
			v, err := in.strs("workspace", "agent", "name")
			if err != nil {
				return request.HTTPRequest{}, err
			}
			if v[0] == "" {
				return request.HTTPRequest{}, fmt.Errorf("input field %q is required", "workspace")
			}
			agent := v[1]
			if agent == "" {
				agent = v[2]
			}
			if agent == "" {
				return request.HTTPRequest{}, fmt.Errorf("input field %q is required", "agent")
			}
			return request.BuildAgentTools(v[0], agent), nil
		}),
		"tool_add": act("POST /v1/workspaces/{id}/agents/{agent}/tools", Input{"workspace": "ws1", "agent": "cmo", "name": "ffmpeg", "from": "github:owner/repo"}, func(in Input) (request.HTTPRequest, error) {
			v, err := in.strs("workspace", "agent", "name", "tool", "from")
			if err != nil {
				return request.HTTPRequest{}, err
			}
			if v[0] == "" {
				return request.HTTPRequest{}, fmt.Errorf("input field %q is required", "workspace")
			}
			agent, tool := v[1], v[3]
			if agent == "" {
				agent = v[2]
			}
			if tool == "" && v[1] != "" {
				tool = v[2]
			}
			if agent == "" || tool == "" {
				return request.HTTPRequest{}, fmt.Errorf("input fields %q and %q are required", "agent", "name")
			}
			return request.BuildAgentToolAdd(v[0], agent, request.ToolAddBody{Name: tool, From: v[4]}), nil
		}),
		"tool_remove": del("DELETE /v1/workspaces/{id}/agents/{agent}/tools/{name}", Input{"workspace": "ws1", "agent": "cmo", "name": "ffmpeg"}, func(in Input) (request.HTTPRequest, error) {
			v, err := in.strs("workspace", "agent", "name", "tool")
			if err != nil {
				return request.HTTPRequest{}, err
			}
			if v[0] == "" {
				return request.HTTPRequest{}, fmt.Errorf("input field %q is required", "workspace")
			}
			agent, tool := v[1], v[3]
			if agent == "" {
				agent = v[2]
			}
			if tool == "" && v[1] != "" {
				tool = v[2]
			}
			if agent == "" || tool == "" {
				return request.HTTPRequest{}, fmt.Errorf("input fields %q and %q are required", "agent", "name")
			}
			return request.BuildAgentToolRemove(v[0], agent, tool), nil
		}),
		"link":       act("POST /v1/workspaces/{id}/agents/{name}/link", Input{"workspace": "ws1", "name": "cmo", "ref": "sales-rep", "inputs": map[string]any{"company": "Acme"}, "title": "CMO", "description": "Growth plans.", "contacts": []any{"admins"}, "contacts_other": "ask", "move_to_notes": true}, Input.agentLink),
		"unlink":     act("POST /v1/workspaces/{id}/agents/{name}/unlink", Input{"workspace": "ws1", "name": "cmo"}, Input.agentUnlink),
		"relink":     act("POST /v1/workspaces/{id}/agents/{name}/relink", Input{"workspace": "ws1", "name": "cmo", "ref": "sales-rep", "move_to_notes": true, "jobs": true}, Input.agentRelink),
		"template":   act("GET /v1/workspaces/{id}/agents/{name}/template", Input{"workspace": "ws1", "name": "cmo"}, Input.agentTemplate),
		"set_inputs": act("PATCH /v1/workspaces/{id}/agents/{name}/template", Input{"workspace": "ws1", "name": "cmo", "inputs": map[string]any{"company": "Acme", "old": nil}}, Input.agentTemplateInputs),
	}
}

// jobLinkActions are the job actions that unlink or relink a job and read
// its template.
func jobLinkActions() map[string]Action {
	return map[string]Action{
		"unlink": act("POST /v1/jobs/{name}/unlink", Input{"name": "cmo/weekly", "workspace": "ws1"}, func(in Input) (request.HTTPRequest, error) {
			v, err := in.head("name", "workspace")
			if err != nil {
				return request.HTTPRequest{}, err
			}
			return request.JobUnlink(v[0], v[1]), nil
		}),
		"relink": act("POST /v1/jobs/{name}/relink", Input{"name": "cmo/weekly", "workspace": "ws1", "ref": "sales-rep/weekly", "move_to_notes": true}, func(in Input) (request.HTTPRequest, error) {
			v, err := in.head("name", "workspace", "ref")
			if err != nil {
				return request.HTTPRequest{}, err
			}
			move, err := in.flag("move_to_notes")
			if err != nil {
				return request.HTTPRequest{}, err
			}
			return request.JobRelink(v[0], v[1], move, v[2]), nil
		}),
		"template": act("GET /v1/jobs/{name}/template", Input{"name": "cmo/weekly", "workspace": "ws1"}, func(in Input) (request.HTTPRequest, error) {
			v, err := in.head("name", "workspace")
			if err != nil {
				return request.HTTPRequest{}, err
			}
			return request.JobTemplate(v[0], v[1]), nil
		}),
	}
}

// templateList builds the list request.
func (in Input) templateList() (request.HTTPRequest, error) {
	v, err := in.strs("workspace", "source", "q")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	return request.TemplateList(v[0], v[1], v[2]), nil
}

// templateShow builds the show request.
func (in Input) templateShow() (request.HTTPRequest, error) {
	r, err := in.templateRef()
	if err != nil {
		return request.HTTPRequest{}, err
	}
	return request.TemplateGet(r), nil
}

// templateCreate builds the create request.
func (in Input) templateCreate() (request.HTTPRequest, error) {
	v, err := in.strs("scope", "workspace", "name", "title", "description", "content")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	for i, field := range []string{"scope", "", "name"} {
		if field != "" && v[i] == "" {
			return request.HTTPRequest{}, fmt.Errorf("input field %q is required", field)
		}
	}
	return request.TemplateCreate(request.TemplateNew{
		Scope: v[0], Workspace: v[1], Name: v[2], Title: v[3], Description: v[4], Content: v[5],
	}), nil
}

// templateCopy builds the copy request.
func (in Input) templateCopy() (request.HTTPRequest, error) {
	r, err := in.templateRef()
	if err != nil {
		return request.HTTPRequest{}, err
	}
	v, err := in.strs("to", "new_name")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	if v[0] == "" {
		return request.HTTPRequest{}, fmt.Errorf("input field %q is required", "to")
	}
	return request.TemplateCopy(r, v[0], v[1]), nil
}

// templateExport builds the export request. The bundle goes to path in the
// workspace.
func (in Input) templateExport() (request.HTTPRequest, error) {
	v, err := in.head("name", "scope", "workspace")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	w, err := in.strs("path", "version")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	for i, field := range []string{"workspace", "path"} {
		if []string{v[2], w[0]}[i] == "" {
			return request.HTTPRequest{}, fmt.Errorf("input field %q is required", field)
		}
	}
	return request.TemplateExportTo(request.TemplateRef{Name: v[0], Scope: v[1], Workspace: v[2]}, w[1], v[2], w[0]), nil
}

// templateCheck builds the check request: a link, or a bundle file in a
// workspace.
func (in Input) templateCheck() (request.HTTPRequest, error) {
	v, err := in.strs("url", "path", "workspace", "catalog", "version")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	given := 0
	for _, i := range []int{0, 1, 3} {
		if v[i] != "" {
			given++
		}
	}
	switch {
	case given > 1:
		return request.HTTPRequest{}, fmt.Errorf("give one of %q, %q or %q", "url", "path", "catalog")
	case v[0] != "":
		return request.TemplateCheckURL(v[0]), nil
	case v[3] != "":
		return request.TemplateCheckCatalog(v[3], v[4], v[2]), nil
	case v[1] == "" || v[2] == "":
		return request.HTTPRequest{}, fmt.Errorf("give %q, %q, or %q with %q", "url", "catalog", "path", "workspace")
	}
	return request.TemplateCheckPath(v[2], v[1]), nil
}

// templateSearch builds the search request.
func (in Input) templateSearch() (request.HTTPRequest, error) {
	v, err := in.strs("q", "tag", "publisher", "workspace", "cursor")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	limit, _, err := in.num("limit")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	featured, err := in.flag("featured")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	worksWith, err := in.flag("works_with")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	o := request.TemplateSearchOpts{Q: v[0], Publisher: v[2], Workspace: v[3], Cursor: v[4], Featured: featured, WorksWith: worksWith, Limit: limit}
	for t := range strings.SplitSeq(v[1], ",") {
		if t = strings.TrimSpace(t); t != "" {
			o.Tags = append(o.Tags, t)
		}
	}
	return request.TemplateSearch(o), nil
}

// templateInstall builds the install request: a catalog template, checked
// and installed in one call.
func (in Input) templateInstall() (request.HTTPRequest, error) {
	name, err := in.reqStr("name")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	scope, err := in.reqStr("scope")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	v, err := in.strs("version", "workspace", "as")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	return request.TemplateImport(request.TemplateImportOpts{Catalog: name, Version: v[0], Scope: scope, Workspace: v[1], Name: v[2]}), nil
}

// templateCheckGet builds the check_get request.
func (in Input) templateCheckGet() (request.HTTPRequest, error) {
	id, err := in.reqStr("check_id")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	return request.TemplateCheckGet(id), nil
}

// templateImport builds the import request. The source is a check or a link.
func (in Input) templateImport() (request.HTTPRequest, error) {
	v, err := in.strs("check_id", "url", "scope", "workspace", "name")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	if (v[0] == "") == (v[1] == "") {
		return request.HTTPRequest{}, fmt.Errorf("give %q or %q", "check_id", "url")
	}
	if v[2] == "" {
		return request.HTTPRequest{}, fmt.Errorf("input field %q is required", "scope")
	}
	return request.TemplateImport(request.TemplateImportOpts{CheckID: v[0], URL: v[1], Scope: v[2], Workspace: v[3], Name: v[4]}), nil
}

// templateCheckUpdates builds the check_updates request. Without a name it
// checks each install.
func (in Input) templateCheckUpdates() (request.HTTPRequest, error) {
	v, err := in.strs("name", "workspace")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	return request.TemplateCheckUpdates(v[0], v[1]), nil
}

// templateUpdatePreview builds the update_preview request.
func (in Input) templateUpdatePreview() (request.HTTPRequest, error) {
	v, err := in.head("name", "workspace")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	return request.TemplateUpdatePreview(v[0], v[1]), nil
}

// templateUpdate builds the update request. values maps <workspace_id>/<agent>
// to the input values of that agent.
func (in Input) templateUpdate() (request.HTTPRequest, error) {
	v, err := in.head("name", "workspace")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	checkID, err := in.reqStr("check_id")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	raw, err := in.obj("values")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	values := map[string]map[string]string{}
	for agent, one := range raw {
		m, ok := one.(map[string]any)
		if !ok {
			return request.HTTPRequest{}, fmt.Errorf("input field %q must map agents to objects of input values", "values")
		}
		values[agent] = map[string]string{}
		for k, val := range m {
			text, ok := val.(string)
			if !ok {
				return request.HTTPRequest{}, fmt.Errorf("input field %q must hold text values", "values")
			}
			values[agent][k] = text
		}
	}
	return request.TemplateUpdateApply(v[0], v[1], checkID, values), nil
}

// templateSet builds the set request.
func (in Input) templateSet() (request.HTTPRequest, error) {
	r, err := in.templateRef()
	if err != nil {
		return request.HTTPRequest{}, err
	}
	content, err := in.optStr("content")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	jobs, err := in.jobFiles()
	if err != nil {
		return request.HTTPRequest{}, err
	}
	if content == nil && jobs == nil {
		return request.HTTPRequest{}, fmt.Errorf("give %q, %q, or both", "content", "jobs")
	}
	confirm, err := in.flag("confirm")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	ifMatch, err := in.str("if_match")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	return request.TemplatePut(r, request.TemplateSave{Content: content, Jobs: jobs, Confirm: confirm, IfMatch: ifMatch}), nil
}

// templatePatch builds the patch request.
func (in Input) templatePatch() (request.HTTPRequest, error) {
	r, err := in.templateRef()
	if err != nil {
		return request.HTTPRequest{}, err
	}
	fields := in.pick(templatePatchFields...)
	if len(fields) == 0 {
		return request.HTTPRequest{}, fmt.Errorf("give at least one of %v", templatePatchFields)
	}
	ifMatch, err := in.str("if_match")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	return request.TemplatePatch(r, fields, ifMatch), nil
}

// templateDelete builds the delete request.
func (in Input) templateDelete() (request.HTTPRequest, error) {
	r, err := in.templateRef()
	if err != nil {
		return request.HTTPRequest{}, err
	}
	confirm, err := in.flag("confirm")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	return request.TemplateDelete(r, confirm), nil
}

// templateJobAdd builds the job_add request.
func (in Input) templateJobAdd() (request.HTTPRequest, error) {
	r, err := in.templateRef()
	if err != nil {
		return request.HTTPRequest{}, err
	}
	v, err := in.strs("job", "prompt", "title", "description", "harness", "if_match")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	for i, field := range []string{"job", "prompt"} {
		if v[i] == "" {
			return request.HTTPRequest{}, fmt.Errorf("input field %q is required", field)
		}
	}
	j := request.TemplateJobSpec{Name: v[0], Prompt: v[1], Title: v[2], Description: v[3]}
	if v[4] != "" {
		j.Harness = v[4]
	}
	if raw, ok := in["suggested_triggers"]; ok && raw != nil {
		list, isList := raw.([]any)
		if !isList {
			return request.HTTPRequest{}, fmt.Errorf("input field %q must be an array", "suggested_triggers")
		}
		j.SuggestedTriggers = list
	}
	if m, err := in.optBool("memory"); err != nil {
		return request.HTTPRequest{}, err
	} else if m != nil {
		j.Memory = *m
	}
	return request.TemplateJobAdd(r, j, v[5]), nil
}

// templateJobPatch builds the job_patch request. A null field removes its key.
func (in Input) templateJobPatch() (request.HTTPRequest, error) {
	r, err := in.templateRef()
	if err != nil {
		return request.HTTPRequest{}, err
	}
	job, err := in.reqStr("job")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	fields := map[string]any{}
	for _, k := range templateJobPatchFields {
		if v, ok := in[k]; ok {
			fields[k] = v
		}
	}
	if len(fields) == 0 {
		return request.HTTPRequest{}, fmt.Errorf("give at least one of %v", templateJobPatchFields)
	}
	ifMatch, err := in.str("if_match")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	return request.TemplateJobPatch(r, job, fields, ifMatch), nil
}

// templateJobSet builds the job_set request.
func (in Input) templateJobSet() (request.HTTPRequest, error) {
	r, err := in.templateRef()
	if err != nil {
		return request.HTTPRequest{}, err
	}
	v, err := in.reqStrs("job", "content")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	ifMatch, err := in.str("if_match")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	return request.TemplateJobPut(r, v[0], v[1], ifMatch), nil
}

// templateJobDelete builds the job_delete request.
func (in Input) templateJobDelete() (request.HTTPRequest, error) {
	r, err := in.templateRef()
	if err != nil {
		return request.HTTPRequest{}, err
	}
	job, err := in.reqStr("job")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	confirm, err := in.flag("confirm")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	ifMatch, err := in.str("if_match")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	return request.TemplateJobDelete(r, job, confirm, ifMatch), nil
}

// agentLink builds the link request.
func (in Input) agentLink() (request.HTTPRequest, error) {
	v, err := in.reqStrs("workspace", "name", "ref")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	rest, err := in.strs("title", "description", "contacts_other")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	inputs, err := in.strMap("inputs")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	contacts, err := in.strList("contacts")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	move, err := in.flag("move_to_notes")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	return request.AgentLink(v[0], v[1], request.AgentLinkSpec{
		Ref: v[2], Inputs: inputs, Title: rest[0], Description: rest[1], Contacts: contacts,
		ContactsOther: rest[2], MoveToNotes: move,
	}), nil
}

// agentUnlink builds the unlink request.
func (in Input) agentUnlink() (request.HTTPRequest, error) {
	v, err := in.reqStrs("workspace", "name")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	return request.AgentUnlink(v[0], v[1]), nil
}

// agentRelink builds the relink request.
func (in Input) agentRelink() (request.HTTPRequest, error) {
	v, err := in.reqStrs("workspace", "name")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	ref, err := in.str("ref")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	move, err := in.flag("move_to_notes")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	jobs, err := in.optBool("jobs")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	return request.AgentRelink(v[0], v[1], ref, move, jobs == nil || *jobs), nil
}

// agentTemplate builds the template request.
func (in Input) agentTemplate() (request.HTTPRequest, error) {
	v, err := in.reqStrs("workspace", "name")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	return request.AgentTemplateGet(v[0], v[1]), nil
}

// agentTemplateInputs builds the set_inputs request.
func (in Input) agentTemplateInputs() (request.HTTPRequest, error) {
	v, err := in.reqStrs("workspace", "name")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	m, err := in.obj("inputs")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	if len(m) == 0 {
		return request.HTTPRequest{}, fmt.Errorf("input field %q is required", "inputs")
	}
	inputs := make(map[string]*string, len(m))
	for k, raw := range m {
		switch t := raw.(type) {
		case nil:
			inputs[k] = nil
		case string:
			inputs[k] = &t
		default:
			return request.HTTPRequest{}, fmt.Errorf("input field %q must map keys to text or null", "inputs")
		}
	}
	ifMatch, err := in.str("if_match")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	return request.AgentTemplateInputs(v[0], v[1], inputs, ifMatch), nil
}
