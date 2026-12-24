package connectors

import (
	"context"
	"fmt"
	"testing"

	"github.com/trebi-ai/trebi/internal/routing"
)

func (e *routerEnv) rowCounts() []int {
	e.t.Helper()
	var out []int
	for _, tbl := range []string{"event_outcomes", "route_choices", "decisions", "event_queue", "events"} {
		var n int
		if err := e.st.DB().QueryRow(`SELECT COUNT(*) FROM ` + tbl).Scan(&n); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

func (e *routerEnv) routeTest(in RouteTestInput) RouteTestReport {
	e.t.Helper()
	in.Workspace, in.Connection = e.wsID, "email"
	rep, err := e.svc.RouteTest(context.Background(), in)
	if err != nil {
		e.t.Fatal(err)
	}
	return rep
}

func TestRouteTestStoresNothing(t *testing.T) {
	e := newRouterEnv(t, chosenRoutes(rtA, rtB), sureAlpha())
	id := e.send("m1", "t1", "ann@x.io", "hello")
	e.decide()
	before, calls := e.rowCounts(), e.fake.Calls()
	rules := []routing.Rule{{Field: routing.RuleTextHas, Value: "invoice", To: "beta"}}
	e.routeTest(RouteTestInput{EventIDs: []string{id}, Text: "an invoice", Routing: &routing.Patch{Rules: &rules}})
	e.routeTest(RouteTestInput{Text: "other words"})
	eq(t, fmt.Sprint(e.rowCounts()), fmt.Sprint(before))
	eq(t, e.fake.Calls(), calls+1)
}
