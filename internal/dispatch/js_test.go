package dispatch_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/dispatch"
)

func TestEvalExtractVars(t *testing.T) {
	t.Parallel()
	r := dispatch.EvalMatch(context.Background(),
		"event.from === 'alice'",
		"({from: event.sender, body: event.text})",
		map[string]any{"sender": "alice", "text": "hi"},
	)
	if r.Error != "" || !r.Matched {
		t.Fatalf("%+v", r)
	}
	if r.Vars["from"] != "alice" || r.Vars["body"] != "hi" {
		t.Fatalf("vars=%v", r.Vars)
	}
}

func TestEvalMatchError(t *testing.T) {
	t.Parallel()
	// goja may throw on undefined property access depending on code;
	// use an explicit throw for a deterministic error.
	_ = dispatch.EvalMatch(context.Background(), "event.nope.deep.x", "", map[string]any{})
	r := dispatch.EvalMatch(context.Background(), "throw new Error('boom')", "", map[string]any{})
	if r.Error == "" {
		t.Fatal("expected error")
	}
}

// TestEvalMatchJSONNumber proves a payload decoded with UseNumber reads as
// JS numbers. JS itself rounds an integer above 2^53.
func TestEvalMatchJSONNumber(t *testing.T) {
	t.Parallel()
	ev := map[string]any{
		"n":     json.Number("7"),
		"ratio": json.Number("0.5"),
		"list":  []any{json.Number("1")},
		"id":    json.Number("1234567890123456789"),
	}
	for _, m := range []string{"event.n === 7", "event.n + 1 === 8", "event.ratio === 0.5", "event.list[0] === 1", "typeof event.id === 'number'"} {
		if r := dispatch.EvalMatch(context.Background(), m, "", ev); r.Error != "" || !r.Matched {
			t.Fatalf("%s: %+v", m, r)
		}
	}
	r := dispatch.EvalMatch(context.Background(), "true", "({n: event.n})", ev)
	if r.Vars["n"] != "7" {
		t.Fatalf("vars = %v", r.Vars)
	}
	if _, ok := ev["n"].(json.Number); !ok {
		t.Fatal("EvalMatch changed the caller's payload")
	}
}

func TestCompileExpr(t *testing.T) {
	t.Parallel()
	for _, expr := range []string{"steps.dump.size > 3", "!failed('x') && success('y')", "({who: event.sender})", "inputs.mode === 'full'"} {
		if err := dispatch.CompileExpr(expr); err != nil {
			t.Errorf("%q: %v", expr, err)
		}
	}
	for _, expr := range []string{"steps.dump.size >", "((", "var x = 1", ""} {
		if err := dispatch.CompileExpr(expr); err == nil || !strings.Contains(err.Error(), "SyntaxError") {
			t.Errorf("%q: err = %v, want a syntax error", expr, err)
		}
	}
}

func TestEvalExpr(t *testing.T) {
	t.Parallel()
	globals := map[string]any{
		"steps":  map[string]map[string]any{"dump": {"size": int64(3), "rows": []any{map[string]any{"a": 1.0}, "b"}, "none": []any{}}},
		"failed": func(id string) bool { return id == "x" },
	}
	cases := []struct {
		name string
		expr string
		want bool
		err  string
	}{
		{"a Go function reads a step", "failed('x')", true, ""},
		{"a Go function reads another step", "failed('y')", false, ""},
		{"a step value", "steps.dump.size > 2", true, ""},
		{"a false value", "steps.dump.size > 5", false, ""},
		{"a truthy number", "1", true, ""},
		{"zero", "0", false, ""},
		{"a run error", "nope.x", false, "ReferenceError"},
		{"the count of a list", "steps.dump.rows.count === 2 && steps.dump.rows.length === 2", true, ""},
		{"the count of an empty list", "steps.dump.none.count > 0", false, ""},
		{"the count of a value that is absent", "steps.dump.nope.count > 0", false, "TypeError"},
		{"a syntax error", "((", false, "SyntaxError"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := dispatch.EvalExpr(context.Background(), tc.expr, globals)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %v, %v; want %v", got, err, tc.want)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := dispatch.EvalExpr(ctx, "true", nil); err == nil || err.Error() != "js cancelled" {
		t.Fatalf("a cancelled context: %v", err)
	}
}
