package tools

import (
	"fmt"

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
		"list": act("GET /v1/templates", Input{"workspace": "ws1", "source": "official", "q": "sales"}, func(in Input) (request.HTTPRequest, error) {
			v, err := in.strs("workspace", "source", "q")
			if err != nil {
				return request.HTTPRequest{}, err
			}
			return request.TemplateList(v[0], v[1], v[2]), nil
		}),
		"show": act("GET /v1/templates/{name}", Input{"name": "sales-rep", "scope": "global"}, func(in Input) (request.HTTPRequest, error) {
			r, err := in.templateRef()
			if err != nil {
				return request.HTTPRequest{}, err
			}
			return request.TemplateGet(r), nil
		}),
		"create": act("POST /v1/templates", Input{"scope": "workspace", "workspace": "ws1", "name": "sales-rep", "title": "Sales rep", "description": "Follows up leads.", "content": "---\ntitle: Sales rep\n---\n\nFollow up leads.\n"}, func(in Input) (request.HTTPRequest, error) {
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
		}),
		"copy": act("POST /v1/templates/{name}/copy", Input{"name": "sales-rep", "scope": "official", "workspace": "ws1", "to": "workspace", "new_name": "my-sales-rep"}, func(in Input) (request.HTTPRequest, error) {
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
		}),
		"set": act("PUT /v1/templates/{name}", Input{"name": "sales-rep", "workspace": "ws1", "content": "---\ntitle: Sales rep\n---\n\nFollow up leads.\n", "jobs": map[string]any{"weekly": "---\ntitle: Weekly\n---\n\nSend the report.\n", "old": nil}, "confirm": true}, func(in Input) (request.HTTPRequest, error) {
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
		}),
		"patch": act("PATCH /v1/templates/{name}", Input{"name": "sales-rep", "workspace": "ws1", "title": "Sales rep"}, func(in Input) (request.HTTPRequest, error) {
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
		}),
		"delete": del("DELETE /v1/templates/{name}", Input{"name": "sales-rep", "scope": "workspace", "workspace": "ws1", "confirm": true}, func(in Input) (request.HTTPRequest, error) {
			r, err := in.templateRef()
			if err != nil {
				return request.HTTPRequest{}, err
			}
			confirm, err := in.flag("confirm")
			if err != nil {
				return request.HTTPRequest{}, err
			}
			return request.TemplateDelete(r, confirm), nil
		}),
		"job_add": act("POST /v1/templates/{name}/jobs", Input{"name": "sales-rep", "workspace": "ws1", "job": "weekly", "prompt": "Send the report.", "title": "Weekly", "description": "Weekly report.", "harness": "claude", "suggested_triggers": []any{map[string]any{"cron": "0 9 * * 1"}}}, func(in Input) (request.HTTPRequest, error) {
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
			return request.TemplateJobAdd(r, j, v[5]), nil
		}),
		"job_set": act("PUT /v1/templates/{name}/jobs/{job}", Input{"name": "sales-rep", "workspace": "ws1", "job": "weekly", "content": "---\ntitle: Weekly\n---\n\nSend the report.\n"}, func(in Input) (request.HTTPRequest, error) {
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
		}),
		"job_delete": del("DELETE /v1/templates/{name}/jobs/{job}", Input{"name": "sales-rep", "workspace": "ws1", "job": "weekly", "confirm": true}, func(in Input) (request.HTTPRequest, error) {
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
		}),
	}
}

// templatePatchFields are the keys that template.patch changes.
var templatePatchFields = []string{ //nolint:gochecknoglobals // static field list, never mutated
	"title", "description", "agent_description", "icon", "tags", "inputs", "defaults", "memory", "instructions",
}

// linkActions are the agent actions that link an agent to a template.
func agentLinkActions() map[string]Action {
	return map[string]Action{
		"link": act("POST /v1/workspaces/{id}/agents/{name}/link", Input{"workspace": "ws1", "name": "cmo", "ref": "sales-rep", "inputs": map[string]any{"company": "Acme"}, "title": "CMO", "description": "Growth plans.", "contacts": []any{"admins"}, "contacts_other": "ask", "move_to_notes": true}, func(in Input) (request.HTTPRequest, error) {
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
		}),
		"unlink": act("POST /v1/workspaces/{id}/agents/{name}/unlink", Input{"workspace": "ws1", "name": "cmo"}, func(in Input) (request.HTTPRequest, error) {
			v, err := in.reqStrs("workspace", "name")
			if err != nil {
				return request.HTTPRequest{}, err
			}
			return request.AgentUnlink(v[0], v[1]), nil
		}),
		"relink": act("POST /v1/workspaces/{id}/agents/{name}/relink", Input{"workspace": "ws1", "name": "cmo", "ref": "sales-rep", "move_to_notes": true, "jobs": true}, func(in Input) (request.HTTPRequest, error) {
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
		}),
		"template": act("GET /v1/workspaces/{id}/agents/{name}/template", Input{"workspace": "ws1", "name": "cmo"}, func(in Input) (request.HTTPRequest, error) {
			v, err := in.reqStrs("workspace", "name")
			if err != nil {
				return request.HTTPRequest{}, err
			}
			return request.AgentTemplateGet(v[0], v[1]), nil
		}),
		"set_inputs": act("PATCH /v1/workspaces/{id}/agents/{name}/template", Input{"workspace": "ws1", "name": "cmo", "inputs": map[string]any{"company": "Acme", "old": nil}}, func(in Input) (request.HTTPRequest, error) {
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
		}),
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
