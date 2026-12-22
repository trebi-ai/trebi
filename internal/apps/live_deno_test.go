//go:build live_deno

package apps

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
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
