package tools

import (
	"fmt"

	"github.com/trebi-ai/trebi/internal/request"
)

// routingActions are the connector actions that read and change the routes
// of one connection in one workspace.
func routingActions() map[string]Action {
	return map[string]Action{
		"routing_list": act("GET /v1/workspaces/{id}/routing", Input{"workspace": "ws1"}, func(r *reader) request.HTTPRequest {
			return mcpGet(request.BuildRoutingListPath(r.reqStr("workspace")))
		}),
		"routing_get": act("GET /v1/workspaces/{id}/connectors/{ref}/routing", Input{"workspace": "ws1", "connector": "gmail"}, func(r *reader) request.HTTPRequest {
			return request.BuildRoutingGet(r.reqStr("workspace"), r.reqStr("connector"))
		}),
		"routing_set": act("PATCH /v1/workspaces/{id}/connectors/{ref}/routing", Input{
			"workspace": "ws1", "connector": "gmail", "if_match": "\"h\"", "mode": "on", "notes": "Billing goes to ops.",
			"unsure": "ask", "no_fit": "drop", "sure_at": 0.7,
			"routes":        []any{map[string]any{"agent": "ops", "gets": "chosen", "use_for": "Billing questions"}},
			"remove_routes": []any{"rt_0123456789"},
			"rules":         []any{map[string]any{"sender_is": "a@b.co", "to": "ops"}},
		}, func(r *reader) request.HTTPRequest {
			v := r.reqStrs("workspace", "connector")
			ifMatch := r.str("if_match")
			return request.BuildRoutingSet(v[0], v[1], r.routingPatch(), ifMatch)
		}),
		"route_test": act("POST /v1/workspaces/{id}/connectors/{ref}/routing/test", Input{
			"workspace": "ws1", "connector": "gmail", "event_ids": []any{"01ABC"}, "text": "Please send the invoice.",
			"from": "a@b.co", "subject": "Invoice", "room": "inbox",
			"mode": "on", "notes": "Billing goes to ops.", "unsure": "ask", "no_fit": "drop", "sure_at": 0.7,
			"routes":        []any{map[string]any{"agent": "ops", "gets": "chosen", "use_for": "Billing questions"}},
			"remove_routes": []any{"rt_0123456789"},
			"rules":         []any{map[string]any{"sender_is": "a@b.co", "to": "ops"}},
		}, func(r *reader) request.HTTPRequest {
			v := r.reqStrs("workspace", "connector")
			t := request.ConnectorRouteTest{
				EventIDs: r.strList("event_ids"), Text: r.str("text"), From: r.str("from"), Subject: r.str("subject"), Room: r.str("room"),
				Routing: request.BuildRoutingSet(v[0], v[1], r.routingPatch(), "").Body.(map[string]any), // the daemon checks the values
			}
			if len(t.Routing) == 0 {
				t.Routing = nil
			}
			return request.BuildConnectorRouteTest(v[0], v[1], t)
		}),
	}
}

// routingPatch reads the patch fields of routing_set. An absent field stays
// nil, so the daemon leaves it alone.
func (r *reader) routingPatch() request.RoutingPatch {
	p := request.RoutingPatch{
		Mode: r.presentStr("mode"), Notes: r.presentStr("notes"), Unsure: r.presentStr("unsure"), NoFit: r.presentStr("no_fit"),
	}
	if v, ok := r.in["sure_at"]; ok && v != nil {
		f, isNum := v.(float64)
		if !isNum {
			r.fail(fmt.Errorf("input field %q must be a number", "sure_at"))
			return p
		}
		p.SureAt = &f
	}
	p.Routes, _ = r.objList("routes")
	p.RemoveRoutes = r.strList("remove_routes")
	if rules, ok := r.objList("rules"); ok {
		p.Rules = &rules
	}
	return p
}

// objList reads one array-of-objects field. ok is false when it is absent.
func (r *reader) objList(key string) (out []map[string]any, ok bool) {
	v, exists := r.in[key]
	if !exists || v == nil {
		return nil, false
	}
	arr, isArr := v.([]any)
	if !isArr {
		r.fail(fmt.Errorf("input field %q must be an array of objects", key))
		return nil, false
	}
	out = make([]map[string]any, len(arr))
	for i, e := range arr {
		m, isMap := e.(map[string]any)
		if !isMap {
			r.fail(fmt.Errorf("input field %q must be an array of objects", key))
			return nil, false
		}
		out[i] = m
	}
	return out, true
}
