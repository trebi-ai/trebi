package protocol_test

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/connectors/protocol/fakeadapter"
)

func TestConformancePass(t *testing.T) {
	t.Parallel()
	c := &protocol.Checker{Features: []string{"rooms.list", "history"}, EventTypes: []string{"message"}, Methods: declared(), Room: "r1"}
	res := runChecker(t, sandbox(), c)
	for _, check := range []string{"initialize", "ping", "feature rooms.list", "feature threads", "feature history", "feature typing", "unsupported", "send once", "login", "events", "shutdown"} {
		if r := res[check]; r.Status != protocol.CheckPass {
			t.Errorf("%s = %+v", check, r)
		}
	}
}

// TestConformanceRoomMembersWarn proves that the room check warns when the
// members of a room hold the account.
func TestConformanceRoomMembersWarn(t *testing.T) {
	t.Parallel()
	sb := sandbox()
	sb.Result.Account = &protocol.Account{ID: "me"}
	sb.Rooms = []protocol.Room{{ID: "r1", Members: []string{"me", "u1"}}}
	checker := func() *protocol.Checker {
		return &protocol.Checker{Features: []string{"rooms.list"}, EventTypes: []string{"message"}, Methods: declared(), Room: "r1"}
	}
	if r := runChecker(t, sb, checker())["feature rooms.list"]; r.Status != protocol.CheckWarn || !strings.Contains(r.Message, "me") {
		t.Fatalf("members with the account: %+v", r)
	}
	sb = sandbox()
	sb.Result.Account = &protocol.Account{ID: "me"}
	sb.Rooms = []protocol.Room{{ID: "r1", Members: []string{"u1"}}}
	if r := runChecker(t, sb, checker())["feature rooms.list"]; r.Status != protocol.CheckPass {
		t.Fatalf("members with no account: %+v", r)
	}
}

func TestConformanceFailures(t *testing.T) {
	t.Parallel()
	sb := sandbox()
	sb.Events[0].Type = "other"
	c := &protocol.Checker{Features: []string{"rooms.list"}, EventTypes: []string{"message"}, Methods: []protocol.LoginMethod{{ID: "pat", Type: protocol.LoginKey}}}
	res := runChecker(t, sb, c)
	if r := res["events"]; r.Status != protocol.CheckFail {
		t.Errorf("events = %+v", r)
	}
	if r := res["login"]; r.Status != protocol.CheckFail {
		t.Errorf("login = %+v", r)
	}
	if r := res["send once"]; r.Status != protocol.CheckSkip {
		t.Errorf("send = %+v", r)
	}

	// A promised feature the adapter does not deliver stops the run.
	c = &protocol.Checker{Features: []string{"reactions"}}
	res = runChecker(t, sandbox(), c)
	if len(res) != 1 || res["initialize"].Status != protocol.CheckFail {
		t.Fatalf("res = %+v", res)
	}
}

func TestConformanceLiveSkipsShutdown(t *testing.T) {
	t.Parallel()
	sb := sandbox()
	init := sb.Result
	c := &protocol.Checker{Init: &init, SkipLogin: true}
	res := runChecker(t, sb, c)
	if res["shutdown"].Status != protocol.CheckSkip || res["login"].Status != protocol.CheckSkip || res["ping"].Status != protocol.CheckPass {
		t.Fatalf("res = %+v", res)
	}
}

// TestConformanceSandboxReference runs every new check against the
// reference sandbox: write features, the self event of a send, replay with
// a cursor, error codes, status, limits, and clean stdout.
func TestConformanceSandboxReference(t *testing.T) {
	t.Parallel()
	sb := sandbox()
	sb.Reference = true
	sb.LoggedIn = false
	sb.Result.Features = []string{"rooms.list", "rooms.open", "threads", "threads.create", "threads.archive", "history", "replay", "typing", "seen", "reactions", "edit", "attachments.out", "replies"}
	sb.Result.Limits = protocol.Limits{MaxText: 1000, Formats: []string{"text"}}
	c := &protocol.Checker{
		Features: sb.Result.Features, EventTypes: []string{"message"}, Methods: declared(),
		Limits: protocol.Limits{MaxText: 4000, Formats: []string{"text", "markdown"}}, Sandbox: true, EmptyState: true,
	}
	res := runChecker(t, sb, c)
	for check, r := range res {
		want := protocol.CheckPass
		switch check {
		case "attachments in":
			want = protocol.CheckSkip // no state folder in process
		case "subscriptions", "webhooks":
			want = protocol.CheckSkip // the conformance package proves them
		}
		if r.Status != want {
			t.Errorf("%s = %+v, want %s", check, r, want)
		}
	}
	for _, check := range []string{"status", "limits", "sandbox login", "feature edit", "feature attachments.out", "feature replies", "events from send", "replay cursor", "error codes", "clean stdout"} {
		if _, ok := res[check]; !ok {
			t.Errorf("no row %q", check)
		}
	}
}

func TestConformanceNewFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		edit  func(*fakeadapter.Sandbox, *protocol.Checker)
		check string
	}{
		{"stdout noise", func(sb *fakeadapter.Sandbox, _ *protocol.Checker) { sb.Faults = []string{fakeadapter.FaultStdoutNoise} }, "clean stdout"},
		{"limits", func(sb *fakeadapter.Sandbox, c *protocol.Checker) {
			sb.Result.Limits.MaxText = 5000
			c.Limits.MaxText = 4000
		}, "limits"},
		{"no echo", func(sb *fakeadapter.Sandbox, _ *protocol.Checker) { sb.Reference = false }, "events from send"},
		{"logged in on empty state", func(sb *fakeadapter.Sandbox, c *protocol.Checker) { sb.LoggedIn = true }, "status"},
		{"rejects reply_to", func(sb *fakeadapter.Sandbox, c *protocol.Checker) {
			sb.Faults = []string{fakeadapter.FaultRejectReplyTo}
			sb.Result.Features = append(sb.Result.Features, "replies")
			c.Features = []string{"replies"}
		}, "feature replies"},
		{"unavailable with no reason", func(sb *fakeadapter.Sandbox, _ *protocol.Checker) { sb.Methods[0].Reason = "" }, "login"},
		{"type differs from the manifest", func(sb *fakeadapter.Sandbox, _ *protocol.Checker) { sb.Methods[1].Type = protocol.LoginBrowser }, "login"},
		{"method missing from auth/methods", func(sb *fakeadapter.Sandbox, _ *protocol.Checker) { sb.Methods = sb.Methods[1:] }, "login"},
		{"manifest lists no event types", func(_ *fakeadapter.Sandbox, c *protocol.Checker) { c.EventTypes = nil }, "events"},
		{"replay ignores the cursor", func(sb *fakeadapter.Sandbox, _ *protocol.Checker) {
			sb.Reference = false
			sb.Result.Features = append(sb.Result.Features, "replay")
		}, "replay cursor"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sb := sandbox()
			sb.Reference = true
			sb.LoggedIn = false
			c := &protocol.Checker{Methods: declared(), Sandbox: true, EmptyState: true}
			tt.edit(sb, c)
			res := runChecker(t, sb, c)
			if r := res[tt.check]; r.Status != protocol.CheckFail {
				t.Fatalf("%s = %+v", tt.check, r)
			}
		})
	}
}

// runChecker runs a checker against an in-process sandbox and returns the
// status of each check.
func runChecker(t *testing.T, sb *fakeadapter.Sandbox, c *protocol.Checker) map[string]protocol.CheckResult {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	go func() { // ends at shutdown or when the test closes inW
		_ = sb.Serve(inR, outW) // the checker reports the failure
		_ = outW.Close()
	}()
	t.Cleanup(func() { _ = inW.Close() })
	conn := protocol.NewConn(outR, inW, c.Notify, protocol.WithBadLine(c.BadLine))
	ctx := context.Background()
	go func() { _ = conn.Run(ctx) }() // ends at EOF of outR
	out := map[string]protocol.CheckResult{}
	for _, r := range c.Run(ctx, conn) {
		out[r.Check] = r
	}
	return out
}

func sandbox() *fakeadapter.Sandbox {
	return &fakeadapter.Sandbox{
		Result: protocol.InitializeResult{
			Protocol: protocol.Version,
			Features: []string{"rooms.list", "threads", "history", "typing"},
			Events:   []protocol.EventDecl{{Type: "message"}},
		},
		Methods: []protocol.LoginMethod{
			{ID: "app", Type: protocol.LoginExisting, Available: false, Reason: "The app is not on this computer."},
			{ID: "qr", Type: protocol.LoginPhone, Available: true},
			{ID: "pick", Type: protocol.LoginExisting, Available: true},
			{ID: "web", Type: protocol.LoginBrowser, Available: true},
		},
		Steps: map[string]protocol.Step{
			"pick": {Kind: protocol.StepInput, Fields: []protocol.StepField{{
				Name: "accounts", Label: "Accounts", Multiple: true,
				Choices: []protocol.Choice{{Value: "a1", Label: "One"}, {Value: "a2", Label: "Two"}},
			}}},
			"web": {Kind: protocol.StepURL, URL: "https://example.com/login", Fields: []protocol.StepField{{Name: "redirect", Label: "Address"}}},
		},
		Rooms:    []protocol.Room{{ID: "r1", Name: "general"}},
		Events:   []protocol.Event{{ID: "e1", Type: "message", TS: "2026-09-28T00:00:00Z", Room: &protocol.Room{ID: "r1"}, Sender: &protocol.Sender{ID: "u1"}}},
		LoggedIn: true,
	}
}

// declared is the setup.login of the manifest that matches sandbox().
func declared() []protocol.LoginMethod {
	return []protocol.LoginMethod{
		{ID: "app", Type: protocol.LoginExisting},
		{ID: "qr", Type: protocol.LoginPhone},
		{ID: "pick", Type: protocol.LoginExisting},
		{ID: "web", Type: protocol.LoginBrowser},
	}
}

var secretFeatures = []string{"secrets.resolve", "secrets.list", "secrets.set", "secrets.update", "secrets.delete"} //nolint:gochecknoglobals // test table

func TestConformanceSecretsFake(t *testing.T) {
	t.Parallel()
	c := &protocol.Checker{Features: secretFeatures, SecretsFolder: "Sandbox"}
	res := runChecker(t, vaultSandbox(), c)
	for _, check := range []string{"initialize", "feature secrets", "unsupported", "clean stdout", "shutdown"} {
		if r := res[check]; r.Status != protocol.CheckPass {
			t.Errorf("%s = %+v", check, r)
		}
	}
}

func TestConformanceSecretsPartial(t *testing.T) {
	t.Parallel()
	sb := vaultSandbox()
	sb.Result.Features = secretFeatures[:2]
	c := &protocol.Checker{Features: sb.Result.Features, SecretsFolder: "Sandbox"}
	res := runChecker(t, sb, c)
	if r := res["feature secrets"]; r.Status != protocol.CheckPass {
		t.Errorf("feature secrets = %+v", r)
	}
	// The secrets probe hits set, update, or delete, which the fake refuses.
	if r := res["unsupported"]; r.Status != protocol.CheckPass {
		t.Errorf("unsupported = %+v", r)
	}
}

func TestConformanceSecretsLeak(t *testing.T) {
	t.Parallel()
	sb := vaultSandbox()
	sb.Faults = []string{fakeadapter.FaultLeakSecret}
	c := &protocol.Checker{Features: secretFeatures}
	sb.Err = c.Stderr()
	res := runChecker(t, sb, c)
	if r := res["clean stdout"]; r.Status != protocol.CheckFail || strings.Contains(r.Message, "password") {
		t.Fatalf("clean stdout = %+v", r)
	}
	if r := res["feature secrets"]; r.Status != protocol.CheckPass {
		t.Fatalf("feature secrets = %+v", r)
	}
}

func TestConformanceSecretsFailures(t *testing.T) {
	t.Parallel()
	// A sandbox that answers each list with every item breaks limit, total, and next.
	sb := vaultSandbox()
	sb.Faults = []string{fakeadapter.FaultIgnoreLimit}
	res := runChecker(t, sb, &protocol.Checker{Features: secretFeatures})
	if r := res["feature secrets"]; r.Status != protocol.CheckFail || !strings.Contains(r.Message, "limit 2") {
		t.Fatalf("feature secrets = %+v", r)
	}
}

func TestConformanceSecretsLocked(t *testing.T) {
	t.Parallel()
	methods := []protocol.LoginMethod{{ID: "existing", Type: protocol.LoginExisting}}
	locked := func() *fakeadapter.Sandbox {
		sb := vaultSandbox()
		sb.Locked = true
		sb.Methods = []protocol.LoginMethod{{ID: "existing", Type: protocol.LoginExisting, Available: true}}
		return sb
	}
	// Outside the sandbox, the checker does not log in: it skips.
	res := runChecker(t, locked(), &protocol.Checker{Features: secretFeatures, Methods: methods, SkipLogin: true})
	if r := res["feature secrets"]; r.Status != protocol.CheckSkip || !strings.Contains(r.Message, "locked") {
		t.Fatalf("feature secrets = %+v", r)
	}
	// In the sandbox, the existing login unlocks the vault.
	res = runChecker(t, locked(), &protocol.Checker{Features: secretFeatures, Methods: methods, Sandbox: true, EmptyState: true})
	if r := res["sandbox login"]; r.Status != protocol.CheckPass {
		t.Fatalf("sandbox login = %+v", r)
	}
	if r := res["feature secrets"]; r.Status != protocol.CheckPass {
		t.Fatalf("feature secrets = %+v", r)
	}
	if r := res["status"]; r.Status != protocol.CheckPass {
		t.Fatalf("status = %+v", r)
	}
}

// vaultSandbox is a sandbox over a vault of three items, with no login.
func vaultSandbox() *fakeadapter.Sandbox {
	return &fakeadapter.Sandbox{
		Result: protocol.InitializeResult{Protocol: protocol.Version, Features: secretFeatures},
		Vault: []fakeadapter.VaultItem{
			{Folder: "Dev", Name: "Github", Fields: map[string]string{"password": "gh-password-1", "username": "octo"}},
			{Folder: "Dev", Name: "Gitlab", Fields: map[string]string{"password": "gl-password-1"}},
			{Folder: "Ops", Name: "Pager", Fields: map[string]string{"": "pager-token-1"}},
		},
	}
}
