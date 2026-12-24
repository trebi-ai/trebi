package conformance_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/hometest"

	"github.com/trebi-ai/trebi/internal/connectors/conformance"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/connectors/protocol/fakeadapter"
)

func TestMain(m *testing.M) {
	if fakeadapter.Enabled() {
		os.Exit(fakeadapter.Main())
	}
	hometest.Main(m)
}

func TestFolderReference(t *testing.T) {
	t.Parallel()
	res := conformance.NewRunner(nil).Run(context.Background(), sandboxTarget(t, reference()), []string{conformance.SuiteFolder})
	rows := statuses(res, conformance.SuiteFolder)
	if len(rows) != 8 {
		t.Fatalf("rows = %+v", res)
	}
	for check, r := range rows {
		if r.Status != conformance.StatusPass {
			t.Errorf("%s = %+v", check, r)
		}
	}
}

// TestConformanceLoginHome proves a fake adapter that writes into
// $HOME/.fake-cli passes only when it lists login.home and TREBI_LOGIN_DIR
// is empty: the main folder runs set TREBI_LOGIN_DIR and keep HOME empty,
// and the standalone run has no TREBI_LOGIN_DIR and allows HOME writes.
func TestConformanceLoginHome(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		features []string
		faults   []string
		want     string
	}{
		{"login home listed", []string{protocol.FeatureLoginHome}, nil, conformance.StatusPass},
		{"login home not listed", nil, []string{fakeadapter.FaultWriteHome}, conformance.StatusFail},
		{"login home ignores login dir", []string{protocol.FeatureLoginHome}, []string{fakeadapter.FaultWriteHome}, conformance.StatusFail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sb := reference()
			sb.Result.Features = append(sb.Result.Features, tc.features...)
			sb.Faults = tc.faults
			res := conformance.NewRunner(nil).Run(context.Background(), sandboxTarget(t, sb), []string{conformance.SuiteFolder})
			if r := statuses(res, conformance.SuiteFolder)["writes stay inside"]; r.Status != tc.want {
				t.Fatalf("writes stay inside = %+v, want %s; all = %+v", r, tc.want, res)
			}
		})
	}
}

func TestFolderFaults(t *testing.T) {
	t.Parallel()
	tests := []struct{ fault, check string }{
		{fakeadapter.FaultWriteHome, "writes stay inside"},
		{fakeadapter.FaultAbsoluteState, "relative paths"},
		{fakeadapter.FaultExitEmpty, "empty state"},
		{"", "restart keeps state"}, // not a reference: no state files
	}
	for _, tt := range tests {
		t.Run(tt.check, func(t *testing.T) {
			t.Parallel()
			sb := reference()
			sb.Reference = tt.fault != ""
			if tt.fault != "" {
				sb.Faults = []string{tt.fault}
			}
			res := conformance.NewRunner(nil).Run(context.Background(), sandboxTarget(t, sb), []string{conformance.SuiteFolder})
			if r := statuses(res, conformance.SuiteFolder)[tt.check]; r.Status != conformance.StatusFail {
				t.Fatalf("%s = %+v; all = %+v", tt.check, r, res)
			}
		})
	}
}

func TestProtocolSandbox(t *testing.T) {
	t.Parallel()
	res := conformance.NewRunner(nil).Run(context.Background(), sandboxTarget(t, reference()), []string{conformance.SuiteProtocol})
	rows := statuses(res, conformance.SuiteProtocol)
	for _, check := range []string{"initialize", "status", "sandbox login", "send once", "events from send", "clean stdout", "shutdown"} {
		if r := rows[check]; r.Status != conformance.StatusPass {
			t.Errorf("%s = %+v", check, r)
		}
	}
	if r := rows[conformance.CheckLogTime]; r.Status != conformance.StatusSkip {
		t.Errorf("log time = %+v", r)
	}

	sb := reference()
	sb.Faults = []string{fakeadapter.FaultStdoutNoise}
	res = conformance.NewRunner(nil).Run(context.Background(), sandboxTarget(t, sb), []string{conformance.SuiteProtocol})
	if r := statuses(res, conformance.SuiteProtocol)["clean stdout"]; r.Status != conformance.StatusFail {
		t.Fatalf("clean stdout = %+v", r)
	}
}

func TestProtocolLogTime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		stderr []string
		want   string
	}{
		{"plain", []string{"level=INFO msg=ready"}, conformance.StatusPass},
		{"time in the message", []string{`level=WARN msg="retry at 11:28:54"`}, conformance.StatusPass},
		{"go log", []string{"2026/11/17 11:28:54 WARN x"}, conformance.StatusWarn},
		{"slog json", []string{`{"time":"2026-11-17T11:28:54Z","msg":"x"}`}, conformance.StatusWarn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sb := reference()
			sb.Stderr = tc.stderr
			res := conformance.NewRunner(nil).Run(context.Background(), sandboxTarget(t, sb), []string{conformance.SuiteProtocol})
			r := statuses(res, conformance.SuiteProtocol)[conformance.CheckLogTime]
			if r.Status != tc.want {
				t.Fatalf("log time = %+v; want %s", r, tc.want)
			}
			if tc.want == conformance.StatusWarn && !strings.Contains(r.Message, strings.TrimSpace(tc.stderr[len(tc.stderr)-1])) {
				t.Fatalf("message %q lacks the line", r.Message)
			}
		})
	}
}

// TestProtocolSubscriptions proves the subscriptions and webhooks steps on
// an api and a manual sandbox, and a fail on a sandbox that accepts a
// changed body.
func TestProtocolSubscriptions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		target string
		faults []string
		hooks  string
	}{
		{"api", "r1", nil, conformance.StatusPass},
		{"manual", fakeadapter.ManualTarget, nil, conformance.StatusPass},
		{"forged", "r1", []string{fakeadapter.FaultAcceptForged}, conformance.StatusFail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sb := reference()
			sb.Faults = tc.faults
			sb.Result.Features = []string{"rooms.list", manifest.FeatureSubscriptions, manifest.FeatureWebhooks}
			sb.Options = map[string][]protocol.FieldOption{fakeadapter.FieldTarget: {{Value: tc.target}}}
			target := sandboxTarget(t, sb)
			target.Manifest.Channel.Features = []string{"rooms.list"}
			target.Manifest.Events.Subscriptions = &manifest.Subscriptions{
				Action:  "Watch a target",
				Modes:   []string{manifest.ModeAPI, manifest.ModeManual},
				Fields:  []manifest.SubscriptionField{{Name: fakeadapter.FieldTarget, Label: "Target", Dynamic: true, Room: true}},
				Webhook: &manifest.Webhook{Headers: []string{fakeadapter.SignatureHeader}},
			}
			rows := statuses(conformance.NewRunner(nil).Run(context.Background(), target, []string{conformance.SuiteProtocol}), conformance.SuiteProtocol)
			if r := rows["subscriptions"]; r.Status != conformance.StatusPass {
				t.Fatalf("subscriptions = %+v", r)
			}
			if r := rows["webhooks"]; r.Status != tc.hooks {
				t.Fatalf("webhooks = %+v", r)
			}
		})
	}
}

// TestCLIOnlyManifest runs a CLI-only catalog entry like apollo: manifest,
// install (warn: no block), inputs, and actions.cli with <dir>/bin on PATH.
func TestCLIOnlyManifest(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("testdata", "apollo")
	data, err := os.ReadFile(filepath.Join(dir, manifest.FileName))
	if err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	res := conformance.NewRunner(nil).Run(context.Background(), conformance.Target{Manifest: m, Dir: dir}, nil)
	want := map[string]string{
		"manifest/validate":           conformance.StatusPass,
		"manifest/skill":              conformance.StatusPass,
		"install/method":              conformance.StatusWarn,
		"inputs/labels":               conformance.StatusPass,
		"inputs/missing input":        conformance.StatusSkip,
		"actions.cli/path apollo-cli": conformance.StatusPass,
		"actions.cli/help apollo-cli": conformance.StatusPass,
	}
	got := map[string]conformance.Result{}
	for _, r := range res {
		got[r.Suite+"/"+r.Check] = r
		if strings.HasPrefix(r.Suite, "protocol") || r.Suite == conformance.SuiteFolder || r.Suite == conformance.SuiteActionsMCP {
			t.Errorf("unexpected row %+v", r)
		}
	}
	for k, st := range want {
		if got[k].Status != st {
			t.Errorf("%s = %+v, want %s", k, got[k], st)
		}
	}
}

// reference is a sandbox that keeps its login and its sent keys in the
// state folder.
func reference() *fakeadapter.Sandbox {
	return &fakeadapter.Sandbox{
		Result: protocol.InitializeResult{
			Protocol: protocol.Version,
			Features: []string{"rooms.list"},
			Events:   []protocol.EventDecl{{Type: "message"}},
		},
		Methods:   []protocol.LoginMethod{{ID: "qr", Type: protocol.LoginPhone, Available: true}},
		Rooms:     []protocol.Room{{ID: "r1", Name: "general"}},
		Reference: true,
	}
}

// sandboxTarget writes sb and returns a target that runs this test binary
// as the adapter. The clean env drops TREBI_FAKEADAPTER, so the command
// line sets it.
func sandboxTarget(t *testing.T, sb *fakeadapter.Sandbox) conformance.Target {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sandbox.json")
	if err := sb.WriteFile(path); err != nil {
		t.Fatal(err)
	}
	return conformance.Target{
		Manifest: manifest.Manifest{
			Schema: manifest.SchemaID, Name: "fake", Title: "Fake", Description: "Fake adapter", Version: "0.1.0",
			Setup:   &manifest.Setup{Login: []manifest.LoginMethod{{ID: "qr", Type: manifest.LoginPhone}}},
			Events:  &manifest.Events{Protocol: manifest.ProtocolConnector, Command: "fake", Types: []manifest.EventType{{Type: "message"}}},
			Channel: &manifest.Channel{Features: sb.Result.Features},
		},
		Command: fakeadapter.Env + "=sandbox:" + path + " '" + os.Args[0] + "'",
	}
}

func statuses(res []conformance.Result, suite string) map[string]conformance.Result {
	out := map[string]conformance.Result{}
	for _, r := range res {
		if r.Suite == suite {
			out[r.Check] = r
		}
	}
	return out
}
