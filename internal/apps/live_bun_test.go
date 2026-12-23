//go:build live_bun

package apps

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	atb "github.com/trebi-ai/agent-toolbed"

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
		c, err := b.Command(caller, env, b.ToolArgs(dir, App{}, Tool{Script: script}, Grant{})...)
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
	c, err := b.Command(dir, env, b.ServeArgs(dir, a, Grant{Port: port})...)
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
