package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/request"
)

// appRef reads app (required: an id, or a name) and workspace.
func (in Input) appRef() (request.AppRef, error) {
	v, err := in.head("app", "workspace")
	if err != nil {
		return request.AppRef{}, err
	}
	return request.AppRef{Ref: v[0], Workspace: v[1]}, nil
}

// reservedApp refuses the name of another view of the apps: only the id of an app with that name reaches the app.
func reservedApp(a request.AppRef) error {
	if a.Reserved() {
		return fmt.Errorf("%q is the name of another view of the apps; an app with that name is reachable only by its id", a.Ref)
	}
	return nil
}

// appActions are the actions of the app tool: the apps of the machine and the private network that reaches them.
func appActions() map[string]Action {
	one := Input{"app": "designs", "workspace": "ws1"}
	actions := map[string]Action{
		"list":            appListAction(),
		"get":             appGetAction(),
		"start":           act("POST /v1/apps/{id}/start", one, appControl(request.AppRef.Start)),
		"stop":            act("POST /v1/apps/{id}/stop", one, appControl(request.AppRef.Stop)),
		"restart":         act("POST /v1/apps/{id}/restart", one, appControl(request.AppRef.Restart)),
		"approval_decide": appApprovalDecideAction(),
		"reviews":         act("GET /v1/apps/{id}/reviews", one, appControl(request.AppRef.Reviews)),
		"review":          appReviewAction(),
		"logs":            appLogsAction(),
		"log_detail":      appLogDetailAction(),
		"data":            appDataAction(),
		"render":          appRenderAction(),
		"render_shot":     appRenderShotAction(),
		"network": act("GET /v1/apps/network", Input{}, func(Input) (request.HTTPRequest, error) {
			return mcpGet(request.BuildAppNetworkGetPath()), nil
		}),
		"network_set": appNetworkSetAction(),
		"restore":     appRestoreAction(),
		"points": act("GET /v1/apps/{id}/points", one, func(in Input) (request.HTTPRequest, error) {
			a, err := in.appRef()
			if err != nil {
				return request.HTTPRequest{}, err
			}
			return mcpGet(a.PointsPath()), nil
		}),
		"points_take":    act("POST /v1/apps/{id}/points", one, appControl(request.AppRef.PointTake)),
		"points_restore": appPointRestoreAction(),
		"rename":         appRenameAction(),
		"schedule_run":   appScheduleRunAction(),
		"reminders":      appRemindersAction(),
		"agents_set":     appAgentsSetAction(),
		"people_set":     appPeopleSetAction(),
		"activity":       appActivityAction(),
		"design_options": act("GET /v1/apps/design", Input{}, func(Input) (request.HTTPRequest, error) {
			return request.DesignKit(), nil
		}),
		"design_set":   appDesignSetAction(),
		"design_reset": act("DELETE /v1/apps/{id}/design", one, appControl(request.AppRef.DesignReset)),
		"chats":        appChatsAction(),
		"chat_delete":  appChatDeleteAction(),

		"guest_password_remove": appGuestPasswordRemoveAction(),
	}
	actions["file_put"] = act("POST /v1/apps/{id}/files", Input{"app": "car-care", "workspace": "ws1", "type": "service", "field": "receipt", "path": "./receipt.jpg"}, appFilePut)
	actions["file_get"] = act("GET /v1/apps/{id}/files/{path...}", Input{"app": "car-care", "workspace": "ws1", "path": "files/service/01abc.jpg", "thumb": float64(256)}, appFileGet)
	maps.Copy(actions, recordActions())
	maps.Copy(actions, operationActions())
	return actions
}

// FileRequest reads the file of app file_put from the local disk, and gives the request that sends it. Only a caller on the machine of the file may use it.
func FileRequest(in Input) (request.HTTPRequest, error) {
	if _, err := appFilePut(in); err != nil {
		return request.HTTPRequest{}, err
	}
	p, _ := in.reqStr("path") // appFilePut checked it
	data, err := os.ReadFile(p)
	if err != nil {
		return request.HTTPRequest{}, err
	}
	a, _ := in.appRef() // appFilePut checked the fields
	typ, _ := in.reqStr("type")
	field, _ := in.reqStr("field")
	return a.FilePut(typ, field, filepath.Base(p), data), nil
}

func appFileGet(in Input) (request.HTTPRequest, error) {
	a, err := in.appRef()
	if err != nil {
		return request.HTTPRequest{}, err
	}
	p, err := in.reqStr("path")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	thumb, _, err := in.num("thumb")
	return a.FileGet(p, thumb, true), err
}

// recordActions are the actions of the app tool on the records of an app.
func recordActions() map[string]Action { //nolint:funlen,gocyclo // one builder for each action
	types := Input{"app": "car-care", "workspace": "ws1"}
	one := Input{"app": "car-care", "workspace": "ws1", "record": "service", "id": "rec_1"}
	list := Input{"app": "car-care", "workspace": "ws1", "record": "service", "where": []any{"cost:gt:100"}, "q": "oil",
		"sort": "-done_on", "limit": float64(20), "cursor": "abc", "count": true}
	add := Input{"app": "car-care", "workspace": "ws1", "record": "service", "id": "rec_1", "fields": map[string]any{"cost": "320"}}
	change := Input{"app": "car-care", "workspace": "ws1", "record": "service", "id": "rec_1", "fields": map[string]any{"cost": nil}, "if_revision": float64(2)}
	remove := Input{"app": "car-care", "workspace": "ws1", "record": "service", "id": "rec_1", "if_revision": float64(2)}
	totals := Input{"app": "car-care", "workspace": "ws1", "record": "service", "where": []any{"cost:gt:100"}, "q": "oil",
		"group": []any{"done_on:month"}, "measure": []any{"sum(cost)"}, "limit": float64(20)}
	actions := map[string]Action{
		"records": act("GET /v1/apps/{id}/records", types, func(in Input) (request.HTTPRequest, error) {
			a, err := in.appRef()
			if err != nil {
				return request.HTTPRequest{}, err
			}
			return mcpGet(a.RecordTypesPath()), nil
		}),
		"record_list": recordAction("GET /v1/apps/{id}/records/{type}", list, func(a request.AppRef, typ string, in Input) (request.HTTPRequest, error) {
			var q request.RecordQuery
			v, err := in.strs("q", "sort", "cursor")
			if err != nil {
				return request.HTTPRequest{}, err
			}
			q.Q, q.Sort, q.Cursor = v[0], v[1], v[2]
			if q.Where, err = in.recordWhere(); err != nil {
				return request.HTTPRequest{}, err
			}
			if q.Limit, _, err = in.num("limit"); err != nil {
				return request.HTTPRequest{}, err
			}
			if q.Count, err = in.flag("count"); err != nil {
				return request.HTTPRequest{}, err
			}
			return mcpGet(a.RecordListPath(typ, q)), nil
		}),
		"record_get": recordAction("GET /v1/apps/{id}/records/{type}/{rid}", one, func(a request.AppRef, typ string, in Input) (request.HTTPRequest, error) {
			id, err := in.reqStr("id")
			return mcpGet(a.RecordGetPath(typ, id)), err
		}),
		"record_add": recordAction("POST /v1/apps/{id}/records/{type}", add, func(a request.AppRef, typ string, in Input) (request.HTTPRequest, error) {
			w, err := in.recordWrite()
			if err == nil {
				w.ID, err = in.str("id")
			}
			return a.RecordAdd(typ, w), err
		}),
		"record_change": recordAction("PATCH /v1/apps/{id}/records/{type}/{rid}", change, func(a request.AppRef, typ string, in Input) (request.HTTPRequest, error) {
			id, err := in.reqStr("id")
			if err != nil {
				return request.HTTPRequest{}, err
			}
			w, err := in.recordWrite()
			if err == nil {
				w.IfRevision, err = in.ifRevision()
			}
			return a.RecordChange(typ, id, w), err
		}),
		"record_remove": recordAction("DELETE /v1/apps/{id}/records/{type}/{rid}", remove, func(a request.AppRef, typ string, in Input) (request.HTTPRequest, error) {
			id, err := in.reqStr("id")
			if err != nil {
				return request.HTTPRequest{}, err
			}
			rev, err := in.ifRevision()
			return a.RecordRemove(typ, id, rev), err
		}),
		"record_aggregate": recordAction("GET /v1/apps/{id}/records/{type}/aggregate", totals, func(a request.AppRef, typ string, in Input) (request.HTTPRequest, error) {
			var q request.RecordAggQuery
			var err error
			if q.Q, err = in.str("q"); err != nil {
				return request.HTTPRequest{}, err
			}
			if q.Where, err = in.recordWhere(); err != nil {
				return request.HTTPRequest{}, err
			}
			if q.Group, err = in.strList("group"); err != nil {
				return request.HTTPRequest{}, err
			}
			q.Measure, err = in.strList("measure")
			if err == nil && len(q.Measure) == 0 {
				err = fmt.Errorf("input field %q is required: count, sum(f), avg(f), min(f), or max(f)", "measure")
			}
			if err != nil {
				return request.HTTPRequest{}, err
			}
			if q.Limit, _, err = in.num("limit"); err != nil {
				return request.HTTPRequest{}, err
			}
			return mcpGet(a.RecordAggregatePath(typ, q)), nil
		}),
	}
	actions["export"] = appExportAction()
	rm := actions["record_remove"]
	rm.Destructive = true
	actions["record_remove"] = rm
	return actions
}

// maxInlineExport is the most bytes of an export that a tool call returns.
const maxInlineExport = 1 << 20

// appExportAction gives all records of one type as one text.
func appExportAction() Action {
	sample := Input{"app": "car-care", "workspace": "ws1", "record": "service", "format": "csv", "labels": true}
	e := recordAction("GET /v1/apps/{id}/records/{type}/export", sample, func(a request.AppRef, typ string, in Input) (request.HTTPRequest, error) {
		format, err := in.str("format")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		labels, err := in.flag("labels")
		return mcpGet(a.ExportPath(typ, format, labels)), err
	})
	e.Transform = func(_ Input, _ int, body []byte) ([]byte, error) {
		if len(body) > maxInlineExport {
			return nil, errTooLarge("the export is larger than 1 MiB; use trebi app export --out")
		}
		return body, nil
	}
	return e
}

// operationActions are the actions of the app tool on the operations of an app.
func operationActions() map[string]Action {
	list := Input{"app": "car-care", "workspace": "ws1", "q": "service", "kind": "record", "cursor": "record.car.list"}
	one := Input{"app": "car-care", "workspace": "ws1", "op": "record.car.list"}
	run := Input{"app": "car-care", "workspace": "ws1", "op": "record.car.remove", "input": map[string]any{"id": "rec_1"}, "confirm": true}
	call := act("POST /v1/apps/{id}/operations/{op}/call", run, func(in Input) (request.HTTPRequest, error) {
		a, err := in.appRef()
		if err != nil {
			return request.HTTPRequest{}, err
		}
		op, err := in.reqStr("op")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		var input json.RawMessage
		if in["input"] != nil {
			if input, err = json.Marshal(in["input"]); err != nil {
				return request.HTTPRequest{}, err
			}
		}
		confirm, err := in.flag("confirm")
		return a.OperationCall(op, input, confirm), err
	})
	call.Destructive = true
	return map[string]Action{
		"operations": act("GET /v1/apps/{id}/operations", list, func(in Input) (request.HTTPRequest, error) {
			a, err := in.appRef()
			if err != nil {
				return request.HTTPRequest{}, err
			}
			v, err := in.strs("q", "kind", "cursor")
			if err != nil {
				return request.HTTPRequest{}, err
			}
			return mcpGet(a.OperationsPath(v[0], v[1], v[2])), nil
		}),
		"describe": act("GET /v1/apps/{id}/operations/{op}", one, func(in Input) (request.HTTPRequest, error) {
			a, err := in.appRef()
			if err != nil {
				return request.HTTPRequest{}, err
			}
			op, err := in.reqStr("op")
			return mcpGet(a.OperationPath(op)), err
		}),
		"call": call,
	}
}

// recordAction is an action on the records of one type: it reads app, workspace, and record.
func recordAction(route string, sample Input, build func(request.AppRef, string, Input) (request.HTTPRequest, error)) Action {
	return act(route, sample, func(in Input) (request.HTTPRequest, error) {
		a, err := in.appRef()
		if err != nil {
			return request.HTTPRequest{}, err
		}
		typ, err := in.reqStr("record")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		if a.As, err = in.str("as"); err != nil {
			return request.HTTPRequest{}, err
		}
		return build(a, typ, in)
	})
}

// recordWhere reads where: each filter is a text field:op:value, or an object {field, op, value}. A list value of the op in becomes one text.
func (in Input) recordWhere() ([]string, error) {
	bad := fmt.Errorf("input field %q must be a list of field:op:value texts, or of {field, op, value} objects", "where")
	if in["where"] == nil {
		return nil, nil
	}
	list, ok := in["where"].([]any)
	if !ok {
		return nil, bad
	}
	out := make([]string, len(list))
	for i, e := range list {
		switch w := e.(type) {
		case string:
			out[i] = w
		case map[string]any:
			field, _ := w["field"].(string)
			op, _ := w["op"].(string)
			values, many := w["value"].([]any)
			if !many {
				values = []any{w["value"]}
			}
			texts := make([]string, len(values))
			for j, v := range values {
				switch x := v.(type) {
				case string:
					texts[j] = x
				case bool:
					texts[j] = strconv.FormatBool(x)
				case float64:
					texts[j] = strconv.FormatFloat(x, 'f', -1, 64)
				default:
					return nil, bad
				}
			}
			if field == "" || op == "" {
				return nil, bad
			}
			out[i] = field + ":" + op + ":" + strings.Join(texts, "|")
		default:
			return nil, bad
		}
	}
	return out, nil
}

// recordWrite reads fields, the required values of an add or a change.
func (in Input) recordWrite() (core.RecordWrite, error) {
	var w core.RecordWrite
	m, err := in.obj("fields")
	if err == nil && m == nil {
		err = fmt.Errorf("input field %q is required: the values of the record", "fields")
	}
	if err != nil {
		return w, err
	}
	err = in.decode("fields", &w.Fields)
	return w, err
}

// ifRevision reads if_revision, nil when it is absent.
func (in Input) ifRevision() (*int64, error) {
	n, ok, err := in.num("if_revision")
	if !ok || err != nil {
		return nil, err
	}
	v := int64(n)
	return &v, nil
}

// appControl makes the handler of a control of one app (a start, a stop, or a restart).
func appControl(build func(request.AppRef) request.HTTPRequest) func(Input) (request.HTTPRequest, error) {
	return func(in Input) (request.HTTPRequest, error) {
		a, err := in.appRef()
		if err != nil {
			return request.HTTPRequest{}, err
		}
		return build(a), nil
	}
}

// appScheduleRunAction runs one schedule of an app now.
func appScheduleRunAction() Action {
	return act("POST /v1/apps/{id}/schedules/{name}/run", Input{"app": "designs", "workspace": "ws1", "name": "morning"}, func(in Input) (request.HTTPRequest, error) {
		a, err := in.appRef()
		if err != nil {
			return request.HTTPRequest{}, err
		}
		v, err := in.strs("name")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		if v[0] == "" {
			return request.HTTPRequest{}, errors.New("name is required")
		}
		return a.ScheduleRun(v[0]), nil
	})
}

// appRemindersAction lists the reminders of an app that wait.
func appRemindersAction() Action {
	return act("GET /v1/apps/{id}/reminders", Input{"app": "designs", "workspace": "ws1", "limit": float64(20)}, func(in Input) (request.HTTPRequest, error) {
		a, err := in.appRef()
		if err != nil {
			return request.HTTPRequest{}, err
		}
		limit, _, err := in.num("limit")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		return a.Reminders(limit), nil
	})
}

// appListAction lists the apps of a workspace.
func appListAction() Action {
	return act("GET /v1/apps", Input{"workspace": "ws1"}, func(in Input) (request.HTTPRequest, error) {
		v, err := in.strs("workspace", "cursor")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		limit, _, err := in.num("limit")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		return mcpGet(request.BuildAppListPath(v[0], v[1], limit)), nil
	})
}

// appGetAction reads the view of one app.
func appGetAction() Action {
	return act("GET /v1/apps/{id}", Input{"app": "designs", "workspace": "ws1"}, func(in Input) (request.HTTPRequest, error) {
		a, err := in.appRef()
		if err != nil {
			return request.HTTPRequest{}, err
		}
		if err := reservedApp(a); err != nil {
			return request.HTTPRequest{}, err
		}
		return mcpGet(a.GetPath()), nil
	})
}

// appApprovalDecideAction lets a person allow or deny an app.
func appApprovalDecideAction() Action {
	return act("POST /v1/apps/{id}/approval/decide", Input{"app": "designs", "workspace": "ws1", "decision": "allow"}, func(in Input) (request.HTTPRequest, error) {
		a, err := in.appRef()
		if err != nil {
			return request.HTTPRequest{}, err
		}
		d, err := in.reqStr("decision") // the API checks allow or deny
		if err != nil {
			return request.HTTPRequest{}, err
		}
		return a.ApprovalDecide(d == "allow"), nil
	})
}

// appReviewAction starts a security review of an app.
func appReviewAction() Action {
	return act("POST /v1/apps/{id}/reviews", Input{"app": "designs", "workspace": "ws1", "level": "full", "version": float64(3)}, func(in Input) (request.HTTPRequest, error) {
		a, err := in.appRef()
		if err != nil {
			return request.HTTPRequest{}, err
		}
		level, err := in.reqStr("level") // the API checks short or full
		if err != nil {
			return request.HTTPRequest{}, err
		}
		n, _, err := in.num("version")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		return a.Review(level, n), nil
	})
}

// appNetworkSetAction puts the app address on the private network or takes it off.
func appNetworkSetAction() Action {
	return act("PUT /v1/apps/network", Input{"mode": "tailnet"}, func(in Input) (request.HTTPRequest, error) {
		mode, err := in.reqStr("mode")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		return request.BuildAppNetworkSet(mode), nil
	})
}

// appPointRestoreAction puts the data of a restore point back.
func appPointRestoreAction() Action {
	sample := Input{"app": "designs", "workspace": "ws1", "point": "01ja2b3c4d5e6f7g8h9j0k1pnt", "confirm": true}
	e := act("POST /v1/apps/{id}/points/{point}/restore", sample, func(in Input) (request.HTTPRequest, error) {
		a, err := in.appRef()
		if err != nil {
			return request.HTTPRequest{}, err
		}
		point, err := in.reqStr("point")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		confirm, err := in.flag("confirm")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		return a.PointRestore(point, confirm), nil
	})
	e.Destructive = true
	return e
}

// appRestoreAction saves the files of an old version as a new version.
func appRestoreAction() Action {
	return act("POST /v1/apps/{id}/restore", Input{"app": "designs", "workspace": "ws1", "version": float64(2), "force": true, "confirm": true}, func(in Input) (request.HTTPRequest, error) {
		a, err := in.appRef()
		if err != nil {
			return request.HTTPRequest{}, err
		}
		n, ok, err := in.num("version")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		if !ok || n < 1 {
			return request.HTTPRequest{}, fmt.Errorf("input field %q is required: the version to go back to, from 1", "version")
		}
		force, err := in.flag("force")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		confirm, err := in.flag("confirm")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		return a.Restore(n, force, confirm), nil
	})
}

// appRenameAction changes the name of an app.
func appRenameAction() Action {
	return act("POST /v1/apps/{id}/rename", Input{"app": "designs", "workspace": "ws1", "name": "designer"}, func(in Input) (request.HTTPRequest, error) {
		a, err := in.appRef()
		if err != nil {
			return request.HTTPRequest{}, err
		}
		name, err := in.str("name")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		if name == "" {
			return request.HTTPRequest{}, fmt.Errorf("input field %q is required: the new name of the app", "name")
		}
		return a.Rename(name), nil
	})
}

// appAgentsSetAction sets the agents that use an app beside its owner.
func appAgentsSetAction() Action {
	return act("PUT /v1/apps/{id}/agents", Input{"app": "designs", "workspace": "ws1", "agents": []any{"cmo"}}, func(in Input) (request.HTTPRequest, error) {
		a, err := in.appRef()
		if err != nil {
			return request.HTTPRequest{}, err
		}
		names, err := in.strList("agents")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		if names == nil {
			return request.HTTPRequest{}, fmt.Errorf("input field %q is required: the agents that use the app, or an empty list", "agents")
		}
		return a.SetAgents(names), nil
	})
}

// appPeopleSetAction sets who can open an app.
func appPeopleSetAction() Action {
	sample := Input{"app": "designs", "workspace": "ws1", "everyone": false, "people": []any{"Emma"}}
	return act("PUT /v1/apps/{id}/people", sample, func(in Input) (request.HTTPRequest, error) {
		a, err := in.appRef()
		if err != nil {
			return request.HTTPRequest{}, err
		}
		names, err := in.strList("people")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		everyone, err := in.flag("everyone")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		if names == nil && in["everyone"] == nil {
			return request.HTTPRequest{}, fmt.Errorf("give %q, or %q: the list of the people who can open the app", "everyone", "people")
		}
		return a.PeopleSet(everyone, names), nil
	})
}

// appGuestPasswordRemoveAction removes the password of an app for guests.
func appGuestPasswordRemoveAction() Action {
	sample := Input{"app": "car-care", "workspace": "ws1", "confirm": true}
	e := act("DELETE /v1/apps/{id}/guest-password", sample, func(in Input) (request.HTTPRequest, error) {
		a, err := in.appRef()
		if err != nil {
			return request.HTTPRequest{}, err
		}
		confirm, err := in.flag("confirm")
		return a.GuestPasswordRemove(confirm), err
	})
	e.Destructive = true
	return e
}

// appDesignSetAction changes the look of an app. A field that is absent stays, and an empty string clears it.
func appDesignSetAction() Action {
	sample := Input{"app": "car-care", "workspace": "ws1", "color": "blue", "icon": "car", "short_name": "Car care", "theme": "auto", "revision": float64(1)}
	return act("PUT /v1/apps/{id}/design", sample, func(in Input) (request.HTTPRequest, error) {
		a, err := in.appRef()
		if err != nil {
			return request.HTTPRequest{}, err
		}
		var body request.DesignBody
		for key, to := range map[string]**string{"color": &body.Color, "icon": &body.Icon, "short_name": &body.ShortName, "theme": &body.Theme} {
			if in[key] == nil {
				continue
			}
			v, err := in.str(key)
			if err != nil {
				return request.HTTPRequest{}, err
			}
			*to = &v
		}
		n, _, err := in.num("revision")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		body.Revision = int64(n)
		return a.DesignSet(body), nil
	})
}

// appChatsAction lists the chat threads of an app.
func appChatsAction() Action {
	sample := Input{"app": "car-care", "workspace": "ws1", "viewer": "owner", "limit": float64(20), "cursor": "01ARZ3NDEKTSV4RRFFQ69G5FAV"}
	return act("GET /v1/apps/{id}/chats", sample, func(in Input) (request.HTTPRequest, error) {
		a, err := in.appRef()
		if err != nil {
			return request.HTTPRequest{}, err
		}
		v, err := in.strs("viewer", "cursor")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		limit, _, err := in.num("limit")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		return a.Chats(v[0], limit, v[1]), nil
	})
}

// appChatDeleteAction deletes one chat thread of an app.
func appChatDeleteAction() Action {
	sample := Input{"app": "car-care", "workspace": "ws1", "thread": "cth_01ARZ3NDEKTSV4RRFFQ69G5FAV", "confirm": true}
	e := act("DELETE /v1/apps/{id}/chats/{thread}", sample, func(in Input) (request.HTTPRequest, error) {
		a, err := in.appRef()
		if err != nil {
			return request.HTTPRequest{}, err
		}
		thread, err := in.reqStr("thread")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		confirm, err := in.flag("confirm")
		return a.ChatDelete(thread, confirm), err
	})
	e.Destructive = true
	return e
}

// appActivityAction reads the activity of an app.
func appActivityAction() Action {
	return act("GET /v1/apps/{id}/activity", Input{"app": "designs", "workspace": "ws1", "limit": float64(20)}, func(in Input) (request.HTTPRequest, error) {
		a, err := in.appRef()
		if err != nil {
			return request.HTTPRequest{}, err
		}
		before, err := in.str("before")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		limit, _, err := in.num("limit")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		return mcpGet(a.ActivityPath(limit, before)), nil
	})
}

// appLogsAction reads the log of an app. The body is bounded from its end: a long log arrives cut.
func appLogsAction() Action {
	sample := Input{"app": "designs", "workspace": "ws1", "source": "service", "level": "error", "trace": "tr_0123456789abcdef",
		"thread": "t1", "since": "1h", "until": "2026-12-22T00:00:00Z", "q": "fail", "limit": float64(200), "cursor": "1.1"}
	return bound(act("GET /v1/apps/{id}/logs", sample, func(in Input) (request.HTTPRequest, error) {
		a, err := in.appRef()
		if err != nil {
			return request.HTTPRequest{}, err
		}
		var q request.LogQuery
		var source string
		for key, to := range map[string]*string{"source": &source, "level": &q.Level, "trace": &q.Trace, "thread": &q.Thread,
			"since": &q.Since, "until": &q.Until, "q": &q.Q, "cursor": &q.Cursor} {
			if *to, err = in.str(key); err != nil {
				return request.HTTPRequest{}, err
			}
		}
		if source != "" {
			q.Sources = []string{source}
		}
		if q.Limit, _, err = in.num("limit"); err != nil {
			return request.HTTPRequest{}, err
		}
		return mcpGet(a.LogsPath(q)), nil
	}), true)
}

// appLogDetailAction turns the detailed logs of an app on or off.
func appLogDetailAction() Action {
	return act("POST /v1/apps/{id}/logs/detail", Input{"app": "designs", "workspace": "ws1", "minutes": float64(30)}, func(in Input) (request.HTTPRequest, error) {
		a, err := in.appRef()
		if err != nil {
			return request.HTTPRequest{}, err
		}
		minutes, ok, err := in.num("minutes")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		if !ok {
			return request.HTTPRequest{}, fmt.Errorf("input field %q is required: the minutes of detailed logs, or 0 to turn them off", "minutes")
		}
		return a.LogDetail(minutes), nil
	})
}

// appRenderAction reads the render check of one version of an app.
func appRenderAction() Action {
	sample := Input{"app": "designs", "workspace": "ws1", "version": float64(3)}
	return act("GET /v1/apps/{id}/renders/{n}", sample, func(in Input) (request.HTTPRequest, error) {
		a, err := in.appRef()
		if err != nil {
			return request.HTTPRequest{}, err
		}
		n, _, err := in.num("version")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		return mcpGet(a.RenderPath(n)), nil
	})
}

// appRenderShotAction reads one screenshot of the render check, as base64.
func appRenderShotAction() Action {
	sample := Input{"app": "designs", "workspace": "ws1", "version": float64(3), "size": "phone"}
	e := bound(act("GET /v1/apps/{id}/renders/{n}/{shot}", sample, func(in Input) (request.HTTPRequest, error) {
		a, err := in.appRef()
		if err != nil {
			return request.HTTPRequest{}, err
		}
		n, _, err := in.num("version")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		size, err := in.reqStr("size")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		return mcpGet(a.RenderShotPath(n, size)), nil
	}), false)
	e.Transform = fileGetTransform
	return e
}

// appDataAction reads the data folder of an app, or one of its files. A file that is not text comes as base64.
func appDataAction() Action {
	e := bound(act("GET /v1/apps/{id}/data", Input{"app": "designs", "workspace": "ws1", "path": "designs/a.png"}, func(in Input) (request.HTTPRequest, error) {
		a, err := in.appRef()
		if err != nil {
			return request.HTTPRequest{}, err
		}
		p, err := in.str("path")
		if err != nil {
			return request.HTTPRequest{}, err
		}
		return mcpGet(a.DataPath(p)), nil
	}), false)
	e.Transform = fileGetTransform
	return e
}

// appFilePut builds the request with no bytes: FileRequest reads the file on the machine of the caller.
func appFilePut(in Input) (request.HTTPRequest, error) {
	a, err := in.appRef()
	if err != nil {
		return request.HTTPRequest{}, err
	}
	if _, err := in.reqStr("path"); err != nil {
		return request.HTTPRequest{}, err
	}
	typ, err := in.reqStr("type")
	if err != nil {
		return request.HTTPRequest{}, err
	}
	field, err := in.reqStr("field")
	return a.FilePut(typ, field, "", nil), err
}
