package policies_test

import (
	"testing"

	"github.com/trebi-ai/trebi/internal/decisions"
	"github.com/trebi-ai/trebi/internal/decisions/policies"
)

func TestPickRouteTable(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		unsure, noFit string
		dist          map[string]float64
		outcome       decisions.Outcome
		method        string
		route         string
	}{
		{"sure route", "ask", "drop", map[string]float64{"r1": 0.8, "r2": 0.1, "nobody": 0.1}, policies.RouteChosen, policies.MethodRouter, "rt_1111111111"},
		{"sure nobody drop", "ask", "drop", map[string]float64{"r1": 0.1, "nobody": 0.9}, policies.RouteNobody, "", ""},
		{"sure nobody ask", "ask", "ask", map[string]float64{"r1": 0.1, "nobody": 0.9}, policies.RouteAsk, "", ""},
		{"unsure ask", "ask", "drop", map[string]float64{"r1": 0.5, "r2": 0.3, "nobody": 0.2}, policies.RouteAsk, "", ""},
		{"unsure guess", "guess", "drop", map[string]float64{"r1": 0.2, "r2": 0.5, "nobody": 0.3}, policies.RouteChosen, policies.MethodGuess, "rt_2222222222"},
		{"guess when nobody leads", "guess", "drop", map[string]float64{"r1": 0.3, "r2": 0.1, "nobody": 0.6}, policies.RouteChosen, policies.MethodGuess, "rt_1111111111"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state := policies.RouteState(routeInput(tc.unsure, tc.noFit))
			q := decisions.Question{ID: "route", Type: decisions.TypeChoice, Shares: true,
				Options: append(append([]decisions.Option{}, state.Choices...), decisions.Option{Key: "nobody"})}
			a := q.Normalize(decisions.Answer{ID: "route", Distribution: tc.dist})
			got := policies.PickRoute(a, state)
			if got.Outcome != tc.outcome || got.Method != tc.method || (tc.outcome == policies.RouteChosen && got.RouteID != tc.route) {
				t.Fatalf("pick = %+v", got)
			}
		})
	}
}

func routeInput(unsure, noFit string) policies.RouteInput {
	return policies.RouteInput{Connection: "gmail", SureAt: 0.7, Unsure: unsure, NoFit: noFit, Text: "hello", Choices: []policies.RouteChoice{
		{Key: "r1", RouteID: "rt_1111111111", Target: "a", TargetKind: "agent", UseFor: "x"},
		{Key: "r2", RouteID: "rt_2222222222", Target: "b", TargetKind: "job", UseFor: "y"},
	}}
}
