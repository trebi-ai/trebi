package apps

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/procgroup"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/streamlog"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// helperFlag is the first argument after `--` when the fake uv starts the helper service.
const helperFlag = "--trebi-test-service"

// TestHelperService is not a test. It is the service of an app in the tests of the supervisor: the fake uv starts the test binary in place of the program of the app. It skips when the helper flag is not in argv.
func TestHelperService(t *testing.T) {
	if args := flag.Args(); len(args) == 0 || args[0] != helperFlag {
		t.Skip("only the fake uv starts the helper service")
	}
	os.Exit(helperService())
}

// The modes of the helper service.
const (
	modeCrash      = "crash"
	modeCrashOnce  = "crash-once"
	modeExit0      = "exit0"
	modeSlow       = "slow"
	modeIgnoreTerm = "ignore-term"
	// modeActivity writes notes of the app before it serves.
	modeActivity = "activity"
	// The modes that open a second port: on 127.0.0.1, on all addresses, and in a child process.
	modePortLocal = "port-local"
	modePortAll   = "port-all"
	modePortChild = "port-child"
)

// shopManifest is an app description with a service that starts on demand and reads one secret.
const shopManifest = `{"schema":"trebi-app/1","kind":"app","title":"Shop",
  "description":"A shopping list with its own API","entry":"web/index.html",
  "icon":"web/icon.svg",
  "runtime":{"uv":{"python":"3.12"}},
  "service":{"script":"shop","routes":["/api/"]},
  "data":{"database":"app.db"},"access":"local","skill":"skill/","secrets":["SHOP_KEY"]}`

const (
	shopName = "shop"
	shopKey  = "SHOP_KEY"
	// rigURL is the address of Trebi in the tests.
	rigURL = "http://127.0.0.1:7433"
)

// allowGate approves each start.
type allowGate struct{}

func (allowGate) CanStart(context.Context, App) error { return nil }

// refuseGate refuses each start with its error.
type refuseGate struct{ err error }

func (g refuseGate) CanStart(context.Context, App) error { return g.err }

// fakeAddresses is the source of the address of an app on the private network.
type fakeAddresses struct{ base string }

func (f fakeAddresses) NetworkAppURL(_ context.Context, a App) string { return f.base + a.Name + "/" }

// fakeSecrets gives the secrets of a test. With locked set, each read gives that error.
type fakeSecrets struct {
	mu     sync.Mutex
	values map[string]secrets.Secret
	locked error
	uses   []secrets.Use
}

func (f *fakeSecrets) Expand(_ context.Context, env map[string]string, u secrets.Use) (secrets.Expanded, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uses = append(f.uses, u)
	if f.locked != nil {
		return secrets.Expanded{}, f.locked
	}
	out := secrets.Expanded{Env: maps.Clone(env), Used: map[string]secrets.Secret{}}
	for k, v := range env {
		name, ok := secrets.RefName(v)
		if !ok {
			continue
		}
		if val, found := f.values[name]; found {
			out.Env[k], out.Used[name] = string(val), val
		} else {
			out.Missing = append(out.Missing, name)
			delete(out.Env, k)
		}
	}
	slices.Sort(out.Missing)
	return out, nil
}

// supRig is an app service with its supervisor, on one store. The fake uv starts the helper service for each `uv run`.
type supRig struct {
	*appServices
	sup    *Supervisor
	tokens *Tokens
	sec    *fakeSecrets
	ctx    context.Context
	cancel context.CancelFunc
}

// start runs StartAll and gives the supervisor the address of Trebi.
func (r *supRig) start() {
	go func() { // ends when ctx ends
		r.sup.StartAll(r.ctx)
		<-r.ctx.Done()
	}()
	r.sup.SetLocalURL(rigURL)
}

// saveShop saves the shop app with the service block of its manifest changed by change.
func (r *supRig) saveShop(t *testing.T, change func(m map[string]any)) artifacts.Version {
	t.Helper()
	manifest := shopManifest
	if change != nil {
		manifest = withManifest(t, shopManifest, change)
	}
	v, err := saveApp(r.appServices, "ws1", "run-1", shopName, withFile(shopFiles(), "trebi.json", manifest))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// waitState waits until the service of the app is in a state.
func (r *supRig) waitState(t *testing.T, id string, want State) Status {
	t.Helper()
	var st Status
	waittest.Until(t, "the service is "+string(want), func() bool {
		st = r.sup.Status(id)
		return st.State == want
	})
	return st
}

// waitReady waits until the service runs version n, and gives its status.
func (r *supRig) waitReady(t *testing.T, id string, n int) Status {
	t.Helper()
	var st Status
	waittest.Until(t, fmt.Sprintf("the service runs version %d", n), func() bool {
		st = r.sup.Status(id)
		return st.State == StateReady && st.Version == n
	})
	return st
}

// acquire calls Acquire with a limit. The test must call the release that it gives.
func (r *supRig) acquire(t *testing.T, id string) (string, func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(r.ctx, waittest.D(15*time.Second))
	defer cancel()
	addr, release, err := r.sup.Acquire(ctx, id)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	return addr, release
}

// restart restarts the service as a person asks, and waits until it runs version 1 again.
func (r *supRig) restart(t *testing.T, id string) {
	t.Helper()
	if err := r.sup.Restart(r.ctx, id); err != nil {
		t.Fatal(err)
	}
	r.waitReady(t, id, 1)
}

// crashRestart starts the service with one request, makes it crash after its first health answer, and waits until its restart is ready with no request in flight.
func (r *supRig) crashRestart(t *testing.T, id string) {
	t.Helper()
	r.uv.mode(modeCrashOnce)
	_, release := r.acquire(t, id)
	release()
	waittest.Until(t, "the service is ready after its crash", func() bool {
		st := r.sup.Status(id)
		return st.Restarts >= 1 && st.State == StateReady && st.InFlight == 0
	})
}

// runCalls lists the calls of the fake uv that start a service.
func (r *supRig) runCalls(t *testing.T) []uvCall {
	t.Helper()
	return slices.DeleteFunc(slices.Clone(r.uv.calls(t)), func(c uvCall) bool { return c.args[0] != "run" })
}

// runDirs lists the folders of the calls that start a service, with their symbolic links resolved.
func (r *supRig) runDirs(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, c := range r.runCalls(t) {
		out = append(out, c.dir)
	}
	return out
}

// frames lists the app.state frames of an app on the bus, oldest first.
func (r *supRig) frames(t *testing.T, id string) []stateFrame {
	t.Helper()
	evs, err := r.st.ListBus(context.Background(), 0, []string{stateTopic}, 500)
	if err != nil {
		t.Fatal(err)
	}
	var out []stateFrame
	for _, ev := range evs {
		var f stateFrame
		if err := json.Unmarshal(ev.Attrs, &f); err != nil {
			t.Fatal(err)
		}
		if f.ArtifactID == id {
			out = append(out, f)
		}
	}
	return out
}

// stateFrame is one app.state frame as the bus carries it.
type stateFrame struct {
	ArtifactID  string     `json:"artifact_id"`
	Workspace   string     `json:"workspace"`
	State       State      `json:"state"`
	Reason      Reason     `json:"reason"`
	Version     int        `json:"version"`
	NextStartAt *time.Time `json:"next_start_at"`
}

// secretUses lists the uses that read the secrets of the test.
func (r *supRig) secretUses() []secrets.Use {
	r.sec.mu.Lock()
	defer r.sec.mu.Unlock()
	return slices.Clone(r.sec.uses)
}

// idleShort makes the idle time of the service short. An app description admits no idle time under one minute, so the test changes the row that the supervisor holds.
func (r *supRig) idleShort(t *testing.T, id string, d time.Duration) {
	t.Helper()
	r.sup.mu.Lock()
	p := r.sup.procs[id]
	r.sup.mu.Unlock()
	if p == nil {
		t.Fatalf("the supervisor holds no record of %s", id)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.app.Manifest.Service.IdleStop = Duration(d)
}

// idleArmed reports if the idle clock of the service runs.
func (r *supRig) idleArmed(t *testing.T, id string) bool {
	t.Helper()
	r.sup.mu.Lock()
	p := r.sup.procs[id]
	r.sup.mu.Unlock()
	if p == nil {
		t.Fatalf("the supervisor holds no record of %s", id)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.idle != nil
}

func TestSupervisorClosedGate(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	r.sup.WithGate(closedGate{})
	id := r.saveShop(t, always).ArtifactID
	st := r.waitState(t, id, StateNeedsApproval)
	if st.PID != 0 || st.Reason != "" {
		t.Fatalf("a service that waits for approval: %+v", st)
	}
	if _, _, err := r.sup.Acquire(r.ctx, id); !errors.Is(err, ErrNeedsApproval) {
		t.Fatalf("acquire with the closed gate: %v, want ErrNeedsApproval", err)
	}
	if err := r.sup.Start(r.ctx, id); !errors.Is(err, ErrNeedsApproval) {
		t.Fatalf("a start with the closed gate: %v, want ErrNeedsApproval", err)
	}
	quiet(300 * time.Millisecond)
	if calls := r.runCalls(t); len(calls) != 0 {
		t.Fatalf("a process started without an approval: %+v", calls)
	}
}

func TestSupervisorGateDenies(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	denied := errors.New("a person denied the service")
	r.sup.WithGate(refuseGate{err: denied})
	id := r.saveShop(t, always).ArtifactID
	st := r.waitState(t, id, StateStopped)
	if st.Message != denied.Error() {
		t.Fatalf("the message of the stop: %q, want %q", st.Message, denied)
	}
	if _, _, err := r.sup.Acquire(r.ctx, id); !errors.Is(err, ErrAppStopped) {
		t.Fatalf("acquire under a gate that denies: %v, want ErrAppStopped", err)
	}
	if calls := r.runCalls(t); len(calls) != 0 {
		t.Fatalf("a process started under a gate that denies: %+v", calls)
	}
}

func TestSupervisorStartAlways(t *testing.T) {
	r := newSupRig(t, testSupOptions(), false)
	id := r.saveShop(t, always).ArtifactID
	r.start()
	st := r.waitReady(t, id, 1)
	if st.PID == 0 || st.Port == 0 || st.StartedAt == nil || st.Reason != "" || st.Restarts != 0 {
		t.Fatalf("a ready service: %+v", st)
	}
	if !alive(st.PID) {
		t.Fatal("the process of the service does not run")
	}
	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d%shealthz", st.Port, appBase(shopName))) //nolint:gosec,noctx // the address is a port of this test
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the health path answers %d", resp.StatusCode)
	}
	var states []State
	for _, f := range r.frames(t, id) {
		if len(states) == 0 || states[len(states)-1] != f.State {
			states = append(states, f.State)
		}
	}
	if got, want := strings.Join(toStrings(states[max(0, len(states)-2):]), ","), "starting,ready"; got != want {
		t.Fatalf("the states on the bus end with %s, want %s (all: %v)", got, want, states)
	}
	// The service runs `uv run --frozen <script>` in the install folder of its version.
	calls := r.runCalls(t)
	if len(calls) != 1 || !slices.Equal(calls[0].args, []string{"run", "--frozen", "shop"}) || calls[0].dir != realPath(t, home.AppVersionDir(id, 1)) {
		t.Fatalf("the calls that start the service: %+v", calls)
	}
}

func TestSupervisorWaitsForLocalURL(t *testing.T) {
	r := newSupRig(t, testSupOptions(), false)
	id := r.saveShop(t, always).ArtifactID
	go func() { // ends when ctx ends
		r.sup.StartAll(r.ctx)
		<-r.ctx.Done()
	}()
	quiet(300 * time.Millisecond)
	if calls := r.runCalls(t); len(calls) != 0 {
		t.Fatalf("a service started before Trebi knew its address: %+v", calls)
	}
	r.sup.SetLocalURL(rigURL)
	if st := r.waitReady(t, id, 1); st.PID == 0 {
		t.Fatalf("a ready service: %+v", st)
	}
}

func TestSupervisorEnv(t *testing.T) {
	t.Setenv("TREBI_RUN_TOKEN", "rt_test") // a run token of the daemon env must not reach a service
	r := newSupRig(t, testSupOptions(), true)
	id := r.saveShop(t, nil).ArtifactID
	addr, release := r.acquire(t, id)
	defer release()
	env := helperEnv(t, addr)
	st := r.sup.Status(id)
	want := map[string]string{
		"PORT": strconv.Itoa(st.Port), "TREBI_APP_ID": id, "TREBI_APP_BASE": appBase(shopName),
		"TREBI_APP_DATA": home.AppDataDir(id), "TREBI_APP_DB": filepath.Join(home.AppDataDir(id), "app.db"),
		"TREBI_URL": rigURL, "TREBI_APP_URL": "", shopKey: "shop-secret-value",
		"PYTHONUNBUFFERED": "1", "TMPDIR": home.AppTmpDir(id), "PATH": os.Getenv("PATH"), "HOME": os.Getenv("HOME"),
		"UV_CACHE_DIR": home.UVCacheDir(), "UV_PYTHON_INSTALL_DIR": home.UVPythonDir(),
		"UV_PYTHON_PREFERENCE": "only-managed", "UV_NO_CONFIG": "1", "UV_NO_PROGRESS": "1",
	}
	for k, w := range want {
		if env[k] != w {
			t.Errorf("%s = %q, want %q", k, env[k], w)
		}
	}
	for _, k := range []string{"TREBI_HOME", "TREBI_RUN_TOKEN", checkFlag} {
		if _, ok := env[k]; ok {
			t.Errorf("the environment of the service holds %s", k)
		}
	}
	token := env["TREBI_APP_TOKEN"]
	if !strings.HasPrefix(token, artifacts.AppTokenPrefix) {
		t.Fatalf("TREBI_APP_TOKEN = %q, want a token with the prefix %s", token, artifacts.AppTokenPrefix)
	}
	if g, ok := r.tokens.Resolve(token); !ok || g != (artifacts.AppGrant{ArtifactID: id, N: 1, Name: shopName}) {
		t.Fatalf("the token opens %+v %v, want the running version of the app", g, ok)
	}

	// The address on the private network comes from the listener. A service sees a change at its next start.
	r.sup.SetAddresses(fakeAddresses{base: "https://mini.tail1234.ts.net/apps/"})
	release()
	if err := r.sup.Stop(r.ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := r.sup.Start(r.ctx, id); err != nil {
		t.Fatal(err)
	}
	st = r.waitReady(t, id, 1)
	if got := helperEnv(t, net.JoinHostPort(appHost, strconv.Itoa(st.Port)))["TREBI_APP_URL"]; got != "https://mini.tail1234.ts.net/apps/shop/" {
		t.Fatalf("TREBI_APP_URL = %q", got)
	}
}

func TestSupervisorSecretMissing(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	delete(r.sec.values, shopKey)
	id := r.saveShop(t, always).ArtifactID
	st := r.waitState(t, id, StateCrashed)
	if st.Reason != ReasonSecretMissing || !strings.Contains(st.Message, shopKey) || strings.Contains(st.Message, "shop-secret-value") {
		t.Fatalf("a service with a missing secret: %+v", st)
	}
	if calls := r.runCalls(t); len(calls) != 0 {
		t.Fatalf("a process started without its secret: %+v", calls)
	}
	// The secret comes later. The next request starts the service.
	r.sec.values[shopKey] = "late-value"
	addr, release := r.acquire(t, id)
	defer release()
	if got := helperEnv(t, addr)[shopKey]; got != "late-value" {
		t.Fatalf("%s = %q in the service", shopKey, got)
	}
}

func TestSupervisorSecretsLocked(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	r.sec.locked = &secrets.LockedError{Sources: []string{"1Password"}, Names: []string{shopKey}}
	id := r.saveShop(t, always).ArtifactID
	st := r.waitState(t, id, StateCrashed)
	if st.Reason != ReasonSecretsLocked || !strings.Contains(st.Message, "1Password") {
		t.Fatalf("a service with a locked source: %+v", st)
	}
	if calls := r.runCalls(t); len(calls) != 0 {
		t.Fatalf("a process started with a locked source: %+v", calls)
	}
}

func TestSupervisorInstallFailed(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	id := r.saveShop(t, always).ArtifactID
	r.waitReady(t, id, 1)
	// A row whose install is not the saved version stops the start.
	if _, err := r.st.DB().Exec(`UPDATE apps SET rev = rev + 1 WHERE artifact_id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if err := r.sup.Restart(r.ctx, id); err != nil {
		t.Fatal(err)
	}
	st := r.waitState(t, id, StateCrashed)
	if st.Reason != ReasonInstallFailed || !strings.Contains(st.Message, "version 1 rev 1") {
		t.Fatalf("a service with an old install: %+v", st)
	}
}

func TestSupervisorHealthTimeout(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	r.uv.mode(modeSlow)
	id := r.saveShop(t, func(m map[string]any) { always(m); restartWith(string(RestartNever))(m) }).ArtifactID
	st := r.waitState(t, id, StateCrashed)
	if st.Reason != ReasonHealthTimeout || st.NextStartAt != nil {
		t.Fatalf("a service with no health answer: %+v", st)
	}
	// The record of the group names its leader. The leader is gone.
	m, ok := procgroup.MarkFile(home.AppProcessPath(id)).Take()
	if !ok || m.PGID <= 1 {
		t.Fatalf("the record of the process group: %+v %v", m, ok)
	}
	if alive(m.PGID) {
		t.Fatalf("the group of the service is alive: pid %d", m.PGID)
	}
	if st := r.sup.Status(id); st.PID != 0 || st.Port != 0 {
		t.Fatalf("a crashed service keeps its process: %+v", st)
	}
	// The log of the service says why.
	rows := logRows(t, streamlog.New(home.AppLogPath(id)).Open())
	if !slices.ContainsFunc(rows, func(row streamlog.Row) bool {
		return row.Stream == "system" && strings.Contains(row.Line, "no health answer")
	}) {
		t.Fatalf("the log holds no line on the timeout: %+v", rows)
	}
}

func TestSupervisorRestartPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, mode, restart string
	}{
		{"on-failure restarts a crash", modeCrash, string(RestartOnFailure)},
		{"never stays down", modeCrash, string(RestartNever)},
		{"always restarts a clean exit", modeExit0, string(RestartAlways)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSupRig(t, testSupOptions(), true)
			r.uv.mode(tc.mode)
			id := r.saveShop(t, func(m map[string]any) { always(m); restartWith(tc.restart)(m) }).ArtifactID
			switch tc.restart {
			case string(RestartNever):
				st := r.waitState(t, id, StateCrashed)
				if st.Reason != ReasonExit || st.NextStartAt != nil || st.Restarts != 0 || !strings.Contains(st.Message, "status 2") {
					t.Fatalf("a crash under the policy never: %+v", st)
				}
				quiet(300 * time.Millisecond)
				if calls := r.runCalls(t); len(calls) != 1 {
					t.Fatalf("the service came back under the policy never: %d starts", len(calls))
				}
				if _, _, err := r.sup.Acquire(r.ctx, id); !errors.Is(err, ErrAppCrashed) {
					t.Fatalf("acquire after a crash under never: %v, want ErrAppCrashed", err)
				}
			case string(RestartOnFailure):
				waittest.Until(t, "two restarts after crashes", func() bool { return r.sup.Status(id).Restarts >= 2 })
				if !slices.ContainsFunc(r.frames(t, id), func(f stateFrame) bool {
					return f.State == StateCrashed && f.Reason == ReasonExit && f.NextStartAt != nil
				}) {
					t.Fatal("no frame shows the wait before a restart")
				}
			case string(RestartAlways):
				waittest.Until(t, "a restart after a clean exit", func() bool {
					st := r.sup.Status(id)
					return st.Restarts >= 1 && st.State == StateReady
				})
				if !slices.ContainsFunc(r.frames(t, id), func(f stateFrame) bool {
					return f.State == StateCrashed && f.Reason == ReasonExit
				}) {
					t.Fatal("no frame shows the backoff after the clean exit")
				}
			}
		})
	}
}

func TestSupervisorCleanExitOnDemandSleeps(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	r.uv.mode(modeExit0)
	id := r.saveShop(t, nil).ArtifactID
	r.waitState(t, id, StateSleeping)
	// The service ends with no error after its first health answer. A service on demand sleeps then.
	_, release := r.acquire(t, id)
	release()
	st := r.waitState(t, id, StateSleeping)
	if st.Reason != "" || st.Restarts != 0 || st.PID != 0 {
		t.Fatalf("a clean exit of a service on demand: %+v", st)
	}
	// The policy on-failure restarts no clean exit. The next request starts the service again.
	quiet(300 * time.Millisecond)
	if calls := r.runCalls(t); len(calls) != 1 {
		t.Fatalf("a clean exit came back: %+v", calls)
	}
	_, release = r.acquire(t, id)
	defer release()
	if calls := r.runCalls(t); len(calls) != 2 {
		t.Fatalf("the next request did not start the service: %+v", calls)
	}
}

func TestSupervisorAcquireStartsOnce(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	id := r.saveShop(t, nil).ArtifactID
	const n = 10
	addrs, releases := make([]string, n), make([]func(), n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() { // ends when the call returns; the test waits with wg
			defer wg.Done()
			ctx, cancel := context.WithTimeout(r.ctx, waittest.D(15*time.Second))
			defer cancel()
			addrs[i], releases[i], _ = r.sup.Acquire(ctx, id) //nolint:errcheck // the check below reads the addresses
		}()
	}
	wg.Wait()
	for i := range n {
		if addrs[i] == "" || addrs[i] != addrs[0] || releases[i] == nil {
			t.Fatalf("call %d: address %q, want %q and a release", i, addrs[i], addrs[0])
		}
	}
	if calls := r.runCalls(t); len(calls) != 1 {
		t.Fatalf("%d processes started for %d requests: %+v", len(calls), n, calls)
	}
	if st := r.sup.Status(id); st.InFlight != n {
		t.Fatalf("in flight %d, want %d", st.InFlight, n)
	}
	for i, release := range releases {
		release()
		if i%2 == 0 {
			release() // a second call changes nothing
		}
	}
	if st := r.sup.Status(id); st.InFlight != 0 {
		t.Fatalf("in flight %d after each release, want 0", st.InFlight)
	}
}

func TestSupervisorIdleStop(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	id := r.saveShop(t, nil).ArtifactID
	addr, release := r.acquire(t, id)
	first := helperEnv(t, addr)
	r.idleShort(t, id, waittest.D(200*time.Millisecond))
	release()
	st := r.waitState(t, id, StateSleeping)
	if st.Reason != ReasonIdle || st.PID != 0 {
		t.Fatalf("the idle stop: %+v", st)
	}
	// The next request starts the service again, with a new token.
	addr, release = r.acquire(t, id)
	defer release()
	second := helperEnv(t, addr)
	if second["TREBI_APP_TOKEN"] == first["TREBI_APP_TOKEN"] || second["TREBI_APP_TOKEN"] == "" {
		t.Fatal("the second start kept the token of the first")
	}
	if _, ok := r.tokens.Resolve(first["TREBI_APP_TOKEN"]); ok {
		t.Fatal("the token of the stopped service still opens the bridge")
	}
	if calls := r.runCalls(t); len(calls) != 2 {
		t.Fatalf("two starts: %+v", calls)
	}
}

func TestSupervisorInFlightHoldsIdle(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	id := r.saveShop(t, nil).ArtifactID
	_, release := r.acquire(t, id)
	r.idleShort(t, id, waittest.D(250*time.Millisecond))
	release()
	// A new request comes before the idle time ends. It holds the service past that time.
	_, hold := r.acquire(t, id)
	quiet(600 * time.Millisecond)
	if st := r.sup.Status(id); st.State != StateReady || st.InFlight != 1 {
		t.Fatalf("a service with a request in flight: %+v", st)
	}
	// The read of the status took the row again, so the idle time is short once more.
	r.idleShort(t, id, waittest.D(250*time.Millisecond))
	hold()
	st := r.waitState(t, id, StateSleeping)
	if st.Reason != ReasonIdle {
		t.Fatalf("the idle stop after the last request: %+v", st)
	}
}

// TestSupervisorIdleClockAfterReady proves that the idle clock of a service on demand starts when the service becomes ready with no request in flight, however it started. A service that always runs starts no clock.
func TestSupervisorIdleClockAfterReady(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(m map[string]any)
		bring  func(t *testing.T, r *supRig, id string) // brings the service to its last start
		armed  bool
	}{
		{"crash restart", nil, func(t *testing.T, r *supRig, id string) { r.crashRestart(t, id) }, true},
		{"person restart", nil, func(t *testing.T, r *supRig, id string) { r.restart(t, id) }, true},
		{"person start", nil, func(t *testing.T, r *supRig, id string) {
			if err := r.sup.Start(r.ctx, id); err != nil {
				t.Fatal(err)
			}
			r.waitReady(t, id, 1)
		}, true},
		{"new version", nil, func(t *testing.T, r *supRig, id string) {
			_, release := r.acquire(t, id)
			release()
			one := 1
			if _, err := r.art.Put(r.ctx, artifacts.PutOpts{Workspace: "ws1", ArtifactID: id, Base: &one, Files: fileInputs(shopFiles()),
				Origin: artifacts.Origin{Kind: artifacts.OriginRun, RunID: "run-2", OwnerKind: artifacts.OwnerAssistant}}); err != nil {
				t.Fatal(err)
			}
			r.waitReady(t, id, 2)
		}, true},
		{"always", always, func(t *testing.T, r *supRig, id string) { r.restart(t, id) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSupRig(t, testSupOptions(), true)
			id := r.saveShop(t, tc.change).ArtifactID
			if tc.change == nil { // a service on demand sleeps until a start asks for it
				r.waitState(t, id, StateSleeping)
			}
			tc.bring(t, r, id)
			if armed := r.idleArmed(t, id); armed != tc.armed {
				t.Fatalf("the idle clock is armed: %t, want %t", armed, tc.armed)
			}
		})
	}
}

// TestSupervisorIdleStopAfterRestart proves that the clock which starts with a ready service stops the service when no request comes: after a restart of a person, and after the restart that follows a crash.
func TestSupervisorIdleStopAfterRestart(t *testing.T) {
	for _, tc := range []struct {
		name  string
		bring func(t *testing.T, r *supRig, id string)
	}{
		{"person restart", func(t *testing.T, r *supRig, id string) { r.restart(t, id) }},
		{"crash restart", func(t *testing.T, r *supRig, id string) { r.crashRestart(t, id) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The manifest admits no idle time under one minute. The option makes the idle stop fast, so the test stays short.
			opts := testSupOptions()
			opts.IdleStop = waittest.D(300 * time.Millisecond)
			r := newSupRig(t, opts, true)
			id := r.saveShop(t, nil).ArtifactID
			r.waitState(t, id, StateSleeping)
			tc.bring(t, r, id)
			st := r.waitState(t, id, StateSleeping)
			if st.Reason != ReasonIdle || st.PID != 0 {
				t.Fatalf("the idle stop after %s: %+v", tc.name, st)
			}
		})
	}
}

// TestSupervisorRenameRestarts proves that a rename restarts a running
// service on the new address, and that a service that a person stopped stays
// stopped.
func TestSupervisorRenameRestarts(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	id := r.saveShop(t, always).ArtifactID
	r.waitReady(t, id, 1)
	if _, err := r.apps.Rename(r.ctx, id, "store", userOrigin); err != nil {
		t.Fatal(err)
	}
	r.waitReady(t, id, 2)
	calls := r.runCalls(t)
	if len(calls) != 2 {
		t.Fatalf("the rename did not restart the service: %d calls", len(calls))
	}
	if got := calls[len(calls)-1].env["TREBI_APP_BASE"]; got != "/apps/store/" {
		t.Fatalf("TREBI_APP_BASE = %q, want /apps/store/", got)
	}
	// A service that a person stopped stays stopped across a rename.
	if err := r.sup.Stop(r.ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := r.apps.Rename(r.ctx, id, "wares", userOrigin); err != nil {
		t.Fatal(err)
	}
	quiet(200 * time.Millisecond)
	if calls := r.runCalls(t); len(calls) != 2 {
		t.Fatalf("the rename started a stopped service: %d calls", len(calls))
	}
	if st := r.sup.Status(id); st.State != StateStopped || st.Reason != ReasonUser {
		t.Fatalf("the stopped service after the rename: %+v", st)
	}
}

func TestSupervisorReloadNewVersion(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	id := r.saveShop(t, always).ArtifactID
	st := r.waitReady(t, id, 1)
	old := helperToken(t, net.JoinHostPort(appHost, strconv.Itoa(st.Port)))
	one := 1
	if _, err := r.art.Put(r.ctx, artifacts.PutOpts{Workspace: "ws1", ArtifactID: id, Base: &one, Files: fileInputs(shopFiles()),
		Origin: artifacts.Origin{Kind: artifacts.OriginRun, RunID: "run-2", OwnerKind: artifacts.OwnerAssistant}}); err != nil {
		t.Fatal(err)
	}
	st = r.waitReady(t, id, 2)
	fresh := helperToken(t, net.JoinHostPort(appHost, strconv.Itoa(st.Port)))
	if fresh == "" || fresh == old {
		t.Fatalf("the token of version 2 is %q, the token of version 1 was %q", fresh, old)
	}
	if _, ok := r.tokens.Resolve(old); ok {
		t.Fatal("the token of version 1 still opens the bridge")
	}
	if g, ok := r.tokens.Resolve(fresh); !ok || g.N != 2 {
		t.Fatalf("the token of version 2 opens %+v %v", g, ok)
	}
	if dirs := r.runDirs(t); !slices.Equal(dirs, []string{realPath(t, home.AppVersionDir(id, 1)), realPath(t, home.AppVersionDir(id, 2))}) {
		t.Fatalf("the services ran in %v", dirs)
	}
}

func TestSupervisorReloadInActivate(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	// A save through the artifacts service reaches the supervisor. A page with no service starts nothing.
	if _, err := saveApp(r.appServices, "ws1", "run-1", "notes", pageFiles()); err != nil {
		t.Fatal(err)
	}
	id := r.saveShop(t, always).ArtifactID
	r.waitReady(t, id, 1)
	// The save of a new revision in place (the same run) restarts the service on it.
	if _, err := saveApp(r.appServices, "ws1", "run-1", shopName, shopFiles()); err != nil {
		t.Fatal(err)
	}
	r.waitReady(t, id, 1)
	if calls := r.runCalls(t); len(calls) != 2 {
		t.Fatalf("the in-place save did not restart the service: %+v", calls)
	}
	// A failed install of a new version changes nothing for the running service.
	r.uv.exit("1")
	two := 2
	if v, err := r.art.Put(r.ctx, artifacts.PutOpts{Workspace: "ws1", ArtifactID: id, Base: &two, Files: fileInputs(shopFiles()),
		Origin: artifacts.Origin{Kind: artifacts.OriginRun, RunID: "run-3", OwnerKind: artifacts.OwnerAssistant}}); err == nil {
		t.Fatalf("a save with a failed install passed: %+v", v)
	}
	if calls := r.runCalls(t); len(calls) != 2 {
		t.Fatalf("a refused save restarted the service: %+v", calls)
	}
}

func TestSupervisorPersonStop(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	id := r.saveShop(t, always).ArtifactID
	st := r.waitReady(t, id, 1)
	token := helperToken(t, net.JoinHostPort(appHost, strconv.Itoa(st.Port)))
	if err := r.sup.Stop(r.ctx, id); err != nil {
		t.Fatal(err)
	}
	if st := r.sup.Status(id); st.State != StateStopped || st.Reason != ReasonUser || st.PID != 0 {
		t.Fatalf("a person stop: %+v", st)
	}
	if alive(st.PID) {
		t.Fatal("the process of the service still runs")
	}
	app, err := r.apps.Get(r.ctx, id)
	if err != nil || !app.Stopped {
		t.Fatalf("the row of the app after a stop: stopped %v (err %v)", app.Stopped, err)
	}
	if _, ok := r.tokens.Resolve(token); ok {
		t.Fatal("the token of a stopped service still opens the bridge")
	}
	if _, _, err := r.sup.Acquire(r.ctx, id); !errors.Is(err, ErrAppStopped) {
		t.Fatalf("acquire after a stop: %v, want ErrAppStopped", err)
	}

	// A new supervisor on the same store does not start the app: the stop stays.
	late := NewSupervisor(r.st, r.apps, r.apps.tc, r.sec, NewTokens(), testSupOptions()).WithGate(allowGate{})
	r.apps.WithSupervisor(late)
	t.Cleanup(func() {
		r.cancel() // ends the StartAll of the late supervisor below
		late.StopAll()
		if err := late.Wait(context.Background()); err != nil {
			t.Errorf("the late supervisor did not stop: %v", err)
		}
	})
	go func() { // ends when ctx ends
		late.StartAll(r.ctx)
		<-r.ctx.Done()
	}()
	late.SetLocalURL(rigURL)
	quiet(300 * time.Millisecond)
	if calls := r.runCalls(t); len(calls) != 1 {
		t.Fatalf("the new supervisor started a stopped app: %+v", calls)
	}
	if st := late.Status(id); st.State != StateStopped || st.Reason != ReasonUser {
		t.Fatalf("the status under the new supervisor: %+v", st)
	}

	// A start of a person clears the stop.
	if err := late.Start(r.ctx, id); err != nil {
		t.Fatal(err)
	}
	waittest.Until(t, "the service is ready again", func() bool {
		st := late.Status(id)
		return st.State == StateReady && st.Version == 1
	})
	if app, err := r.apps.Get(r.ctx, id); err != nil || app.Stopped {
		t.Fatalf("the row of the app after a start: stopped %v (err %v)", app.Stopped, err)
	}
	if calls := r.runCalls(t); len(calls) != 2 {
		t.Fatalf("the start did not start the service: %+v", calls)
	}
}

func TestSupervisorRestart(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	id := r.saveShop(t, nil).ArtifactID
	r.waitState(t, id, StateSleeping)
	if err := r.sup.Restart(r.ctx, id); err != nil {
		t.Fatal(err)
	}
	st := r.waitReady(t, id, 1)
	pid := st.PID
	if err := r.sup.Restart(r.ctx, id); err != nil {
		t.Fatal(err)
	}
	st = r.waitReady(t, id, 1)
	if st.PID == pid {
		t.Fatalf("the restart kept the process %d", pid)
	}
	if st.Restarts != 2 || len(r.runCalls(t)) != 2 {
		t.Fatalf("two restarts: %+v, calls %+v", st, r.runCalls(t))
	}
}

func TestSupervisorIgnoresTerm(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	r.uv.mode(modeIgnoreTerm)
	id := r.saveShop(t, always).ArtifactID
	pid := r.waitReady(t, id, 1).PID
	began := time.Now()
	if err := r.sup.Stop(r.ctx, id); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took < r.sup.opts.ExitWait {
		t.Fatalf("the stop took %s: the service that ignores SIGTERM ended before %s", took, r.sup.opts.ExitWait)
	}
	if alive(pid) {
		t.Fatalf("the process %d still runs after the stop", pid)
	}
}

func TestSupervisorSweepLeftGroup(t *testing.T) {
	r := newSupRig(t, testSupOptions(), false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel() // ends the sleeper when the sweep does not
	cmd, _, _, err := procgroup.Command{Script: "sleep 60"}.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// A killed process stays in the table until its parent reads its end. So the read runs now.
	reaped := make(chan struct{})
	go func() { // ends when the process ends
		_ = cmd.Wait() //nolint:errcheck // the sweep kills the group
		close(reaped)
	}()
	m, err := procgroup.MarkOf(ctx, cmd)
	if err != nil {
		t.Fatal(err)
	}
	if err := procgroup.MarkFile(home.AppProcessPath("art_old")).Save(m); err != nil {
		t.Fatal(err)
	}
	r.start()
	waittest.Until(t, "the left group ended", func() bool {
		select {
		case <-reaped:
			return true
		default:
			return false
		}
	})
	if _, err := os.Stat(home.AppProcessPath("art_old")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the record of the left group stays: %v", err)
	}
}

func TestSupervisorLogFile(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	id := r.saveShop(t, always).ArtifactID
	r.waitReady(t, id, 1)
	var rows []streamlog.Row
	waittest.Until(t, "the log holds the two streams", func() bool {
		rows = logRows(t, streamlog.New(home.AppLogPath(id)).Open())
		return slices.ContainsFunc(rows, func(row streamlog.Row) bool { return row.Stream == "stderr" })
	})
	stdout := slices.ContainsFunc(rows, func(row streamlog.Row) bool { return row.Stream == "stdout" && strings.HasPrefix(row.Line, "env {") })
	stderr := slices.ContainsFunc(rows, func(row streamlog.Row) bool {
		return row.Stream == "stderr" && strings.HasPrefix(row.Line, "helper: listening on port")
	})
	if !stdout || !stderr {
		t.Fatalf("the log of the service: %+v", rows)
	}
	for _, row := range rows {
		if row.T == "" {
			t.Errorf("a row with no time: %+v", row)
		}
	}
}

// TestSupervisorActivityLine proves that a note of a service on its stdout becomes one row of the activity, and that the line stays in the log of the service.
func TestSupervisorActivityLine(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	r.uv.mode(modeActivity)
	id := r.saveShop(t, always).ArtifactID
	r.waitReady(t, id, 1)
	// The log is the proof that the reader read each line: a line reaches the log before its note.
	var lines []streamlog.Row
	waittest.Until(t, "the log holds each line of the service", func() bool {
		lines = logRows(t, streamlog.New(home.AppLogPath(id)).Open())
		return slices.ContainsFunc(lines, func(row streamlog.Row) bool { return row.Stream == "stdout" && row.Line == "Added sugar" })
	})
	rows, err := r.apps.Activity(r.ctx, id, ActivityOpts{})
	if err != nil || len(rows) != 1 || rows[0].Kind != ActivityNote || rows[0].Actor != shopName || rows[0].Text != "Added milk" {
		t.Fatalf("the activity of the service: %+v %v", rows, err)
	}
	if !slices.ContainsFunc(lines, func(row streamlog.Row) bool {
		return row.Stream == "stdout" && row.Line == `{"activity": "Added milk"}`
	}) {
		t.Errorf("the note is not in the log of the service: %+v", lines)
	}
	evs, err := r.st.ListBus(context.Background(), 0, []string{string(ActivityNote)}, 10)
	if err != nil || len(evs) != 1 || evs[0].ID != id || evs[0].Action != "activity" {
		t.Fatalf("the frames of the note: %+v %v", evs, err)
	}
}

// TestSupervisorTrebiLines proves that a start, a crash, a restart, and a stop each write one line of Trebi.
func TestSupervisorTrebiLines(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	id := r.saveShop(t, nil).ArtifactID
	r.crashRestart(t, id)
	if err := r.sup.Stop(r.ctx, id); err != nil {
		t.Fatal(err)
	}
	lines, _, err := r.apps.AppLog().Read(r.ctx, id, LogQuery{Sources: []string{SourceTrebi}})
	if err != nil {
		t.Fatal(err)
	}
	var events []string
	for _, x := range lines {
		events = append(events, x.Event)
	}
	want := []string{"service.start", "service.crash", "service.restart", "service.start", "service.stop"}
	if !slices.Equal(events, want) {
		t.Fatalf("the lines of Trebi: %v, want %v", events, want)
	}
	if crash := lines[1]; crash.Level != LogError || crash.Err == "" || !strings.Contains(crash.Stack, "helper: listening on port") {
		t.Errorf("the crash line: %+v", crash)
	}
	if lines[4].Fields["reason"] != string(ReasonUser) {
		t.Errorf("the stop line: %+v", lines[4])
	}
}

func TestSupervisorShadow(t *testing.T) {
	opts := testSupOptions()
	opts.Shadow = true
	r := newSupRig(t, opts, true)
	id := r.saveShop(t, always).ArtifactID
	st := r.waitState(t, id, StateStopped)
	if st.Reason != ReasonShadow {
		t.Fatalf("a service in shadow mode: %+v", st)
	}
	if _, _, err := r.sup.Acquire(r.ctx, id); !errors.Is(err, ErrAppStopped) {
		t.Fatalf("acquire in shadow mode: %v, want ErrAppStopped", err)
	}
	if err := r.sup.Start(r.ctx, id); !errors.Is(err, ErrAppStopped) {
		t.Fatalf("a start in shadow mode: %v, want ErrAppStopped", err)
	}
	if calls := r.runCalls(t); len(calls) != 0 {
		t.Fatalf("shadow mode started a process: %+v", calls)
	}
}

func TestSupervisorAcquireAfterStopAll(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	id := r.saveShop(t, always).ArtifactID
	pid := r.waitReady(t, id, 1).PID
	r.sup.StopAll()
	ctx, cancel := context.WithTimeout(context.Background(), waittest.D(15*time.Second))
	defer cancel()
	if err := r.sup.Wait(ctx); err != nil {
		t.Fatalf("the services did not stop: %v", err)
	}
	if alive(pid) {
		t.Fatalf("the process %d still runs after StopAll", pid)
	}
	if _, _, err := r.sup.Acquire(r.ctx, id); !errors.Is(err, ErrAppStopped) {
		t.Fatalf("acquire after StopAll: %v, want ErrAppStopped", err)
	}
	if err := r.sup.Start(r.ctx, id); !errors.Is(err, ErrAppStopped) {
		t.Fatalf("a start after StopAll: %v, want ErrAppStopped", err)
	}
	quiet(300 * time.Millisecond)
	if calls := r.runCalls(t); len(calls) != 1 {
		t.Fatalf("a start came after StopAll: %+v", calls)
	}
}

func TestSupervisorForgetOnDelete(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	id := r.saveShop(t, always).ArtifactID
	st := r.waitReady(t, id, 1)
	token := helperToken(t, net.JoinHostPort(appHost, strconv.Itoa(st.Port)))
	if err := r.art.Delete(r.ctx, id); err != nil {
		t.Fatal(err)
	}
	if alive(st.PID) {
		t.Fatalf("the process %d of the deleted app still runs", st.PID)
	}
	if _, err := os.Stat(home.AppDir(id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the folder of the deleted app stays: %v", err)
	}
	if _, ok := r.tokens.Resolve(token); ok {
		t.Fatal("the token of a deleted app still opens the bridge")
	}
	r.sup.mu.Lock()
	_, held := r.sup.procs[id]
	r.sup.mu.Unlock()
	if held {
		t.Fatal("the supervisor keeps the record of a deleted app")
	}
}

// TestSupervisorHold proves what a move needs from the apps of a workspace:
// the hold ends their services and refuses each start, also a start that a
// person asks; the end of the hold starts a service again when its row is
// not stopped; a retired app stays stopped after the end of its hold. An app
// of another workspace is not held.
func TestSupervisorHold(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	ctx := r.ctx
	id := r.saveShop(t, always).ArtifactID
	other, err := saveApp(r.appServices, "ws2", "run-2", "pulse", withFile(shopFiles(), "trebi.json", withManifest(t, shopManifest, always)))
	if err != nil {
		t.Fatal(err)
	}
	otherPID := r.waitReady(t, other.ArtifactID, 1).PID
	pid := r.waitReady(t, id, 1).PID
	shopDir := realPath(t, home.AppVersionDir(id, 1))
	shopRuns := func() int {
		runs := slices.DeleteFunc(slices.Clone(r.uv.calls(t)), func(c uvCall) bool { return c.args[0] != "run" || c.dir != shopDir })
		return len(runs)
	}

	release, err := r.apps.Hold(ctx, "ws1")
	if err != nil {
		t.Fatal(err)
	}
	if alive(pid) {
		t.Fatalf("the process %d of the held app still runs", pid)
	}
	if st := r.sup.Status(id); st.State != StateStopped {
		t.Fatalf("the held service is %s, want stopped", st.State)
	}
	for name, call := range map[string]func() error{
		"acquire": func() error { _, _, err := r.sup.Acquire(ctx, id); return err },
		"start":   func() error { return r.sup.Start(ctx, id) },
		"restart": func() error { return r.sup.Restart(ctx, id) },
	} {
		if err := call(); !errors.Is(err, ErrAppStopped) {
			t.Errorf("%s of a held app: %v, want ErrAppStopped", name, err)
		}
	}
	// A save of a new version starts it neither.
	app, err := r.apps.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	r.sup.Reload(ctx, app)
	quiet(300 * time.Millisecond)
	if n := shopRuns(); n != 1 {
		t.Fatalf("the held service started again: %d starts", n)
	}
	if st := r.sup.Status(other.ArtifactID); st.State != StateReady || !alive(otherPID) {
		t.Fatalf("the hold stopped an app of another workspace: %+v", st)
	}

	// The end of the hold starts the service again: its row is not stopped.
	release()
	if st := r.waitReady(t, id, 1); st.PID == 0 || st.PID == pid {
		t.Fatalf("the service did not start again after the hold: %+v", st)
	}
	if n := shopRuns(); n != 2 {
		t.Fatalf("the service started %d times, want 2", n)
	}

	// A move retires the apps before the end of their hold: the service then stays stopped.
	release, err = r.apps.Hold(ctx, "ws1")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.apps.Retire(ctx, "ws1"); err != nil {
		t.Fatal(err)
	}
	release()
	quiet(300 * time.Millisecond)
	if st := r.sup.Status(id); st.State != StateStopped {
		t.Fatalf("a retired service is %s, want stopped", st.State)
	}
	if n := shopRuns(); n != 2 {
		t.Fatalf("a retired service started again: %d starts", n)
	}
	if app, err := r.apps.Get(ctx, id); err != nil || !app.Stopped {
		t.Fatalf("the row of a retired app: stopped %v (err %v)", app.Stopped, err)
	}
	if st := r.sup.Status(other.ArtifactID); st.State != StateReady {
		t.Fatalf("the retire stopped an app of another workspace: %+v", st)
	}
	if err := r.apps.Retire(ctx, "ws_none"); err != nil {
		t.Fatalf("the retire of a workspace with no app: %v", err)
	}
}

func TestSupervisorNoService(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	notes, err := saveApp(r.appServices, "ws1", "run-1", "notes", pageFiles())
	if err != nil {
		t.Fatal(err)
	}
	if st := r.sup.Status(notes.ArtifactID); st.State != StateReady || st.Version != 0 {
		t.Fatalf("an app with no service: %+v", st)
	}
	if _, _, err := r.sup.Acquire(r.ctx, notes.ArtifactID); !errors.Is(err, ErrNoService) {
		t.Fatalf("acquire of an app with no service: %v, want ErrNoService", err)
	}
	for name, call := range map[string]func() error{
		"start": func() error { return r.sup.Start(r.ctx, notes.ArtifactID) },
		"stop":  func() error { return r.sup.Stop(r.ctx, notes.ArtifactID) },
	} {
		if err := call(); !errors.Is(err, ErrNoService) {
			t.Errorf("%s of an app with no service: %v, want ErrNoService", name, err)
		}
	}
	if _, _, err := r.sup.Acquire(r.ctx, "art_none"); !errors.Is(err, artifacts.ErrNotFound) {
		t.Fatalf("acquire of an app that is not there: %v, want ErrNotFound", err)
	}
	// A new version with no service stops the service of the app.
	id := r.saveShop(t, always).ArtifactID
	pid := r.waitReady(t, id, 1).PID
	page := withFile(pageFiles(), "trebi.json", strings.Replace(pageManifest, `"Notes"`, `"Shop"`, 1))
	one := 1
	if _, err := r.art.Put(r.ctx, artifacts.PutOpts{Workspace: "ws1", ArtifactID: id, Base: &one, Mode: artifacts.SaveReplace, Files: fileInputs(page),
		Origin: artifacts.Origin{Kind: artifacts.OriginRun, RunID: "run-2", OwnerKind: artifacts.OwnerAssistant}}); err != nil {
		t.Fatal(err)
	}
	waittest.Until(t, "the service of the app stopped", func() bool { return !alive(pid) })
	r.sup.mu.Lock()
	_, held := r.sup.procs[id]
	r.sup.mu.Unlock()
	if held {
		t.Fatal("the supervisor keeps the record of an app with no service")
	}
}

func TestSupervisorEnvUsed(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	m, errs := ParseManifest([]byte(shopManifest))
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	a := App{ArtifactID: "art_1", Workspace: "ws1", Name: shopName, Manifest: m}
	env, used, err := r.sup.Env(r.ctx, a, EnvOpts{Port: 4321, Token: "tat_test", Use: secrets.Use{Actor: "app:shop"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(used) != 1 || used[shopKey] != "shop-secret-value" {
		t.Fatalf("the used secrets: %v", used)
	}
	if got := envMap(env); got[shopKey] != "shop-secret-value" || got["PORT"] != "4321" || got["TREBI_APP_TOKEN"] != "tat_test" {
		t.Fatalf("the environment: %v", got)
	}
	if uses := r.secretUses(); len(uses) != 1 || uses[0].Actor != "app:shop" {
		t.Fatalf("the reads of the secrets: %+v", uses)
	}

	// A check gets no secret value.
	_, used, err = r.sup.Env(r.ctx, a, EnvOpts{Check: true, DataDir: t.TempDir()})
	if err != nil || len(used) != 0 {
		t.Fatalf("a check: used %v, err %v", used, err)
	}
	// A missing secret and a locked source name the secrets and never a value.
	delete(r.sec.values, shopKey)
	_, _, err = r.sup.Env(r.ctx, a, EnvOpts{})
	var missing *MissingSecretsError
	if !errors.As(err, &missing) || !slices.Equal(missing.Names, []string{shopKey}) {
		t.Fatalf("a missing secret: %v", err)
	}
	r.sec.locked = &secrets.LockedError{Sources: []string{"1Password"}, Names: []string{shopKey}}
	_, _, err = r.sup.Env(r.ctx, a, EnvOpts{})
	var locked *secrets.LockedError
	if !errors.As(err, &locked) {
		t.Fatalf("a locked source: %v", err)
	}
}

// TestSupervisorEnvTool proves that the env of a tool holds what Trebi adds and nothing of the daemon: the run keeps its own PATH and its own environment.
func TestSupervisorEnvTool(t *testing.T) {
	r := newSupRig(t, testSupOptions(), false)
	r.sup.SetLocalURL(rigURL)
	m, errs := ParseManifest([]byte(shopManifest))
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	a := App{ArtifactID: "art_1", Workspace: "ws1", Name: shopName, Manifest: m}
	env, used, err := r.sup.Env(r.ctx, a, EnvOpts{Tool: true, Token: "tat_test", Use: secrets.Use{RunID: "run-1", JobID: "jb_1", Actor: "app:shop"}})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"TREBI_APP_ID": "art_1", "TREBI_APP_BASE": appBase(shopName),
		"TREBI_APP_DATA": home.AppDataDir("art_1"), "TREBI_APP_DB": filepath.Join(home.AppDataDir("art_1"), "app.db"),
		"TREBI_URL": rigURL, "TREBI_APP_URL": "", "TREBI_APP_TOKEN": "tat_test", shopKey: "shop-secret-value",
		"PYTHONUNBUFFERED": "1", "TMPDIR": home.AppTmpDir("art_1"),
		"UV_CACHE_DIR": home.UVCacheDir(), "UV_PYTHON_INSTALL_DIR": home.UVPythonDir(),
		"UV_PYTHON_PREFERENCE": "only-managed", "UV_NO_CONFIG": "1", "UV_NO_PROGRESS": "1",
	}
	if got := envMap(env); !maps.Equal(got, want) {
		t.Fatalf("the env of a tool: %v, want %v", got, want)
	}
	if len(used) != 1 || used[shopKey] != "shop-secret-value" {
		t.Fatalf("the used secrets: %v", used)
	}
	if uses := r.secretUses(); len(uses) != 1 || uses[0].RunID != "run-1" || uses[0].JobID != "jb_1" || uses[0].Actor != "app:shop" {
		t.Fatalf("the read of the secrets names the run: %+v", uses)
	}
	// The address of the app on the private network comes from the listener, as for a service.
	r.sup.SetAddresses(fakeAddresses{base: "https://mini.tail1234.ts.net/apps/"})
	env, _, err = r.sup.Env(r.ctx, a, EnvOpts{Tool: true, Token: "tat_test"})
	if err != nil {
		t.Fatal(err)
	}
	if got := envMap(env)["TREBI_APP_URL"]; got != "https://mini.tail1234.ts.net/apps/shop/" {
		t.Fatalf("TREBI_APP_URL = %q", got)
	}
}

func TestSupervisorServe(t *testing.T) {
	r := newSupRig(t, testSupOptions(), false)
	m, errs := ParseManifest([]byte(shopManifest))
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	a := App{Name: shopName, Manifest: m} // a new app has no artifact id
	dir := t.TempDir()
	// A supervisor with only the uv runtime can probe: no store, no secret, and no token.
	sup := NewSupervisor(nil, nil, r.apps.tc, nil, nil, testSupOptions())
	// fn runs while the service answers, with its database.
	served := ""
	out, err := sup.Probe(r.ctx, dir, a, "", func(_ context.Context, addr, db string) error {
		_, served = previewGet(t, "http://"+addr, m.Service.Health, "")
		if filepath.Base(db) != "app.db" {
			t.Errorf("the database of the service: %q", db)
		}
		return nil
	})
	if err == nil && served == "" {
		t.Error("fn did not reach the service")
	}
	if err != nil {
		t.Fatalf("the probe of a healthy service: %v\n%s", err, out)
	}
	env := helperOutput(t, out)
	if env[checkFlag] != "1" || env[shopKey] != "" || env["TREBI_APP_TOKEN"] != "" || env["TREBI_URL"] != "" || env["TREBI_APP_URL"] != "" {
		t.Fatalf("the environment of a check: %v", env)
	}
	if _, ok := env["TREBI_APP_ID"]; ok {
		t.Error("the environment of a check names an artifact id")
	}
	data, tmp := env["TREBI_APP_DATA"], env["TMPDIR"]
	if data == "" || strings.HasPrefix(data, home.AppsDir()) || filepath.Dir(tmp) != data {
		t.Fatalf("a check runs with the data folder %q and the temporary folder %q", data, tmp)
	}
	for _, p := range []string{data, tmp} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s stays after the probe: %v", p, err)
		}
	}
	if calls := r.runCalls(t); len(calls) != 1 || calls[0].dir != realPath(t, dir) || calls[0].env["TREBI_APP_CHECK"] != "1" {
		t.Fatalf("the call of the probe: %+v", calls)
	}

	// A service that crashes gives ErrAppCrashed, and the error holds its output.
	r.uv.mode(modeCrash)
	out, err = sup.Probe(r.ctx, dir, a, "", nil)
	if !errors.Is(err, ErrAppCrashed) || !strings.Contains(err.Error(), "crashes on purpose") || !strings.Contains(string(out), "status 2") {
		t.Fatalf("the probe of a crash: %v\n%s", err, out)
	}
	// An app with no service has nothing to probe.
	if _, err := sup.Probe(r.ctx, dir, App{Name: "notes"}, "", nil); !errors.Is(err, ErrNoService) {
		t.Fatalf("the probe of an app with no service: %v, want ErrNoService", err)
	}
}

func TestSupervisorAcquireWaitsForEndOfCtx(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	r.uv.mode(modeSlow)
	id := r.saveShop(t, nil).ArtifactID
	ctx, cancel := context.WithTimeout(r.ctx, waittest.D(300*time.Millisecond))
	defer cancel()
	if _, _, err := r.sup.Acquire(ctx, id); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("acquire under a deadline: %v, want the end of the context", err)
	}
}

// TestSupervisorAcquireWaitsForRestart proves that a request which comes while a restart waits for its backoff waits for that restart, once. A service that crashes again at that restart gives ErrAppCrashed after the one wait. A restart that comes after the end of the context of the request gives ErrAppCrashed at once.
func TestSupervisorAcquireWaitsForRestart(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mode       string        // the mode of the helper service from the restart on; "" lets it serve
		endsBefore time.Duration // the context of the call ends this long before the next start; zero gives a context of 10 s
		want       error         // the error of the call; nil when it gets the address of the service that came back
		restarts   int           // the restarts of the service when the call ends
	}{
		{"waits for the restart", "", 0, nil, 1},
		{"crashes again", modeCrash, 0, ErrAppCrashed, 1},
		{"restart after the deadline", "", 200 * time.Millisecond, ErrAppCrashed, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The backoff is wide, so the call comes during the wait of the first restart.
			opts := testSupOptions()
			opts.Backoff = procgroup.Backoff{Base: waittest.D(600 * time.Millisecond), Cap: waittest.D(2 * time.Second)}
			r := newSupRig(t, opts, true)
			r.uv.mode(modeCrashOnce)
			id := r.saveShop(t, nil).ArtifactID
			r.waitState(t, id, StateSleeping)
			_, release := r.acquire(t, id) // the service crashes after its first health answer
			release()
			first := r.sup.Status(id)
			if tc.mode != "" {
				r.uv.mode(tc.mode) // the fake uv gives the mode to the helper at each start
			}
			crashed := r.waitState(t, id, StateCrashed)
			if crashed.NextStartAt == nil {
				t.Fatalf("a crash that waits for its backoff: %+v", crashed)
			}
			end := time.Now().Add(waittest.D(10 * time.Second))
			if tc.endsBefore > 0 {
				end = crashed.NextStartAt.Add(-waittest.D(tc.endsBefore))
			}
			ctx, cancel := context.WithDeadline(r.ctx, end)
			defer cancel()
			addr, release, err := r.sup.Acquire(ctx, id)
			if !errors.Is(err, tc.want) {
				t.Fatalf("acquire during the backoff: %v %q, want %v", err, addr, tc.want)
			}
			st := r.sup.Status(id)
			if st.Restarts != tc.restarts {
				t.Fatalf("the service restarted %d times, want %d: %+v", st.Restarts, tc.restarts, st)
			}
			if err != nil {
				return
			}
			defer release()
			if st.State != StateReady || st.PID == first.PID || addr != net.JoinHostPort(appHost, strconv.Itoa(st.Port)) {
				t.Fatalf("the call did not get the service that came back: %+v, address %q", st, addr)
			}
		})
	}
}

func TestSupervisorNilGateAllows(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	r.sup.WithGate(nil)
	id := r.saveShop(t, always).ArtifactID
	if st := r.waitReady(t, id, 1); st.PID == 0 {
		t.Fatalf("a ready service under no gate: %+v", st)
	}
}

func TestSupervisorStopWhileStarting(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	r.uv.mode(modeSlow)
	id := r.saveShop(t, always).ArtifactID
	r.waitState(t, id, StateStarting)
	// The process runs and gives no health answer. A stop ends the start.
	waittest.Until(t, "the process of the service starts", func() bool { return len(r.runCalls(t)) == 1 })
	if err := r.sup.Stop(r.ctx, id); err != nil {
		t.Fatal(err)
	}
	if st := r.sup.Status(id); st.State != StateStopped || st.Reason != ReasonUser || st.PID != 0 || st.Port != 0 {
		t.Fatalf("a stop during the start: %+v", st)
	}
	// The start does not end later with a state of its own, and the service does not come back.
	quiet(300 * time.Millisecond)
	if st := r.sup.Status(id); st.State != StateStopped || st.PID != 0 {
		t.Fatalf("the start went on after the stop: %+v", st)
	}
	if calls := r.runCalls(t); len(calls) != 1 {
		t.Fatalf("the stopped service came back: %+v", calls)
	}
}

func TestSupervisorLoopYieldsToStop(t *testing.T) {
	r := newSupRig(t, testSupOptions(), false)
	id := r.saveShop(t, nil).ArtifactID
	r.waitState(t, id, StateSleeping)
	a, err := r.apps.Get(r.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	p := r.sup.procOf(a)
	lctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l := &loop{ctx: lctx, cancel: cancel, done: make(chan struct{})}
	// A stop asked the loop to end. Its context lives on for a moment, and no path of the loop changes the state then.
	p.mu.Lock()
	l.stopping = true
	r.sup.setStateLocked(p, StateStopped, ReasonUser, "", time.Time{})
	p.mu.Unlock()
	r.sup.loopState(p, l, StateReady, "", "", time.Time{})
	r.sup.ready(p, l, &runner{})
	r.sup.loopState(p, l, StateCrashed, ReasonExit, "a late exit", time.Time{})
	r.sup.settle(p, l, exit{how: endFailed, reason: ReasonExit})
	if st := r.sup.Status(id); st.State != StateStopped || st.Reason != ReasonUser || st.PID != 0 || st.Port != 0 {
		t.Fatalf("the loop changed the state of a stopped service: %+v", st)
	}
	// A loop that no stop asked to end sets its state.
	p.mu.Lock()
	l.stopping = false
	p.mu.Unlock()
	r.sup.loopState(p, l, StateCrashed, ReasonExit, "an exit", time.Time{})
	if st := r.sup.Status(id); st.State != StateCrashed || st.Reason != ReasonExit {
		t.Fatalf("a loop that no stop asked to end: %+v", st)
	}
}

// helperService is the program of the helper service. The mode file in its data folder says how it acts: crash ends with an error at once, exit0 ends with no error after its first health answer, crash-once ends with an error after its first health answer and serves from its next start on, slow gives no health answer, and ignore-term ignores SIGTERM. It serves its health path and api/env, which answers its environment. It runs until a signal ends it.
func helperService() int {
	mode := helperMode()
	switch mode {
	case "crash":
		fmt.Fprintln(os.Stderr, "helper: the service crashes on purpose")
		return 2
	case "ignore-term":
		signal.Ignore(syscall.SIGTERM) //nolint:errcheck // Ignore gives no error on unix
	case modeActivity:
		// The first line is a note of the app. Each other line is no note.
		fmt.Println(`{"activity": "Added milk"}`)
		fmt.Println(`{"activity": 7}`)
		fmt.Println(`{"activity": ""}`)
		fmt.Println(`{"tool": "designs"}`)
		fmt.Println("Added sugar")
	case modePortLocal, modePortAll, modePortChild:
		addr := net.JoinHostPort(appHost, "0")
		if mode == modePortAll {
			addr = ":0"
		}
		extra, err := net.Listen("tcp", addr)
		if err != nil {
			fmt.Fprintln(os.Stderr, "helper:", err)
			return 1
		}
		defer extra.Close() //nolint:errcheck // it lives as long as the service
		if mode == modePortChild {
			// Only the child holds the socket after the close here.
			file, err := extra.(*net.TCPListener).File()
			if err == nil {
				child := exec.Command("sleep", "60") //nolint:noctx // the kill of the group ends it
				child.ExtraFiles = []*os.File{file}
				err = child.Start()
				_ = file.Close()
				_ = extra.Close()
			}
			if err != nil {
				fmt.Fprintln(os.Stderr, "helper:", err)
				return 1
			}
		}
	}
	// The file crashed says that this app crashed once.
	crashed := filepath.Join(os.Getenv("TREBI_APP_DATA"), "crashed")
	if _, err := os.Stat(crashed); mode == modeCrashOnce && err == nil {
		mode = "" // the start after the crash serves as the default mode
	}
	base := os.Getenv("TREBI_APP_BASE")
	ln, err := net.Listen("tcp", net.JoinHostPort(appHost, os.Getenv("PORT")))
	if err != nil {
		fmt.Fprintln(os.Stderr, "helper:", err)
		return 1
	}
	var exit sync.Once
	mux := http.NewServeMux()
	mux.HandleFunc(base+"healthz", func(w http.ResponseWriter, r *http.Request) {
		if mode == "slow" {
			<-r.Context().Done() // no answer comes
			return
		}
		fmt.Fprintln(w, "ok")
		switch mode {
		case modeExit0:
			exit.Do(func() { go func() { time.Sleep(100 * time.Millisecond); os.Exit(0) }() }) //nolint:errcheck // the test wants a clean end
		case modeCrashOnce:
			_ = os.WriteFile(crashed, nil, 0o644) // without the file, the next start crashes once more
			exit.Do(func() { go func() { time.Sleep(100 * time.Millisecond); os.Exit(2) }() })
		}
	})
	mux.HandleFunc(base+"_trebi/operations", func(w http.ResponseWriter, _ *http.Request) {
		// The helper runs in its bundle, and lists the routes that the bundle names.
		if raw, err := os.ReadFile(apiFile); err == nil {
			_, _ = w.Write(raw)
			return
		}
		fmt.Fprint(w, emptyAPI)
	})
	mux.HandleFunc(base+"api/env", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(environ()) //nolint:errcheck // a closed connection ends the answer
	})
	raw, _ := json.Marshal(environ())
	fmt.Printf("env %s\n", raw)
	fmt.Fprintf(os.Stderr, "helper: listening on port %s\n", os.Getenv("PORT"))
	_ = (&http.Server{Handler: mux}).Serve(ln) // ends when a signal ends the process
	return 0
}

// helperMode reads the mode file of the helper service.
func helperMode() string {
	raw, _ := os.ReadFile(filepath.Join(os.Getenv("TREBI_APP_DATA"), "mode"))
	return strings.TrimSpace(string(raw))
}

// environ is the environment of this process as a map.
func environ() map[string]string {
	out := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			out[k] = v
		}
	}
	return out
}

// emptyAPI is the api.json of a service with no API.
const emptyAPI = `{"openapi":"3.1.0","paths":{}}`

// shopFiles is the bundle of the shop app.
func shopFiles() map[string]string {
	return map[string]string{
		"trebi.json":     shopManifest,
		"api.json":       emptyAPI,
		"web/index.html": "<!doctype html><title>Shop</title><h1>Shop</h1>",
		"web/icon.svg":   "<svg xmlns=\"http://www.w3.org/2000/svg\" viewBox=\"0 0 64 64\"></svg>\n",
		"pyproject.toml": "[project]\nname = \"shop\"\nversion = \"0.1.0\"\nrequires-python = \">=3.12\"\ndependencies = []\n\n[project.scripts]\nshop = \"shop.service:main\"\n",
		"uv.lock":        "version = 1\nrequire-python = \">=3.12\"\n",
		"skill/SKILL.md": "---\nname: shop\ndescription: Keep a shopping list.\n---\n\nUse the shop tool.\n",
	}
}

// TestSupervisorStartsBun proves that a Bun service starts with the flags of ServeArgs and the cache of Trebi.
func TestSupervisorStartsBun(t *testing.T) {
	r, f, id := newBunRig(t)
	_, release := r.acquire(t, id)
	defer release()
	r.waitReady(t, id, 1)
	a, err := r.apps.Get(r.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	dir := home.AppVersionDir(id, 1)
	want := r.sup.tc.Bun.ServeArgs(dir, a)
	calls := f.calls(t, "run")
	if len(calls) != 1 || calls[0].args != strings.Join(want, " ") || calls[0].cacheDir != filepath.Join(home.BunDir(), "cache") {
		t.Fatalf("the start of the service: %+v, want %q", calls, want)
	}
}

// TestSupervisorNoBun proves that a start with no Bun crashes with its reason and downloads nothing.
func TestSupervisorNoBun(t *testing.T) {
	r, f, id := newBunRig(t)
	f.gone.Store(true)
	if _, _, err := r.sup.Acquire(r.ctx, id); err == nil {
		t.Fatal("the service started with no runtime")
	}
	if st := r.waitState(t, id, StateCrashed); st.Reason != ReasonNoBun {
		t.Fatalf("the state: %+v", st)
	}
	if n := f.downloads.Load(); n != 0 || len(f.calls(t, "run")) != 0 {
		t.Fatalf("a start with no runtime asked for %d downloads", n)
	}
}

// TestProbeBunCheckMode proves that the health step of a Bun service gets no address of Trebi.
func TestProbeBunCheckMode(t *testing.T) {
	r, f, id := newBunRig(t)
	a, err := r.apps.Get(r.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	a.Manifest.Capabilities.Ask = true
	if out, err := r.sup.Probe(r.ctx, home.AppVersionDir(id, 1), a, "", nil); err != nil {
		t.Fatalf("the probe: %v\n%s", err, out)
	}
	calls := f.calls(t, "run")
	if len(calls) != 1 || calls[0].check != "1" || calls[0].url != "" || strings.Contains(calls[0].args, "7433") {
		t.Fatalf("the probe: %+v", calls)
	}
}

// newSupRig makes the rig with an allow gate. With start, the supervisor starts and knows the address of Trebi at once.
func newSupRig(t *testing.T, opts SupervisorOptions, start bool) *supRig {
	t.Helper()
	s := newAppServices(t, true, Options{})
	s.uv.serve(t)
	r := &supRig{appServices: s, sec: &fakeSecrets{values: map[string]secrets.Secret{shopKey: "shop-secret-value"}}, tokens: NewTokens()}
	r.sup = NewSupervisor(s.st, s.apps, s.apps.tc, r.sec, r.tokens, opts).WithGate(allowGate{})
	s.apps.WithSupervisor(r.sup)
	r.ctx, r.cancel = context.WithCancel(context.Background())
	t.Cleanup(func() {
		r.cancel()
		r.sup.StopAll()
		ctx, cancel := context.WithTimeout(context.Background(), waittest.D(15*time.Second))
		defer cancel()
		if err := r.sup.Wait(ctx); err != nil {
			t.Errorf("a service did not stop: %v", err)
		}
	})
	if start {
		r.start()
	}
	return r
}

// testSupOptions is the options of a supervisor in a test.
func testSupOptions() SupervisorOptions {
	return SupervisorOptions{
		StartWait: waittest.D(6 * time.Second), HealthEvery: waittest.D(20 * time.Millisecond), HealthyAfter: waittest.D(time.Hour),
		StopWait: waittest.D(8 * time.Second), ExitWait: waittest.D(400 * time.Millisecond),
		Backoff: procgroup.Backoff{Base: waittest.D(40 * time.Millisecond), Cap: waittest.D(400 * time.Millisecond)},
	}
}

// always is the change that makes the service start always.
func always(m map[string]any) { m["service"].(map[string]any)["start"] = "always" }

// restartWith is the change that sets the restart policy of the service.
func restartWith(policy string) func(map[string]any) {
	return func(m map[string]any) { m["service"].(map[string]any)["restart"] = policy }
}

// helperEnv reads the environment of the helper service on addr.
func helperEnv(t *testing.T, addr string) map[string]string {
	t.Helper()
	return getJSON(t, "http://"+addr+appBase(shopName)+"api/env")
}

// helperToken is the app token of the helper service on addr.
func helperToken(t *testing.T, addr string) string {
	t.Helper()
	return helperEnv(t, addr)["TREBI_APP_TOKEN"]
}

// getJSON reads a JSON object from an address of the helper service.
func getJSON(t *testing.T, url string) map[string]string {
	t.Helper()
	resp, err := http.Get(url) //nolint:gosec,noctx // the address is a port of this test
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// helperOutput reads the environment that the helper service printed to its output.
func helperOutput(t *testing.T, out []byte) map[string]string {
	t.Helper()
	for _, line := range strings.Split(string(out), "\n") {
		if raw, ok := strings.CutPrefix(line, "env "); ok {
			env := map[string]string{}
			if err := json.Unmarshal([]byte(raw), &env); err != nil {
				t.Fatal(err)
			}
			return env
		}
	}
	t.Fatalf("the output of the helper holds no environment:\n%s", out)
	return nil
}

// alive reports if a process with this pid runs.
func alive(pid int) bool { return syscall.Kill(pid, 0) == nil } //nolint:errcheck // the answer is the error

// quiet waits for a time that is short in a test. The test uses it to prove that nothing happens.
func quiet(d time.Duration) { time.Sleep(waittest.D(d)) }

// toStrings is the list of the states as text.
func toStrings(states []State) []string {
	out := make([]string, len(states))
	for i, s := range states {
		out[i] = string(s)
	}
	return out
}

// logRows reads the last rows of the log of a service.
func logRows(t *testing.T, rd *streamlog.Reader) []streamlog.Row {
	t.Helper()
	defer rd.Close()
	lines, err := rd.Tail(100)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]streamlog.Row, len(lines))
	for i, line := range lines {
		if err := json.Unmarshal([]byte(line), &out[i]); err != nil {
			t.Fatalf("the log holds a bad row %q: %v", line, err)
		}
	}
	return out
}

// TestSupervisorOpenPort proves that a service that listens on more than its port stops, with the address and with no restart. A check that cannot run stops nothing.
func TestSupervisorOpenPort(t *testing.T) {
	for _, tc := range []struct {
		name, mode, addr string
		lister           listenLister
	}{
		{name: "a second port on this machine", mode: modePortLocal, addr: "127.0.0.1:"},
		{name: "a port on all addresses", mode: modePortAll, addr: "*:"},
		{name: "a port of a child", mode: modePortChild, addr: "127.0.0.1:"},
		{name: "the check cannot run", mode: modePortLocal, lister: func(context.Context, int) ([]procgroup.Listener, error) {
			return nil, errors.New("no lsof")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := testSupOptions()
			opts.listeners = tc.lister
			r := newSupRig(t, opts, false)
			id := r.saveShop(t, func(m map[string]any) { always(m); restartWith(string(RestartAlways))(m) }).ArtifactID
			r.uv.mode(tc.mode)
			r.start()
			if tc.lister != nil {
				r.waitReady(t, id, 1)
				return
			}
			st := r.waitState(t, id, StateStopped)
			want := tc.addr
			if runtime.GOOS == "linux" && tc.mode == modePortAll {
				want = "[::]:"
			}
			if st.Reason != ReasonOpenPort || !strings.Contains(st.Message, "The service listens on "+want) || st.Restarts != 0 || st.PID != 0 {
				t.Fatalf("a service with a second port: %+v", st)
			}
			quiet(300 * time.Millisecond)
			if n := len(r.runCalls(t)); n != 1 {
				t.Fatalf("the service started %d times", n)
			}
			pids := r.uv.begun(t)
			waitGroupGone(t, pids[len(pids)-1]) // the last call is the service
		})
	}
}

// TestSupervisorOpenPortStarts proves that only a person or a new version starts a service again after an open port.
func TestSupervisorOpenPortStarts(t *testing.T) {
	for _, tc := range []struct {
		name  string
		again func(t *testing.T, r *supRig, id string)
	}{
		{"a person", func(t *testing.T, r *supRig, id string) {
			if err := r.sup.Start(r.ctx, id); err != nil {
				t.Fatal(err)
			}
		}},
		{"a new version", func(t *testing.T, r *supRig, _ string) {
			r.saveShop(t, restartWith(string(RestartNever))) // a change, so the save installs again
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSupRig(t, testSupOptions(), true)
			id := r.saveShop(t, nil).ArtifactID
			r.uv.mode(modePortLocal)
			ctx, cancel := context.WithTimeout(r.ctx, waittest.D(15*time.Second))
			defer cancel()
			if _, _, err := r.sup.Acquire(ctx, id); err == nil {
				t.Fatal("acquire of a service with a second port gives no error")
			}
			r.waitState(t, id, StateStopped)
			if _, _, err := r.sup.Acquire(ctx, id); !errors.Is(err, ErrAppStopped) {
				t.Fatalf("a request after an open port: %v, want ErrAppStopped", err)
			}
			r.uv.mode("")
			tc.again(t, r, id)
			r.waitReady(t, id, 1) // a save of the same run changes the version 1
		})
	}
}

// TestHaltKeepsStoppedUntilReload proves that Halt stops a service that runs, and that the next Reload starts it.
func TestHaltKeepsStoppedUntilReload(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	id := r.saveShop(t, nil).ArtifactID
	_, release := r.acquire(t, id)
	release()
	r.sup.Halt(r.ctx, id)
	if st := r.sup.Status(id); st.State != StateStopped || st.Reason != ReasonNewVersion {
		t.Fatalf("after the halt: %+v", st)
	}
	quiet(100 * time.Millisecond)
	if st := r.sup.Status(id); st.State != StateStopped {
		t.Fatalf("a halt starts nothing: %+v", st)
	}
	a, err := r.apps.Get(r.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	r.sup.Reload(r.ctx, a)
	r.waitReady(t, id, 1)
}

// shopBunFiles is the shop app with its service on Bun.
func shopBunFiles(t *testing.T) map[string]string {
	t.Helper()
	files := withoutFile(withoutFile(shopFiles(), "pyproject.toml"), "uv.lock")
	files["trebi.json"] = withManifest(t, shopManifest, func(m map[string]any) {
		m["runtime"] = map[string]any{"bun": map[string]any{}}
		m["service"].(map[string]any)["script"] = "src/server.ts"
	})
	files["package.json"], files["bun.lock"], files["src/server.ts"] = "{}\n", `{"packages":{}}`, "export {};\n"
	return files
}

// newBunRig is a rig whose supervisor and app service run the fake Bun, with the shop app on Bun saved.
func newBunRig(t *testing.T) (*supRig, *fakeBun, string) {
	t.Helper()
	r := newSupRig(t, testSupOptions(), true)
	f := newFakeBun(t)
	f.serve(t)
	b := NewBun(f, home.BunDir())
	r.apps.tc.Bun, r.sup.tc.Bun = b, b
	v, err := saveApp(r.appServices, "ws1", "run-1", shopName, shopBunFiles(t))
	if err != nil {
		t.Fatal(err)
	}
	return r, f, v.ArtifactID
}
