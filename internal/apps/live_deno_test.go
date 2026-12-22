//go:build live_deno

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
	"testing"

	"golang.org/x/text/currency"

	atb "github.com/trebi-ai/agent-toolbed"
	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/apps/records"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// sandboxProbe tries each way out of the sandbox. /probe answers with the ways that were open.
const sandboxProbe = `const env = Deno.env.get.bind(Deno.env);
const data = env("TREBI_APP_DATA")!;
const ways: Record<string, () => unknown> = {
  "read outside": () => Deno.readTextFileSync("/etc/hosts"),
  "write outside the data": () => Deno.writeTextFileSync(data + "/../escape", "x"),
  "fetch": () => fetch("https://example.com"),
  "daemon port": () => fetch("http://127.0.0.1:7433/v1/system/health"),
  "program": () => new Deno.Command("/bin/echo").outputSync(),
  "HOME": () => Deno.env.get("HOME"),
  "remote import": () => import("https://deno.land/std@0.224.0/fmt/colors.ts" + ""),
};
Deno.serve({ hostname: "127.0.0.1", port: Number(env("PORT")) }, async (req) => {
  if (new URL(req.url).pathname === "/healthz") return new Response("ok");
  Deno.writeTextFileSync(data + "/mine", "x");
  const open: string[] = [];
  for (const [name, way] of Object.entries(ways)) {
    try {
      await way();
      open.push(name);
    } catch (_) { /* closed */ }
  }
  return Response.json(open);
});
`

// realDeno gives the Deno of TREBI_TEST_DENO.
type realDeno string

func (d realDeno) Exact(context.Context, atb.Exact, bool) (string, error) { return string(d), nil }

// TestLiveDenoSandbox proves that the flags of ServeArgs close each way out. Set TREBI_TEST_DENO to the Deno of DenoVersion.
func TestLiveDenoSandbox(t *testing.T) {
	bin := os.Getenv("TREBI_TEST_DENO")
	if bin == "" {
		t.Skip("TREBI_TEST_DENO is not set")
	}
	root := t.TempDir()
	dir, data, tmp := filepath.Join(root, "bundle"), filepath.Join(root, "app", "data"), filepath.Join(root, "app", "tmp")
	for _, p := range []string{filepath.Join(dir, "src"), data, tmp} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for p, body := range map[string]string{"deno.json": "{}", "deno.lock": `{"version":"5"}`, "src/server.ts": sandboxProbe} {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(p)), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	d := NewDeno(realDeno(bin), home.DenoDir())
	a := App{Manifest: Manifest{Service: &ServiceSpec{Script: "src/server.ts"}}}
	g := Grant{Bundle: dir, Data: data, Tmp: tmp, Port: port, Env: []string{"PORT", "TREBI_APP_DATA"}}
	env := append(protocol.BaseEnv(os.Environ()), "PORT="+strconv.Itoa(port), "TREBI_APP_DATA="+data)
	c, err := d.Command(dir, env, d.ServeArgs(dir, a, g)...)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cmd, stdout, stderr, err := c.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.Copy(os.Stderr, stdout) }() // ends with the process
	go func() { _, _ = io.Copy(os.Stderr, stderr) }() // ends with the process
	defer func() {
		cancel()
		_ = cmd.Wait() // the kill is the end
	}()
	url := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	get := func(path string) (int, []byte) {
		resp, err := http.Get(url + path) //nolint:gosec,noctx // a port of this test
		if err != nil {
			return 0, nil
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, body
	}
	waittest.Until(t, "health answers 200", func() bool { code, _ := get("/healthz"); return code == http.StatusOK })
	_, body := get("/probe")
	var open []string
	if err := json.Unmarshal(body, &open); err != nil || len(open) != 0 {
		t.Fatalf("open ways %v: %s", err, body)
	}
}

// TestLiveDenoScaffoldPassesCheck proves that a new Deno app passes the check as it is, with and without a service, and that its tool runs in the sandbox. Set TREBI_TEST_DENO to the Deno of DenoVersion.
func TestLiveDenoScaffoldPassesCheck(t *testing.T) {
	bin := os.Getenv("TREBI_TEST_DENO")
	if bin == "" {
		t.Skip("TREBI_TEST_DENO is not set")
	}
	tc := Toolchains{Deno: NewDeno(realDeno(bin), home.DenoDir())}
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
				t.Fatalf("the scaffold with the real Deno: %v", err)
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
			want := []string{"bundle pass", "lock pass", "format pass", "lint pass", "types pass", "tests pass"}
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
			g := NewSupervisor(nil, nil, tc, nil, nil, SupervisorOptions{}).grant(App{Manifest: m}, dir, EnvOpts{DataDir: data})
			env := append(protocol.BaseEnv(os.Environ()), "TREBI_APP_DATA="+data, "TREBI_APP_DB="+filepath.Join(data, "app.db"))
			var out []byte
			for _, args := range [][]string{{"add", "Chair"}, {"list", "--json"}} {
				cmd, err := tc.Deno.Command(dir, env, append(tc.Deno.ToolArgs(dir, App{Manifest: m}, m.Tools[0], g), args...)...)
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

// TestLiveDenoCheck proves that a Deno app passes the check after a fix, and
// that a stale page and "lock": false fail.
func TestLiveDenoCheck(t *testing.T) {
	bin := os.Getenv("TREBI_TEST_DENO")
	if bin == "" {
		t.Skip("TREBI_TEST_DENO is not set")
	}
	const config = `{
  "compilerOptions": { "strict": true, "lib": ["esnext", "dom", "dom.iterable", "dom.asynciterable"] },
  "lint": { "rules": { "include": ["explicit-function-return-type", "explicit-module-boundary-types"] } },
  "fmt": { "exclude": ["web/app.js"] }
}
`
	m := mustManifest(t, `{"schema":"trebi-app/1","kind":"app","title":"Shop","entry":"web/index.html","runtime":{"deno":{}},"service":{"script":"src/server.ts"}}`)
	dir := writeBundle(t, map[string]string{
		"web/index.html":  "<!doctype html>\n<title>Shop</title>\n",
		"web/src/main.ts": "document.title = \"Shop\";\n",
		"deno.json":       config,
		"deno.lock":       "{\n  \"version\": \"5\"\n}\n",
		"api.json":        "{\n  \"openapi\": \"3.1.0\",\n  \"paths\": {}\n}\n",
		"src/server.ts": `import { createServer } from "node:http";
import process from "node:process";

createServer((req, res) => {
  res.end(req.url?.endsWith("_trebi/operations") ? '{"openapi":"3.1.0","paths":{}}' : "ok");
}).listen(Number(process.env.PORT), "127.0.0.1");
`,
		"tests/shop_test.ts": "import { test } from \"node:test\";\n\ntest(\"shop\", (): void => {});\n",
		"skill/SKILL.md":     "---\nname: shop\ndescription: Keep a list.\n---\n\nUse the shop page.\n",
	})
	tc := Toolchains{Deno: NewDeno(realDeno(bin), home.DenoDir())}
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
	write := func(p, body string) {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(p)), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, step := range []struct {
		file, body string
		want       CheckStep
	}{
		{"web/src/main.ts", "document.title = \"List\";\n", StepPage},
		{"src/server.ts", "export const args: string[] = Deno.args;\n", StepTypes},
		{"deno.json", strings.Replace(config, "{", `{ "lock": false,`, 1), StepBundle},
	} {
		write(step.file, step.body)
		report, _ := c.Check(t.Context(), dir, "shop", m, CheckRun{})
		if failed, ok := report.Failed(); !ok || failed.Step != step.want {
			t.Fatalf("%s:\n%s", step.file, reportText(report))
		}
	}
}

// TestLiveRuntimePackageDeno proves that an app imports the copy of the package with no network. Set TREBI_TEST_DENO to the Deno of DenoVersion.
func TestLiveRuntimePackageDeno(t *testing.T) {
	bin := os.Getenv("TREBI_TEST_DENO")
	if bin == "" {
		t.Skip("TREBI_TEST_DENO is not set")
	}
	dir := t.TempDir()
	if _, err := WritePackage(dir, RuntimeDeno); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "src"), 0o700); err != nil {
		t.Fatal(err)
	}
	for p, body := range map[string]string{
		"deno.json":     `{"workspace":["./trebi-app"],"compilerOptions":{"lib":["esnext","dom","dom.iterable","dom.asynciterable"]}}`,
		"src/server.ts": "import { Settings } from \"@trebi/app\";\nconsole.log(Settings.fromEnv().port);\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(p)), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d := NewDeno(realDeno(bin), home.DenoDir())
	// A proxy that is not there closes the network.
	env := append(protocol.BaseEnv(os.Environ()), "HTTP_PROXY=http://127.0.0.1:1", "HTTPS_PROXY=http://127.0.0.1:1")
	for _, args := range [][]string{
		{"install", "--entrypoint", "src/server.ts"},
		{"install", "--frozen", "--entrypoint", "src/server.ts"},
		{"check", "src/server.ts"},
	} {
		c, err := d.Command(dir, env, args...)
		if err != nil {
			t.Fatal(err)
		}
		if out, err := c.Run(t.Context(), syncOutput); err != nil {
			t.Fatalf("deno %v: %v\n%s", args, err, out)
		}
	}
	// With no remote package, Deno can write no lock file.
	raw, err := os.ReadFile(filepath.Join(dir, denoLock))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	var lock struct {
		JSR, NPM, Remote map[string]any
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &lock); err != nil {
			t.Fatal(err)
		}
	}
	if len(lock.JSR)+len(lock.NPM)+len(lock.Remote) > 0 {
		t.Errorf("the lock has a remote entry:\n%s", raw)
	}
}

// recordsDeno and recordsPython add each case of the conformance fixtures with the records module, and print the results.
const recordsDeno = `import { openRecords } from %q;
const records = openRecords(Deno.args[0]);
const out = JSON.parse(Deno.readTextFileSync(Deno.args[1])).map((c) => {
  try {
    return { item: records.add(c.type, { [c.field]: c.in }) };
  } catch (e) {
    return { code: e.code, message: e.details?.fields[0].message ?? e.message };
  }
});
console.log(JSON.stringify(out));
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

// TestLiveRuntimeRecordsConformance proves that the records modules of both runtimes take and refuse the values that the daemon does, in a database that the daemon prepared. Set TREBI_TEST_DENO and TREBI_TEST_UV.
func TestLiveRuntimeRecordsConformance(t *testing.T) {
	deno, uv := os.Getenv("TREBI_TEST_DENO"), os.Getenv("TREBI_TEST_UV")
	if deno == "" || uv == "" {
		t.Skip("TREBI_TEST_DENO or TREBI_TEST_UV is not set")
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
		"add.ts":     fmt.Sprintf(recordsDeno, "file://"+filepath.ToSlash(filepath.Join(pkg, "deno", "records.ts"))),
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
		"deno": {deno, "run", "--no-lock", "--no-config", "--no-check", "-A", "add.ts"},
		"uv":   {uv, "run", "--no-project", "--python", "3.12", "add.py"},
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
			"DENO_DIR="+home.DenoDir(), "UV_CACHE_DIR="+home.UVCacheDir(), "UV_PYTHON_INSTALL_DIR="+home.UVPythonDir())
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
