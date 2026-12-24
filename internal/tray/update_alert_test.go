package tray

import (
	"testing"

	"github.com/trebi-ai/trebi/internal/update"
)

func TestUpdateAlertAvailable(t *testing.T) {
	t.Parallel()
	plan := update.Plan{Kind: update.PlanAvailable, Release: update.Release{Tag: "v0.2.401"}}
	want := UpdateAlert{Title: "Version 0.2.401 is available", Info: "You have version 0.2.400.", OK: "Update", Cancel: "Later"}
	if got := NewUpdateAlert(plan, nil, "0.2.400"); got != want {
		t.Fatalf("alert %+v, want %+v", got, want)
	}
}
