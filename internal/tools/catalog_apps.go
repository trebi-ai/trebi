package tools

import (
	"fmt"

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
	return map[string]Action{
		"list":            appListAction(),
		"get":             appGetAction(),
		"start":           act("POST /v1/apps/{id}/start", one, appControl(request.AppRef.Start)),
		"stop":            act("POST /v1/apps/{id}/stop", one, appControl(request.AppRef.Stop)),
		"restart":         act("POST /v1/apps/{id}/restart", one, appControl(request.AppRef.Restart)),
		"approval_decide": appApprovalDecideAction(),
		"logs":            appLogsAction(),
		"log_detail":      appLogDetailAction(),
		"data":            appDataAction(),
		"network": act("GET /v1/apps/network", Input{}, func(Input) (request.HTTPRequest, error) {
			return mcpGet(request.BuildAppNetworkGetPath()), nil
		}),
		"network_set": appNetworkSetAction(),
		"restore":     appRestoreAction(),
		"rename":      appRenameAction(),
		"agents_set":  appAgentsSetAction(),
		"activity":    appActivityAction(),
		"design_options": act("GET /v1/apps/design", Input{}, func(Input) (request.HTTPRequest, error) {
			return request.DesignKit(), nil
		}),
		"design_set":   appDesignSetAction(),
		"design_reset": act("DELETE /v1/apps/{id}/design", one, appControl(request.AppRef.DesignReset)),
	}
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

// appRestoreAction saves the files of an old version as a new version.
func appRestoreAction() Action {
	return act("POST /v1/apps/{id}/restore", Input{"app": "designs", "workspace": "ws1", "version": float64(2)}, func(in Input) (request.HTTPRequest, error) {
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
		return a.Restore(n), nil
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
