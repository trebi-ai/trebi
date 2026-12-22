//go:build live_deno

package apps

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	atb "github.com/trebi-ai/agent-toolbed"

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
			o := ScaffoldOpts{Name: "designs", Title: `The "Designs" & <more>`, Description: long, Service: service}
			if _, err := NewScaffold(tc).Write(t.Context(), dir, o); err != nil {
				t.Fatalf("the scaffold with the real Deno: %v", err)
			}
			m := mustManifest(t, fileOf(t, filepath.Join(dir, "trebi.json")))
			// A save also needs the lock file.
			if errs := m.CheckBundle(os.DirFS(dir)); len(errs) > 0 {
				t.Fatalf("the check of the bundle: %v", errs)
			}
			report, err := c.Check(t.Context(), dir, "designs", m)
			if err != nil || !report.Passed {
				t.Fatalf("the live check of the scaffold:\n%v\n%s", err, reportText(report))
			}
			want := []string{"bundle pass", "lock pass", "format pass", "lint pass", "types pass", "tests pass"}
			if service {
				want = append(want, "page pass", "health pass")
			}
			if got := stepStatuses(report); !slices.Equal(got, want) {
				t.Fatalf("the steps are %v", got)
			}

			data := t.TempDir()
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
  "compilerOptions": { "strict": true, "lib": ["deno.window", "dom"] },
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
		"src/server.ts": `Deno.serve(
  { hostname: "127.0.0.1", port: Number(Deno.env.get("PORT")) },
  () => new Response("ok"),
);
`,
		"tests/shop_test.ts": "Deno.test(\"shop\", (): void => {});\n",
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
	if report, err := c.Check(t.Context(), dir, "shop", m); err != nil {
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
		{"deno.json", strings.Replace(config, "{", `{ "lock": false,`, 1), StepBundle},
	} {
		write(step.file, step.body)
		report, _ := c.Check(t.Context(), dir, "shop", m)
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
		"deno.json":     `{"workspace":["./trebi-app"]}`,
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
