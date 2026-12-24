package pricing

import (
	"math"
	"testing"
)

const epsilon = 1e-9

func TestApplyRatesComputesCostFromRates(t *testing.T) {
	t.Parallel()
	u := &TokenUsage{
		Model:         "claude",
		Input:         1_000_000,
		Output:        1_000_000,
		CacheRead:     1_000_000,
		CacheCreation: 1_000_000,
	}
	u.ApplyRates()
	// claude builtin: 3.0 + 15.0 + 0.30 + 3.75 per million each.
	want := 3.0 + 15.0 + 0.30 + 3.75
	if math.Abs(u.CostUSD-want) > epsilon {
		t.Fatalf("CostUSD = %v, want %v", u.CostUSD, want)
	}
}

func TestApplyRatesIsIdempotent(t *testing.T) {
	t.Parallel()
	(*TokenUsage)(nil).ApplyRates() // no-op
	u := &TokenUsage{Model: "claude", Input: 500_000, Output: 200_000}
	u.ApplyRates()
	first := u.CostUSD
	u.ApplyRates()
	if math.Abs(u.CostUSD-first) > epsilon {
		t.Fatalf("CostUSD changed on second ApplyRates: %v != %v", u.CostUSD, first)
	}
}

func TestTableApplyOverrides(t *testing.T) {
	t.Parallel()
	tbl := NewTable(map[string]Rates{
		"model-x": {Input: 100.0},
	})
	u := &TokenUsage{Model: "model-x", Input: 1_000_000}
	tbl.apply(u)
	if math.Abs(u.CostUSD-100.0) > epsilon {
		t.Fatalf("override CostUSD = %v, want 100.0", u.CostUSD)
	}
	tbl = NewTable(map[string]Rates{
		"model-y": {Input: 50.0},
	})
	tbl.apply(u)
	// model-x falls back to builtin default: 3.0 per million input.
	if math.Abs(u.CostUSD-3.0) > epsilon {
		t.Fatalf("after replace CostUSD = %v, want 3.0", u.CostUSD)
	}
}

func TestApplyRatesHarnessCostWins(t *testing.T) {
	t.Parallel()
	u := &TokenUsage{Model: "claude", Input: 1_000_000, HarnessUSD: 0.5}
	u.ApplyRates()
	if u.CostUSD != 0.5 || u.Billed != 1_000_000 {
		t.Fatalf("usage = %+v, want the harness cost 0.5", u)
	}
}
