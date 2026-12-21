package apps

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// fakeTailscale is a stand-in for the Tailscale program: a shell script in a
// temp folder. Each call adds its arguments to the file args. The file
// serve.json holds the answer of `serve status --json`, node.json the answer
// of `status --json`, and serve.out the output of each other command. With
// no file, a status answers null, as the program does with no rule. The
// file exit holds the exit code of the next commands that write, and
// readexit the exit code of the next commands that read.
type fakeTailscale struct {
	dir string
}

// fakeTailscaleScript is the program of the fake. It reads its orders from
// the files next to it.
const fakeTailscaleScript = `#!/bin/sh
d="$(dirname "$0")"
{ echo "call"; for a in "$@"; do echo "arg=$a"; done; } >> "$d/args"
case "$1" in
status) f=node.json ;;
serve) if [ "$2" = status ]; then f=serve.json; r=readexit; else f=serve.out; r=exit; fi ;;
esac
if [ -n "$f" ]; then if [ -f "$d/$f" ]; then cat "$d/$f"; else echo null; fi; fi
code="$(cat "$d/$r" 2>/dev/null)"
if [ -n "$code" ] && [ "$code" != "0" ]; then echo "fake tailscale: the command failed on purpose" >&2; fi
exit "${code:-0}"
`

// nodeStatus is the answer of `status --json` for a node that runs.
const nodeStatus = `{"BackendState":"Running","Self":{"HostName":"mini","DNSName":"mini.tail1234.ts.net."},"Peer":{}}`

// nodeName is the DNS name of the node of the fake, as the host of a request that the rule sends.
const nodeName = "mini.tail1234.ts.net"

// networkAddress is the address of the apps on the node of the fake.
const networkAddress = "https://" + nodeName + "/apps/"

func TestTailnetServeArgs(t *testing.T) {
	f := newFakeTailscale(t)
	tn := NewTailnet(f.dir)
	f.answer(t, "serve.json", serveStatus(config.DefaultAppsListen))
	f.answer(t, "node.json", nodeStatus)
	if err := tn.Serve(context.Background(), config.DefaultAppsListen); err != nil {
		t.Fatalf("serve: %v", err)
	}
	want := [][]string{
		{"serve", "--bg", "--yes", "--set-path", "/apps", "http://127.0.0.1:7435/_tailnet/apps"},
		{"serve", "--bg", "--yes", "--set-path", "/_t", "http://127.0.0.1:7435/_t"},
		{"serve", "status", "--json"},
	}
	if got := f.calls(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls %v, want %v", got, want)
	}
	if st := tn.Status(context.Background(), config.DefaultAppsListen); st != (TailnetStatus{Mode: config.AppsNetworkTailnet, On: true, URL: networkAddress}) {
		t.Errorf("the status after serve: %+v", st)
	}

	// The program can exit with code 0 and set no rule. That is an error.
	f.answer(t, "serve.json", "null")
	if err := tn.Serve(context.Background(), config.DefaultAppsListen); err == nil || !strings.Contains(err.Error(), "set no rule") {
		t.Fatalf("no rule after the command: %v", err)
	}
	// A non-zero exit is an error that holds the output.
	f.answer(t, "exit", "1")
	f.answer(t, "serve.out", "error: Tailscale is stopped.")
	err := tn.Serve(context.Background(), config.DefaultAppsListen)
	if err == nil || !strings.Contains(err.Error(), "Tailscale is stopped") {
		t.Fatalf("a failed command: %v", err)
	}
	// The status keeps the error of the last call.
	f.answer(t, "exit", "0")
	if st := tn.Status(context.Background(), config.DefaultAppsListen); st.Mode != config.AppsNetworkTailnet || st.On || !strings.Contains(st.Error, "Tailscale is stopped") {
		t.Errorf("the status after a failed serve: %+v", st)
	}
}

func TestTailnetOff(t *testing.T) {
	f := newFakeTailscale(t)
	tn := NewTailnet(f.dir)
	// A node without the rules gets no command: Trebi only reads them.
	if err := tn.Off(context.Background(), config.DefaultAppsListen); err != nil {
		t.Fatalf("off: %v", err)
	}
	if want := [][]string{{"serve", "status", "--json"}}; !reflect.DeepEqual(f.calls(t), want) {
		t.Fatalf("calls %v, want %v", f.calls(t), want)
	}
	// Each rule that is on the node goes.
	f.answer(t, "serve.json", serveStatus(config.DefaultAppsListen))
	if err := tn.Off(context.Background(), config.DefaultAppsListen); err != nil {
		t.Fatalf("off: %v", err)
	}
	want := [][]string{
		{"serve", "status", "--json"},
		{"serve", "--yes", "--set-path", "/apps", "off"},
		{"serve", "--yes", "--set-path", "/_t", "off"},
	}
	if got := f.calls(t); !reflect.DeepEqual(got[1:], want) {
		t.Fatalf("calls %v, want %v", got, want)
	}
	// A rule that is not on the node is not an error.
	f.answer(t, "exit", "1")
	for _, out := range []string{
		"error: failed to remove web serve: handler does not exist",
		"error: tailscale serve: no rule for /apps: not found",
	} {
		f.answer(t, "serve.out", out)
		if err := tn.Off(context.Background(), config.DefaultAppsListen); err != nil {
			t.Errorf("off with %q: %v", out, err)
		}
	}
	// Each other failure is an error.
	f.answer(t, "serve.out", "error: Another client is changing the serve config; please try again.")
	if err := tn.Off(context.Background(), config.DefaultAppsListen); err == nil {
		t.Error("off with a failed command is not an error")
	}
	// A node that cannot be read gets no command, and the error stays.
	f.answer(t, "readexit", "1")
	n := len(f.calls(t))
	if err := tn.Off(context.Background(), config.DefaultAppsListen); err == nil || !strings.Contains(err.Error(), "failed on purpose") {
		t.Errorf("off with a node that cannot be read: %v", err)
	}
	if len(f.calls(t)) != n+1 {
		t.Errorf("off with a node that cannot be read wrote: %v", f.calls(t)[n:])
	}
}

// TestTailnetOffKeepsOtherRule proves that the mode off removes only the rules
// that point at the app address of this Trebi. A rule of the node that points
// at another app address stays, and it gets no command.
func TestTailnetOffKeepsOtherRule(t *testing.T) {
	const own, other = "127.0.0.1:17535", "127.0.0.1:7435"
	read := []string{"serve", "status", "--json"}
	for _, c := range []struct {
		name          string
		apps, library string // the app address that each rule of the node points at
		want          [][]string
	}{
		{"the rules of another address", other, other, [][]string{read}},
		{"one rule of another address", other, own, [][]string{read, {"serve", "--yes", "--set-path", "/_t", "off"}}},
		{"the rules of this address", own, own, [][]string{read,
			{"serve", "--yes", "--set-path", "/apps", "off"}, {"serve", "--yes", "--set-path", "/_t", "off"}}},
	} {
		f := newFakeTailscale(t)
		f.answer(t, "serve.json", `{"Web":{"mini.tail1234.ts.net:443":{"Handlers":{"/apps":{"Proxy":"`+tailnetTarget(c.apps)+`"},`+
			`"/_t":{"Proxy":"http://`+c.library+`/_t"}}}}}`)
		if err := NewTailnet(f.dir).Off(context.Background(), own); err != nil {
			t.Errorf("%s: off: %v", c.name, err)
		}
		if got := f.calls(t); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: calls %v, want %v", c.name, got, c.want)
		}
	}
}

func TestTailnetStatus(t *testing.T) {
	f := newFakeTailscale(t)
	tn := NewTailnet(f.dir)
	const addr = "127.0.0.1:7435"
	f.answer(t, "serve.json", serveStatus(addr))
	f.answer(t, "node.json", nodeStatus)
	on := TailnetStatus{On: true, URL: networkAddress}
	if got := tn.Status(context.Background(), addr); got != on {
		t.Errorf("the rule points at the address: %+v, want %+v", got, on)
	}
	// The rule points at another address, so this address is not on.
	if got := tn.Status(context.Background(), "127.0.0.1:7444"); got.On || got.URL != on.URL {
		t.Errorf("the rule points at another address: %+v", got)
	}
	// The node has no rule.
	f.answer(t, "serve.json", "null")
	if got := tn.Status(context.Background(), addr); got.On || got.URL != on.URL {
		t.Errorf("no rule: %+v", got)
	}
	// A node that does not say its name gives no address.
	f.answer(t, "node.json", `{"BackendState":"Stopped"}`)
	if got := tn.Status(context.Background(), addr); got.URL != "" {
		t.Errorf("a node with no name: %+v", got)
	}

	// The mode off needs no node: a read that fails is not an error.
	if err := tn.Off(context.Background(), addr); err != nil {
		t.Fatal(err)
	}
	f.answer(t, "exit", "1")
	if got := tn.Status(context.Background(), addr); got != (TailnetStatus{Mode: config.AppsNetworkOff}) {
		t.Errorf("the mode off with a node that cannot be read: %+v", got)
	}
	// The mode tailnet shows the error.
	if err := tn.Serve(context.Background(), addr); err == nil {
		t.Fatal("serve with a node that cannot be read is not an error")
	}
	if got := tn.Status(context.Background(), addr); got.Mode != config.AppsNetworkTailnet || got.On || !strings.Contains(got.Error, "failed on purpose") {
		t.Errorf("the mode tailnet with a node that cannot be read: %+v", got)
	}
	// A rule that comes on clears the old error.
	f.answer(t, "exit", "0")
	f.answer(t, "node.json", nodeStatus)
	f.answer(t, "serve.json", serveStatus(addr))
	if got, want := tn.Status(context.Background(), addr), (TailnetStatus{Mode: config.AppsNetworkTailnet, On: true, URL: networkAddress}); got != want {
		t.Errorf("the rule is on again: %+v, want %+v", got, want)
	}
}

func TestTailnetMissing(t *testing.T) {
	tn := NewTailnet(t.TempDir())
	if _, err := tn.bin(); !errors.Is(err, ErrNoTailscale) {
		t.Fatalf("an empty folder: %v, want ErrNoTailscale", err)
	}
	// An empty entry of the search path does not use the PATH of the process.
	if _, err := NewTailnet("").bin(); !errors.Is(err, ErrNoTailscale) {
		t.Fatalf("an empty search path: %v, want ErrNoTailscale", err)
	}
	if err := tn.Off(context.Background(), config.DefaultAppsListen); err != nil {
		t.Errorf("off with no program: %v", err)
	}
	if got := tn.Status(context.Background(), config.DefaultAppsListen); got != (TailnetStatus{Mode: config.AppsNetworkOff}) {
		t.Errorf("the mode off with no program: %+v", got)
	}
	if err := tn.Serve(context.Background(), config.DefaultAppsListen); !errors.Is(err, ErrNoTailscale) {
		t.Fatalf("serve with no program: %v", err)
	}
	if got := tn.Status(context.Background(), config.DefaultAppsListen); got.Mode != config.AppsNetworkTailnet || got.On || !strings.Contains(got.Error, ErrNoTailscale.Error()) {
		t.Errorf("the mode tailnet with no program: %+v", got)
	}
}

// TestTailnetWarnsBeforeJSON proves that a line before the JSON document in
// the output of a command changes nothing. A program of a version other than
// the server of Tailscale prints a warning there.
func TestTailnetWarnsBeforeJSON(t *testing.T) {
	f := newFakeTailscale(t)
	tn := NewTailnet(f.dir)
	const addr = "127.0.0.1:7435"
	const warning = "Warning: client version \"1.104.7\" != tailscaled server version \"1.102.1\"\n"
	f.answer(t, "serve.json", warning+serveStatus(addr))
	f.answer(t, "node.json", warning+nodeStatus)
	want := TailnetStatus{On: true, URL: networkAddress}
	if got := tn.Status(context.Background(), addr); got != want {
		t.Errorf("a warning before the JSON: %+v, want %+v", got, want)
	}
}

// TestTailnetTERM proves that the program gets a TERM when the daemon has
// none. The program of the macOS app answers that the GUI failed to start
// when its environment has no TERM, and launchd starts the daemon with none.
func TestTailnetTERM(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tailscale"), []byte("#!/bin/sh\necho \"term=$TERM\"\n"), 0o755); err != nil { //nolint:gosec // the fake must run
		t.Fatal(err)
	}
	tn := NewTailnet(dir)
	t.Setenv("TERM", "")
	if out, err := tn.run(context.Background(), "status"); err != nil || strings.TrimSpace(string(out)) != "term=dumb" {
		t.Errorf("with no TERM: %q, %v; want term=dumb", out, err)
	}
	t.Setenv("TERM", "xterm")
	if out, err := tn.run(context.Background(), "status"); err != nil || strings.TrimSpace(string(out)) != "term=xterm" {
		t.Errorf("with a TERM: %q, %v; want term=xterm", out, err)
	}
}

// TestTailnetRecent proves that a reader of the last answer of the node does
// not ask the node again while the answer is young, gets an old answer at once
// while one refresh runs, and sees the new answer after it.
func TestTailnetRecent(t *testing.T) {
	f := newFakeTailscale(t)
	tn := NewTailnet(f.dir)
	const addr = "127.0.0.1:7435"
	f.answer(t, "serve.json", serveStatus(addr))
	f.answer(t, "node.json", nodeStatus)
	ctx := context.Background()
	want := TailnetStatus{On: true, URL: networkAddress}
	if got := tn.Recent(ctx, addr); got != want {
		t.Fatalf("the first call reads the node: %+v, want %+v", got, want)
	}
	calls := len(f.calls(t))
	if calls != 2 {
		t.Fatalf("calls of the first read: %d, want 2", calls)
	}
	// A young answer asks the node no more.
	if got := tn.Recent(ctx, addr); got != want || len(f.calls(t)) != calls {
		t.Errorf("a young answer: %+v, %d calls", got, len(f.calls(t)))
	}
	// An old answer comes at once, while one refresh reads the new rule of the node.
	tn.mu.Lock()
	tn.last.at = time.Now().Add(-time.Minute)
	tn.mu.Unlock()
	f.answer(t, "serve.json", serveStatus("127.0.0.1:7444"))
	if got := tn.Recent(ctx, addr); got != want {
		t.Errorf("an old answer comes at once: %+v, want %+v", got, want)
	}
	// The rule now points at another address.
	moved := TailnetStatus{URL: networkAddress}
	waittest.Until(t, "the refresh to keep its answer", func() bool { return tn.Recent(ctx, addr) == moved })
	if got := tn.Status(ctx, addr); got != moved {
		t.Errorf("the live read: %+v, want %+v", got, moved)
	}
	// Serve drops the last answer: the next reader waits for the node again.
	f.answer(t, "serve.json", serveStatus(addr))
	if err := tn.Serve(ctx, addr); err != nil {
		t.Fatal(err)
	}
	after := TailnetStatus{Mode: config.AppsNetworkTailnet, On: true, URL: networkAddress}
	if got := tn.Recent(ctx, addr); got != after {
		t.Errorf("after a serve, the node is read again: %+v, want %+v", got, after)
	}
	calls = len(f.calls(t))
	f.answer(t, "serve.json", serveStatus("127.0.0.1:7444"))
	if got := tn.Recent(ctx, addr); got != after || len(f.calls(t)) != calls {
		t.Errorf("the answer after the serve is young: %+v, %d calls", got, len(f.calls(t)))
	}
}

// TestTailnetHost proves that Host gives the name of the node as the node last said it: a young answer asks the node no more, and a refresh outlives the context of the caller. A node with no Self and a machine with no program give no name.
func TestTailnetHost(t *testing.T) {
	f := newFakeTailscale(t)
	tn := NewTailnet(f.dir)
	const addr = "127.0.0.1:7435"
	ctx := context.Background()
	f.answer(t, "node.json", nodeStatus)
	if got := tn.Host(ctx, addr); got != nodeName {
		t.Fatalf("the first call reads the node: %q, want %q", got, nodeName)
	}
	// A young answer asks the node no more.
	calls := len(f.calls(t))
	if got := tn.Host(ctx, addr); got != nodeName || len(f.calls(t)) != calls {
		t.Errorf("a young answer: %q, %d calls, want %q and %d calls", got, len(f.calls(t)), nodeName, calls)
	}
	// An old answer comes at once. One refresh then reads the new name, and it outlives the context of the caller.
	f.answer(t, "node.json", `{"BackendState":"Running","Self":{"DNSName":"other.tail9999.ts.net."}}`)
	reqCtx, cancel := context.WithCancel(ctx)
	tn.mu.Lock()
	tn.last.at = time.Now().Add(-time.Minute)
	tn.mu.Unlock()
	if got := tn.Host(reqCtx, addr); got != nodeName {
		t.Errorf("an old answer comes at once: %q, want %q", got, nodeName)
	}
	cancel()
	waittest.Until(t, "the refresh to keep the new name", func() bool {
		tn.mu.Lock()
		defer tn.mu.Unlock()
		return tn.last.name == "other.tail9999.ts.net"
	})

	// A node that does not say its name gives none.
	f.answer(t, "node.json", `{"BackendState":"Stopped"}`)
	if got := NewTailnet(f.dir).Host(ctx, addr); got != "" {
		t.Errorf("a node with no Self: %q, want no name", got)
	}
	// A machine with no program gives none.
	if got := NewTailnet(t.TempDir()).Host(ctx, addr); got != "" {
		t.Errorf("no program: %q, want no name", got)
	}
}

// TestTailnetAppProgram proves that the search also finds the program of
// the macOS app, which has the name Tailscale.
func TestTailnetAppProgram(t *testing.T) {
	app := t.TempDir()
	if err := os.WriteFile(filepath.Join(app, "Tailscale"), []byte(fakeTailscaleScript), 0o755); err != nil { //nolint:gosec // the fake must run
		t.Fatal(err)
	}
	f := &fakeTailscale{dir: app}
	f.answer(t, "serve.json", serveStatus(config.DefaultAppsListen))
	// The order of the caller decides: the folder of the app comes first here, so its program runs.
	other := newFakeTailscale(t)
	if err := NewTailnet(app+string(os.PathListSeparator)+other.dir).Serve(context.Background(), config.DefaultAppsListen); err != nil {
		t.Fatalf("serve through the program of the app: %v", err)
	}
	if len(f.calls(t)) != 3 || len(other.calls(t)) != 0 {
		t.Errorf("calls of the app %v, calls of the other %v", f.calls(t), other.calls(t))
	}
}

// answer sets the file name of the fake for its next calls.
func (f *fakeTailscale) answer(t *testing.T, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// calls lists the arguments of each call so far.
func (f *fakeTailscale) calls(t *testing.T) [][]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.dir, "args"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out [][]string
	for _, record := range strings.Split(string(raw), "call\n") {
		var args []string
		for _, line := range strings.Split(record, "\n") {
			if a, ok := strings.CutPrefix(line, "arg="); ok {
				args = append(args, a)
			}
		}
		if len(args) > 0 {
			out = append(out, args)
		}
	}
	return out
}

// newFakeTailscale writes the fake tailscale into a temp folder.
func newFakeTailscale(t *testing.T) *fakeTailscale {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tailscale"), []byte(fakeTailscaleScript), 0o755); err != nil { //nolint:gosec // the fake must run
		t.Fatal(err)
	}
	return &fakeTailscale{dir: dir}
}

// serveStatus is the answer of `serve status --json` when the rules for /apps
// and /_t point at addr. The node has another rule, which must stay.
func serveStatus(addr string) string {
	return `{"TCP":{"443":{"HTTPS":true}},"Web":{"mini.tail1234.ts.net:443":{"Handlers":{` +
		`"/designs":{"Proxy":"http://127.0.0.1:8740"},"/apps":{"Proxy":"` + tailnetTarget(addr) + `"},` +
		`"/_t":{"Proxy":"http://` + addr + `/_t"}}}}}`
}
