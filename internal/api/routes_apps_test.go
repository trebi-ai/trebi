package api_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	atb "github.com/trebi-ai/agent-toolbed"
	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/api"
	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/apps/records"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/artifacts/sharetest"
	"github.com/trebi-ai/trebi/internal/assistant"
	"github.com/trebi-ai/trebi/internal/audience"
	config "github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/decisions"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/request"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/signin"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/streamlog"
	"github.com/trebi-ai/trebi/internal/tools"
	"github.com/trebi-ai/trebi/internal/waittest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// appBunScript is the stand-in for Bun in the tests of the apps. Each call adds its arguments to the file bun-calls, then ends at once with no output, so a service that starts runs nothing. The file tests/FAKE_FAIL of the folder of a call names the step of a check that fails.
const appBunScript = `#!/bin/sh
d="$(dirname "$0")"
echo "$*" >> "$d/bun-calls"
if [ "$1" = "$(cat tests/FAKE_FAIL 2>/dev/null)" ]; then
	echo "fake bun: $1 failed on purpose" >&2
	exit 1
fi
exit 0
`

// appTailscale is the stand-in for the program of Tailscale. Each call adds its arguments to the file args. The file serve.json holds the answer of `serve status --json`, and node.json the answer of `status --json`. The file exit holds the exit code of the next commands that write. A command that sets the rule of the apps changes serve.json, as the node would.
const appTailscale = `#!/bin/sh
d="$(dirname "$0")"
{ echo "call"; for a in "$@"; do echo "arg=$a"; done; } >> "$d/args"
case "$1" in
status) f=node.json ;;
serve) if [ "$2" = status ]; then f=serve.json; r=readexit; else f=serve.out; r=exit; fi ;;
esac
if [ -n "$f" ]; then if [ -f "$d/$f" ]; then cat "$d/$f"; else echo null; fi; fi
code="$(cat "$d/$r" 2>/dev/null)"
if [ -n "$code" ] && [ "$code" != "0" ]; then echo "fake tailscale: the command failed on purpose" >&2; exit "$code"; fi
# The value of the rule of the apps is the argument after /apps.
prev=""
for a in "$@"; do
	if [ "$prev" = /apps ]; then
		if [ "$a" = off ]; then echo null > "$d/serve.json"; else printf '{"Web":{"mini.tail1234.ts.net:443":{"Handlers":{"/apps":{"Proxy":"%s"}}}}}\n' "$a" > "$d/serve.json"; fi
	fi
	prev="$a"
done
exit 0
`

const (
	// appNodeStatus is the answer of `status --json` for a node that runs.
	appNodeStatus = `{"BackendState":"Running","Self":{"HostName":"mini","DNSName":"mini.tail1234.ts.net."},"Peer":{}}`
	// appNetworkAddress is the address of the apps on the node of the stand-in.
	appNetworkAddress = "https://mini.tail1234.ts.net/apps/"
)

// The app descriptions of the tests: a page, a page with a tool, and a page with a service.
const (
	appToolManifest = `{"schema":"trebi-app/1","kind":"app","title":"Designs","description":"Furniture designs","entry":"web/index.html","icon":"web/icon.svg",` +
		`"runtime":{"bun":{}},"tools":[{"name":"designs","script":"src/designs.ts","description":"Make a design","input":{"type":"object","properties":{}},"output":{"type":"string","description":"The result"}}],"skill":"skill/"}`
	appServiceManifest = `{"schema":"trebi-app/1","kind":"app","title":"Shop","description":"A shopping list with its own API","entry":"web/index.html",` +
		`"runtime":{"bun":{}},"service":{"script":"src/shop.ts","routes":["/api/"]}}`
)

// viewKeys are the keys of the view of an app on the wire.
var viewKeys = []string{ //nolint:gochecknoglobals // static list, never mutated
	"access", "agents", "approval", "cloud_review", "description", "design", "guest_password", "icon", "id", "install_error", "installed", "level", "name", "network_url", "open_to", "owner_id", "owner_kind", "owner_name",
	"problems_open", "reason", "review", "revision", "runtime", "service", "skill", "state", "title", "tools", "updated_at", "url", "version", "workspace",
}

// appSkill is the skill folder of the app with a tool, which its description names.
const appSkill = "---\nname: designs\ndescription: Make a design.\n---\n\nUse the tool.\n"

// appIcon is the icon of the app with a tool.
const appIcon = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><rect width="64" height="64"/></svg>`

// The secret of the apps in the tests of the tool routes.
const (
	appKey      = "APP_KEY"
	appKeyValue = "app-key-value-7f3a"
)

// appSecrets is the source of the secrets of the apps in the tests of the routes: it gives the value of APP_KEY, and no other.
type appSecrets struct{}

func (appSecrets) Expand(_ context.Context, env map[string]string, _ secrets.Use) (secrets.Expanded, error) {
	out := secrets.Expanded{Env: map[string]string{}, Used: map[string]secrets.Secret{}}
	for k, ref := range env {
		name, ok := secrets.RefName(ref)
		if !ok {
			continue
		}
		if name == appKey {
			out.Env[k], out.Used[name] = appKeyValue, appKeyValue
		} else {
			out.Missing = append(out.Missing, name)
		}
	}
	slices.Sort(out.Missing)
	return out, nil
}

// appRig is a test server with the apps of a machine: the artifact service with the app hooks, a stand-in for Bun, a supervisor with an open gate, and the app listener with a stand-in for the program of Tailscale. The workspace has the agents ops and beta, the job ops/report, and the job beta/other.
type appRig struct {
	srv     *api.Server
	base    string
	st      *store.Store
	wsID    string
	bin     string // the folder of the two stand-ins
	art     *artifacts.Service
	apps    *apps.Service
	sup     *apps.Supervisor
	appr    *apps.Approvals
	reviews *apps.Reviews
	apl     *apps.Listener
	signIn  *signin.Service
	usage   *apps.Insights
	ctx     context.Context
	cancel  context.CancelFunc
}

// q is the query that finds an app by its name in the workspace of the rig.
func (r *appRig) q() string { return "?workspace=" + r.wsID }

// save saves an app of the workspace of the rig, as a person. extra adds keys of the save, such as owner. It gives the id of the artifact.
func (r *appRig) save(t *testing.T, name string, files map[string]string, extra map[string]any) string {
	t.Helper()
	list := make([]any, 0, len(files))
	for p, body := range files {
		list = append(list, map[string]any{"path": p, "content": body})
	}
	body := map[string]any{"name": name, "owner": "assistant", "files": list}
	for k, v := range extra {
		body[k] = v
	}
	return r.saveBody(t, body)
}

// saveBody saves an artifact of the workspace from a whole body, as a person. It gives the id of the artifact.
func (r *appRig) saveBody(t *testing.T, body map[string]any) string {
	t.Helper()
	body["workspace"] = r.wsID
	code, m, _ := doJSON(t, http.MethodPost, r.base+"/v1/artifacts", body)
	if code != http.StatusCreated {
		t.Fatalf("the save of %v: %d %v", body["name"], code, m)
	}
	return m["artifact"].(map[string]any)["id"].(string)
}

// view reads the view of an app by its id, as a person.
func (r *appRig) view(t *testing.T, id string) map[string]any {
	t.Helper()
	code, body, _ := doJSON(t, http.MethodGet, r.base+"/v1/apps/"+id, nil)
	if code != http.StatusOK {
		t.Fatalf("the view of %s: %d %v", id, code, body)
	}
	return body
}

// assistant makes a live session of the assistant of the workspace, and gives its token.
func (r *appRig) assistant(t *testing.T) string {
	t.Helper()
	code, conv, _ := doJSON(t, http.MethodPost, r.base+"/v1/conversations", map[string]any{"workspace": r.wsID, "origin_channel": "cli", "harness": "fake"})
	if code != http.StatusCreated {
		t.Fatalf("the conversation %d %v", code, conv)
	}
	token, hash, err := assistant.MintSessionToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.srv.AssistantStore().Update(t.Context(), conv["id"].(string), func(rec *assistant.Record) {
		rec.ActorTokenHash = hash
		rec.Status = assistant.StatusRunning
	}); err != nil {
		t.Fatal(err)
	}
	return token
}

// run makes a live run of a job or of an agent of the workspace, and gives its token. name tells the runs apart: it starts the token, and needs eight characters or more.
func (r *appRig) run(t *testing.T, job, kind, name string) string {
	t.Helper()
	token := name + "-token-00000000000000000000"
	insertRunCaller(t, r.st, r.wsID, job, kind, token)
	return token
}

// answer sets a file of the stand-in for the program of Tailscale.
func (r *appRig) answer(t *testing.T, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(r.bin, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// testRuns counts the calls of the stand-in for Bun that run the tests of an app: one for each check that passes.
func (r *appRig) testRuns(t *testing.T) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(r.bin, "bun-calls"))
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.HasPrefix(line, "test ") {
			n++
		}
	}
	return n
}

// calls lists the arguments of each call of the stand-in for the program of Tailscale so far.
func (r *appRig) calls(t *testing.T) [][]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(r.bin, "args"))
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

// TestAppRoutesList proves the list of the apps: an artifact with an app description is in it, each with its level, and each other artifact is not.
func TestAppRoutesList(t *testing.T) {
	r := startAppRig(t)
	designs := r.save(t, "designs", appToolFiles(), nil)
	notes := r.save(t, "notes", appFiles(appPageManifest, false), nil)
	shop := r.save(t, "shop", appFiles(appServiceManifest, true), nil)
	// A React page with no app description, and a markdown artifact, are not apps.
	dash := r.saveBody(t, map[string]any{"name": "dash", "files": []any{
		map[string]any{"path": "web/main.tsx", "content": "import { useState } from \"react\";\nexport default function App() { const [n] = useState(1); return <p>{n}</p>; }\n"},
	}})
	readme := r.saveBody(t, map[string]any{"name": "readme", "content": "# Read me", "file_name": "readme.md"})
	for _, a := range []string{dash, readme} {
		if code, m, _ := doJSON(t, http.MethodGet, r.base+"/v1/apps/"+a, nil); code != http.StatusNotFound || errCode(m) != "not_found" {
			t.Fatalf("the artifact %s is an app: %d %v", a, code, m)
		}
	}

	// The list holds the three apps by name, with the keys of the view and the address on this machine.
	code, body, _ := doJSON(t, http.MethodGet, r.base+"/v1/apps"+r.q(), nil)
	if code != http.StatusOK || len(rows(t, body)) != 3 || body["next_cursor"] != "" {
		t.Fatalf("the list: %d %v", code, body)
	}
	for i, want := range []struct{ id, name, level, state, icon string }{
		{designs, "designs", "tool", "ready", "web/icon.svg"},
		{notes, "notes", "page", "ready", ""},
		{shop, "shop", "service", "sleeping", ""},
	} {
		row := item(t, body, i)
		if row["id"] != want.id || row["name"] != want.name || row["level"] != want.level || row["state"] != want.state || row["workspace"] != r.wsID || row["icon"] != want.icon {
			t.Errorf("the item %d: %v", i, row)
		}
		if !slices.Equal(keys(row), viewKeys) {
			t.Errorf("the keys of the view: %v", keys(row))
		}
		if row["url"] != "http://"+r.apl.Addr()+"/apps/"+want.name+"/" || row["network_url"] != "" {
			t.Errorf("the addresses of %s: %v", want.name, row)
		}
	}

	// limit=2 gives a cursor, and the next page has the third app.
	code, body, _ = doJSON(t, http.MethodGet, r.base+"/v1/apps"+r.q()+"&limit=2", nil)
	next, _ := body["next_cursor"].(string)
	if code != http.StatusOK || len(rows(t, body)) != 2 || next == "" {
		t.Fatalf("the first page: %d %v", code, body)
	}
	code, body, _ = doJSON(t, http.MethodGet, r.base+"/v1/apps"+r.q()+"&limit=2&cursor="+next, nil)
	if code != http.StatusOK || len(rows(t, body)) != 1 || item(t, body, 0)["id"] != shop || body["next_cursor"] != "" {
		t.Fatalf("the second page: %d %v", code, body)
	}
	// A bad cursor is 400.
	if code, body, _ = doJSON(t, http.MethodGet, r.base+"/v1/apps"+r.q()+"&cursor=not-a-cursor", nil); code != http.StatusBadRequest || errCode(body) != "validation" {
		t.Fatalf("a bad cursor: %d %v", code, body)
	}
	// With no workspace, a person sees the apps of each workspace.
	if code, body, _ = doJSON(t, http.MethodGet, r.base+"/v1/apps", nil); code != http.StatusOK || len(rows(t, body)) != 3 {
		t.Fatalf("the list of each workspace: %d %v", code, body)
	}
}

// TestAppRoutesGetByName proves one app by name and by id, and that an artifact that is not an app, or an app of another workspace for a run, is 404.
func TestAppRoutesGetByName(t *testing.T) {
	r := startAppRig(t)
	designs := r.save(t, "designs", appToolFiles(), nil)
	dash := r.saveBody(t, map[string]any{"name": "dash", "files": []any{
		map[string]any{"path": "web/main.tsx", "content": "export default function App() { return <p>Dash</p>; }\n"},
	}})

	code, body, _ := doJSON(t, http.MethodGet, r.base+"/v1/apps/designs"+r.q(), nil)
	if code != http.StatusOK || body["id"] != designs {
		t.Fatalf("by name: %d %v", code, body)
	}
	if body["level"] != "tool" || body["title"] != "Designs" || body["description"] != "Furniture designs" || body["runtime"] != "bun "+apps.BunVersion ||
		body["tools"].([]any)[0].(map[string]any)["name"] != "designs" || body["skill"] != "skill/" || body["service"] != nil ||
		body["owner_kind"] != "assistant" || body["install_error"] != "" || body["version"] != float64(1) || body["url"] != "http://"+r.apl.Addr()+"/apps/designs/" {
		t.Fatalf("the view of the app with a tool: %v", body)
	}
	if code, body, _ = doJSON(t, http.MethodGet, r.base+"/v1/apps/"+designs, nil); code != http.StatusOK || body["id"] != designs {
		t.Fatalf("by id: %d %v", code, body)
	}
	// The React page is an artifact, and not an app.
	if code, body, _ = doJSON(t, http.MethodGet, r.base+"/v1/apps/"+dash, nil); code != http.StatusNotFound || errCode(body) != "not_found" ||
		!strings.Contains(errMsg(body), "is not an app") {
		t.Fatalf("a React page as an app: %d %v", code, body)
	}
	if code, body, _ = doJSON(t, http.MethodGet, r.base+"/v1/apps/nope"+r.q(), nil); code != http.StatusNotFound || errCode(body) != "not_found" {
		t.Fatalf("an app that is not there: %d %v", code, body)
	}
	// A name with no workspace is 400, as for an artifact.
	if code, body, _ = doJSON(t, http.MethodGet, r.base+"/v1/apps/designs", nil); code != http.StatusBadRequest || errCode(body) != "validation" {
		t.Fatalf("a name with no workspace: %d %v", code, body)
	}

	// A run of another workspace gets 404 for the app: by its id, and by its name in its own workspace.
	otherDir := t.TempDir()
	writeAgentFile(t, otherDir, "ops")
	other := addWorkspace(t, r.base, otherDir, "other-ws")
	token := "other-space-token-00000000000000000000"
	insertRunCaller(t, r.st, other, "ops", "agent", token)
	for _, path := range []string{"/v1/apps/" + designs, "/v1/apps/designs"} {
		if code, body := doScoped(t, http.MethodGet, r.base+path, token, nil); code != http.StatusNotFound || errCode(body) != "not_found" {
			t.Errorf("a run of another workspace, %s: %d %v, want 404", path, code, body)
		}
	}
	// The run reads the apps of its own workspace.
	if code, body := doScoped(t, http.MethodGet, r.base+"/v1/apps", token, nil); code != http.StatusOK || len(rows(t, body)) != 0 {
		t.Fatalf("the list for a run of another workspace: %d %v", code, body)
	}
}

// TestAppRoutesStartStop proves the controls of a service: who can call them, and the answers for an app with no service and for a service that waits for an approval.
func TestAppRoutesStartStop(t *testing.T) {
	r := startAppRig(t)
	shop := r.save(t, "shop", appFiles(appServiceManifest, true), nil)
	designs := r.save(t, "designs", appToolFiles(), nil)

	// An app with no service has nothing to start, to stop, or to restart.
	for _, verb := range []string{"start", "stop", "restart"} {
		if code, body, _ := doJSON(t, http.MethodPost, r.base+"/v1/apps/"+designs+"/"+verb, nil); code != http.StatusUnprocessableEntity || errCode(body) != "invalid" ||
			!strings.Contains(errMsg(body), "no service") {
			t.Errorf("%s of an app with no service: %d %v", verb, code, body)
		}
	}
	// An app that is not there is 404.
	if code, body, _ := doJSON(t, http.MethodPost, r.base+"/v1/apps/art_none/start", nil); code != http.StatusNotFound || errCode(body) != "not_found" {
		t.Fatalf("the start of an app that is not there: %d %v", code, body)
	}

	// A job run and an agent run cannot start or stop an app.
	job := r.run(t, "ops/report", "job", "some-job")
	agent := r.run(t, "ops", "agent", "some-agent")
	for _, verb := range []string{"start", "stop", "restart"} {
		if code, body := doScoped(t, http.MethodPost, r.base+"/v1/apps/"+shop+"/"+verb, job, nil); code != http.StatusForbidden || errCode(body) != "forbidden" ||
			!strings.Contains(errMsg(body), "a run cannot start or stop an app; ask the user to do it") {
			t.Errorf("%s from a job run: %d %v", verb, code, body)
		}
		if code, body := doScoped(t, http.MethodPost, r.base+"/v1/apps/"+shop+"/"+verb, agent, nil); code != http.StatusForbidden || errCode(body) != "forbidden" {
			t.Errorf("%s from an agent run: %d %v", verb, code, body)
		}
	}

	// While the gate of the supervisor refuses each start, a start asks for the approval of a person.
	refusing := apps.NewSupervisor(r.st, r.apps, apps.NewBun(appBun(r.bin), home.BunDir()), nil, nil, apps.SupervisorOptions{})
	refusing.SetLocalURL(r.base)
	refusing.StartAll(r.ctx)
	r.apps.WithSupervisor(refusing)
	code, body, _ := doJSON(t, http.MethodPost, r.base+"/v1/apps/"+shop+"/start", nil)
	if code != http.StatusConflict || errCode(body) != "needs_approval" {
		t.Fatalf("a start with the gate closed: %d %v, want 409 needs_approval", code, body)
	}
	if view := r.view(t, shop); view["state"] != "needs_approval" {
		t.Errorf("the view of a service that waits for an approval: %v", view)
	}
	r.apps.WithSupervisor(r.sup)
	refusing.StopAll()

	// A person and the assistant can start, stop, and restart.
	asst := r.assistant(t)
	for _, caller := range []struct {
		name, token string
	}{{"person", ""}, {"assistant", asst}} {
		headers := map[string]string{}
		if caller.token != "" {
			headers[tools.HeaderRunToken] = caller.token
		}
		code, body, _ := doJSONHeaders(t, http.MethodPost, r.base+"/v1/apps/"+shop+"/start", nil, headers)
		if code != http.StatusOK || body["id"] != shop || body["service"] == nil || body["level"] != "service" || body["url"] != "http://"+r.apl.Addr()+"/apps/shop/" {
			t.Errorf("the start by the %s: %d %v", caller.name, code, body)
		}
		code, body, _ = doJSONHeaders(t, http.MethodPost, r.base+"/v1/apps/"+shop+"/stop", nil, headers)
		if code != http.StatusOK || body["id"] != shop || body["state"] != "stopped" || body["reason"] != "user" {
			t.Errorf("the stop by the %s: %d %v", caller.name, code, body)
		}
		code, body, _ = doJSONHeaders(t, http.MethodPost, r.base+"/v1/apps/"+shop+"/restart", nil, headers)
		if code != http.StatusOK || body["id"] != shop || body["state"] == "stopped" {
			t.Errorf("the restart by the %s: %d %v", caller.name, code, body)
		}
		if view := r.view(t, shop); view["state"] == "stopped" {
			t.Errorf("the view after the restart by the %s: %v", caller.name, view)
		}
	}
}

// TestAppLogsRoute proves the query of the log, the follow stream, the log of an app with no service, and the detail route.
func TestAppLogsRoute(t *testing.T) {
	r := startAppRig(t)
	shop := r.save(t, "shop", appFiles(appServiceManifest, true), nil)
	log := streamlog.New(home.AppLogPath(shop))
	add := func(line string) {
		t.Helper()
		if err := log.Append(time.Now(), "stdout", line); err != nil {
			t.Fatal(err)
		}
	}
	add("line 0")
	add(`{"level":"error","msg":"line 1","trace":"tr_a"}`)
	add("line 2")
	url := r.base + "/v1/apps/" + shop + "/logs"
	for query, want := range map[string]string{
		"": "line 0,line 1,line 2", "?lines=2": "line 1,line 2", "?limit=1&source=service": "line 2",
		"?level=error&since=1h": "line 1", "?trace=tr_a": "line 1", "?q=LINE+2": "line 2", "?source=page,trebi": "",
	} {
		code, body, _ := doJSON(t, http.MethodGet, url+query, nil)
		var got []string
		for i := range rows(t, body) {
			got = append(got, item(t, body, i)["msg"].(string))
		}
		if code != http.StatusOK || strings.Join(got, ",") != want {
			t.Errorf("%s: %d %v, want %q", query, code, body, want)
		}
	}
	for _, query := range []string{"?lines=0", "?limit=x", "?source=other", "?level=loud", "?since=yesterday", "?cursor=x"} {
		if code, body, _ := doJSON(t, http.MethodGet, url+query, nil); code != http.StatusBadRequest {
			t.Errorf("%s: %d %v, want 400", query, code, body)
		}
	}

	// An app with no service has a log.
	notes := r.save(t, "notes", appFiles(appPageManifest, false), nil)
	code, _, raw := getRaw(t, r.base+"/v1/apps/"+notes+"/logs")
	if code != http.StatusOK || strings.TrimSpace(string(raw)) != `{"detail_until":null,"items":[],"next_cursor":""}` {
		t.Fatalf("the log of a page: %d %s", code, raw)
	}

	// The follow stream gives the lines that are there, then each new one.
	ctx, cancel := context.WithTimeout(t.Context(), waittest.D(waittest.Default))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"?follow=1&limit=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	stream := bufio.NewScanner(res.Body)
	next := func() string {
		t.Helper()
		for stream.Scan() {
			if data, ok := strings.CutPrefix(stream.Text(), "data: "); ok {
				return data
			}
		}
		t.Fatalf("the stream ended: %v", stream.Err())
		return ""
	}
	if got := next(); !strings.Contains(got, `"msg":"line 2"`) {
		t.Fatalf("the first line: %s", got)
	}
	add("line 3")
	if got := next(); !strings.Contains(got, `"msg":"line 3"`) {
		t.Fatalf("the new line: %s", got)
	}

	// Detailed logs: a person and the assistant, never a run.
	detail := url + "/detail"
	code, body, _ := doJSON(t, http.MethodPost, detail, map[string]any{"minutes": 30})
	if code != http.StatusOK || body["detail_until"] == nil {
		t.Fatalf("detail on: %d %v", code, body)
	}
	if _, body, _ = doJSON(t, http.MethodGet, url, nil); body["detail_until"] == nil {
		t.Fatalf("the log names no end of detail: %v", body)
	}
	if code, body, _ = doJSON(t, http.MethodPost, detail, map[string]any{"minutes": 121}); code != http.StatusUnprocessableEntity {
		t.Fatalf("121 minutes: %d %v", code, body)
	}
	run := r.run(t, "ops/report", "job", "logs-run")
	if code, body = doScoped(t, http.MethodPost, detail, run, map[string]any{"minutes": 0}); code != http.StatusForbidden {
		t.Fatalf("a run: %d %v", code, body)
	}
}

// TestAppRoutesData proves the reads of the data folder: a folder lists its entries, a file comes as a download, and a bad path is refused.
func TestAppRoutesData(t *testing.T) {
	r := startAppRig(t)
	notes := r.save(t, "notes", appFiles(appPageManifest, false), nil)
	data := home.AppDataDir(notes)
	for p, body := range map[string]string{"app.db": "sqlite-bytes", "designs/a.png": "png", "designs/b/c.txt": "nested"} {
		if err := os.MkdirAll(filepath.Join(data, filepath.Dir(p)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(data, filepath.FromSlash(p)), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// A folder lists its entries of one level, by name.
	for path, want := range map[string][]string{"": {"app.db", "designs"}, "designs": {"designs/a.png", "designs/b"}} {
		code, body, _ := doJSON(t, http.MethodGet, r.base+"/v1/apps/"+notes+"/data?path="+path, nil)
		var got []string
		for _, it := range rows(t, body) {
			row := it.(map[string]any)
			dir, _ := row["dir"].(bool)
			if (!dir && row["size_bytes"] == float64(0)) || row["modified_at"] == "" {
				t.Errorf("the entry %v", row)
			}
			got = append(got, row["path"].(string))
		}
		if code != http.StatusOK || !slices.Equal(keys(body), []string{"items"}) || !slices.Equal(got, want) {
			t.Errorf("the folder %q: %d %v", path, code, body)
		}
	}
	// A file comes as a download, with its name, and the browser does not sniff it.
	code, h, raw := getRaw(t, r.base+"/v1/apps/"+notes+"/data?path=designs%2Fa.png")
	if code != http.StatusOK || string(raw) != "png" || !strings.HasPrefix(h.Get("Content-Disposition"), "attachment;") || !strings.Contains(h.Get("Content-Disposition"), "a.png") ||
		h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Content-Type") == "" {
		t.Errorf("the download of a file: %d %v %q", code, h, raw)
	}
	// A path that leaves the folder is 422, and a path that is not there is 404.
	code, body, _ := doJSON(t, http.MethodGet, r.base+"/v1/apps/"+notes+"/data?path=..%2Fx", nil)
	if code != http.StatusUnprocessableEntity || errCode(body) != "invalid" || fieldOf(t, body) != "path" {
		t.Fatalf("a path with ..: %d %v", code, body)
	}
	for _, query := range []string{"?path=nope.txt", "?path=designs%2Fa.png%2Fmore"} {
		if code, body, _ = doJSON(t, http.MethodGet, r.base+"/v1/apps/"+notes+"/data"+query, nil); code != http.StatusNotFound || errCode(body) != "not_found" {
			t.Errorf("a path that is not there, with %s: %d %v", query, code, body)
		}
	}
}

// TestAppRoutesNetwork proves the view of the private network and its switch: who can change it, that a write sets apps.network and applies at once, and that a failed apply keeps the mode and names the cause.
func TestAppRoutesNetwork(t *testing.T) {
	r := startAppRig(t)
	gallery := r.save(t, "gallery", appWithFile(appFiles(appPageManifest, false), "trebi.json",
		strings.Replace(appPageManifest, `"entry":"index.html"`, `"entry":"index.html","access":"private_network"`, 1)), nil)
	notes := r.save(t, "notes", appFiles(appPageManifest, false), nil)

	// With no rule on the node, the mode off is off.
	code, body, _ := doJSON(t, http.MethodGet, r.base+"/v1/apps/network", nil)
	if code != http.StatusOK || body["mode"] != "off" || body["listen"] != r.apl.Addr() || body["address"] != "" || body["state"] != "off" || body["error"] != nil {
		t.Fatalf("the network: %d %v", code, body)
	}
	// The node does not say its name yet.
	origins := []any{"http://127.0.0.1:7433", "http://localhost:7433", apps.ShellOrigin}
	if !reflect.DeepEqual(body["ui_origins"], origins) {
		t.Fatalf("the origins of the UI: %v", body["ui_origins"])
	}
	if body := r.view(t, gallery); body["network_url"] != "" {
		t.Fatalf("the address on the network while the network is off: %v", body)
	}
	put := func(mode, token string) map[string]any {
		t.Helper()
		headers := map[string]string{}
		if token != "" {
			headers[tools.HeaderRunToken] = token
		}
		code, body, _ := doJSONHeaders(t, http.MethodPut, r.base+"/v1/apps/network", map[string]any{"mode": mode}, headers)
		if code != http.StatusOK {
			t.Fatalf("the switch to %s: %d %v", mode, code, body)
		}
		return body
	}

	// A job run and an agent run cannot change the network.
	job := r.run(t, "ops/report", "job", "some-job")
	agent := r.run(t, "ops", "agent", "some-agent")
	for _, token := range []string{job, agent} {
		if code, body := doScoped(t, http.MethodPut, r.base+"/v1/apps/network", token, map[string]any{"mode": "tailnet"}); code != http.StatusForbidden || errCode(body) != "forbidden" {
			t.Errorf("the switch from a run: %d %v", code, body)
		}
	}
	if !savedMode("off") {
		t.Fatal("a run changed apps.network")
	}
	// A bad mode is 400, and so is a bad body.
	for _, b := range []any{map[string]any{"mode": "public"}, map[string]any{}, "not an object"} {
		if code, body, _ := doJSON(t, http.MethodPut, r.base+"/v1/apps/network", b); code != http.StatusBadRequest || errCode(body) != "validation" {
			t.Errorf("the body %v: %d %v, want 400", b, code, body)
		}
	}

	// The program fails: the mode is kept, and the view names the cause.
	r.answer(t, "exit", "1")
	if body := put("tailnet", ""); body["mode"] != "tailnet" || body["state"] != "failed" || !strings.Contains(body["error"].(string), "the command failed on purpose") || !savedMode("tailnet") {
		t.Fatalf("a failed apply: %v", body)
	}
	r.answer(t, "exit", "0")

	// The node says its name. A person puts the apps on the network: the mode is written, and the rule is set at once.
	r.answer(t, "node.json", appNodeStatus)
	if body := put("tailnet", ""); body["mode"] != "tailnet" || body["state"] != "on" || body["address"] != appNetworkAddress || body["error"] != nil || !savedMode("tailnet") {
		t.Fatalf("the network on: %v", body)
	} else if want := slices.Insert(origins, 2, any("http://mini.tail1234.ts.net:7433")); !reflect.DeepEqual(body["ui_origins"], want) {
		t.Fatalf("the origins of the UI with the name of the node: %v", body["ui_origins"])
	}
	want := []string{"serve", "--bg", "--yes", "--set-path", "/apps", "http://" + r.apl.Addr() + "/_tailnet/apps"}
	if !slices.ContainsFunc(r.calls(t), func(args []string) bool { return slices.Equal(args, want) }) {
		t.Errorf("the program got no command that sets the rule of the apps")
	}
	// The app that opens on the network has its address there. The app for this machine only has none.
	if body := r.view(t, gallery); body["network_url"] != appNetworkAddress+"gallery/" || body["url"] != "http://"+r.apl.Addr()+"/apps/gallery/" {
		t.Fatalf("the addresses of the app on the network: %v", body)
	}
	if body := r.view(t, notes); body["network_url"] != "" {
		t.Fatalf("an app for this machine only has an address on the network: %v", body)
	}
	// The assistant takes the apps off the network.
	if body := put("off", r.assistant(t)); body["mode"] != "off" || body["state"] != "off" || body["address"] != "" || !savedMode("off") {
		t.Fatalf("the network off: %v", body)
	}
	if body := r.view(t, gallery); body["network_url"] != "" {
		t.Fatalf("the address on the network stays after the network is off: %v", body)
	}
}

// TestAppRoutesRestore proves the way back to a version: a person, the assistant, the owner agent, and a job of the owner agent can go back. Another run cannot. The newest version is refused.
func TestAppRoutesRestore(t *testing.T) {
	r := startAppRig(t)
	page := func(n int) string { return "<!doctype html><title>Notes " + strconv.Itoa(n) + "</title>" }
	id := r.save(t, "notes", appWithFile(appFiles(appPageManifest, false), "index.html", page(1)), map[string]any{"owner": "agent:ops"})
	// A pin closes a version, so the next save makes a new one.
	for n := 2; n <= 3; n++ {
		if code, body, _ := doJSON(t, http.MethodPost, r.base+"/v1/artifacts/"+id+"/versions/"+strconv.Itoa(n-1)+"/pin", nil); code != http.StatusOK {
			t.Fatalf("the pin of version %d: %d %v", n-1, code, body)
		}
		if code, body, _ := doJSON(t, http.MethodPost, r.base+"/v1/artifacts", map[string]any{"workspace": r.wsID, "artifact_id": id, "base": n - 1,
			"files": []any{map[string]any{"path": "index.html", "content": page(n)}}}); code != http.StatusCreated {
			t.Fatalf("the save of version %d: %d %v", n, code, body)
		}
	}
	data := filepath.Join(home.AppDataDir(id), "kept.txt")
	if err := os.WriteFile(data, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	restore := func(token string, n int) (int, map[string]any) {
		t.Helper()
		headers := map[string]string{}
		if token != "" {
			headers[tools.HeaderRunToken] = token
		}
		code, body, _ := doJSONHeaders(t, http.MethodPost, r.base+"/v1/apps/"+id+"/restore", map[string]any{"version": n}, headers)
		return code, body
	}
	// restoreFor restores a version of another app, as a person.
	restoreFor := func(artifact string, n int) (int, map[string]any) {
		t.Helper()
		code, body, _ := doJSON(t, http.MethodPost, r.base+"/v1/apps/"+artifact+"/restore", map[string]any{"version": n})
		return code, body
	}
	entry := func(n int) string {
		t.Helper()
		code, _, raw := getRaw(t, r.base+"/v1/artifacts/"+id+"/versions/"+strconv.Itoa(n)+"/content")
		if code != http.StatusOK {
			t.Fatalf("the entry of version %d: %d %q", n, code, raw)
		}
		return string(raw)
	}
	versions := func() []map[string]any {
		t.Helper()
		code, body, _ := doJSON(t, http.MethodGet, r.base+"/v1/artifacts/"+id+"/versions", nil)
		if code != http.StatusOK {
			t.Fatalf("the versions: %d %v", code, body)
		}
		out := []map[string]any{}
		for _, v := range rows(t, body) {
			out = append(out, v.(map[string]any))
		}
		return out
	}

	// A bad body is 400, the newest version is 422, and a version that is not there is 404.
	if code, body, _ := doJSON(t, http.MethodPost, r.base+"/v1/apps/"+id+"/restore", nil); code != http.StatusBadRequest || errCode(body) != "validation" {
		t.Fatalf("a restore with no body: %d %v", code, body)
	}
	if code, body := restore("", 3); code != http.StatusUnprocessableEntity || errCode(body) != "invalid" || fieldOf(t, body) != "version" {
		t.Fatalf("a restore of the newest version: %d %v", code, body)
	}
	if code, body := restore("", 9); code != http.StatusNotFound || errCode(body) != "not_found" {
		t.Fatalf("a restore of a version that is not there: %d %v", code, body)
	}

	// A person restores version 1: version 4 has its files and the note. Version 3 and the data folder keep their files.
	code, body := restore("", 1)
	if code != http.StatusOK || body["id"] != id || body["version"] != float64(4) || body["level"] != "page" || body["owner_kind"] != "agent" || body["owner_name"] != "ops" {
		t.Fatalf("the restore by a person: %d %v", code, body)
	}
	if got := entry(4); got != page(1) {
		t.Fatalf("the entry of version 4 is %q", got)
	}
	if got := entry(3); got != page(3) {
		t.Fatalf("the restore changed version 3: %q", got)
	}
	if list := versions(); len(list) != 4 || list[0]["n"] != float64(4) || list[0]["note"] != "Back to version 1" || list[0]["origin_kind"] != "user" {
		t.Fatalf("the versions after the restore: %v", list)
	}
	if kept, err := os.ReadFile(data); err != nil || string(kept) != "data" {
		t.Fatalf("the restore changed the data folder: %q %v", kept, err)
	}

	// The owner agent, a job of the owner agent, and the assistant can go back.
	if code, body := restore(r.run(t, "ops", "agent", "owner-agent"), 2); code != http.StatusOK || body["version"] != float64(5) ||
		!slices.Equal(keys(body), viewKeys) || item(t, map[string]any{"items": body["agents"]}, 0)["owner"] != true {
		t.Fatalf("the restore by the owner agent: %d %v", code, body)
	}
	if code, body := restore(r.run(t, "ops/report", "job", "owner-job"), 2); code != http.StatusOK || body["version"] != float64(6) {
		t.Fatalf("the restore by a job of the owner agent: %d %v", code, body)
	}
	if code, body := restore(r.assistant(t), 1); code != http.StatusOK || body["version"] != float64(7) || body["url"] != "http://"+r.apl.Addr()+"/apps/notes/" {
		t.Fatalf("the restore by the assistant: %d %v", code, body)
	}
	// Another agent does not find the app, and neither does a job of another agent. A job with no owner agent finds it, but cannot go back.
	for _, token := range []string{r.run(t, "beta", "agent", "other-agent"), r.run(t, "beta/other", "job", "other-job")} {
		if code, body := restore(token, 1); code != http.StatusNotFound || errCode(body) != "not_found" {
			t.Fatalf("the restore by another run: %d %v", code, body)
		}
	}
	if _, err := r.st.DB().Exec(`INSERT INTO job_index (id, workspace_id, name, path, kind, owner_id, updated_at)
		VALUES ('jb_loose', ?, 'loose', 'jobs/loose', 'job', '', '2026-12-22T00:00:00Z')`, r.wsID); err != nil {
		t.Fatal(err)
	}
	if code, body := restore(r.run(t, "loose", "job", "lone-job"), 1); code != http.StatusForbidden || errCode(body) != "not_allowed" ||
		!strings.Contains(errMsg(body), "only the owner agent of the app can go back to a version") {
		t.Fatalf("the restore by a job with no owner: %d %v", code, body)
	}
	if list := versions(); len(list) != 7 {
		t.Fatalf("a refused restore made a version: %d versions", len(list))
	}

	// The save of a restore runs the check of the app, as any save. The first version of an app with a tool fails the lint step of the check of today. No checker is set for these saves, as before the gate.
	// The bundle holds a test, as the rules of a save with a check ask.
	tool := appWithFile(appToolFiles(), "tests/designs_test.ts", "export {};\n")
	designs := r.save(t, "designs", appWithFile(tool, "tests/FAKE_FAIL", "lint\n"), nil)
	for n := 2; n <= 3; n++ {
		if code, body, _ := doJSON(t, http.MethodPost, r.base+"/v1/artifacts/"+designs+"/versions/"+strconv.Itoa(n-1)+"/pin", nil); code != http.StatusOK {
			t.Fatalf("the pin of version %d: %d %v", n-1, code, body)
		}
		// A save that replaces drops the file that orders the lint step to fail.
		r.saveBody(t, map[string]any{"artifact_id": designs, "base": n - 1, "mode": "replace", "files": appFileBody(tool)})
	}
	r.apps.WithChecker(apps.NewChecker(apps.NewBun(appBun(r.bin), home.BunDir()), nil, apps.CheckOptions{}))
	designVersions := func() []map[string]any {
		t.Helper()
		code, body, _ := doJSON(t, http.MethodGet, r.base+"/v1/artifacts/"+designs+"/versions", nil)
		if code != http.StatusOK {
			t.Fatalf("the versions of the app with a tool: %d %v", code, body)
		}
		out := []map[string]any{}
		for _, v := range rows(t, body) {
			out = append(out, v.(map[string]any))
		}
		return out
	}

	// A checker that refuses the old version refuses the restore: 422 invalid, with the report of the check and the field of the step that failed.
	code, body = restoreFor(designs, 1)
	details := errDetails(body)
	checks, _ := details["checks"].(map[string]any)
	var lint map[string]any
	steps, _ := checks["steps"].([]any)
	for _, it := range steps {
		if row := it.(map[string]any); row["step"] == "lint" {
			lint = row
		}
	}
	if code != http.StatusUnprocessableEntity || errCode(body) != "invalid" || checks["passed"] != false || len(steps) != 5 || lint == nil ||
		lint["status"] != "fail" || !strings.Contains(lint["output"].(string), "failed on purpose") {
		t.Fatalf("a restore of a version that fails the check: %d %v", code, body)
	}
	if fields, _ := details["fields"].([]any); len(fields) != 1 || fields[0].(map[string]any)["field"] != "check.lint" {
		t.Fatalf("the fields of the refused check: %v", details)
	}
	if list := designVersions(); len(list) != 3 || list[0]["n"] != float64(3) {
		t.Fatalf("the refused restore changed the versions: %v", list)
	}
	// The version that passes comes back, and its check runs first.
	before := r.testRuns(t)
	if code, body := restoreFor(designs, 2); code != http.StatusOK || body["version"] != float64(4) || body["install_error"] != "" || r.testRuns(t) != before+1 {
		t.Fatalf("the restore of a version that passes the check: %d %v", code, body)
	}
}

// TestAppRoutesRename proves the rename of an app: a person and the assistant can change the name and the address, a run cannot, and a bad or taken name is refused.
func TestAppRoutesRename(t *testing.T) {
	r := startAppRig(t)
	id := r.save(t, "notes", appFiles(appPageManifest, false), nil)
	r.save(t, "memo", appFiles(appPageManifest, false), nil)
	readme := r.saveBody(t, map[string]any{"name": "readme", "content": "# Read me", "file_name": "readme.md"})
	rename := func(token, ref, query, name string) (int, map[string]any) {
		t.Helper()
		headers := map[string]string{}
		if token != "" {
			headers[tools.HeaderRunToken] = token
		}
		code, body, _ := doJSONHeaders(t, http.MethodPost, r.base+"/v1/apps/"+ref+"/rename"+query, map[string]any{"name": name}, headers)
		return code, body
	}

	// A run cannot rename an app, also the owner agent of the app.
	for _, token := range []string{r.run(t, "ops", "agent", "some-agent"), r.run(t, "ops/report", "job", "some-job")} {
		if code, body := rename(token, id, "", "ideas"); code != http.StatusForbidden || errCode(body) != "forbidden" {
			t.Fatalf("a rename by a run: %d %v", code, body)
		}
	}
	// An artifact that is not an app is 404.
	if code, body := rename("", readme, "", "notes2"); code != http.StatusNotFound || errCode(body) != "not_found" {
		t.Fatalf("a rename of a non-app: %d %v", code, body)
	}
	// A bad body is 400 and a bad name is 422 on the field name.
	if code, body, _ := doJSON(t, http.MethodPost, r.base+"/v1/apps/"+id+"/rename", "not an object"); code != http.StatusBadRequest || errCode(body) != "validation" {
		t.Fatalf("a rename with a bad body: %d %v", code, body)
	}
	if code, body := rename("", id, "", "Bad Name"); code != http.StatusUnprocessableEntity || errCode(body) != "invalid" || fieldOf(t, body) != "name" {
		t.Fatalf("a rename with a bad name: %d %v", code, body)
	}
	if code, body := rename("", id, "", "notes"); code != http.StatusUnprocessableEntity || errCode(body) != "invalid" || fieldOf(t, body) != "name" ||
		!strings.Contains(errMsg(body), "is the name of the app now") {
		t.Fatalf("a rename to the same name: %d %v", code, body)
	}
	// The name of another app, and the name of another artifact of the same owner, are 409 conflict.
	if code, body := rename("", id, "", "memo"); code != http.StatusConflict || errCode(body) != "conflict" {
		t.Fatalf("a rename to the name of another app: %d %v", code, body)
	}
	if code, body := rename("", id, "", "readme"); code != http.StatusConflict || errCode(body) != "conflict" ||
		!strings.Contains(errMsg(body), "another artifact of this owner has this name") {
		t.Fatalf("a rename to the name of another artifact: %d %v", code, body)
	}
	// A person renames the app by its id: the reply is the view with the new name and address.
	code, body := rename("", id, "", "ideas")
	if code != http.StatusOK || body["id"] != id || body["name"] != "ideas" || body["version"] != float64(2) ||
		body["url"] != "http://"+r.apl.Addr()+"/apps/ideas/" || !slices.Equal(keys(body), viewKeys) {
		t.Fatalf("the rename of an app: %d %v", code, body)
	}
	// The assistant renames by name with the workspace.
	code, body = rename(r.assistant(t), "ideas", r.q(), "thoughts")
	if code != http.StatusOK || body["name"] != "thoughts" || body["version"] != float64(3) ||
		body["url"] != "http://"+r.apl.Addr()+"/apps/thoughts/" {
		t.Fatalf("the rename by name: %d %v", code, body)
	}
	// The old name reaches no app now, and the old address gives 404. The new address answers.
	if code, body, _ := doJSON(t, http.MethodGet, r.base+"/v1/apps/ideas"+r.q(), nil); code != http.StatusNotFound || errCode(body) != "not_found" {
		t.Fatalf("the view by the old name: %d %v", code, body)
	}
	if code, _, _ := getRaw(t, "http://"+r.apl.Addr()+"/apps/ideas/"); code != http.StatusNotFound {
		t.Fatalf("the old address after the rename: %d", code)
	}
	if code, _, _ := getRaw(t, "http://"+r.apl.Addr()+"/apps/thoughts/"); code != http.StatusOK {
		t.Fatalf("the new address after the rename: %d", code)
	}
}

// appFiles are the files of an app of the tests: its description and its page. withCode adds the code that a tool or a service needs. The page of an app with code sits in web/, as the rules of a save ask.
// TestAppApprovalDecideRoute proves the decision on the approval of an app. A run of an agent saves a service, and its approval waits in the Inbox. A person decides and gets the approval. A run and the assistant get 403, a bad decision is 400, and an approval that waits no more is 422.
func TestAppApprovalDecideRoute(t *testing.T) {
	r := startAppRig(t)
	agent := r.run(t, "ops", "agent", "some-agent")
	save := func(name string) string {
		t.Helper()
		code, body := doScoped(t, http.MethodPost, r.base+"/v1/artifacts?workspace="+r.wsID, agent, map[string]any{"name": name, "files": appFileBody(appFiles(appServiceManifest, true))})
		if code != http.StatusCreated {
			t.Fatalf("the save of %s by a run: %d %v", name, code, body)
		}
		return body["artifact"].(map[string]any)["id"].(string)
	}
	decide := func(id, token string, body any) (int, map[string]any) {
		t.Helper()
		headers := map[string]string{}
		if token != "" {
			headers[tools.HeaderRunToken] = token
		}
		code, out, _ := doJSONHeaders(t, http.MethodPost, r.base+"/v1/apps/"+id+"/approval/decide", body, headers)
		return code, out
	}
	shop := save("shop")

	// The approval waits, and the service waits with it. The Inbox holds one item with the three actions.
	view := r.view(t, shop)
	ap := view["approval"].(map[string]any)
	if view["state"] != "needs_approval" || ap["state"] != "pending" || ap["requested_version"] != float64(1) || len(ap["granted"].(map[string]any)) != 0 ||
		len(ap["lines"].([]any)) != 1 || ap["lines"].([]any)[0] != "Starts when someone opens it" || ap["operations"] != nil {
		t.Fatalf("the view of an app that waits: %v", view)
	}
	code, body, _ := doJSON(t, http.MethodGet, r.base+"/v1/inbox?workspace="+r.wsID, nil)
	if code != http.StatusOK || len(rows(t, body)) != 1 {
		t.Fatalf("the inbox: %d %v", code, body)
	}
	it := item(t, body, 0)
	acts := it["actions"].([]any)
	if it["kind"] != "approval" || it["alert_kind"] != "app_approval" || it["subject"] != "app/"+shop+"/approval" || it["title"] != "Ops wants to start a new app" ||
		!it["needs_action"].(bool) || it["job_name"] != "ops" || it["done"].(bool) {
		t.Fatalf("the item: %v", it)
	}
	for i, want := range []struct{ kind, label string }{{"approve", "Allow and start"}, {"review", "Show details"}, {"deny", "Deny"}} {
		a := acts[i].(map[string]any)
		if a["kind"] != want.kind || a["label"] != want.label {
			t.Errorf("the action %d: %v", i, a)
		}
	}
	if route := acts[0].(map[string]any)["route"]; route != "/v1/apps/"+shop+"/approval/decide" || acts[2].(map[string]any)["route"] != route {
		t.Errorf("the routes of the actions: %v", acts)
	}
	itemID := it["id"].(string)

	// Only a person can decide: a job run, an agent run, and the assistant get 403.
	job := r.run(t, "ops/report", "job", "some-job")
	for _, token := range []string{job, agent, r.assistant(t)} {
		if code, body := decide(shop, token, map[string]any{"decision": "allow"}); code != http.StatusForbidden || errCode(body) != "forbidden" {
			t.Errorf("a decision by %q: %d %v, want 403", token, code, body)
		}
	}
	if code, body := decide(shop, job, map[string]any{"decision": "allow"}); code != http.StatusForbidden || !strings.Contains(errMsg(body), "only a person can allow an app") {
		t.Errorf("the message of the refusal of a job run: %d %v", code, body)
	}
	// A bad body and a bad decision are 400. An app that is not there is 404.
	for _, b := range []any{nil, "not an object", map[string]any{}, map[string]any{"decision": "maybe"}} {
		if code, body := decide(shop, "", b); code != http.StatusBadRequest || errCode(body) != "validation" {
			t.Errorf("the body %v: %d %v, want 400", b, code, body)
		}
	}
	if code, body := decide("art_none", "", map[string]any{"decision": "allow"}); code != http.StatusNotFound || errCode(body) != "not_found" {
		t.Errorf("an app that is not there: %d %v", code, body)
	}

	// A person allows: the approval is allowed, the item closes, and the service starts.
	code, body = decide(shop, "", map[string]any{"decision": "allow"})
	if code != http.StatusOK || body["artifact_id"] != shop || body["state"] != "allowed" || body["granted"].(map[string]any)["service"] != "on_demand" ||
		body["decided_by"] != "user" || body["decided_at"] == nil || body["revision"] != float64(2) || len(body["missing"].(map[string]any)) != 0 || body["operations"] != nil {
		t.Fatalf("the allow: %d %v", code, body)
	}
	if !slices.Equal(keys(body), []string{"artifact_id", "decided_at", "decided_by", "granted", "lines", "missing", "requested", "requested_version", "revision", "state"}) {
		t.Errorf("the keys of the approval on the wire: %v", keys(body))
	}
	if view := r.view(t, shop); view["state"] == "needs_approval" || view["approval"].(map[string]any)["state"] != "allowed" {
		t.Errorf("the view after the allow: %v", view)
	}
	code, body, _ = doJSON(t, http.MethodGet, r.base+"/v1/inbox/"+itemID, nil)
	if code != http.StatusOK || body["done"] != true || body["done_by"] != "system" || body["body"] != "Starts when someone opens it" {
		t.Errorf("the item after the allow: %d %v", code, body)
	}
	// Nothing waits now: a second decision is 422.
	if code, body := decide(shop, "", map[string]any{"decision": "deny"}); code != http.StatusUnprocessableEntity || errCode(body) != "invalid" || fieldOf(t, body) != "decision" {
		t.Fatalf("a second decision: %d %v, want 422 on decision", code, body)
	}

	// A person denies a second app: the service stays stopped with the reason denied, and a start is not allowed.
	idle := save("idle")
	if code, body := decide(idle, "", map[string]any{"decision": "deny"}); code != http.StatusOK || body["state"] != "denied" || len(body["granted"].(map[string]any)) != 0 ||
		!slices.Equal(body["lines"].([]any), []any{"Starts when someone opens it"}) {
		t.Fatalf("the deny: %d %v", code, body)
	}
	if view := r.view(t, idle); view["state"] != "stopped" || view["reason"] != "denied" {
		t.Fatalf("the view after the deny: %v", view)
	}
	if code, body, _ := doJSON(t, http.MethodPost, r.base+"/v1/apps/"+idle+"/start", nil); code != http.StatusForbidden || errCode(body) != "not_allowed" {
		t.Fatalf("a start after the deny: %d %v, want 403 not_allowed", code, body)
	}
}

// TestServeAppBridgeAskApproval proves the approval of the AI on the page bridge of an app: the ask of a page waits while the app waits for a person, it runs when a person allowed the app, and it is not allowed when a person denied the app.
func TestServeAppBridgeAskApproval(t *testing.T) {
	r := startAppRig(t)
	// Only the model of the ask is bound here: a nil keeps each other service of the server.
	r.srv.BindControlPlane(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, pageModel{}, nil, nil)
	agent := r.run(t, "ops", "agent", "some-agent")
	const manifest = `{"schema":"trebi-app/1","kind":"app","title":"Ask","entry":"index.html","capabilities":{"ask":true}}`
	// A run saves each app, so its approval waits for a person.
	save := func(name string) string {
		t.Helper()
		code, body := doScoped(t, http.MethodPost, r.base+"/v1/artifacts?workspace="+r.wsID, agent, map[string]any{"name": name, "files": appFileBody(appFiles(manifest, false))})
		if code != http.StatusCreated {
			t.Fatalf("the save of %s by a run: %d %v", name, code, body)
		}
		return body["artifact"].(map[string]any)["id"].(string)
	}
	decide := func(id, decision string) {
		t.Helper()
		if code, body, _ := doJSON(t, http.MethodPost, r.base+"/v1/apps/"+id+"/approval/decide", map[string]any{"decision": decision}); code != http.StatusOK {
			t.Fatalf("the %s of %s: %d %v", decision, id, code, body)
		}
	}
	ask := map[string]any{"request": map[string]any{"v": "trebi-artifact/1", "type": "request", "id": "a1", "capability": "ask", "method": "ask",
		"args": map[string]any{"prompt": "Which?"}}}

	// The approval waits: the ask waits with it.
	notes := save("notes")
	if code, body := appBridgeCall(t, r.apl, "/apps/notes/_trebi/bridge", nil, ask); code != http.StatusConflict || errCode(body) != "pending_access" {
		t.Fatalf("an ask while the approval waits: %d %v, want 409 pending_access", code, body)
	}

	// A person allowed the app: the ask runs, and the page gets its answer.
	decide(notes, "allow")
	code, body := appBridgeCall(t, r.apl, "/apps/notes/_trebi/bridge", nil, ask)
	if result, _ := body["result"].(map[string]any); code != http.StatusOK || body["type"] != "response" || body["id"] != "a1" || result["text"] != "ok" {
		t.Fatalf("an ask after the allow: %d %v", code, body)
	}

	// A person denied another app: its page does not ask.
	idle := save("idle")
	decide(idle, "deny")
	if code, body := appBridgeCall(t, r.apl, "/apps/idle/_trebi/bridge", nil, ask); code != http.StatusForbidden || errCode(body) != "not_allowed" {
		t.Fatalf("an ask after the deny: %d %v, want 403 not_allowed", code, body)
	}
}

// appPeople gives each workspace of the rig one person.
type appPeople struct{}

func (appPeople) People(context.Context, string) (audience.People, error) {
	return audience.NewPeople([]audience.Person{{Name: "Emma", IDs: []string{"emma@example.com"}, Role: audience.RoleMember}}, nil), nil
}

func (appPeople) PersonKnown(_ context.Context, name string) (bool, error) {
	return strings.EqualFold(name, "Emma"), nil
}

// TestServeAppBridgeNetworkViewer proves the page bridge for a person of the private network, and the rules of the body. The person changes nothing outside the records of the app, and a body with a cap or with no one frame is refused.
func TestServeAppBridgeNetworkViewer(t *testing.T) {
	r := startAppRig(t)
	// A marked call carries the name of the node as its host, so the node must say its name.
	r.answer(t, "node.json", appNodeStatus)
	const manifest = `{"schema":"trebi-app/1","kind":"app","title":"Shop","entry":"index.html","access":"private_network","capabilities":{` +
		`"connectors":{"read":[{"connection":"db","operation":"query"}],"write":["db.send"]},"ask":true,"db":{"collections":{"notes":{"scope":"viewer"}}}}}`
	// A person saves the app, so it opens on the network and its page may ask.
	r.save(t, "shop", appFiles(manifest, false), nil)
	const local, marked = "/apps/shop/_trebi/bridge", "/_tailnet/apps/shop/_trebi/bridge"
	password, err := r.signIn.SetPassword(t.Context(), "Emma", "", "test")
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := r.signIn.SignIn(t.Context(), signin.Try{Person: "Emma", Password: password})
	if err != nil {
		t.Fatal(err)
	}
	identity := map[string]string{"Cookie": "trebi_session=" + token}
	hello := map[string]any{"v": "trebi-artifact/1", "type": "hello", "runtime": "trebi.js/1"}
	call := func(capability, method string, args any) map[string]any {
		return map[string]any{"v": "trebi-artifact/1", "type": "request", "id": "r1", "capability": capability, "method": method, "args": args}
	}
	for _, c := range []struct {
		name   string
		target string
		header map[string]string
		body   any
		status int
		code   string
	}{
		{"a write from the network", marked, identity, map[string]any{"request": call("connectors", "call", map[string]any{"connection": "db", "operation": "send"})},
			http.StatusForbidden, "not_picked"},
		{"ask from the network", marked, identity, map[string]any{"request": call("ask", "ask", map[string]any{"prompt": "Which?"})}, http.StatusForbidden, "not_allowed"},
		{"a capability that is not declared", marked, identity, map[string]any{"request": call("data", "list", nil)}, http.StatusForbidden, "not_declared"},
		{"a cap in the body", local, nil, map[string]any{"cap": "x", "hello": hello}, http.StatusBadRequest, "validation"},
		{"hello and request", local, nil, map[string]any{"hello": hello, "request": call("user", "get", nil)}, http.StatusBadRequest, "validation"},
		{"no frame", local, nil, map[string]any{}, http.StatusBadRequest, "validation"},
		{"a body that is not JSON", local, nil, "{", http.StatusBadRequest, "validation"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if code, body := appBridgeCall(t, r.apl, c.target, c.header, c.body); code != c.status || errCode(body) != c.code {
				t.Errorf("%d %v, want %d %s", code, body, c.status, c.code)
			}
		})
	}

	// The page opens for the person as a viewer of the network: with no ask, and with the name of the person.
	code, body := appBridgeCall(t, r.apl, marked, identity, map[string]any{"hello": hello})
	caps, _ := body["capabilities"].([]any)
	if viewer, _ := body["viewer"].(map[string]any); code != http.StatusOK || body["type"] != "ready" || viewer["kind"] != "network" ||
		viewer["id"] != "person:Emma" || !slices.Equal(caps, []any{"connectors", "db", "user", "log"}) {
		t.Fatalf("the hello from the network: %d %v", code, body)
	}
	code, body = appBridgeCall(t, r.apl, marked, identity, map[string]any{"request": call("user", "get", nil)})
	if result, _ := body["result"].(map[string]any); code != http.StatusOK || result["name"] != "Emma" || result["role"] != "member" {
		t.Fatalf("user.get from the network: %d %v", code, body)
	}
	// The records of the app pass for the person of the network.
	code, body = appBridgeCall(t, r.apl, marked, identity, map[string]any{"request": call("db", "put", map[string]any{"collection": "notes", "key": "bread", "doc": "2"})})
	if code != http.StatusOK || body["type"] != "response" {
		t.Fatalf("db.put from the network: %d %v", code, body)
	}
}

// TestBridgeLogWrite proves that the lines of an app page land in the page log, within the limits of one viewer.
func TestBridgeLogWrite(t *testing.T) {
	r := startAppRig(t)
	id := r.save(t, "shop", appFiles(appPageManifest, false), nil)
	// send gives args to the log as the page of the owner, or of a person of the network, with the trace tr_call.
	send := func(person, args string) (int, map[string]any) {
		t.Helper()
		body := `{"request":{"v":"trebi-artifact/1","type":"request","id":"l1","capability":"log","method":"log.write","args":{` + args + `}}}`
		req := httptest.NewRequest(http.MethodPost, "/apps/shop/_trebi/bridge", strings.NewReader(body))
		w := httptest.NewRecorder()
		ctx := apps.WithTrace(t.Context(), "tr_call")
		var viewer artifacts.AppViewer
		if person != "" {
			viewer = artifacts.AppViewer{ID: "person:" + person, Person: person, Role: "member", Remote: true}
		}
		r.srv.ServeAppBridge(w, req.WithContext(ctx), artifacts.AppPage{ArtifactID: id, N: 1, Viewer: viewer})
		var m map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		return w.Code, m
	}
	write := func(person string, lines ...string) (int, map[string]any) {
		t.Helper()
		return send(person, `"lines":[`+strings.Join(lines, ",")+`]`)
	}
	line := func(event string) string {
		return `{"ts":"2026-01-01T00:00:00Z","level":"error","event":"` + event + `"}`
	}
	logged := func(query string) map[string]any {
		t.Helper()
		_, body, _ := doJSON(t, http.MethodGet, r.base+"/v1/apps/"+id+"/logs?"+query, nil)
		return body
	}
	// The page does not wait for the writer.
	written := func(query string, n int) map[string]any {
		t.Helper()
		var body map[string]any
		waittest.Until(t, "the page lines", func() bool { body = logged(query); return len(rows(t, body)) >= n })
		return body
	}

	code, m := write("", `{"ts":"2026-01-01T00:00:00Z","level":"error","event":"fetch.fail","trace":"tr_line","url":"/apps/shop/","fields":{"status":500}}`,
		line("page.error"), `{"ts":"2026-01-01T00:00:00Z","level":"error","event":"bridge.fail","fields":{"code":"held"}}`)
	if code != http.StatusOK {
		t.Fatalf("the write: %d %v", code, m)
	}
	body := written("source=page", 2)
	if len(rows(t, body)) != 2 {
		t.Fatalf("the page lines, with no line of the held call: %v", body)
	}
	first, second := item(t, body, 0), item(t, body, 1)
	fields, _ := first["fields"].(map[string]any)
	if first["viewer"] != "owner" || first["trace"] != "tr_line" || first["level"] != "error" || fields["url"] != "/apps/shop/" || second["trace"] != "tr_call" {
		t.Errorf("the page lines: %v, %v", first, second)
	}
	if body = logged("source=trebi"); len(rows(t, body)) != 0 {
		t.Errorf("a log call wrote a line of Trebi: %v", body)
	}

	if code, m = write("Ana", slices.Repeat([]string{line("page.note")}, 21)...); code != http.StatusUnprocessableEntity || errCode(m) != "invalid" {
		t.Errorf("21 lines: %d %v", code, m)
	}
	for range 3 {
		if code, m = write("Ana", slices.Repeat([]string{line("page.note")}, 20)...); code != http.StatusOK {
			t.Fatalf("60 lines: %d %v", code, m)
		}
	}
	for range 2 {
		if code, m = write("Ana", line("page.note")); code != http.StatusTooManyRequests || errCode(m) != "rate_limited" {
			t.Errorf("the 61st line: %d %v", code, m)
		}
	}
	if body = written("source=page&q=log.dropped", 1); len(rows(t, body)) != 1 || item(t, body, 0)["viewer"] != "person:Ana" {
		t.Errorf("the dropped line: %v", body)
	}

	// The events have a limit of their own.
	events := func(n int) (int, map[string]any) {
		return send("Ana", `"events":[`+strings.Join(slices.Repeat([]string{`{"kind":"page","route":"/apps/shop/"}`}, n), ",")+`]`)
	}
	for range 3 {
		if code, m = events(40); code != http.StatusOK {
			t.Fatalf("120 events: %d %v", code, m)
		}
	}
	if code, m = events(1); code != http.StatusTooManyRequests {
		t.Errorf("the 121st event: %d %v", code, m)
	}

	// A page on a content link has no log.
	for _, manifest := range []string{appPageManifest, `{"entry":"index.html"}`} {
		other := r.saveBody(t, map[string]any{"name": "p" + strconv.Itoa(len(manifest)), "owner": "assistant", "files": []any{
			map[string]any{"path": "trebi.json", "content": manifest}, map[string]any{"path": "index.html", "content": "<p>x</p>"}}})
		_, link, _ := doJSON(t, http.MethodPost, r.base+"/v1/artifacts/"+other+"/versions/latest/link", map[string]any{})
		u, _ := link["url"].(string)
		code, m, _ := doJSON(t, http.MethodPost, r.base+"/v1/artifacts/"+other+"/bridge", map[string]any{"cap": strings.Split(strings.TrimPrefix(u, "/a/"), "/")[0],
			"request": map[string]any{"v": "trebi-artifact/1", "type": "request", "id": "l1", "capability": "log", "method": "log.write", "args": map[string]any{"lines": []any{}}}})
		if code != http.StatusForbidden || errCode(m) != "not_declared" {
			t.Errorf("a content link of %s: %d %v", manifest, code, m)
		}
	}
}

// appToolSecretManifest is the description of the app with a tool that reads one secret.
var appToolSecretManifest = strings.Replace(appToolManifest, `"skill":"skill/"`, `"skill":"skill/","secrets":["APP_KEY"]`, 1) //nolint:gochecknoglobals // a fixture of the tests, never mutated

// TestAppToolLaunchRoute proves the launch of a tool. Only a caller on this machine gets the env. A run of the owner agent gets it, and the values of the secrets join the redactor of the run. Another run cannot start the tool.
func TestAppToolLaunchRoute(t *testing.T) {
	r := startAppRig(t)
	// A phone reaches only an app that opens on the private network.
	manifest := strings.Replace(appToolSecretManifest, `"entry"`, `"access":"private_network","entry"`, 1)
	designs := r.save(t, "designs", appWithFile(appToolFiles(), "trebi.json", manifest), map[string]any{"owner": "agent:ops"})
	owner := r.run(t, "ops", "agent", "owner-agent")
	launchPath := "/v1/apps/" + designs + "/tools/designs/launch"
	// The remote gate lets a remote caller with the full scope write: the handler then refuses the launch itself.
	scopes := []string{"mcp:read", "mcp:write"}
	remote := &tools.Actor{Kind: tools.ActorRemote, Name: "remote:claude.ai", Scopes: scopes}
	phone := r.adminPhone(t)
	for _, c := range []struct {
		name      string
		actor     *tools.Actor
		forwarded bool
	}{
		{"a remote actor", remote, false}, {"a phone", phone, false}, {"a forwarded call", nil, true},
	} {
		rec := remoteToolCall(t, r.srv, launchPath, c.actor, c.forwarded)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "an app tool runs only on this machine") || strings.Contains(rec.Body.String(), appKeyValue) {
			t.Errorf("%s: %d %s", c.name, rec.Code, rec.Body.String())
		}
	}
	// A tool call has no socket: the assistant cannot start a tool.
	status, out, err := r.srv.Dispatch(tools.WithActor(t.Context(), tools.Actor{Kind: "assistant"}), (request.AppRef{Ref: designs}).ToolLaunch("designs"))
	if err != nil || status != http.StatusForbidden || strings.Contains(string(out), appKeyValue) {
		t.Fatalf("a tool call of the assistant: %d %s %v", status, out, err)
	}

	// A run of the owner agent starts the tool. The reply is never cached, and the redactor of the run holds the secret.
	code, body, h := appLaunch(t, r.base, designs, "designs", owner)
	env, _ := body["env"].(map[string]any)
	if code != http.StatusOK || h.Get("Cache-Control") != "no-store" || !slices.Equal(keys(body), []string{"argv", "dir", "env", "launch_id"}) {
		t.Fatalf("the launch for the owner agent: %d %v %v", code, body, h)
	}
	if env[appKey] != appKeyValue || env["PORT"] != nil || env["PATH"] != nil || body["launch_id"] == "" || body["dir"] != home.AppVersionDir(designs, 1) {
		t.Fatalf("the env of the tool: %v %v", env, body["dir"])
	}
	argv, _ := body["argv"].([]any)
	if len(argv) < 3 || argv[1] != "run" || argv[len(argv)-1] != filepath.Join(home.AppVersionDir(designs, 1), "src", "designs.ts") || !strings.HasSuffix(argv[0].(string), "/bun") {
		t.Fatalf("the argv of the tool: %v", argv)
	}
	if red := r.srv.Runs().Redactor("run-" + owner[:8]); red == nil || strings.Contains(red.String("out "+appKeyValue), appKeyValue) {
		t.Fatalf("the secret of the tool is not held for the run: %v", red)
	}
	// A person and the assistant can start it too.
	if code, body, _ = appLaunch(t, r.base, designs, "designs", ""); code != http.StatusOK || body["launch_id"] == "" {
		t.Fatalf("a person: %d %v", code, body)
	}
	if code, _, _ := appLaunch(t, r.base, designs, "designs", r.assistant(t)); code != http.StatusOK {
		t.Fatalf("the assistant: %d", code)
	}
	// A run of another agent, and a job of another agent, do not find the app.
	added := r.run(t, "beta", "agent", "other-agent")
	for _, token := range []string{added, r.run(t, "beta/other", "job", "other-job")} {
		if code, body, _ := appLaunch(t, r.base, designs, "designs", token); code != http.StatusNotFound || errCode(body) != "not_found" {
			t.Errorf("a run of another agent: %d %v, want 404", code, body)
		}
	}
	// Once a person adds the agent, its run starts the tool.
	if code, body, _ := doJSON(t, http.MethodPut, r.base+"/v1/apps/"+designs+"/agents", map[string]any{"agents": []string{"beta"}}); code != http.StatusOK {
		t.Fatalf("the agents: %d %v", code, body)
	}
	if code, body, _ := appLaunch(t, r.base, designs, "designs", added); code != http.StatusOK {
		t.Fatalf("the run of the added agent: %d %v", code, body)
	}

	// A tool that the app does not have is 404, on the field tool. A missing secret is 422 with its name.
	if code, body, _ := appLaunch(t, r.base, designs, "nope", owner); code != http.StatusNotFound || errCode(body) != "not_found" || fieldOf(t, body) != "tool" ||
		!strings.Contains(errMsg(body), "its tools are designs") {
		t.Fatalf("an unknown tool: %d %v", code, body)
	}
	notes := r.save(t, "notes", appFiles(appPageManifest, false), map[string]any{"owner": "agent:ops"})
	if code, body, _ := appLaunch(t, r.base, notes, "designs", owner); code != http.StatusNotFound || fieldOf(t, body) != "tool" {
		t.Fatalf("a tool of a page: %d %v", code, body)
	}
	lacking := r.save(t, "lacking", appWithFile(appToolFiles(), "trebi.json", strings.Replace(appToolSecretManifest, "APP_KEY", "NO_KEY", 1)), map[string]any{"owner": "agent:ops"})
	if code, body, _ := appLaunch(t, r.base, lacking, "designs", owner); code != http.StatusUnprocessableEntity || errCode(body) != "invalid" ||
		fmt.Sprint(errDetails(body)["missing"]) != "[NO_KEY]" {
		t.Fatalf("a missing secret: %d %v", code, body)
	}
	if code, body, _ := appLaunch(t, r.base, "art_none", "designs", owner); code != http.StatusNotFound || errCode(body) != "not_found" {
		t.Fatalf("an app that is not there: %d %v", code, body)
	}
}

// TestAppToolEndRoute proves the end of a tool run: a caller that is not on this machine gets 403, the run records the activity of the app, and a launch that nobody made is 404.
func TestAppToolEndRoute(t *testing.T) {
	r := startAppRig(t)
	designs := r.save(t, "designs", appToolFiles(), map[string]any{"owner": "agent:ops"})
	owner := r.run(t, "ops", "agent", "owner-agent")
	_, body, _ := appLaunch(t, r.base, designs, "designs", owner)
	launchID, _ := body["launch_id"].(string)
	endPath := "/v1/apps/" + designs + "/tools/designs/end"
	for _, c := range []struct {
		name      string
		actor     *tools.Actor
		forwarded bool
	}{{"a remote actor", &tools.Actor{Kind: tools.ActorRemote, Scopes: []string{"mcp:read", "mcp:write"}}, false}, {"a forwarded call", nil, true}} {
		if rec := remoteToolCall(t, r.srv, endPath, c.actor, c.forwarded); rec.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s", c.name, rec.Code, rec.Body.String())
		}
	}
	end := map[string]any{"launch_id": launchID, "exit_code": 0, "duration_ms": 1000, "activities": []string{"Added a chair"}}
	if code, body := doScoped(t, http.MethodPost, r.base+endPath, owner, end); code != http.StatusNoContent || body != nil {
		t.Fatalf("the end of the run: %d %v, want 204", code, body)
	}
	code, body, _ := doJSON(t, http.MethodGet, r.base+"/v1/apps/"+designs+"/activity", nil)
	if code != http.StatusOK || len(rows(t, body)) != 2 || item(t, body, 1)["text"] != "Ran designs (1 s)" || item(t, body, 1)["actor"] != "ops" ||
		item(t, body, 0)["kind"] != "app.activity" {
		t.Fatalf("the activity after the run: %d %v", code, body)
	}
	// Each launch answers one end.
	if code, body := doScoped(t, http.MethodPost, r.base+endPath, owner, end); code != http.StatusNotFound || errCode(body) != "not_found" {
		t.Fatalf("a second end: %d %v, want 404", code, body)
	}
	end["launch_id"] = "01NONE"
	if code, body := doScoped(t, http.MethodPost, r.base+endPath, owner, end); code != http.StatusNotFound || errCode(body) != "not_found" {
		t.Fatalf("an unknown launch: %d %v, want 404", code, body)
	}
	if code, body := doScoped(t, http.MethodPost, r.base+endPath, owner, nil); code != http.StatusBadRequest || errCode(body) != "validation" {
		t.Fatalf("a body that is not valid: %d %v, want 400", code, body)
	}
}

// TestAppAgentsRoute proves who sets the agents of an app: a person and the assistant get the view of the app, and a run of a job or of an agent cannot. The owner stays, an unknown name is refused, and a body with no list changes nothing.
func TestAppAgentsRoute(t *testing.T) {
	r := startAppRig(t)
	designs := r.save(t, "designs", appToolFiles(), map[string]any{"owner": "agent:ops"})
	path := r.base + "/v1/apps/" + designs + "/agents"
	beta := indexedJobID(t, r.st, r.wsID, "beta")
	ops := indexedJobID(t, r.st, r.wsID, "ops")
	put := func(token string, body any) (int, map[string]any) {
		t.Helper()
		headers := map[string]string{}
		if token != "" {
			headers[tools.HeaderRunToken] = token
		}
		code, out, _ := doJSONHeaders(t, http.MethodPut, path, body, headers)
		return code, out
	}
	agentsOf := func(body map[string]any) [][]any {
		t.Helper()
		var out [][]any
		for i, a := range rows(t, map[string]any{"items": body["agents"]}) {
			row := a.(map[string]any)
			if !slices.Equal(keys(row), []string{"id", "name", "owner"}) {
				t.Fatalf("the agent %d: %v", i, row)
			}
			owner, _ := row["owner"].(bool)
			out = append(out, []any{row["id"], row["name"], owner})
		}
		return out
	}
	// A person sets the list. The owner stays first. The reply is the view of the app.
	code, body := put("", map[string]any{"agents": []string{"beta"}})
	if code != http.StatusOK || body["id"] != designs || !slices.Equal(keys(body), viewKeys) ||
		fmt.Sprint(agentsOf(body)) != fmt.Sprint([][]any{{ops, "ops", true}, {beta, "beta", false}}) {
		t.Fatalf("the set by a person: %d %v", code, body)
	}
	if view := r.view(t, designs); fmt.Sprint(view["agents"]) != fmt.Sprint(body["agents"]) {
		t.Fatalf("the view after the set: %v", view["agents"])
	}
	// A run of the agent now gets the action of the app.
	actions, err := r.apps.RunActions(t.Context(), r.wsID, beta)
	if err != nil || len(actions) != 1 || actions[0].ID != "app:designs" {
		t.Fatalf("the actions of the added agent: %+v %v", actions, err)
	}
	// The assistant empties the list. A job run and an agent run cannot change it.
	if code, body = put(r.assistant(t), map[string]any{"agents": []string{}}); code != http.StatusOK || fmt.Sprint(agentsOf(body)) != fmt.Sprint([][]any{{ops, "ops", true}}) {
		t.Fatalf("the set by the assistant: %d %v", code, body)
	}
	for _, token := range []string{r.run(t, "ops/report", "job", "some-job"), r.run(t, "ops", "agent", "some-agent")} {
		if code, body := put(token, map[string]any{"agents": []string{"beta"}}); code != http.StatusForbidden || errCode(body) != "forbidden" {
			t.Errorf("the set by a run: %d %v, want 403", code, body)
		}
	}
	if code, body := put(r.run(t, "ops/report", "job", "other-job"), map[string]any{"agents": []string{"beta"}}); code != http.StatusForbidden ||
		!strings.Contains(errMsg(body), "a run cannot choose the agents of an app; ask the user to do it") {
		t.Fatalf("the message for a job run: %d %v", code, body)
	}
	// An unknown name, a job, and a body with no list change nothing.
	if code, body := put("", map[string]any{"agents": []string{"beta", "nobody"}}); code != http.StatusUnprocessableEntity || errCode(body) != "invalid" || fieldOf(t, body) != "agents[1]" {
		t.Fatalf("an unknown agent: %d %v, want 422 on agents[1]", code, body)
	}
	if code, body := put("", map[string]any{"agents": []string{"ops/report"}}); code != http.StatusUnprocessableEntity || fieldOf(t, body) != "agents[0]" ||
		!strings.Contains(errMsg(body), "is a job, not an agent") {
		t.Fatalf("a job in the list: %d %v, want 422 on agents[0]", code, body)
	}
	for _, b := range []any{map[string]any{}, map[string]any{"agents": nil}, "not an object"} {
		if code, body := put("", b); code != http.StatusBadRequest || errCode(body) != "validation" {
			t.Errorf("the body %v: %d %v, want 400", b, code, body)
		}
	}
	if view := r.view(t, designs); fmt.Sprint(view["agents"]) != fmt.Sprint([]any{map[string]any{"id": ops, "name": "ops", "owner": true}}) {
		t.Fatalf("the agents after the refused bodies: %v", view["agents"])
	}
	if code, body, _ := doJSON(t, http.MethodPut, r.base+"/v1/apps/art_none/agents", map[string]any{"agents": []string{}}); code != http.StatusNotFound || errCode(body) != "not_found" {
		t.Fatalf("an app that is not there: %d %v", code, body)
	}
}

// appRecordsManifest is a records app: a car, and the services of a car.
const appRecordsManifest = `{"schema":"trebi-app/1","kind":"app","title":"Car care","entry":"index.html","records":{` +
	`"car":{"fields":{"name":{"type":"text","required":true}}},` +
	`"service":{"fields":{"car":{"type":"link","to":"car"},"kind":{"type":"text"},"cost":{"type":"money","currency":"BRL"}}}}}`

// records saves the records app of the agent ops, and gives its id and a caller of its record routes.
func (r *appRig) records(t *testing.T) (string, func(token, method, path string, body any) (int, map[string]any)) {
	t.Helper()
	id := r.save(t, "car-care", appFiles(appRecordsManifest, false), map[string]any{"owner": "agent:ops"})
	return id, func(token, method, path string, body any) (int, map[string]any) {
		t.Helper()
		headers := map[string]string{}
		if token != "" {
			headers[tools.HeaderRunToken] = token
		}
		code, out, _ := doJSONHeaders(t, method, r.base+"/v1/apps/"+id+"/records"+path, body, headers)
		return code, out
	}
}

func TestAppRecordRoutes(t *testing.T) {
	r := startAppRig(t)
	_, call := r.records(t)
	for _, c := range []struct {
		method, path string
		body         any
		status       int
		code         string
	}{
		{"GET", "", nil, 200, ""},
		{"POST", "/car", map[string]any{"id": "civic", "fields": map[string]any{"name": "Civic"}}, 201, ""},
		{"POST", "/service", map[string]any{"id": "oil", "fields": map[string]any{"car": "civic", "kind": "Oil", "cost": "320.50"}}, 201, ""},
		{"GET", "/service?where=cost:gt:100&count=1", nil, 200, ""},
		{"GET", "/service/aggregate?measure=sum(cost)", nil, 200, ""},
		{"GET", "/service/oil", nil, 200, ""},
		{"PATCH", "/service/oil", map[string]any{"fields": map[string]any{"cost": 300}, "if_revision": 1}, 200, ""},
		{"GET", "/plane", nil, 404, "not_found"},
		{"GET", "/car/none", nil, 404, "not_found"},
		{"GET", "/car?where=bad", nil, 400, "validation"},
		{"POST", "/car", "text", 400, "validation"},
		{"POST", "/car", map[string]any{"fields": nil}, 422, "invalid"},
		{"POST", "/car", map[string]any{"id": "civic", "fields": map[string]any{"name": "Civic"}}, 412, "conflict"},
		{"DELETE", "/service/oil?if_revision=1", nil, 412, "conflict"},
		{"DELETE", "/car/civic", nil, 409, "in_use"},
		{"DELETE", "/service/oil?if_revision=2", nil, 200, ""},
	} {
		code, out := call("", c.method, c.path, c.body)
		if code != c.status || c.code != "" && errCode(out) != c.code {
			t.Errorf("%s %s: %d %v, want %d %s", c.method, c.path, code, out, c.status, c.code)
		}
	}
}

func TestAppRecordExportRoute(t *testing.T) {
	r := startAppRig(t)
	id, call := r.records(t)
	call("", "POST", "/car", map[string]any{"fields": map[string]any{"name": "Civic"}})
	get := func(path, token string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequest("GET", r.base+"/v1/apps/"+id+"/records"+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set(tools.HeaderRunToken, token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp, string(body)
	}
	resp, body := get("/car/export", "")
	name := `attachment; filename="car-care-car-` + time.Now().Format(time.DateOnly) + `.csv"`
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/csv; charset=utf-8" || resp.Header.Get("Content-Disposition") != name || !strings.HasPrefix(body, "id,name\r\n") || !strings.HasSuffix(body, ",Civic\r\n") {
		t.Fatalf("%d %v %q", resp.StatusCode, resp.Header, body)
	}
	if resp, body := get("/car/export?format=ndjson", ""); resp.Header.Get("Content-Type") != "application/x-ndjson" || !strings.Contains(body, `"name":"Civic"`) {
		t.Fatalf("%v %q", resp.Header, body)
	}
	if _, err := r.st.DB().Exec(`INSERT INTO job_index (id, workspace_id, name, path, kind, owner_id, updated_at)
		VALUES ('jb_loose', ?, 'loose', 'jobs/loose', 'job', '', '2026-12-22T00:00:00Z')`, r.wsID); err != nil {
		t.Fatal(err)
	}
	other := r.run(t, "loose", "job", "lone-job")
	for _, c := range []struct {
		path, token string
		status      int
	}{{"/plane/export", "", 404}, {"/car/export?format=xml", "", 400}, {"/car/export", other, 403}} {
		if resp, body := get(c.path, c.token); resp.StatusCode != c.status || resp.Header.Get("Content-Disposition") != "" {
			t.Errorf("%s: %d %v %q", c.path, resp.StatusCode, resp.Header, body)
		}
	}
}

func TestAppRecordRunAccess(t *testing.T) {
	r := startAppRig(t)
	_, call := r.records(t)
	owner := r.run(t, "ops", "agent", "some-agent")
	if _, err := r.st.DB().Exec(`INSERT INTO job_index (id, workspace_id, name, path, kind, owner_id, updated_at)
		VALUES ('jb_loose', ?, 'loose', 'jobs/loose', 'job', '', '2026-12-22T00:00:00Z')`, r.wsID); err != nil {
		t.Fatal(err)
	}
	// Another agent does not find the app. A job with no owner agent finds it, but cannot write.
	others := map[string]int{r.run(t, "beta", "agent", "beta-agent"): http.StatusNotFound, r.run(t, "loose", "job", "lone-job"): http.StatusForbidden}
	for _, c := range []struct {
		method, path string
		body         any
		status       int
	}{
		{"POST", "/car", map[string]any{"id": "civic", "fields": map[string]any{"name": "Civic"}}, 201},
		{"PATCH", "/car/civic", map[string]any{"fields": map[string]any{"name": "Fit"}}, 200},
		{"DELETE", "/car/civic", nil, 200},
	} {
		for token, status := range others {
			if code, out := call(token, c.method, c.path, c.body); code != status {
				t.Errorf("%s %s by another run: %d %v", c.method, c.path, code, out)
			}
		}
		if code, out := call(owner, c.method, c.path, c.body); code != c.status {
			t.Errorf("%s %s by the owner agent: %d %v", c.method, c.path, code, out)
		}
	}
	// With no grant for a delete, only a run is refused.
	for _, c := range []struct {
		name, state, token string
		status             int
		code               string
	}{
		{"a run that waits", "pending", owner, 403, "needs_approval"},
		{"a run that was denied", "denied", owner, 403, "not_allowed"},
		{"a person", "pending", "", 200, ""},
		{"the assistant", "pending", r.assistant(t), 200, ""},
	} {
		if _, err := r.st.DB().Exec(`UPDATE app_approvals SET state=?, granted_json='{}'`, c.state); err != nil {
			t.Fatal(err)
		}
		call("", "POST", "/car", map[string]any{"id": "fit", "fields": map[string]any{"name": "Fit"}})
		if code, out := call(c.token, "DELETE", "/car/fit", nil); code != c.status || c.code != "" && errCode(out) != c.code {
			t.Errorf("a delete by %s: %d %v, want %d %s", c.name, code, out, c.status, c.code)
		}
	}
}

func TestAppRecordNeedsApproval(t *testing.T) {
	r := startAppRig(t)
	id, call := r.records(t)
	if code, body, _ := doJSON(t, http.MethodPost, r.base+"/v1/artifacts/"+id+"/versions/1/pin", nil); code != http.StatusOK {
		t.Fatalf("the pin: %d %v", code, body)
	}
	drop := strings.Replace(appRecordsManifest, `,"cost":{"type":"money","currency":"BRL"}}`, `},"drop":["cost"]`, 1)
	code, body := doScoped(t, http.MethodPost, r.base+"/v1/artifacts?workspace="+r.wsID, r.run(t, "ops", "agent", "some-agent"),
		map[string]any{"artifact_id": id, "base": 1, "files": appFileBody(appFiles(drop, false))})
	if code != http.StatusCreated {
		t.Fatalf("the save by a run: %d %v", code, body)
	}
	if code, out := call("", "GET", "/car", nil); code != http.StatusForbidden || errCode(out) != "needs_approval" {
		t.Fatalf("the list while the change waits: %d %v", code, out)
	}
}

func TestAppRestorePoints(t *testing.T) {
	r := startAppRig(t)
	r.apps.WithChecker(apps.NewChecker(nil, nil, apps.CheckOptions{}))
	id, call := r.records(t)
	if code, out := call("", "POST", "/car", map[string]any{"fields": map[string]any{"name": "Civic"}}); code != http.StatusCreated {
		t.Fatalf("the add: %d %v", code, out)
	}
	base := r.base + "/v1/apps/" + id
	code, pt, _ := doJSON(t, http.MethodPost, base+"/points", nil)
	if code != http.StatusCreated || pt["reason"] != "person" {
		t.Fatalf("the point: %d %v", code, pt)
	}
	if code, out, _ := doJSON(t, http.MethodGet, base+"/points", nil); code != http.StatusOK || len(rows(t, out)) != 1 {
		t.Fatalf("the list: %d %v", code, out)
	}
	restore := base + "/points/" + pt["id"].(string) + "/restore"
	code, out, _ := doJSON(t, http.MethodPost, restore, nil)
	if details, _ := out["error"].(map[string]any)["details"].(map[string]any); code != http.StatusBadRequest || details["confirm_required"] != true {
		t.Fatalf("no confirm: %d %v", code, out)
	}
	if code, out, _ := doJSON(t, http.MethodPost, restore+"?confirm=1", nil); code != http.StatusOK || out["before"] == nil {
		t.Fatalf("the restore: %d %v", code, out)
	}
	if code, _, _ := doJSONHeaders(t, http.MethodPost, base+"/points", nil, map[string]string{tools.HeaderRunToken: r.run(t, "ops", "agent", "some-agent")}); code != http.StatusForbidden {
		t.Fatalf("a run takes a point: %d", code)
	}

	// Version 2 drops cost: version 1 does not work with that data.
	if code, body, _ := doJSON(t, http.MethodPost, r.base+"/v1/artifacts/"+id+"/versions/1/pin", nil); code != http.StatusOK {
		t.Fatalf("the pin: %d %v", code, body)
	}
	drop := strings.Replace(appRecordsManifest, `,"cost":{"type":"money","currency":"BRL"}}`, `},"drop":["cost"]`, 1)
	r.saveBody(t, map[string]any{"artifact_id": id, "base": 1, "files": appFileBody(appFiles(drop, false))})
	code, out, _ = doJSON(t, http.MethodPost, base+"/restore", map[string]any{"version": 1})
	if errCode(out) != "restore_check_failed" || code != http.StatusConflict || out["error"].(map[string]any)["details"].(map[string]any)["report"] == nil {
		t.Fatalf("the refused restore: %d %v", code, out)
	}
}

// appLaunch is the launch of a tool of an app, as a caller on this machine asks it.
func appLaunch(t *testing.T, base, id, tool, token string) (int, map[string]any, http.Header) {
	t.Helper()
	headers := map[string]string{}
	if token != "" {
		headers[tools.HeaderRunToken] = token
	}
	return doJSONHeaders(t, http.MethodPost, base+"/v1/apps/"+id+"/tools/"+tool+"/launch", nil, headers)
}

// remoteLaunch is the answer of a route of a tool to a caller that is not on this machine: a remote actor, or a forwarded call.
func remoteToolCall(t *testing.T, srv *api.Server, path string, actor *tools.Actor, forwarded bool) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, nil)
	req.RemoteAddr = "127.0.0.1:5000" // the socket is on this machine: only the actor or the header makes the call remote
	if actor != nil {
		req = req.WithContext(tools.WithActor(req.Context(), *actor))
	}
	if forwarded {
		req.Header.Set("X-Forwarded-For", "203.0.113.9")
	}
	rec := httptest.NewRecorder()
	srv.Root().ServeHTTP(rec, req)
	return rec
}

func appFiles(manifest string, withCode bool) map[string]string {
	page := "<!doctype html><title>App</title><h1>App</h1>"
	out := map[string]string{"trebi.json": manifest}
	if withCode {
		out["web/index.html"] = page
		out["package.json"], out["bun.lock"] = `{"private":true}`, `{"packages":{}}`
		out["src/designs.ts"], out["src/shop.ts"] = "export {};\n", "export {};\n"
		if strings.Contains(manifest, `"service"`) {
			out["api.json"] = `{"openapi":"3.1.0","paths":{}}`
		}
		return out
	}
	out["index.html"] = page
	return out
}

// appToolFiles are the files of the app with a tool.
func appToolFiles() map[string]string {
	return appWithFile(appWithFile(appFiles(appToolManifest, true), "skill/SKILL.md", appSkill), "web/icon.svg", appIcon)
}

// appFileBody is the files of an app as the body of a save takes them.
func appFileBody(files map[string]string) []any {
	out := make([]any, 0, len(files))
	for p, body := range files {
		out = append(out, map[string]any{"path": p, "content": body})
	}
	return out
}

// appWithFile is a copy of the files of an app with one file replaced.
func appWithFile(files map[string]string, p, body string) map[string]string {
	out := map[string]string{}
	for k, v := range files {
		out[k] = v
	}
	out[p] = body
	return out
}

// keys lists the keys of an object of an answer, in order.
// keys lists the keys of an object of an answer, in order.
func keys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// appBun gives the stand-in Bun of the folder.
type appBun string

func (b appBun) Exact(context.Context, atb.Exact, bool) (string, error) {
	return filepath.Join(string(b), "bun"), nil
}

// startAppRig starts the rig of the apps. Its cleanup stops the listener and the services before the server and the store go.
func startAppRig(t *testing.T) *appRig {
	t.Helper()
	var st *store.Store
	// The rig has no browser: the doctor says so, and a test of the render step gives its own.
	o := api.Options{FindBrowser: func() (string, error) { return "", core.ErrNoRenderer }}
	srv, base := startTestServerSeeded(t, o, func(s *store.Store) { st = s })
	r := &appRig{srv: srv, base: base, st: st, bin: t.TempDir()}
	for name, body := range map[string]string{"bun": appBunScript, "tailscale": appTailscale} {
		if err := os.WriteFile(filepath.Join(r.bin, name), []byte(body), 0o755); err != nil { //nolint:gosec // the stand-ins must run
			t.Fatal(err)
		}
	}
	r.ctx, r.cancel = context.WithCancel(context.Background())
	bun := apps.NewBun(appBun(r.bin), home.BunDir())
	// As in the daemon, the artifact service knows the runs and the jobs: the origin of a run names the agent that owns it.
	art := artifacts.NewService(st, artifacts.NewBlobs(t.TempDir(), 1<<20), srv.Runs(), srv.Workspaces(), artifacts.Config{})
	r.art = art
	r.apps = apps.New(st, bun, art, apps.Options{})
	art.WithApps(r.apps)
	// As in the daemon, the page host signs the caps of the page bridge.
	if _, err := art.WithHost([]byte(strings.Repeat("k", 32))); err != nil {
		t.Fatal(err)
	}
	srv.BindArtifacts(art)
	srv.BindApps(r.apps)
	// The gate allows each start: the approval of a service is not a subject of this rig. The secrets of the apps come from the stand-in.
	r.sup = apps.NewSupervisor(st, r.apps, bun, appSecrets{}, nil, apps.SupervisorOptions{StartWait: waittest.D(2 * time.Second), ExitWait: waittest.D(time.Second)})
	r.apps.WithSupervisor(r.sup)
	srv.BindAppSupervisor(r.sup) // the server listens, so the supervisor knows the address of Trebi
	// As in the daemon, the app service reads the jobs: it names the agents of an app and finds the agent of a run.
	r.apps.WithAgents(srv.Workspaces())
	// As in the daemon, the approvals are the gate. A save of the rig is a save of a person, so it needs no question and each start is allowed.
	r.appr = apps.NewApprovals(st, art, srv.Alerts(), r.apps).WithRefresher(r.sup)
	r.apps.WithApprovals(r.appr)
	r.sup.WithGate(r.appr)
	srv.BindAppApprovals(r.appr)
	r.reviews = apps.NewReviews(st, art, r.apps, &highReviewer{})
	r.apps.WithReviews(r.reviews)
	srv.BindAppReviews(r.reviews)
	pool := records.NewPool()
	rec := apps.NewRecords(r.apps, pool)
	r.apps.WithRecords(rec).WithPoints(apps.NewPoints(r.apps, pool, r.sup))
	r.appr.WithMigrations(rec)
	srv.BindAppRecords(rec)
	srv.BindAppFiles(apps.NewFiles(r.apps, pool))
	t.Cleanup(pool.CloseAll)
	insightsDB, err := apps.OpenInsightsDB(home.InsightsDB())
	if err != nil {
		t.Fatal(err)
	}
	r.usage = apps.NewInsights(insightsDB, r.apps, func() string { return "UTC" }, apps.NewNotifier(r.apps, appPeople{}, srv.Alerts(), r.appr))
	srv.BindAppInsights(r.usage)
	var tracking sync.WaitGroup
	tracking.Go(func() { r.usage.Run(r.ctx) })
	r.sup.StartAll(r.ctx)
	r.signIn = signin.New(st, appPeople{})
	r.apl = apps.NewListener(r.apps, art, apps.ListenerOptions{UIOrigins: func(node string) []string { return apps.UIOrigins("http", "0.0.0.0:7433", node) }, Tailnet: apps.NewTailnet(r.bin), Approvals: r.appr, Viewers: apps.NewViewers(appPeople{}), SignIn: r.signIn})
	if _, err := r.apl.ListenAndServe("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	srv.BindAppsListener(r.apl)
	r.apl.SetBackends(r.sup)
	r.apl.SetBridge(srv) // as in the daemon: the server answers the page bridge of the apps
	t.Cleanup(func() {
		r.cancel()
		ctx, cancel := context.WithTimeout(context.Background(), waittest.D(waittest.Default))
		defer cancel()
		if err := r.apl.Shutdown(ctx); err != nil {
			t.Errorf("the app listener: %v", err)
		}
		r.sup.StopAll()
		if err := r.sup.Wait(ctx); err != nil {
			t.Errorf("a service did not stop: %v", err)
		}
		tracking.Wait()
		_ = insightsDB.Close()
	})

	wsDir := t.TempDir()
	writeAgentFile(t, wsDir, "ops")
	writeAgentFile(t, wsDir, "beta")
	writeJobFile(t, wsDir, "ops/report")
	writeJobFile(t, wsDir, "beta/other")
	r.wsID = addWorkspace(t, base, wsDir, "apps-ws")
	return r
}

// adminPhone makes Emma, the person that the app listener of the rig knows, the admin of the workspace of the rig, and gives the phone of Emma.
func (r *appRig) adminPhone(t *testing.T) *tools.Actor {
	t.Helper()
	people := []audience.Person{{Name: "Emma", IDs: []string{"emma@example.com"}, Role: audience.RoleAdmin}}
	if _, err := r.srv.Workspaces().Patch(t.Context(), r.wsID, workspaces.Patch{People: &people}); err != nil {
		t.Fatal(err)
	}
	return phoneOf("Emma")
}

// savedMode reports whether apps.network is mode in the config.
func savedMode(mode string) bool {
	cfg, err := config.Load()
	return err == nil && cfg.Apps.NetworkMode() == mode
}

// getRaw reads one answer as it is: the status, the headers, and the bytes.
func getRaw(t *testing.T, url string) (int, http.Header, []byte) {
	t.Helper()
	resp, err := http.Get(url) //nolint:noctx // the test server of this test answers
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, raw
}

// rows are the items of the list of an answer. It fails the test when the answer holds no list.
func rows(t *testing.T, body map[string]any) []any {
	t.Helper()
	items, ok := body["items"].([]any)
	if !ok {
		t.Fatalf("the answer holds no list: %v", body)
	}
	return items
}

// item is one row of the list of an answer.
func item(t *testing.T, body map[string]any, i int) map[string]any {
	t.Helper()
	items := rows(t, body)
	if i >= len(items) {
		t.Fatalf("the list has %d items, and there is no item %d: %v", len(items), i+1, body)
	}
	row, _ := items[i].(map[string]any)
	return row
}

// fieldOf reads the first field of the details of an invalid answer.
func fieldOf(t *testing.T, body map[string]any) string {
	t.Helper()
	fields, _ := errDetails(body)["fields"].([]any)
	if len(fields) != 1 {
		t.Fatalf("the fields of the answer: %v", body)
	}
	return fields[0].(map[string]any)["field"].(string)
}

// pageModel answers each ask of a page with one text.
type pageModel struct{}

func (pageModel) Ask(context.Context, artifacts.ModelAsk) (artifacts.ModelAnswer, error) {
	return artifacts.ModelAnswer{Text: "ok"}, nil
}

// appBridgeCall posts body to the page bridge of an app on the listener l, as the page runtime does, and answers the status and the JSON of the answer. A string is the body as it is. headers name the person of the private network.
func appBridgeCall(t *testing.T, l *apps.Listener, target string, headers map[string]string, body any) (int, map[string]any) {
	t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		rd = strings.NewReader(string(raw))
	}
	req := httptest.NewRequest(http.MethodPost, target, rd)
	// The app address answers its own host names only: the address that bound, or the name of the node, which the rule keeps for a marked path.
	req.Host = l.Addr()
	if strings.HasPrefix(target, "/_tailnet/apps/") {
		req.Host = "mini.tail1234.ts.net"
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	l.ServeHTTP(w, req)
	var out map[string]any
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s: %d %q is not JSON: %v", target, w.Code, w.Body.String(), err)
		}
	}
	return w.Code, out
}

// TestServeAppBridgeChatPendingAccess proves that the chat of a page waits while the app waits for a person.
func TestServeAppBridgeChatPendingAccess(t *testing.T) {
	r := startAppRig(t)
	// The refusal comes before the conversations, so the chats need none here.
	r.srv.BindAppChats(apps.NewChats(r.st, r.apps, r.appr, nil, nil, nil, nil, apps.ChatOptions{}))
	const manifest = `{"schema":"trebi-app/1","kind":"app","title":"Talk","entry":"index.html","capabilities":{"chat":{"options":[{"harness":"claude"}]}}}`
	agent := r.run(t, "ops", "agent", "some-agent")
	if code, body := doScoped(t, http.MethodPost, r.base+"/v1/artifacts?workspace="+r.wsID, agent, map[string]any{"name": "talk", "files": appFileBody(appFiles(manifest, false))}); code != http.StatusCreated {
		t.Fatalf("the save by a run: %d %v", code, body)
	}
	send := map[string]any{"request": map[string]any{"v": "trebi-artifact/1", "type": "request", "id": "c1", "capability": "chat", "method": "chat.send",
		"args": map[string]any{"thread": "cth_01ARZ3NDEKTSV4RRFFQ69G5FAV", "text": "hi"}}}
	if code, body := appBridgeCall(t, r.apl, "/apps/talk/_trebi/bridge", nil, send); code != http.StatusConflict || errCode(body) != "pending_access" {
		t.Fatalf("a send while the approval waits: %d %v, want 409 pending_access", code, body)
	}
}

// TestAppScheduleRunRoute proves the answers of a run of a schedule: 202, 404, and 409.
func TestAppScheduleRunRoute(t *testing.T) {
	r := startAppRig(t)
	runner := apps.NewScheduleRunner(r.apps, r.sup, r.srv.Alerts())
	t.Cleanup(runner.Close)
	r.srv.BindAppSchedules(runner)
	manifest := strings.Replace(appToolManifest, `"skill":"skill/"}`,
		`"skill":"skill/","schedules":[{"name":"morning","when":"each day at 07:00","tool":"designs"}]}`, 1)
	id := r.save(t, "designs", appWithFile(appToolFiles(), "trebi.json", manifest), nil)
	run := func(name string) (int, map[string]any) {
		t.Helper()
		code, body, _ := doJSON(t, http.MethodPost, r.base+"/v1/apps/"+id+"/schedules/"+name+"/run", nil)
		return code, body
	}
	if code, body := run("morning"); code != http.StatusAccepted || body["started"] != true {
		t.Fatalf("the run: %d %v", code, body)
	}
	other := r.run(t, "beta", "agent", "other-agent")
	if code, body, _ := doJSONHeaders(t, http.MethodPost, r.base+"/v1/apps/"+id+"/schedules/morning/run", nil, map[string]string{tools.HeaderRunToken: other}); code != http.StatusForbidden {
		t.Fatalf("a run of another agent: %d %v", code, body)
	}
	if code, body := run("nope"); code != http.StatusNotFound || errCode(body) != "not_found" {
		t.Fatalf("an unknown schedule: %d %v", code, body)
	}
	if list, ok := r.view(t, id)["schedules"].([]any); !ok || len(list) != 1 {
		t.Fatalf("the schedules of the view: %v", list)
	}
	if _, err := r.st.DB().Exec(`UPDATE app_approvals SET state='pending', granted_json='{}'`); err != nil {
		t.Fatal(err)
	}
	secret := strings.Replace(manifest, `"skill":"skill/",`, `"skill":"skill/","secrets":["APP_KEY"],`, 1)
	r.save(t, "designs", appWithFile(appToolFiles(), "trebi.json", secret), nil)
	if _, err := r.st.DB().Exec(`UPDATE app_approvals SET state='pending', granted_json='{}'`); err != nil {
		t.Fatal(err)
	}
	if code, body := run("morning"); code != http.StatusConflict || errCode(body) != "needs_approval" {
		t.Fatalf("an app that waits: %d %v", code, body)
	}
}

func TestAppOperationRoutes(t *testing.T) {
	r := startAppRig(t)
	id, _ := r.records(t)
	base := r.base + "/v1/apps/" + id + "/operations"
	for _, c := range []struct {
		method, path string
		body         any
		status       int
		want         string
	}{
		{"GET", "?q=car+add&kind=record", nil, 200, `"id":"record.car.add"`},
		{"GET", "/record.car.add", nil, 200, `"input":`},
		{"GET", "/record.car.nope", nil, 404, `"not_found"`},
		{"POST", "/record.car.add/call", map[string]any{"input": map[string]any{"id": "civic", "fields": map[string]any{"name": "Civic"}}}, 200, `"output":`},
		{"POST", "/record.car.add/call", map[string]any{"input": map[string]any{}}, 400, `"schema"`},
		{"POST", "/record.car.get/call", map[string]any{"input": map[string]any{"id": "none"}}, 404, `"not_found"`},
		{"POST", "/record.car.remove/call", map[string]any{"input": map[string]any{"id": "civic"}}, 400, `"confirm_required":true`},
		{"POST", "/record.car.remove/call", map[string]any{"input": map[string]any{"id": "civic"}, "confirm": true}, 200, `"removed":true`},
	} {
		code, out, _ := doJSON(t, c.method, base+c.path, c.body)
		if raw, _ := json.Marshal(out); code != c.status || !strings.Contains(string(raw), c.want) {
			t.Errorf("%s %s: %d %s, want %d %s", c.method, c.path, code, raw, c.status, c.want)
		}
	}

	// all=1 gives each endpoint with its schemas and its route, also the hidden one. A version from before the save check can have gaps.
	shop := r.save(t, "shop", appFiles(appServiceManifest, true), nil)
	doc := `{"openapi":"3.1.0","paths":{"/x/{id}":{"get":{"operationId":"read_x","summary":"Read","parameters":[{"name":"id","in":"path","required":true}]}},
		"/ws":{"get":{"operationId":"socket","summary":"Socket","x-trebi-hidden":"a WebSocket"}}}}`
	if err := os.WriteFile(filepath.Join(home.AppVersionDir(shop, 1), "api.json"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]string{
		"?all=1": `[{"effect":"read","id":"api.read_x","input":{"properties":{"id":{}},"required":["id"],"type":"object"},"kind":"api","method":"GET","missing":["description","input.id","output"],"path":"/x/{id}","title":"Read"},` +
			`{"effect":"read","hidden":"a WebSocket","id":"api.socket","input":{"properties":{},"type":"object"},"kind":"api","method":"GET","path":"/ws","title":"Socket"}]`,
		"": `[{"effect":"read","id":"api.read_x","kind":"api","missing":["description","input.id","output"],"title":"Read"}]`,
	} {
		code, out, _ := doJSON(t, "GET", r.base+"/v1/apps/"+shop+"/operations"+query, nil)
		if raw, _ := json.Marshal(out["items"]); code != 200 || string(raw) != want || out["next_cursor"] != "" {
			t.Errorf("the operations%s: %d %s, want %s", query, code, raw, want)
		}
	}
}

// TestAppNotifyRoute proves who can send a notice of an app, and the answers of the errors.
func TestAppNotifyRoute(t *testing.T) {
	r := startAppRig(t)
	tokens := apps.NewTokens()
	r.srv.BindAppNotices(apps.NewNotifier(r.apps, appPeople{}, r.srv.Alerts(), r.appr), tokens)
	manifest := strings.Replace(appToolManifest, `"skill":"skill/"}`, `"skill":"skill/","access":"private_network","capabilities":{"notify":{"to":["owner"]}}}`, 1)
	id := r.save(t, "designs", appWithFile(appToolFiles(), "trebi.json", manifest), nil)
	send := func(token string, to string) (int, map[string]any) {
		t.Helper()
		headers := map[string]string{}
		if token != "" {
			headers["Authorization"] = "Bearer " + token
		}
		code, body, _ := doJSONHeaders(t, http.MethodPost, r.base+"/v1/apps/"+id+"/notify", map[string]any{"to": []string{to}, "title": "Oil"}, headers)
		return code, body
	}
	own := tokens.Mint(apps.App{ArtifactID: id, Name: "designs"}, 1)
	for name, token := range map[string]string{"the app": own, "a person": ""} {
		if code, body := send(token, "owner"); code != http.StatusOK || len(body["items"].([]any)) != 1 {
			t.Fatalf("%s: %d %v", name, code, body)
		}
	}
	if code, body := send(tokens.Mint(apps.App{ArtifactID: "art_other"}, 1), "owner"); code != http.StatusForbidden || errCode(body) != "not_allowed" {
		t.Fatalf("the token of another app: %d %v", code, body)
	}
	if rec := remoteToolCall(t, r.srv, "/v1/apps/"+id+"/notify", r.adminPhone(t), false); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "not_allowed") {
		t.Fatalf("a phone: %d %s", rec.Code, rec.Body)
	}
	if code, body := send(own, "members"); code != http.StatusForbidden || errCode(body) != "needs_approval" {
		t.Fatalf("a target with no grant: %d %v", code, body)
	}
}

// TestAppChatsRoutes proves that the owner lists and deletes the threads of an app, and that a run reaches none of them.
func TestAppChatsRoutes(t *testing.T) {
	r := startAppRig(t)
	conv := conversations.New(r.st)
	r.srv.BindAppChats(apps.NewChats(r.st, r.apps, r.appr, conv, r.srv.Assistant(), r.srv.AssistantStore(), nil, apps.ChatOptions{}))
	id := r.save(t, "talk", map[string]string{"index.html": "<!doctype html><title>Talk</title>",
		"trebi.json": `{"schema":"trebi-app/1","kind":"app","title":"Talk","entry":"index.html","capabilities":{"chat":{"options":[{"harness":"claude"}]}}}`}, nil)
	var convs []string
	for i, viewer := range []string{"owner", "person:Ana"} {
		c, err := conv.Create(t.Context(), conversations.CreateOpts{Workspace: r.wsID, OriginChannel: conversations.ChannelApp,
			Key: fmt.Sprintf("app:%s:%s:cth_%026d", id, viewer, i)})
		if err != nil {
			t.Fatal(err)
		}
		convs = append(convs, c.ID)
	}
	base := r.base + "/v1/apps/talk/chats"
	list := func(query string) (viewers []string, next string) {
		t.Helper()
		code, body, _ := doJSON(t, http.MethodGet, base+r.q()+query, nil)
		if code != http.StatusOK {
			t.Fatalf("list %q: %d %v", query, code, body)
		}
		for _, item := range body["items"].([]any) {
			viewers = append(viewers, item.(map[string]any)["viewer"].(string))
		}
		next, _ = body["next_cursor"].(string)
		return viewers, next
	}
	for query, want := range map[string][]string{
		"":                   {"person:Ana", "owner"},
		"&viewer=owner":      {"owner"},
		"&viewer=Ana":        {"person:Ana"},
		"&viewer=person:Ana": {"person:Ana"},
		"&viewer=bob":        nil,
	} {
		if got, _ := list(query); !slices.Equal(got, want) {
			t.Errorf("list %q: %v, want %v", query, got, want)
		}
	}
	// A filter reads past the threads of other viewers to fill a page.
	if got, next := list("&viewer=owner&limit=1"); !slices.Equal(got, []string{"owner"}) || next != convs[0] {
		t.Errorf("a filtered page: %v %q", got, next)
	}

	run := r.run(t, "ops", "agent", "some-agent")
	thread := fmt.Sprintf("cth_%026d", 1)
	for _, c := range []struct {
		method, url string
		want        int
	}{
		{http.MethodGet, base + r.q(), http.StatusForbidden},
		{http.MethodDelete, base + "/" + thread + r.q() + "&confirm=1", http.StatusForbidden},
		{http.MethodGet, r.base + "/v1/conversations?channel=app&workspace=" + r.wsID, http.StatusForbidden},
		{http.MethodGet, r.base + "/v1/conversations/" + convs[1] + "/events", http.StatusNotFound},
		{http.MethodGet, r.base + "/v1/conversations/" + convs[1] + "/messages", http.StatusNotFound},
	} {
		if code, body := doScoped(t, c.method, c.url, run, nil); code != c.want {
			t.Errorf("run %s %s: %d %v, want %d", c.method, c.url, code, body, c.want)
		}
	}
	// A pointer writes the recap of a thread into a room. An agent run cannot set one, and a job run cannot read an app chat.
	if code, body := doScoped(t, http.MethodPut, r.base+"/v1/channel-pointers/whatsapp/11@lid", r.run(t, "ops/report", "job", "some-job"),
		map[string]any{"workspace": r.wsID, "conversation_id": convs[1]}); code != http.StatusNotFound {
		t.Errorf("a job run points a room at an app chat: %d %v", code, body)
	}

	del := base + "/" + thread + r.q()
	if code, body, _ := doJSON(t, http.MethodDelete, del, nil); code == http.StatusNoContent {
		t.Fatalf("a delete with no confirm: %d %v", code, body)
	}
	if code, body, _ := doJSON(t, http.MethodDelete, del+"&confirm=1", nil); code != http.StatusNoContent {
		t.Fatalf("delete: %d %v", code, body)
	}
	if code, body, _ := doJSON(t, http.MethodDelete, del+"&confirm=1", nil); code != http.StatusNotFound {
		t.Fatalf("delete twice: %d %v", code, body)
	}
	if _, err := conv.Get(t.Context(), convs[1]); !errors.Is(err, conversations.ErrNotFound) {
		t.Fatalf("the conversation stays: %v", err)
	}
	if got, _ := list(""); !slices.Equal(got, []string{"owner"}) {
		t.Fatalf("after the delete: %v", got)
	}
}

func TestAppFileRoutes(t *testing.T) {
	r := startAppRig(t)
	id := r.save(t, "car-care", appFiles(`{"schema":"trebi-app/1","kind":"app","title":"Car care","entry":"index.html","records":{`+
		`"service":{"fields":{"sheet":{"type":"file","accept":["csv"]}}}}}`, false), nil)
	send := func(method, path, body string, headers ...string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, r.base+"/v1/apps/"+id+"/files"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i+1 < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(out)
	}
	status, body := send("POST", "?type=service&field=sheet&name=cost.csv", "a,b\n")
	var ref apps.FileRef
	if status != 201 || json.Unmarshal([]byte(body), &ref) != nil {
		t.Fatal(status, body)
	}
	if status, body := send("GET", "/"+ref.Path, ""); status != 200 || body != "a,b\n" {
		t.Fatal(status, body)
	}
	if status, body := send("GET", "/"+ref.Path+"?inline=1", ""); status != 200 || !strings.Contains(body, `"content_base64":"YSxiCg=="`) {
		t.Fatal(status, body)
	}
	for _, path := range []string{"?type=service&field=sheet", "/" + ref.Path} {
		method := "GET"
		if path[0] == '?' {
			method = "POST"
		}
		if status, body := send(method, path, "a", "X-Forwarded-For", "203.0.113.9"); status != 403 {
			t.Error(path, status, body)
		}
	}
}

// highReviewer is the AI of the reviews. It finds one serious problem in each app.
type highReviewer struct{}

func (*highReviewer) Name() string { return "claude" }

func (*highReviewer) Ask(_ context.Context, prompt string) (decisions.Result, error) {
	m := regexp.MustCompile(`(?m)^Review: (\S+)\nLevel: (\S+)\nChecks: (.+)$`).FindStringSubmatch(prompt)
	checks := []map[string]any{}
	for i, id := range strings.Split(m[3], ", ") {
		checks = append(checks, map[string]any{"id": id, "result": []string{"finding", "ok"}[min(i, 1)], "evidence": "read the page"})
	}
	raw, err := json.Marshal(map[string]any{"schema": "trebi-app-review/1", "review": m[1], "level": m[2], "checks": checks, "summary": "",
		"findings": []any{map[string]any{"check": checks[0]["id"], "severity": "high", "title": "A guest can write", "detail": "", "file": "", "line": 0, "fix": ""}}})
	return decisions.Result{Raw: raw}, err
}

func TestAppReviewRoutes(t *testing.T) {
	r := startAppRig(t)
	id := r.save(t, "shop", appFiles(strings.Replace(appPageManifest, `"entry":"index.html"`, `"entry":"index.html","access":"private_network"`, 1), false), nil)
	path := "/v1/apps/" + id + "/reviews"
	send := func(token, level string) (int, map[string]any) {
		t.Helper()
		headers := map[string]string{}
		if token != "" {
			headers[tools.HeaderRunToken] = token
		}
		code, body, _ := doJSONHeaders(t, http.MethodPost, r.base+path, map[string]any{"level": level}, headers)
		return code, body
	}
	if code, body := send(r.run(t, "ops", "agent", "ops-agent"), "short"); code != http.StatusForbidden {
		t.Fatalf("a run: %d %v", code, body)
	}
	if code, body := send("", "deep"); code != http.StatusUnprocessableEntity || errCode(body) != "invalid" {
		t.Fatalf("a bad level: %d %v", code, body)
	}
	assistant := r.assistant(t)
	code, queued := send(assistant, "short")
	if code != http.StatusAccepted || queued["state"] != "queued" || queued["requested_by"] != "assistant" {
		t.Fatalf("the assistant: %d %v", code, queued)
	}
	if ran, err := r.reviews.RunNext(t.Context()); err != nil || !ran {
		t.Fatalf("RunNext: %v %v", ran, err)
	}
	code, list, _ := doJSON(t, http.MethodGet, r.base+path, nil)
	if got := item(t, list, 0); code != http.StatusOK || got["id"] != queued["id"] || got["passed"] != false || got["counts"].(map[string]any)["high"] != float64(1) {
		t.Fatalf("the list: %d %v", code, list)
	}
	if code, body := send(assistant, "full"); code != http.StatusConflict || errCode(body) != "review_blocked" {
		t.Fatalf("the assistant after a serious problem: %d %v", code, body)
	}
	if code, body := send("", "full"); code != http.StatusAccepted || body["requested_by"] != "user" {
		t.Fatalf("a person after a serious problem: %d %v", code, body)
	}

	for role, sees := range map[audience.Role]bool{audience.RoleAdmin: true, audience.RoleMember: false} {
		people := []audience.Person{{Name: "Fritz", IDs: []string{"fritz@example.com"}, Role: audience.RoleAdmin}, {Name: "Emma", IDs: []string{"emma@example.com"}, Role: role}}
		if _, err := r.srv.Workspaces().Patch(t.Context(), r.wsID, workspaces.Patch{People: &people}); err != nil {
			t.Fatal(err)
		}
		if code, view := asActor(r.srv, phoneOf("Emma"), http.MethodGet, "/v1/apps/"+id); code != http.StatusOK || (view["review"] != nil) != sees || (view["cloud_review"] != nil) != sees {
			t.Errorf("the app on the phone of an %s: %d %v %v", role, code, view["review"], view["cloud_review"])
		}
	}
}

// TestAppReviewSwitch proves that only a person changes the switch of the reviews, and that a link that waits is sent when it goes off.
func TestAppReviewSwitch(t *testing.T) {
	r := startAppRig(t)
	cloud := sharetest.New()
	shares := artifacts.NewShares(r.st, r.srv.ArtifactService(), cloud).WithGate(r.reviews)
	r.reviews.WithShares(shares).WithSwitch(func() bool {
		cfg, err := config.Load()
		return err != nil || cfg.Apps.SecurityReviewOn()
	})
	set := func(token, value string) (int, map[string]any) {
		t.Helper()
		headers := map[string]string{}
		if token != "" {
			headers[tools.HeaderRunToken] = token
		}
		code, body, _ := doJSONHeaders(t, http.MethodPatch, r.base+"/v1/config", map[string]any{"set": map[string]any{"apps.security_review": value}}, headers)
		return code, body
	}
	id := r.save(t, "shop", appFiles(appPageManifest, false), nil)
	if code, body := set("", "false"); code != http.StatusOK {
		t.Fatalf("a person: %d %v", code, body)
	}
	if _, err := shares.Share(t.Context(), artifacts.ShareOpts{ArtifactID: id, Access: artifacts.AccessPublic}); err != nil {
		t.Fatal(err)
	}
	if code, body := set("", "true"); code != http.StatusOK {
		t.Fatalf("a person: %d %v", code, body)
	}
	if sh, err := shares.Get(t.Context(), id); err != nil || sh.HeldVersion != 1 {
		t.Fatalf("the link: %+v %v", sh, err)
	}

	for _, token := range []string{r.run(t, "ops", "agent", "ops-agent"), r.run(t, "ops/report", "job", "ops-job-run")} {
		if code, body := set(token, "false"); code != http.StatusForbidden || errCode(body) != "forbidden" {
			t.Errorf("a run: %d %v", code, body)
		}
	}
	for name, actor := range map[string]*tools.Actor{"remote": {Kind: tools.ActorRemote, Scopes: []string{"mcp:read", "mcp:write"}}, "phone": r.adminPhone(t)} {
		for _, patch := range []map[string]any{{"set": map[string]any{"apps.security_review": "false"}}, {"unset": []string{"apps.security_review"}}} {
			if code, body := sendActor(r.srv, actor, http.MethodPatch, "/v1/config", patch); code != http.StatusForbidden || errCode(body) != "remote_denied" {
				t.Errorf("%s: %d %v", name, code, body)
			}
		}
	}
	if n := len(cloud.Updates()); n != 0 {
		t.Fatalf("the link that waits was sent %d times", n)
	}
	if code, body := set(r.assistant(t), "false"); code != http.StatusOK {
		t.Fatalf("the assistant: %d %v", code, body)
	}
	waittest.Until(t, "the link that waited", func() bool { return len(cloud.Updates()) == 1 })
}

// TestAppsForPhonePerson proves that the person of a phone lists and reaches only the apps that the person may see.
func TestAppsForPhonePerson(t *testing.T) {
	r := startAppRig(t)
	local := r.save(t, "designs", appToolFiles(), nil)
	shared := r.save(t, "shop", appFiles(strings.Replace(appPageManifest, `"entry":"index.html"`, `"entry":"index.html","access":"private_network"`, 1), false), nil)
	emma := phoneOf("Emma")

	code, body := asActor(r.srv, emma, http.MethodGet, "/v1/apps")
	if code != http.StatusOK || len(rows(t, body)) != 1 {
		t.Fatalf("the list of the phone: %d %v", code, body)
	}
	got := item(t, body, 0)
	if got["id"] != shared || got["phone_path"] != "/apps/shop/" || got["short_name"] == "" ||
		got["icon_url"] != "/apps/shop/_trebi/apple-touch-icon.png" {
		t.Fatalf("the app of the phone: %v", got)
	}
	if code, body = asActor(r.srv, emma, http.MethodGet, "/v1/apps/"+shared); code != http.StatusOK || body["phone_path"] != "/apps/shop/" {
		t.Fatalf("the app: %d %v", code, body)
	}
	if code, body = asActor(r.srv, phoneOf("Zed"), http.MethodGet, "/v1/apps"); code != http.StatusOK || len(rows(t, body)) != 0 {
		t.Fatalf("the list of another person: %d %v", code, body)
	}
	if code, body = asActor(r.srv, nil, http.MethodGet, "/v1/apps"); code != http.StatusOK || len(rows(t, body)) != 2 || item(t, body, 0)["phone_path"] != nil {
		t.Fatalf("the list of this machine: %d %v", code, body)
	}

	routes := []string{
		"GET ", "PUT design", "DELETE design", "POST start", "POST stop", "POST restart", "POST approval/decide", "GET reviews", "POST reviews",
		"GET logs", "POST logs/detail", "GET data", "GET renders/0", "GET renders/0/phone.png", "POST restore", "GET points",
		"POST points", "POST points/p1/restore", "POST rename", "GET activity", "POST mcp", "GET operations", "GET operations/x",
		"POST operations/x/call", "POST tools/x/launch", "POST tools/x/end", "PUT agents", "POST schedules/x/run", "GET reminders", "POST notify",
		"POST files", "GET files/x", "GET records", "GET records/x", "POST records/x", "GET records/x/aggregate",
		"GET records/x/export", "GET records/x/1", "PATCH records/x/1", "DELETE records/x/1", "GET chats", "DELETE chats/t1",
	}
	for name, c := range map[string]struct {
		actor *tools.Actor
		ref   string
		q     string
	}{
		"a local app":         {emma, local, ""},
		"a local app by name": {emma, "designs", r.q()},
		"another person":      {phoneOf("Zed"), shared, ""},
	} {
		for _, route := range routes {
			method, sub, _ := strings.Cut(route, " ")
			path := "/v1/apps/" + c.ref
			if sub != "" {
				path += "/" + sub
			}
			// A route that only an admin uses is refused before the look at the app.
			code, body := asActor(r.srv, c.actor, method, path+c.q)
			if (code != http.StatusNotFound || errCode(body) != "not_found") && (code != http.StatusForbidden || errCode(body) != "forbidden") {
				t.Errorf("%s: %s: %d %v", name, route, code, body)
			}
		}
	}
	for _, path := range []string{"/v1/apps/network", "/v1/apps/design"} {
		if code, body := asActor(r.srv, emma, http.MethodGet, path); code != http.StatusForbidden {
			t.Errorf("%s: %d %v", path, code, body)
		}
	}
}

// TestReachHidden proves that the artifact routes leave out an app that the person of a phone cannot open.
func TestReachHidden(t *testing.T) {
	r := startAppRig(t)
	shop := appFiles(strings.Replace(appPageManifest, `"entry":"index.html"`, `"entry":"index.html","access":"private_network"`, 1), false)
	id := r.save(t, "shop", shop, nil)
	people := []audience.Person{{Name: "Fritz", Role: audience.RoleAdmin}, {Name: "Emma", Role: audience.RoleMember}}
	if _, err := r.srv.Workspaces().Patch(t.Context(), r.wsID, workspaces.Patch{People: &people}); err != nil {
		t.Fatal(err)
	}
	r.apps.WithPeople(appPeople{})
	emma := phoneOf("Emma")
	for _, c := range []struct {
		to   apps.OpenTo
		sees bool
	}{
		{apps.OpenTo{Everyone: true}, true},
		{apps.OpenTo{}, false},
		{apps.OpenTo{People: []string{"Emma"}}, true},
	} {
		if err := r.apps.SetOpenTo(t.Context(), id, c.to); err != nil {
			t.Fatal(err)
		}
		code, list := asActor(r.srv, emma, http.MethodGet, "/v1/artifacts")
		if code != http.StatusOK || (len(rows(t, list)) == 1) != c.sees {
			t.Errorf("%+v: the list: %d %v", c.to, code, list)
		}
		for _, path := range []string{"/v1/artifacts/" + id, "/v1/artifacts/" + id + "/versions/latest"} {
			if code, body := asActor(r.srv, emma, http.MethodGet, path); (code == http.StatusOK) != c.sees {
				t.Errorf("%+v: %s: %d %v", c.to, path, code, body)
			}
		}
	}
}

// TestAppAccessRoutes proves who changes who can open an app, and its guest password.
func TestAppAccessRoutes(t *testing.T) {
	r := startAppRig(t)
	id := r.save(t, "shop", appFiles(strings.Replace(appPageManifest, `"entry":"index.html"`, `"entry":"index.html","access":"private_network"`, 1), false), nil)
	emma := r.adminPhone(t)
	// As in the daemon, the app service reads the people of the workspaces. The listener of the rig knows Emma only.
	r.apps.WithPeople(audience.New(r.st, r.srv.Workspaces(), func(string) string { return "" }))
	run := &tools.Actor{Kind: "agent", Name: "ops", RunID: "run1", WorkspaceID: r.wsID}
	linked := &tools.Actor{Kind: tools.ActorMobile, Name: "machine:studio", Scopes: []string{"full"}}
	assistant := &tools.Actor{Kind: "assistant", RunID: "run2", WorkspaceID: r.wsID}

	at := "/v1/apps/" + id
	// check sends the three routes as the caller.
	check := func(name string, actor *tools.Actor, status [3]int) {
		t.Helper()
		for i, route := range []struct {
			method, path string
			body         any
		}{
			{http.MethodPut, at + "/people", map[string]any{"everyone": true}},
			{http.MethodPut, at + "/guest-password", map[string]any{}},
			{http.MethodDelete, at + "/guest-password?confirm=1", nil},
		} {
			if code, body := sendActor(r.srv, actor, route.method, route.path, route.body); code != status[i] {
				t.Errorf("%s: %s %s: %d %v, want %d", name, route.method, route.path, code, body, status[i])
			}
		}
	}
	ok, no := [3]int{200, 200, 200}, [3]int{403, 403, 403}
	check("this machine", nil, ok)
	check("the phone of an admin", emma, ok)
	check("a run", run, no)
	check("a linked machine", linked, no)
	check("the assistant, with the confirm", assistant, [3]int{200, 403, 200})
	people := []audience.Person{{Name: "Ada", Role: audience.RoleAdmin}, {Name: "Emma", IDs: []string{"emma@example.com"}, Role: audience.RoleMember}}
	if _, err := r.srv.Workspaces().Patch(t.Context(), r.wsID, workspaces.Patch{People: &people}); err != nil {
		t.Fatal(err)
	}
	check("the phone of a member", emma, no)
	other := []audience.Person{{Name: "Emma", Role: audience.RoleAdmin}}
	if _, err := r.srv.Workspaces().AddWith(t.Context(), workspaces.AddOpts{Path: t.TempDir(), Name: "other-ws", People: other}); err != nil {
		t.Fatal(err)
	}
	check("a member here who is an admin of another workspace", emma, no)

	if code, body := sendActor(r.srv, assistant, http.MethodDelete, at+"/guest-password", nil); code != http.StatusBadRequest {
		t.Errorf("a removal with no confirm: %d %v", code, body)
	}
	if code, body := sendActor(r.srv, nil, http.MethodPut, at+"/people", map[string]any{}); code != http.StatusBadRequest {
		t.Errorf("a body with no field: %d %v", code, body)
	}
	if code, body := sendActor(r.srv, nil, http.MethodPut, at+"/people", map[string]any{"people": []string{"Nobody"}}); code != http.StatusUnprocessableEntity {
		t.Errorf("an unknown name: %d %v", code, body)
	}

	// The answers hold a made password one time only.
	code, body := sendActor(r.srv, nil, http.MethodPut, at+"/guest-password", map[string]any{})
	made, _ := body["generated"].(string)
	if state, _ := body["guest_password"].(map[string]any); code != http.StatusOK || made == "" || state["set"] != true || state["changed_at"] == nil {
		t.Fatalf("a made password: %d %v", code, body)
	}
	code, body = sendActor(r.srv, nil, http.MethodPut, at+"/people", map[string]any{"people": []string{"ada"}})
	raw, err := json.Marshal(body)
	if err != nil || code != http.StatusOK || !strings.Contains(string(raw), `"open_to":{"everyone":false,"people":["Ada"]}`) ||
		strings.Contains(string(raw), made) || strings.Contains(string(raw), "pbkdf2") {
		t.Fatalf("the view: %d %s %v", code, raw, err)
	}
	// A person who cannot open the app does not find it.
	for _, opens := range []bool{false, true} {
		if opens {
			sendActor(r.srv, nil, http.MethodPut, at+"/people", map[string]any{"people": []string{"Emma"}})
		}
		if code, body := asActor(r.srv, emma, http.MethodGet, at); (code == http.StatusOK) != opens {
			t.Errorf("the app, open %v: %d %v", opens, code, body)
		}
	}
}

func TestRelayApps(t *testing.T) {
	r := startAppRig(t)
	r.save(t, "shop", appFiles(strings.Replace(appPageManifest, `"entry":"index.html"`, `"entry":"index.html","access":"private_network"`, 1), false), nil)
	peer := &tools.Actor{Kind: tools.ActorMobile, Name: "machine:studio", Scopes: []string{"full"}}
	for name, c := range map[string]struct {
		actor  *tools.Actor
		status int
	}{
		"no actor":       {nil, http.StatusNotFound},
		"a machine peer": {peer, http.StatusNotFound},
		"a phone":        {phoneOf("Emma"), http.StatusOK},
	} {
		if code, _ := asActor(r.srv, c.actor, http.MethodGet, "/_relay/apps/shop/"); code != c.status {
			t.Errorf("%s: %d, want %d", name, code, c.status)
		}
	}
	nobody := &tools.Actor{Kind: tools.ActorMobile, Name: "mobile:old phone", Scopes: []string{"full"}}
	if code, body := asActor(r.srv, nobody, http.MethodGet, "/_relay/apps/shop/"); code != http.StatusForbidden || errCode(body) != "person_required" {
		t.Errorf("a phone with no person: %d %v", code, body)
	}
	srv, _, _ := startAPI(t)
	if code, body := asActor(srv, phoneOf("Emma"), http.MethodGet, "/_relay/apps/shop/"); code != http.StatusServiceUnavailable || errCode(body) != "unavailable" {
		t.Errorf("no listener: %d %v", code, body)
	}
}

// TestAppPeopleRoutes proves that a phone acts as its person, that a linked machine acts as the user of this machine, and that each caller sees only the reminders of its records.
func TestAppPeopleRoutes(t *testing.T) {
	r := startAppRig(t)
	manifest := `{"schema":"trebi-app/1","kind":"app","title":"Notes","entry":"index.html","access":"private_network",
		"records":{"car":{"title":"name","fields":{"name":{"type":"text"},"next":{"type":"date"}}},
		"note":{"title":"name","scope":"each_person","fields":{"name":{"type":"text"},"next":{"type":"date"},"doc":{"type":"file"}}}},
		"capabilities":{"notify":{"to":["owner","record_owner"]}},
		"reminders":[{"name":"car","record":"car","date":"next","to":"owner","text":"x"},{"name":"note","record":"note","date":"next","to":"record_owner","text":"x"}]}`
	id := r.save(t, "notes", appFiles(manifest, false), map[string]any{"owner": "agent:ops"})
	feed := apps.NewChangeFeed(r.apps, records.NewPool())
	notifier := apps.NewNotifier(r.apps, appPeople{}, r.srv.Alerts(), r.appr)
	r.srv.BindAppNotices(notifier, apps.NewTokens())
	reminders := apps.NewReminders(r.apps, notifier, feed, func() string { return "UTC" })
	r.apps.WithReminders(reminders).WithPeople(appPeople{})
	base := "/v1/apps/" + id
	emma := phoneOf("Emma")
	machine := &tools.Actor{Kind: tools.ActorMobile, Name: "machine:studio", Scopes: []string{"full"}}
	run := r.run(t, "ops", "agent", "some-agent")

	// The person of this machine adds one shared record and one own note.
	for _, c := range []struct{ typ, id string }{{"car", "civic"}, {"note", "mine"}} {
		if code, out, _ := doJSON(t, http.MethodPost, r.base+base+"/records/"+c.typ, map[string]any{"id": c.id, "fields": map[string]any{"name": c.id, "next": "2099-01-10"}}); code != http.StatusCreated {
			t.Fatalf("add %s: %d %v", c.id, code, out)
		}
	}
	add := map[string]any{"id": "emmas", "fields": map[string]any{"name": "emmas", "next": "2099-01-10"}}
	if code, out := sendActor(r.srv, emma, http.MethodPost, base+"/records/note", add); code != http.StatusCreated {
		t.Fatalf("the add of a phone: %d %v", code, out)
	}
	a, err := r.apps.Get(t.Context(), id)
	if err == nil {
		err = reminders.Follow(t.Context(), a)
	}
	if err != nil {
		t.Fatal(err)
	}

	// titles gives the record ids of the reminders, each with its title.
	titles := func(items []any) string {
		var out []string
		for _, i := range items {
			m := i.(map[string]any)
			out = append(out, fmt.Sprint(m["record_id"], "=", m["title"]))
		}
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	all := "civic=civic emmas=emmas mine=mine"
	for name, c := range map[string]struct {
		actor     *tools.Actor
		reminders string
		notes     int
		data      int
	}{
		"a person":  {nil, all, 2, 200},
		"a machine": {machine, all, 2, 200},
		"a phone":   {emma, "civic=civic emmas=emmas", 1, 403},
	} {
		code, out := sendActor(r.srv, c.actor, http.MethodGet, base+"/reminders", nil)
		if code != http.StatusOK || titles(out["items"].([]any)) != c.reminders {
			t.Errorf("the reminders of %s: %d %v, want %s", name, code, out, c.reminders)
		}
		for _, path := range []string{base, "/v1/apps"} {
			code, out = sendActor(r.srv, c.actor, http.MethodGet, path, nil)
			if code != http.StatusOK {
				t.Fatalf("%s for %s: %d %v", path, name, code, out)
			}
			if list, ok := out["items"].([]any); ok {
				out = list[0].(map[string]any)
			}
			var next []any
			for _, v := range out["reminders"].([]any) {
				n, _ := v.(map[string]any)["next"].([]any)
				next = append(next, n...)
			}
			if got := titles(next); got != c.reminders {
				t.Errorf("%s for %s: %s, want %s", path, name, got, c.reminders)
			}
		}
		code, out = sendActor(r.srv, c.actor, http.MethodGet, base+"/records/note?as=Nobody", nil)
		if c.actor != emma {
			code, out = sendActor(r.srv, c.actor, http.MethodGet, base+"/records/note", nil)
		}
		if code != http.StatusOK || len(out["items"].([]any)) != c.notes {
			t.Errorf("the notes of %s: %d %v, want %d", name, code, out, c.notes)
		}
		if code, out = sendActor(r.srv, c.actor, http.MethodGet, base+"/data", nil); code != c.data {
			t.Errorf("the data for %s: %d %v, want %d", name, code, out, c.data)
		}
		if code, out = sendActor(r.srv, c.actor, http.MethodPost, base+"/operations/record.car.get/call", map[string]any{"input": map[string]any{"id": "civic"}}); code != http.StatusOK {
			t.Errorf("an operation of %s: %d %v", name, code, out)
		}
	}
	code, out, _ := doJSONHeaders(t, http.MethodGet, r.base+base+"/reminders", nil, map[string]string{tools.HeaderRunToken: run})
	if code != http.StatusOK || titles(out["items"].([]any)) != "civic=civic" {
		t.Errorf("the reminders of a run: %d %v", code, out)
	}
	code, out, _ = doJSON(t, http.MethodPost, r.base+base+"/notify", map[string]any{"to": []string{"record_owner"}, "title": "Oil"})
	if code != http.StatusUnprocessableEntity || !strings.Contains(fmt.Sprint(out), "only for reminders") {
		t.Errorf("a notice to the record owner: %d %v", code, out)
	}
}

// sendActor sends one request with a body to the root of srv as actor, as the relay hub does.
func sendActor(srv *api.Server, actor *tools.Actor, method, path string, body any) (int, map[string]any) {
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(method, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if actor != nil {
		req = req.WithContext(tools.WithActor(req.Context(), *actor))
	}
	rec := httptest.NewRecorder()
	srv.Root().ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// asActor is sendActor with an empty object.
func asActor(srv *api.Server, actor *tools.Actor, method, path string) (int, map[string]any) {
	return sendActor(srv, actor, method, path, map[string]any{})
}

// TestRunReachApps proves a run of an agent does not reach the app of another
// agent until a person adds the agent, and that the added agent cannot change
// the content or the design of the app.
func TestRunReachApps(t *testing.T) {
	r := startAppRig(t)
	cars := r.save(t, "car-care", appFiles(appRecordsManifest, false), map[string]any{"owner": "agent:beta"})
	designs := r.save(t, "designs", appToolFiles(), map[string]any{"owner": "agent:beta"})
	if code, body, _ := doJSON(t, http.MethodPost, r.base+"/v1/apps/"+cars+"/records/car", map[string]any{"id": "civic", "fields": map[string]any{"name": "Civic"}}); code != http.StatusCreated {
		t.Fatalf("the record: %d %v", code, body)
	}
	tokens := []string{r.run(t, "ops", "agent", "ops-agent"), r.run(t, "ops/report", "job", "ops-job-run")}
	at := "/v1/apps/" + cars
	// use lists the calls that an added agent can do, and change those that only the owner can do.
	use := []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, at, nil},
		{http.MethodGet, at + "/activity", nil},
		{http.MethodGet, at + "/records/car", nil},
		{http.MethodPost, at + "/files?type=car&field=name&name=a.txt", "x"},
		{http.MethodPost, at + "/operations/record.car.get/call", map[string]any{"input": map[string]any{"id": "civic"}}},
		{http.MethodPost, "/v1/apps/" + designs + "/tools/designs/launch", map[string]any{}},
	}
	change := []struct {
		method, path string
		body         any
	}{
		{http.MethodPut, at + "/design", map[string]any{}},
		{http.MethodDelete, at + "/design", nil},
		{http.MethodPost, at + "/restore", map[string]any{"version": 1}},
		{http.MethodPost, "/v1/artifacts/" + cars + "/edit", map[string]any{"base": 1}},
		{http.MethodPost, "/v1/artifacts", map[string]any{"artifact_id": cars, "content": "x"}},
	}
	check := func(added bool) {
		t.Helper()
		want := []string{}
		if added {
			want = []string{"car-care", "designs"}
		}
		for _, token := range tokens {
			code, page := doScoped(t, http.MethodGet, r.base+"/v1/apps", token, nil)
			if got := names(page, "items", "name"); code != http.StatusOK || !slices.Equal(got, want) {
				t.Errorf("added %v: list %d %v", added, code, got)
			}
			for _, c := range use {
				if code, out := doScoped(t, c.method, r.base+c.path, token, c.body); added == (code == http.StatusNotFound) {
					t.Errorf("added %v: %s %s: %d %v", added, c.method, c.path, code, out)
				}
			}
			for _, c := range change {
				if code, out := doScoped(t, c.method, r.base+c.path, token, c.body); code != http.StatusNotFound {
					t.Errorf("added %v: %s %s: %d %v, want 404", added, c.method, c.path, code, out)
				}
			}
		}
	}
	check(false)
	for _, id := range []string{cars, designs} {
		if code, body, _ := doJSON(t, http.MethodPut, r.base+"/v1/apps/"+id+"/agents", map[string]any{"agents": []string{"ops"}}); code != http.StatusOK {
			t.Fatalf("the agents: %d %v", code, body)
		}
	}
	check(true)
}

// TestAppApprovalDecidePhone proves that the phone of an admin allows an app
// that waits, also an app for this machine only, and that a member cannot.
func TestAppApprovalDecidePhone(t *testing.T) {
	r := startAppRig(t)
	people := []audience.Person{
		{Name: "Fritz", IDs: []string{"fritz@example.com"}, Role: audience.RoleAdmin},
		{Name: "Emma", IDs: []string{"emma@example.com"}, Role: audience.RoleMember},
	}
	if _, err := r.srv.Workspaces().Patch(t.Context(), r.wsID, workspaces.Patch{People: &people}); err != nil {
		t.Fatal(err)
	}
	agent := r.run(t, "ops", "agent", "some-agent")
	for name, access := range map[string]string{"shop": "private_network", "home": "local"} {
		manifest := strings.Replace(appServiceManifest, `"title":"Shop"`, `"title":"Shop","access":"`+access+`"`, 1)
		code, body := doScoped(t, http.MethodPost, r.base+"/v1/artifacts?workspace="+r.wsID, agent, map[string]any{"name": name, "files": appFileBody(appFiles(manifest, true))})
		if code != http.StatusCreated {
			t.Fatalf("the save of %s: %d %v", name, code, body)
		}
		id := body["artifact"].(map[string]any)["id"].(string)
		path, allow := "/v1/apps/"+id+"/approval/decide", map[string]any{"decision": "allow"}
		if code, body := sendActor(r.srv, phoneOf("Emma"), http.MethodPost, path, allow); code != http.StatusForbidden {
			t.Errorf("%s: a member decides: %d %v", name, code, body)
		}
		if view := r.view(t, id); view["state"] != "needs_approval" {
			t.Errorf("%s: the state after the member: %v", name, view["state"])
		}
		if code, body := sendActor(r.srv, phoneOf("Fritz"), http.MethodPost, path, allow); code != http.StatusOK || body["state"] != "allowed" {
			t.Errorf("%s: an admin decides: %d %v", name, code, body)
		}
	}
}
