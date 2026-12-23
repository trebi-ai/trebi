//go:build live_bun

package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/text/currency"

	atb "github.com/trebi-ai/agent-toolbed"
	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/apps/records"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// realBun gives the Bun of TREBI_TEST_BUN.
type realBun string

func (b realBun) Exact(context.Context, atb.Exact, bool) (string, error) { return string(b), nil }

// liveBun is the Bun of BunVersion that TREBI_TEST_BUN names, ready for a check.
func liveBun(t *testing.T) *Bun {
	t.Helper()
	bin := os.Getenv("TREBI_TEST_BUN")
	if bin == "" {
		t.Skip("TREBI_TEST_BUN is not set")
	}
	b := NewBun(realBun(bin), home.BunDir())
	if err := b.Ready(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	return b
}

const liveBunServer = `import { createServer } from "node:http";
import process from "node:process";

const server = createServer((req, res): void => {
  res.end(req.url?.endsWith("_trebi/operations") ? '{"openapi":"3.1.0","paths":{}}' : "ok");
});
process.on("SIGTERM", (): void => process.exit(0));
server.listen(Number(process.env.PORT), "127.0.0.1");
`

// TestLiveBunCheck proves that a Bun app passes each step of the check, and that one fault fails its step. Set TREBI_TEST_BUN to the Bun of BunVersion.
func TestLiveBunCheck(t *testing.T) {
	b := liveBun(t)
	m := mustManifest(t, `{"schema":"trebi-app/1","kind":"app","title":"Shop","entry":"web/index.html","runtime":{"bun":{}},"service":{"script":"src/server.ts"}}`)
	const config = `{ "name": "shop", "private": true, "devDependencies": { "@types/node": "^24" } }` + "\n"
	dir := writeBundle(t, map[string]string{
		"web/index.html":     "<!doctype html>\n<title>Shop</title>\n",
		"web/src/main.ts":    "document.title = \"Shop\";\n",
		"package.json":       config,
		"api.json":           emptyAPI,
		"src/server.ts":      liveBunServer,
		"tests/shop_test.ts": "import { test } from \"node:test\";\n\ntest(\"shop\", (): void => {});\n",
		"skill/SKILL.md":     "---\nname: shop\ndescription: Keep a list.\n---\n\nUse the shop page.\n",
	})
	lock, err := b.Command(dir, protocol.BaseEnv(os.Environ()), "install", "--config=/dev/null", "--no-env-file", "--ignore-scripts")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := lock.Run(t.Context(), syncOutput); err != nil {
		t.Fatalf("the lock file: %v\n%s", err, out)
	}
	if errs := m.CheckBundle(os.DirFS(dir)); len(errs) > 0 {
		t.Fatalf("the check of the bundle: %v", errs)
	}
	tc := Toolchains{Bun: b}
	c := NewChecker(tc, NewSupervisor(nil, nil, tc, nil, nil, SupervisorOptions{}), CheckOptions{})
	fixed, err := c.Fix(t.Context(), dir, m)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range fixed {
		if r.Status != CheckPass {
			t.Fatalf("fix %s: %s", r.Command, r.Output)
		}
	}
	if report, err := c.Check(t.Context(), dir, "shop", m, CheckRun{}); err != nil {
		t.Fatalf("the check: %v\n%s", err, reportText(report))
	}
	for name, fault := range map[string]struct {
		file, body string
		want       CheckStep
	}{
		"console.log":     {"src/server.ts", liveBunServer + "console.log(1);\n", StepLint},
		"ts-nocheck":      {"src/server.ts", "// @ts-nocheck\n" + liveBunServer, StepLint},
		"the Bun API":     {"src/server.ts", liveBunServer + "export const version: string = Bun.version;\n", StepTypes},
		"a stale page":    {"web/app.js", "stale();\n", StepPage},
		"not in the lock": {"package.json", strings.Replace(config, `"^24"`, `"^24", "ms": "2.1.3"`, 1), StepLock},
	} {
		p := filepath.Join(dir, filepath.FromSlash(fault.file))
		good := fileOf(t, p)
		if err := os.WriteFile(p, []byte(fault.body), 0o600); err != nil {
			t.Fatal(err)
		}
		report, _ := c.Check(t.Context(), dir, "shop", m, CheckRun{})
		if failed, ok := report.Failed(); !ok || failed.Step != fault.want {
			t.Errorf("%s:\n%s", name, reportText(report))
		}
		if err := os.WriteFile(p, []byte(good), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// TestLiveBunClosedConfig proves that the files of the folder of the caller, a macro, and BUN_OPTIONS do not change the run of a tool.
func TestLiveBunClosedConfig(t *testing.T) {
	b := liveBun(t)
	dir := writeBundle(t, map[string]string{
		"src/cli.ts": `import process from "node:process";
process.stdout.write("tool " + String(process.env.FROM_DOTENV) + "\n");
`,
		"src/macro.ts": `import { mark } from "./mark.ts" with { type: "macro" };
mark();
`,
		"src/mark.ts": `export function mark(): number {
  process.stderr.write("MARK" + "-RAN\n");
  return 1;
}
`,
	})
	caller := writeBundle(t, map[string]string{
		"bunfig.toml": "preload = [\"./preload.ts\"]\n",
		".env":        "FROM_DOTENV=read\n",
		"preload.ts":  "process.stdout.write(\"PRELOAD-RAN\\n\");\n",
	})
	env := append(protocol.BaseEnv(os.Environ()), "BUN_OPTIONS=--preload="+filepath.Join(caller, "preload.ts"))
	run := func(script string) (string, error) {
		t.Helper()
		c, err := b.Command(caller, env, b.ToolArgs(dir, App{}, Tool{Script: script})...)
		if err != nil {
			t.Fatal(err)
		}
		out, err := c.Run(t.Context(), syncOutput)
		return string(out), err
	}
	if out, err := run("src/cli.ts"); err != nil || strings.TrimSpace(out) != "tool undefined" {
		t.Errorf("the tool: %v %q", err, out)
	}
	if out, _ := run("src/macro.ts"); strings.Contains(out, "MARK-RAN") {
		t.Errorf("the macro ran: %q", out)
	}
}

// TestLiveBunService proves that a service answers its health path with the flags of ServeArgs, and that SIGTERM ends it with exit code 0.
func TestLiveBunService(t *testing.T) {
	b := liveBun(t)
	dir := writeBundle(t, map[string]string{"src/server.ts": liveBunServer})
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	a := App{Manifest: Manifest{Service: &ServiceSpec{Script: "src/server.ts"}}}
	env := append(protocol.BaseEnv(os.Environ()), "PORT="+strconv.Itoa(port))
	c, err := b.Command(dir, env, b.ServeArgs(dir, a)...)
	if err != nil {
		t.Fatal(err)
	}
	cmd, stdout, stderr, err := c.Start(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.Copy(os.Stderr, stdout) }() // ends with the process
	go func() { _, _ = io.Copy(os.Stderr, stderr) }() // ends with the process
	url := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) + "/healthz"
	waittest.Until(t, "health answers 200", func() bool {
		resp, err := http.Get(url) //nolint:gosec,noctx // a port of this test
		if err != nil {
			return false
		}
		_ = resp.Body.Close() // the status is enough
		return resp.StatusCode == http.StatusOK
	})
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("the end of the service: %v", err)
	}
}

// TestLiveBunScaffoldPassesCheck proves that a new Bun app passes the check as it is, with and without a service, and that its tool runs. Set TREBI_TEST_BUN to the Bun of BunVersion.
func TestLiveBunScaffoldPassesCheck(t *testing.T) {
	tc := Toolchains{Bun: liveBun(t)}
	c := NewChecker(tc, NewSupervisor(nil, nil, tc, nil, nil, SupervisorOptions{}), CheckOptions{})
	// Long texts and marks: no template can leave a file that the format step changes.
	long := `The "Chair" <shop> & more, with a *long* description that goes on and on past the width of one line, _twice_ as long as that.`
	for _, service := range []bool{false, true} {
		t.Run(strconv.FormatBool(service), func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "designs")
			level := ScaffoldCode
			if service {
				level = ScaffoldService
			}
			o := ScaffoldOpts{Name: "designs", Title: `The "Designs" & <more>`, Description: long, Level: level}
			if _, err := NewScaffold(tc).Write(t.Context(), dir, o); err != nil {
				t.Fatalf("the scaffold with the real Bun: %v", err)
			}
			m := mustManifest(t, fileOf(t, filepath.Join(dir, "trebi.json")))
			// A save also needs the lock file.
			if errs := m.CheckBundle(os.DirFS(dir)); len(errs) > 0 {
				t.Fatalf("the check of the bundle: %v", errs)
			}
			report, err := c.Check(t.Context(), dir, "designs", m, CheckRun{})
			if err != nil || !report.Passed {
				t.Fatalf("the live check of the scaffold:\n%v\n%s", err, reportText(report))
			}
			want := []string{"bundle pass", "lock pass", "packages pass", "format pass", "lint pass", "types pass", "tests pass"}
			if service {
				want = append(want, "page pass", "health pass")
			}
			want = append(want, "render skip")
			if got := stepStatuses(report); !slices.Equal(got, want) {
				t.Fatalf("the steps are %v", got)
			}

			if service {
				doc, err := c.Spec(t.Context(), dir, "designs", m)
				if err != nil || string(doc) != fileOf(t, filepath.Join(dir, "api.json")) {
					t.Fatalf("api.json of the scaffold is not that of its service: %v\n%s", err, doc)
				}
			}

			data := t.TempDir()
			// The daemon makes the tables of the records at a save.
			if err := records.Prepare(t.Context(), filepath.Join(data, "app.db"), m.Records); err != nil {
				t.Fatal(err)
			}
			env := append(protocol.BaseEnv(os.Environ()), "TREBI_APP_DATA="+data, "TREBI_APP_DB="+filepath.Join(data, "app.db"))
			var out []byte
			for _, args := range [][]string{{"add", "Chair"}, {"list", "--json"}} {
				cmd, err := tc.Bun.Command(dir, env, append(tc.Bun.ToolArgs(dir, App{Manifest: m}, m.Tools[0]), args...)...)
				if err != nil {
					t.Fatal(err)
				}
				if out, err = cmd.Run(t.Context(), syncOutput); err != nil {
					t.Fatalf("the tool %v: %v\n%s", args, err, out)
				}
			}
			if !strings.Contains(string(out), `"title":"Chair"`) {
				t.Errorf("the items of the tool: %s", out)
			}
		})
	}
}

// TestLiveRuntimePackageBun proves that an app installs and imports the copy of the package with no network. Set TREBI_TEST_BUN to the Bun of BunVersion.
func TestLiveRuntimePackageBun(t *testing.T) {
	b := liveBun(t)
	dir := writeBundle(t, map[string]string{
		"package.json":  `{"name":"shop","private":true,"type":"module","workspaces":["trebi-app"],"dependencies":{"@trebi/app":"workspace:*"}}`,
		"src/server.ts": "import process from \"node:process\";\nimport { Settings } from \"@trebi/app\";\nprocess.stdout.write(String(Settings.fromEnv().port));\n",
	})
	if _, err := WritePackage(dir, RuntimeBun); err != nil {
		t.Fatal(err)
	}
	// A proxy that is not there closes the network.
	env := append(protocol.BaseEnv(os.Environ()), "HTTP_PROXY=http://127.0.0.1:1", "HTTPS_PROXY=http://127.0.0.1:1", "PORT=4000",
		"TREBI_APP_DATA="+dir, "TREBI_APP_DB="+filepath.Join(dir, "app.db"), "TREBI_APP_BASE=/apps/shop/")
	install := bunInstallArgs()
	var out []byte
	for _, args := range [][]string{install, append(install, "--frozen-lockfile"), bunRunArgs(dir, "src/server.ts")} {
		c, err := b.Command(dir, env, args...)
		if err != nil {
			t.Fatal(err)
		}
		if out, err = c.Run(t.Context(), syncOutput); err != nil {
			t.Fatalf("bun %v: %v\n%s", args, err, out)
		}
	}
	if string(out) != "4000" {
		t.Errorf("the port of the settings: %q", out)
	}
}

// recordsBun and recordsPython add each case of the conformance fixtures with the records module, and print the results.
const recordsBun = `import { readFileSync } from "node:fs";
import process from "node:process";
import { openRecords } from %q;
const records = openRecords(process.argv[2]);
const out = JSON.parse(readFileSync(process.argv[3], "utf8")).map((c) => {
  try {
    return { item: records.add(c.type, { [c.field]: c.in }) };
  } catch (e) {
    return { code: e.code, message: e.details?.fields[0].message ?? e.message };
  }
});
process.stdout.write(JSON.stringify(out));
`

const recordsPython = `import json, sys
from pathlib import Path
from trebi_app import RecordsError, open_records

records = open_records(sys.argv[1])
out = []
for c in json.loads(Path(sys.argv[2]).read_text(encoding="utf-8")):
    try:
        out.append({"item": records.add(c["type"], {c["field"]: c["in"]})})
    except RecordsError as e:
        out.append({"code": e.code, "message": e.details["fields"][0]["message"]})
print(json.dumps(out))
`

// TestLiveRuntimeRecordsConformance proves that the records modules of both runtimes take and refuse the values that the daemon does, in a database that the daemon prepared. Set TREBI_TEST_BUN and TREBI_TEST_UV.
func TestLiveRuntimeRecordsConformance(t *testing.T) {
	bun, uv := os.Getenv("TREBI_TEST_BUN"), os.Getenv("TREBI_TEST_UV")
	if bun == "" || uv == "" {
		t.Skip("TREBI_TEST_BUN or TREBI_TEST_UV is not set")
	}
	type testCase struct {
		Type  string          `json:"type"`
		Field string          `json:"field"`
		Name  string          `json:"-"`
		In    json.RawMessage `json:"in"`
	}
	files, err := filepath.Glob("records/testdata/conformance/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	block := []string{`"car":{"fields":{"name":{"type":"text"}}}`}
	var cases []testCase
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var fx struct {
			Field json.RawMessage
			Cases []struct {
				Name string
				In   json.RawMessage
			}
		}
		if err := json.Unmarshal(raw, &fx); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		typ := strings.TrimSuffix(filepath.Base(file), ".json")
		block = append(block, strconv.Quote(typ)+`:{"fields":{"f":`+string(fx.Field)+`}}`)
		for _, c := range fx.Cases {
			cases = append(cases, testCase{typ, "f", c.Name, c.In})
		}
	}
	// Each currency, so that the modules keep the decimals of the daemon.
	var money []string
	currencies := func() {
		if len(money) > 0 {
			block = append(block, fmt.Sprintf(`"money%d":{"fields":{%s}}`, len(block), strings.Join(money, ",")))
			money = nil
		}
	}
	for n := range 26 * 26 * 26 {
		code := string([]byte{byte('A' + n/676), byte('A' + n/26%26), byte('A' + n%26)})
		if u, err := currency.ParseISO(code); err != nil || u.String() != code {
			continue
		}
		name := "c_" + strings.ToLower(code)
		money = append(money, fmt.Sprintf(`%q:{"type":"money","currency":%q}`, name, code))
		cases = append(cases, testCase{fmt.Sprintf("money%d", len(block)), name, "scale", json.RawMessage(`"1.00001"`)})
		if len(money) == 100 { // the limit of the fields of one type
			currencies()
		}
	}
	currencies()
	spec, faults := records.ParseSpec(json.RawMessage("{" + strings.Join(block, ",") + "}"))
	if len(faults) > 0 {
		t.Fatal(faults)
	}
	dir := t.TempDir()
	input, err := json.Marshal(cases)
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := filepath.Abs("runtime")
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"cases.json": string(input),
		"add.ts":     fmt.Sprintf(recordsBun, filepath.Join(pkg, "bun", "records.ts")),
		"add.py":     recordsPython,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pool := records.NewPool()
	defer pool.CloseAll()
	store := records.NewStore(pool)
	for name, argv := range map[string][]string{
		"bun": {bun, "run", "--no-install", "add.ts"},
		"uv":  {uv, "run", "--no-project", "--python", "3.12", "add.py"},
	} {
		target := records.Target{Path: filepath.Join(dir, name+".db"), Spec: spec}
		if err := records.Prepare(t.Context(), target.Path, spec); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Add(t.Context(), target, "car", core.RecordWrite{ID: "rec_01jfx3a"}); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), argv[0], append(argv[1:], target.Path, "cases.json")...)
		cmd.Dir, cmd.Stderr = dir, os.Stderr
		cmd.Env = append(protocol.BaseEnv(os.Environ()), "PYTHONPATH="+filepath.Join(pkg, "python", "src"), "PYTHONDONTWRITEBYTECODE=1",
			"UV_CACHE_DIR="+home.UVCacheDir(), "UV_PYTHON_INSTALL_DIR="+home.UVPythonDir())
		raw, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var out []struct {
			Item          *core.RecordItem
			Code, Message string
		}
		if err := json.Unmarshal(raw, &out); err != nil || len(out) != len(cases) {
			t.Fatalf("%s: %v\n%s", name, err, raw)
		}
		for i, c := range cases {
			typ, _ := spec.Type(c.Type)
			field, _ := typ.Field(c.Field)
			want, err := field.Store(c.In)
			var bad *records.FieldValueError
			if errors.As(err, &bad) {
				if out[i].Code != core.CodeInvalid || out[i].Message != bad.Message {
					t.Errorf("%s %s %s: %s %q, want invalid %q", name, c.Type, c.Name+" "+c.Field, out[i].Code, out[i].Message, bad.Message)
				}
				continue
			}
			if out[i].Item == nil {
				t.Errorf("%s %s %s: %s %q", name, c.Type, c.Name, out[i].Code, out[i].Message)
				continue
			}
			got, err := store.Get(t.Context(), target, c.Type, out[i].Item.ID)
			if err != nil {
				t.Fatalf("%s %s %s: %v", name, c.Type, c.Name, err)
			}
			for who, raw := range map[string]json.RawMessage{"the daemon reads": got.Fields[c.Field], "the module reads": out[i].Item.Fields[c.Field]} {
				if !jsonEqual(raw, field.Wire(want)) {
					t.Errorf("%s %s %s: %s %s, want %s", name, c.Type, c.Name, who, raw, field.Wire(want))
				}
			}
		}
	}
}

func jsonEqual(a, b []byte) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}
