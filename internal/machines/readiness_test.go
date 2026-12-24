package machines

import (
	"context"
	"reflect"
	"testing"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/secrets"
)

func TestReadiness(t *testing.T) {
	testHome(t)
	ctx := context.Background()
	st := openStore(t)
	if err := secrets.Set("openai_key", "x"); err != nil {
		t.Fatal(err)
	}
	conns := fakeConns{
		rows: []map[string]any{
			{"id": "con_slack", "slug": "slack", "provenance": "managed", "login": map[string]any{"state": "connected"}},
			{"id": "con_gh", "slug": "github", "provenance": "managed", "login": map[string]any{"state": "auth_required"}},
		},
		res: map[string]connectors.Resolved{
			"slack":  {ID: "con_slack", Inputs: map[string]string{"SLACK_TOKEN": "secret:slack_token"}},
			"github": {ID: "con_gh"},
		},
		errs: map[string]error{"linear": connectors.ErrNotInstalled},
	}
	ready := fakeAuth{"claude": authState(1), "codex": authState(0)}
	loc := fakeLocator{"claude": true, "codex": true, "opencode": true}

	for _, tc := range []struct {
		name  string
		needs Needs
		want  []Item
	}{
		{
			name:  "all ready",
			needs: Needs{Harness: "claude", Secrets: []string{"openai_key"}},
			want: []Item{
				{KindHarness, "claude", StateReady, ""},
				{KindSecret, "openai_key", StateReady, ""},
			},
		},
		{
			name:  "default harness",
			needs: Needs{},
			want:  []Item{{KindHarness, "claude", StateReady, ""}},
		},
		{
			name:  "missing login",
			needs: Needs{Harness: "codex"},
			want:  []Item{{KindHarness, "codex", StateLoggedOut, "Log in"}},
		},
		{
			name:  "harness off",
			needs: Needs{Harness: "opencode"},
			want:  []Item{{KindHarness, "opencode", StateOff, "Turn on"}},
		},
		{
			name:  "harness not installed",
			needs: Needs{Harness: "gemini"},
			want:  []Item{{KindHarness, "gemini", StateNotInstalled, "Install"}},
		},
		{
			name:  "missing connector",
			needs: Needs{Harness: "claude", Connectors: []string{"notion", "linear", "github"}},
			want: []Item{
				{KindHarness, "claude", StateReady, ""},
				{KindConnector, "notion", StateMissing, "Connect"},
				{KindConnector, "linear", StateNotInstalled, "Install"},
				{KindConnector, "github", StateLoggedOut, "Log in"},
			},
		},
		{
			name:  "missing secret",
			needs: Needs{Harness: "claude", Connectors: []string{"slack"}, Secrets: []string{"stripe_key", "openai_key"}},
			want: []Item{
				{KindHarness, "claude", StateReady, ""},
				{KindConnector, "slack", StateReady, ""},
				{KindSecret, "openai_key", StateReady, ""},
				{KindSecret, "slack_token", StateMissing, "Add secret"},
				{KindSecret, "stripe_key", StateMissing, "Add secret"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := New(st, ready, loc, conns, nil)
			got, err := svc.Readiness(ctx, "", tc.needs)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("readiness =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}
