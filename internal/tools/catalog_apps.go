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
func (r *reader) appRef() request.AppRef {
	return request.AppRef{Ref: r.reqStr("app"), Workspace: r.str("workspace")}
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
		"network": act("GET /v1/apps/network", Input{}, func(*reader) request.HTTPRequest {
			return mcpGet(request.BuildAppNetworkGetPath())
		}),
		"network_set": appNetworkSetAction(),
		"restore":     appRestoreAction(),
		"points": act("GET /v1/apps/{id}/points", one, func(r *reader) request.HTTPRequest {
			return mcpGet(r.appRef().PointsPath())
		}),
		"points_take":    act("POST /v1/apps/{id}/points", one, appControl(request.AppRef.PointTake)),
		"points_restore": appPointRestoreAction(),
		"rename":         appRenameAction(),
		"schedule_run":   appScheduleRunAction(),
		"reminders":      appRemindersAction(),
		"agents_set":     appAgentsSetAction(),
		"people_set":     appPeopleSetAction(),
		"activity":       appActivityAction(),
		"design_options": act("GET /v1/apps/design", Input{}, func(*reader) request.HTTPRequest {
			return request.DesignKit()
		}),
		"design_set":   appDesignSetAction(),
		"design_reset": act("DELETE /v1/apps/{id}/design", one, appControl(request.AppRef.DesignReset)),
		"chats":        appChatsAction(),
		"chat_delete":  appChatDeleteAction(),

		"guest_password_remove": appGuestPasswordRemoveAction(),
	}
	actions["file_put"] = act("POST /v1/apps/{id}/files", Input{"app": "car-care", "workspace": "ws1", "type": "service", "field": "receipt", "path": "./receipt.jpg"}, appFilePut)
	actions["file_get"] = act("GET /v1/apps/{id}/files/{path...}", Input{"app": "car-care", "workspace": "ws1", "path": "files/service/01abc.jpg", "thumb": float64(256)}, appFileGet)
	maps.Copy(actions, insightActions())
	maps.Copy(actions, recordActions())
	maps.Copy(actions, operationActions())
	return actions
}

// FileRequest reads the file of app file_put from the local disk, and gives the request that sends it. Only a caller on the machine of the file may use it.
func FileRequest(in Input) (request.HTTPRequest, error) {
	return builder(func(r *reader) request.HTTPRequest {
		a := r.appRef()
		p := r.reqStr("path")
		typ := r.reqStr("type")
		field := r.reqStr("field")
		if r.err != nil {
			return request.HTTPRequest{}
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return r.fail(err)
		}
		return a.FilePut(typ, field, filepath.Base(p), data)
	})(in)
}

func appFileGet(r *reader) request.HTTPRequest {
	return r.appRef().FileGet(r.reqStr("path"), r.int("thumb"), true)
}

// insightActions are the actions of the app tool on the usage and the problems of an app.
func insightActions() map[string]Action {
	one := Input{"app": "car-care", "workspace": "ws1", "problem": "prb_1"}
	return map[string]Action{
		"usage": act("GET /v1/apps/{id}/usage", Input{"app": "car-care", "workspace": "ws1", "range": "30d"}, func(r *reader) request.HTTPRequest {
			return mcpGet(r.appRef().UsagePath(r.str("range")))
		}),
		"problems": act("GET /v1/apps/{id}/problems", Input{"app": "car-care", "workspace": "ws1", "state": "resolved", "limit": float64(20), "cursor": "1.prb_1"}, func(r *reader) request.HTTPRequest {
			a := r.appRef()
			v := r.strs("state", "cursor")
			return mcpGet(a.ProblemsPath(v[0], v[1], r.int("limit")))
		}),
		"problem": bound(act("GET /v1/apps/{id}/problems/{pid}", one, func(r *reader) request.HTTPRequest {
			return mcpGet(r.appRef().ProblemPath(r.reqStr("problem")))
		}), false),
		"problem_set": act("POST /v1/apps/{id}/problems/{pid}/state", Input{"app": "car-care", "workspace": "ws1", "problem": "prb_1", "state": "resolved"}, func(r *reader) request.HTTPRequest {
			a := r.appRef()
			return a.ProblemSet(r.reqStr("problem"), r.reqStr("state"))
		}),
		"problem_ask": act("POST /v1/apps/{id}/problems/{pid}/ask", one, func(r *reader) request.HTTPRequest {
			return r.appRef().ProblemAsk(r.reqStr("problem"))
		}),
	}
}

// recordActions are the actions of the app tool on the records of an app.
func recordActions() map[string]Action { //nolint:funlen // one builder for each action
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
		"records": act("GET /v1/apps/{id}/records", types, func(r *reader) request.HTTPRequest {
			return mcpGet(r.appRef().RecordTypesPath())
		}),
		"record_list": recordAction("GET /v1/apps/{id}/records/{type}", list, func(a request.AppRef, typ string, r *reader) request.HTTPRequest {
			return mcpGet(a.RecordListPath(typ, request.RecordQuery{
				Q: r.str("q"), Sort: r.str("sort"), Cursor: r.str("cursor"), Where: r.recordWhere(), Limit: r.int("limit"),
				Count: r.flag("count"),
			}))
		}),
		"record_get": recordAction("GET /v1/apps/{id}/records/{type}/{rid}", one, func(a request.AppRef, typ string, r *reader) request.HTTPRequest {
			return mcpGet(a.RecordGetPath(typ, r.reqStr("id")))
		}),
		"record_add": recordAction("POST /v1/apps/{id}/records/{type}", add, func(a request.AppRef, typ string, r *reader) request.HTTPRequest {
			w := r.recordWrite()
			w.ID = r.str("id")
			return a.RecordAdd(typ, w)
		}),
		"record_change": recordAction("PATCH /v1/apps/{id}/records/{type}/{rid}", change, func(a request.AppRef, typ string, r *reader) request.HTTPRequest {
			id := r.reqStr("id")
			w := r.recordWrite()
			w.IfRevision = r.ifRevision()
			return a.RecordChange(typ, id, w)
		}),
		"record_remove": recordAction("DELETE /v1/apps/{id}/records/{type}/{rid}", remove, func(a request.AppRef, typ string, r *reader) request.HTTPRequest {
			return a.RecordRemove(typ, r.reqStr("id"), r.ifRevision())
		}),
		"record_aggregate": recordAction("GET /v1/apps/{id}/records/{type}/aggregate", totals, func(a request.AppRef, typ string, r *reader) request.HTTPRequest {
			var q request.RecordAggQuery
			q.Q = r.str("q")
			q.Where = r.recordWhere()
			q.Group = r.strList("group")
			q.Measure = r.strList("measure")
			if len(q.Measure) == 0 {
				return r.fail(fmt.Errorf("input field %q is required: count, sum(f), avg(f), min(f), or max(f)", "measure"))
			}
			q.Limit = r.int("limit")
			return mcpGet(a.RecordAggregatePath(typ, q))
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
	e := recordAction("GET /v1/apps/{id}/records/{type}/export", sample, func(a request.AppRef, typ string, r *reader) request.HTTPRequest {
		return mcpGet(a.ExportPath(typ, r.str("format"), r.flag("labels")))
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
	call := act("POST /v1/apps/{id}/operations/{op}/call", run, func(r *reader) request.HTTPRequest {
		a := r.appRef()
		op := r.reqStr("op")
		var input json.RawMessage
		if r.in["input"] != nil {
			var err error
			if input, err = json.Marshal(r.in["input"]); err != nil {
				return r.fail(err)
			}
		}
		return a.OperationCall(op, input, r.flag("confirm"))
	})
	call.Destructive = true
	return map[string]Action{
		"operations": act("GET /v1/apps/{id}/operations", list, func(r *reader) request.HTTPRequest {
			return mcpGet(r.appRef().OperationsPath(r.str("q"), r.str("kind"), r.str("cursor")))
		}),
		"describe": act("GET /v1/apps/{id}/operations/{op}", one, func(r *reader) request.HTTPRequest {
			return mcpGet(r.appRef().OperationPath(r.reqStr("op")))
		}),
		"call": call,
	}
}

// recordAction is an action on the records of one type: it reads app, workspace, and record.
func recordAction(route string, sample Input, build func(request.AppRef, string, *reader) request.HTTPRequest) Action {
	return act(route, sample, func(r *reader) request.HTTPRequest {
		a := r.appRef()
		typ := r.reqStr("record")
		a.As = r.str("as")
		return build(a, typ, r)
	})
}

// recordWhere reads where: each filter is a text field:op:value, or an object {field, op, value}. A list value of the op in becomes one text.
func (r *reader) recordWhere() []string {
	bad := fmt.Errorf("input field %q must be a list of field:op:value texts, or of {field, op, value} objects", "where")
	if r.in["where"] == nil {
		return nil
	}
	list, ok := r.in["where"].([]any)
	if !ok {
		r.fail(bad)
		return nil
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
					r.fail(bad)
					return nil
				}
			}
			if field == "" || op == "" {
				r.fail(bad)
				return nil
			}
			out[i] = field + ":" + op + ":" + strings.Join(texts, "|")
		default:
			r.fail(bad)
			return nil
		}
	}
	return out
}

// recordWrite reads fields, the required values of an add or a change.
func (r *reader) recordWrite() core.RecordWrite {
	var w core.RecordWrite
	if r.obj("fields") == nil {
		r.fail(fmt.Errorf("input field %q is required: the values of the record", "fields"))
	}
	r.decode("fields", &w.Fields)
	return w
}

// ifRevision reads if_revision, nil when it is absent.
func (r *reader) ifRevision() *int64 {
	n, ok := r.num("if_revision")
	if !ok {
		return nil
	}
	v := int64(n)
	return &v
}

// appControl makes the handler of a control of one app (a start, a stop, or a restart).
func appControl(build func(request.AppRef) request.HTTPRequest) func(*reader) request.HTTPRequest {
	return func(r *reader) request.HTTPRequest {
		return build(r.appRef())
	}
}

// appScheduleRunAction runs one schedule of an app now.
func appScheduleRunAction() Action {
	return act("POST /v1/apps/{id}/schedules/{name}/run", Input{"app": "designs", "workspace": "ws1", "name": "morning"}, func(r *reader) request.HTTPRequest {
		a := r.appRef()
		name := r.str("name")
		if name == "" {
			return r.fail(errors.New("name is required"))
		}
		return a.ScheduleRun(name)
	})
}

// appRemindersAction lists the reminders of an app that wait.
func appRemindersAction() Action {
	return act("GET /v1/apps/{id}/reminders", Input{"app": "designs", "workspace": "ws1", "limit": float64(20)}, func(r *reader) request.HTTPRequest {
		return r.appRef().Reminders(r.int("limit"))
	})
}

// appListAction lists the apps of a workspace.
func appListAction() Action {
	return act("GET /v1/apps", Input{"workspace": "ws1"}, func(r *reader) request.HTTPRequest {
		return mcpGet(request.BuildAppListPath(r.str("workspace"), r.str("cursor"), r.int("limit")))
	})
}

// appGetAction reads the view of one app.
func appGetAction() Action {
	return act("GET /v1/apps/{id}", Input{"app": "designs", "workspace": "ws1"}, func(r *reader) request.HTTPRequest {
		a := r.appRef()
		if err := reservedApp(a); err != nil {
			return r.fail(err)
		}
		return mcpGet(a.GetPath())
	})
}

// appApprovalDecideAction lets a person allow or deny an app.
func appApprovalDecideAction() Action {
	return act("POST /v1/apps/{id}/approval/decide", Input{"app": "designs", "workspace": "ws1", "decision": "allow"}, func(r *reader) request.HTTPRequest {
		return r.appRef().ApprovalDecide(r.reqStr("decision") == "allow")
	})
}

// appReviewAction starts a security review of an app.
func appReviewAction() Action {
	return act("POST /v1/apps/{id}/reviews", Input{"app": "designs", "workspace": "ws1", "level": "full", "version": float64(3)}, func(r *reader) request.HTTPRequest {
		return r.appRef().Review(r.reqStr("level"), r.int("version"))
	})
}

// appNetworkSetAction puts the app address on the private network or takes it off.
func appNetworkSetAction() Action {
	return act("PUT /v1/apps/network", Input{"mode": "tailnet"}, func(r *reader) request.HTTPRequest {
		return request.BuildAppNetworkSet(r.reqStr("mode"))
	})
}

// appPointRestoreAction puts the data of a restore point back.
func appPointRestoreAction() Action {
	sample := Input{"app": "designs", "workspace": "ws1", "point": "01ja2b3c4d5e6f7g8h9j0k1pnt", "confirm": true}
	e := act("POST /v1/apps/{id}/points/{point}/restore", sample, func(r *reader) request.HTTPRequest {
		return r.appRef().PointRestore(r.reqStr("point"), r.flag("confirm"))
	})
	e.Destructive = true
	return e
}

// appRestoreAction saves the files of an old version as a new version.
func appRestoreAction() Action {
	return act("POST /v1/apps/{id}/restore", Input{"app": "designs", "workspace": "ws1", "version": float64(2), "force": true, "confirm": true}, func(r *reader) request.HTTPRequest {
		a := r.appRef()
		n, ok := r.num("version")
		if !ok || n < 1 {
			return r.fail(fmt.Errorf("input field %q is required: the version to go back to, from 1", "version"))
		}
		return a.Restore(n, r.flag("force"), r.flag("confirm"))
	})
}

// appRenameAction changes the name of an app.
func appRenameAction() Action {
	return act("POST /v1/apps/{id}/rename", Input{"app": "designs", "workspace": "ws1", "name": "designer"}, func(r *reader) request.HTTPRequest {
		a := r.appRef()
		name := r.str("name")
		if name == "" {
			return r.fail(fmt.Errorf("input field %q is required: the new name of the app", "name"))
		}
		return a.Rename(name)
	})
}

// appAgentsSetAction sets the agents that use an app beside its owner.
func appAgentsSetAction() Action {
	return act("PUT /v1/apps/{id}/agents", Input{"app": "designs", "workspace": "ws1", "agents": []any{"cmo"}}, func(r *reader) request.HTTPRequest {
		a := r.appRef()
		names := r.strList("agents")
		if names == nil {
			return r.fail(fmt.Errorf("input field %q is required: the agents that use the app, or an empty list", "agents"))
		}
		return a.SetAgents(names)
	})
}

// appPeopleSetAction sets who can open an app.
func appPeopleSetAction() Action {
	sample := Input{"app": "designs", "workspace": "ws1", "everyone": false, "people": []any{"Emma"}}
	return act("PUT /v1/apps/{id}/people", sample, func(r *reader) request.HTTPRequest {
		a := r.appRef()
		names := r.strList("people")
		everyone := r.flag("everyone")
		if names == nil && r.in["everyone"] == nil {
			return r.fail(fmt.Errorf("give %q, or %q: the list of the people who can open the app", "everyone", "people"))
		}
		return a.PeopleSet(everyone, names)
	})
}

// appGuestPasswordRemoveAction removes the password of an app for guests.
func appGuestPasswordRemoveAction() Action {
	sample := Input{"app": "car-care", "workspace": "ws1", "confirm": true}
	e := act("DELETE /v1/apps/{id}/guest-password", sample, func(r *reader) request.HTTPRequest {
		return r.appRef().GuestPasswordRemove(r.flag("confirm"))
	})
	e.Destructive = true
	return e
}

// appDesignSetAction changes the look of an app. A field that is absent stays, and an empty string clears it.
func appDesignSetAction() Action {
	sample := Input{"app": "car-care", "workspace": "ws1", "color": "blue", "icon": "car", "short_name": "Car care", "theme": "auto", "revision": float64(1)}
	return act("PUT /v1/apps/{id}/design", sample, func(r *reader) request.HTTPRequest {
		a := r.appRef()
		var body request.DesignBody
		for key, to := range map[string]**string{"color": &body.Color, "icon": &body.Icon, "short_name": &body.ShortName, "theme": &body.Theme} {
			if r.in[key] == nil {
				continue
			}
			v := r.str(key)
			*to = &v
		}
		body.Revision = int64(r.int("revision"))
		return a.DesignSet(body)
	})
}

// appChatsAction lists the chat threads of an app.
func appChatsAction() Action {
	sample := Input{"app": "car-care", "workspace": "ws1", "viewer": "owner", "limit": float64(20), "cursor": "01ARZ3NDEKTSV4RRFFQ69G5FAV"}
	return act("GET /v1/apps/{id}/chats", sample, func(r *reader) request.HTTPRequest {
		a := r.appRef()
		v := r.strs("viewer", "cursor")
		return a.Chats(v[0], r.int("limit"), v[1])
	})
}

// appChatDeleteAction deletes one chat thread of an app.
func appChatDeleteAction() Action {
	sample := Input{"app": "car-care", "workspace": "ws1", "thread": "cth_01ARZ3NDEKTSV4RRFFQ69G5FAV", "confirm": true}
	e := act("DELETE /v1/apps/{id}/chats/{thread}", sample, func(r *reader) request.HTTPRequest {
		return r.appRef().ChatDelete(r.reqStr("thread"), r.flag("confirm"))
	})
	e.Destructive = true
	return e
}

// appActivityAction reads the activity of an app.
func appActivityAction() Action {
	return act("GET /v1/apps/{id}/activity", Input{"app": "designs", "workspace": "ws1", "limit": float64(20)}, func(r *reader) request.HTTPRequest {
		a := r.appRef()
		before := r.str("before")
		return mcpGet(a.ActivityPath(r.int("limit"), before))
	})
}

// appLogsAction reads the log of an app. The body is bounded from its end: a long log arrives cut.
func appLogsAction() Action {
	sample := Input{"app": "designs", "workspace": "ws1", "source": "service", "level": "error", "trace": "tr_0123456789abcdef",
		"thread": "t1", "since": "1h", "until": "2026-12-22T00:00:00Z", "q": "fail", "limit": float64(200), "cursor": "1.1"}
	return bound(act("GET /v1/apps/{id}/logs", sample, func(r *reader) request.HTTPRequest {
		a := r.appRef()
		q := request.LogQuery{
			Level: r.str("level"), Trace: r.str("trace"), Thread: r.str("thread"), Since: r.str("since"), Until: r.str("until"),
			Q: r.str("q"), Cursor: r.str("cursor"),
		}
		if source := r.str("source"); source != "" {
			q.Sources = []string{source}
		}
		q.Limit = r.int("limit")
		return mcpGet(a.LogsPath(q))
	}), true)
}

// appLogDetailAction turns the detailed logs of an app on or off.
func appLogDetailAction() Action {
	return act("POST /v1/apps/{id}/logs/detail", Input{"app": "designs", "workspace": "ws1", "minutes": float64(30)}, func(r *reader) request.HTTPRequest {
		a := r.appRef()
		minutes, ok := r.num("minutes")
		if !ok {
			return r.fail(fmt.Errorf("input field %q is required: the minutes of detailed logs, or 0 to turn them off", "minutes"))
		}
		return a.LogDetail(minutes)
	})
}

// appRenderAction reads the render check of one version of an app.
func appRenderAction() Action {
	sample := Input{"app": "designs", "workspace": "ws1", "version": float64(3)}
	return act("GET /v1/apps/{id}/renders/{n}", sample, func(r *reader) request.HTTPRequest {
		return mcpGet(r.appRef().RenderPath(r.int("version")))
	})
}

// appRenderShotAction reads one screenshot of the render check, as base64.
func appRenderShotAction() Action {
	sample := Input{"app": "designs", "workspace": "ws1", "version": float64(3), "size": "phone"}
	e := bound(act("GET /v1/apps/{id}/renders/{n}/{shot}", sample, func(r *reader) request.HTTPRequest {
		return mcpGet(r.appRef().RenderShotPath(r.int("version"), r.reqStr("size")))
	}), false)
	e.Transform = fileGetTransform
	return e
}

// appDataAction reads the data folder of an app, or one of its files. A file that is not text comes as base64.
func appDataAction() Action {
	e := bound(act("GET /v1/apps/{id}/data", Input{"app": "designs", "workspace": "ws1", "path": "designs/a.png"}, func(r *reader) request.HTTPRequest {
		return mcpGet(r.appRef().DataPath(r.str("path")))
	}), false)
	e.Transform = fileGetTransform
	return e
}

// appFilePut builds the request with no bytes: FileRequest reads the file on the machine of the caller.
func appFilePut(r *reader) request.HTTPRequest {
	a := r.appRef()
	r.reqStr("path")
	return a.FilePut(r.reqStr("type"), r.reqStr("field"), "", nil)
}
