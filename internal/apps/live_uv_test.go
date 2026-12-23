//go:build live_uv

package apps

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// pulseService is the service of the bundle of TestLiveUVService: its health
// path, and a stream with no end. uvicorn ends its open streams 2 s after a
// SIGTERM, as the service of a new app does.
const pulseService = `import asyncio
import os

from fastapi import FastAPI
from fastapi.responses import StreamingResponse

app = FastAPI()


@app.get(os.environ["TREBI_APP_BASE"] + "healthz")
def health():
    return {"ok": True}


@app.get(os.environ["TREBI_APP_BASE"] + "api/stream")
async def stream():
    async def ticks():
        while True:
            yield "data: tick\n\n"
            await asyncio.sleep(1)

    return StreamingResponse(ticks(), media_type="text/event-stream")


def main():
    import uvicorn

    uvicorn.run(app, host="127.0.0.1", port=int(os.environ["PORT"]), timeout_graceful_shutdown=2)
`

// TestLiveUVSync runs the real uv on a minimal bundle. Set TREBI_TEST_UV to
// the path of uv. The test skips when the variable is not set, because no
// other test may start the real uv. The run is isolated as each test run:
// the cache and the Python of uv stay under the Trebi home of the test.
func TestLiveUVSync(t *testing.T) {
	uvPath := os.Getenv("TREBI_TEST_UV")
	if uvPath == "" {
		t.Skip("TREBI_TEST_UV is not set")
	}
	u := NewUV(filepath.Dir(uvPath), home.UVCacheDir(), home.UVPythonDir())
	dir := t.TempDir()
	project := "[project]\nname = \"tiny\"\nversion = \"0.1.0\"\ndescription = \"A minimal app\"\nrequires-python = \">=3.12\"\ndependencies = []\n"
	if err := os.WriteFile(filepath.Join(dir, "pyproject.toml"), []byte(project), 0o644); err != nil {
		t.Fatal(err)
	}
	// The lock file comes from uv itself. The Python keeps uv from a second download.
	ctx, cancel := context.WithTimeout(context.Background(), waittest.D(2*time.Minute))
	defer cancel()
	lock, err := u.Command(dir, protocol.BaseEnv(os.Environ()), "lock", "--python", "3.12")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := lock.Run(ctx, syncOutput); err != nil {
		t.Fatalf("uv lock: %v\n%s", err, out)
	}
	out, err := u.Sync(ctx, dir, "3.12")
	if err != nil {
		t.Fatalf("uv sync: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, ".venv", "bin", "python")); err != nil {
		t.Fatalf("the sync made no venv: %v", err)
	}
	// The cache and the Python installs are under the Trebi home, and nowhere else.
	for _, dir := range []string{home.UVCacheDir(), home.UVPythonDir()} {
		if !strings.HasPrefix(dir, home.Base()+string(filepath.Separator)) {
			t.Errorf("%s is not under the Trebi home %s", dir, home.Base())
		}
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("%s is not there: %v", dir, err)
		}
	}
}

// TestLiveUVService starts the service of a FastAPI bundle with the real
// uv. A probe waits for its health check: it is the shortest way to start a
// service, because it needs no store. A stop of the service with an open
// stream ends before the SIGKILL of the group, because uvicorn ends its
// streams at timeout_graceful_shutdown. Set TREBI_TEST_UV to the path of uv.
// The test skips when the variable is not set.
func TestLiveUVService(t *testing.T) {
	uvPath := os.Getenv("TREBI_TEST_UV")
	if uvPath == "" {
		t.Skip("TREBI_TEST_UV is not set")
	}
	home.SetBase(t.TempDir())
	t.Cleanup(func() { home.SetBase("") })
	u := NewUV(filepath.Dir(uvPath), home.UVCacheDir(), home.UVPythonDir())
	dir := t.TempDir()
	for p, body := range map[string]string{
		"pyproject.toml":        "[project]\nname = \"pulse\"\nversion = \"0.1.0\"\ndescription = \"A minimal service\"\nrequires-python = \">=3.12\"\ndependencies = [\"fastapi\", \"uvicorn\"]\n\n[project.scripts]\npulse = \"pulse.service:main\"\n\n[build-system]\nrequires = [\"hatchling\"]\nbuild-backend = \"hatchling.build\"\n\n[tool.hatch.build.targets.wheel]\npackages = [\"src/pulse\"]\n",
		"src/pulse/__init__.py": "",
		"src/pulse/service.py":  pulseService,
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), waittest.D(5*time.Minute))
	defer cancel()
	// The lock file comes from uv itself. The Python keeps uv from a second download.
	lock, err := u.Command(dir, protocol.BaseEnv(os.Environ()), "lock", "--python", "3.12")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := lock.Run(ctx, syncOutput); err != nil {
		t.Fatalf("uv lock: %v\n%s", err, out)
	}
	if out, err := u.Sync(ctx, dir, "3.12"); err != nil {
		t.Fatalf("uv sync: %v\n%s", err, out)
	}
	m, errs := ParseManifest([]byte(`{"schema":"trebi-app/1","kind":"app","title":"Pulse","description":"A service with its own API",
		"entry":"web/index.html","runtime":{"uv":{"python":"3.12"}},"service":{"script":"pulse","routes":["/api/"]},
		"data":{"database":"app.db"},"access":"local","skill":"skill/"}`))
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	a := App{Name: "pulse", Manifest: m}
	sup := NewSupervisor(nil, nil, Toolchains{UV: u}, nil, nil, SupervisorOptions{})

	t.Run("probe", func(t *testing.T) {
		out, err := sup.Probe(ctx, dir, a, "", nil)
		if err != nil {
			t.Fatalf("the probe of the FastAPI service: %v\n%s", err, out)
		}
		if !strings.Contains(string(out), "Uvicorn running") {
			t.Errorf("the output of the service does not show that it listens:\n%s", out)
		}
	})

	t.Run("open stream", func(t *testing.T) {
		data, err := os.MkdirTemp("", "trebi-app-live-")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(data)
		port, err := freePort()
		if err != nil {
			t.Fatal(err)
		}
		o := EnvOpts{Port: port, Check: true, DataDir: data}
		env, _, err := sup.Env(ctx, a, o)
		if err != nil {
			t.Fatal(err)
		}
		runCtx, stop := context.WithCancel(ctx)
		defer stop() // SIGTERM, then SIGKILL after ExitWait
		r, err := sup.startRunner(runCtx, a, dir, env, sup.grant(a, dir, o), "", 0)
		if err != nil {
			t.Fatal(err)
		}
		wait, endWait := context.WithTimeout(runCtx, sup.opts.StartWait)
		defer endWait()
		if err := sup.awaitHealthy(wait, r); err != nil {
			stop()
			t.Fatalf("the service gave no health answer: %v", err)
		}
		// The stream is open when its first line comes. The goroutine ends
		// when the service closes the stream, or when ctx ends.
		url := fmt.Sprintf("http://%s%sapi/stream", net.JoinHostPort(appHost, strconv.Itoa(port)), appBase("pulse"))
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		opened, streamEnd := make(chan struct{}), make(chan error, 1)
		go func() {
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				streamEnd <- err
				return
			}
			defer resp.Body.Close()
			if _, err := bufio.NewReader(resp.Body).ReadString('\n'); err != nil {
				streamEnd <- err
				return
			}
			close(opened)
			_, _ = io.Copy(io.Discard, resp.Body)
			streamEnd <- nil
		}()
		select {
		case <-opened:
		case err := <-streamEnd:
			stop()
			t.Fatalf("the stream of the service did not open: %v", err)
		case <-time.After(waittest.D(10 * time.Second)):
			stop()
			t.Fatal("the stream of the service did not open")
		}
		// The stop sends SIGTERM to the group. The service must end before
		// the SIGKILL of the group.
		began := time.Now()
		stop()
		err = r.wait()
		if took := time.Since(began); took >= sup.opts.ExitWait || killedBy(err) {
			t.Fatalf("the stop took %s and the service ended with %v; want less than %s and no SIGKILL", took, err, sup.opts.ExitWait)
		}
		select {
		case <-streamEnd:
		case <-time.After(sup.opts.ExitWait):
			t.Fatal("the stream of the service stayed open after the service ended")
		}
	})
}

// killedBy reports if err says that SIGKILL ended the process.
func killedBy(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.String() == "signal: killed"
}

// TestLiveUVScaffoldPassesCheck runs the checker with the real uv on the scaffold of a new app, with a tool and with a service. Each step passes, and the health step starts the real service of the scaffold. Set TREBI_TEST_UV to the path of uv. The test skips when the variable is not set. The scaffold makes the lock file with the real uv, and the cache and the Python of uv stay under the Trebi home of the test.
func TestLiveUVScaffoldPassesCheck(t *testing.T) {
	uvPath := os.Getenv("TREBI_TEST_UV")
	if uvPath == "" {
		t.Skip("TREBI_TEST_UV is not set")
	}
	home.SetBase(t.TempDir())
	t.Cleanup(func() { home.SetBase("") })
	u := NewUV(filepath.Dir(uvPath), home.UVCacheDir(), home.UVPythonDir())
	ctx, cancel := context.WithTimeout(context.Background(), waittest.D(20*time.Minute))
	defer cancel()
	c := NewChecker(Toolchains{UV: u}, NewSupervisor(nil, nil, Toolchains{UV: u}, nil, nil, SupervisorOptions{}), CheckOptions{Timeout: waittest.D(10 * time.Minute)})
	for _, service := range []bool{false, true} {
		t.Run(fmt.Sprint(service), func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "designs")
			level := ScaffoldCode
			if service {
				level = ScaffoldService
			}
			o := ScaffoldOpts{Name: "designs", Title: "Designs", Description: "Keep the designs", Level: level, Runtime: RuntimeUV}
			if _, err := NewScaffold(Toolchains{UV: u}).Write(ctx, dir, o); err != nil {
				t.Fatalf("the scaffold with the real uv: %v", err)
			}
			want := []string{"bundle pass", "lock pass", "sync pass", "format pass", "lint pass", "types pass", "tests pass", "health pass", "render skip"}
			if !service {
				want[len(want)-2] = "health skip" // a tool app has no service to start
			}
			report, err := c.Check(ctx, dir, "designs", mustManifest(t, fileOf(t, filepath.Join(dir, "trebi.json"))), CheckRun{})
			if err != nil || !report.Passed {
				t.Fatalf("the live check of the scaffold:\n%v\n%s", err, reportText(report))
			}
			if got := stepStatuses(report); !slices.Equal(got, want) {
				t.Fatalf("the steps are %v", got)
			}
			if service {
				doc, err := c.Spec(ctx, dir, "designs", mustManifest(t, fileOf(t, filepath.Join(dir, "trebi.json"))))
				if err != nil || string(doc) != fileOf(t, filepath.Join(dir, "api.json")) {
					t.Fatalf("api.json of the scaffold is not that of its service: %v\n%s", err, doc)
				}
			}
			// Each command of uv uses the Python of the app, so the venv of
			// the check is that of a save.
			// uv 0.14 writes no patch number.
			if cfg := fileOf(t, filepath.Join(dir, ".venv", "pyvenv.cfg")); !regexp.MustCompile(`(?m)^version_info = 3\.12(\.|$)`).MatchString(cfg) {
				t.Errorf("the venv of the check is not on Python 3.12:\n%s", cfg)
			}
		})
	}
}
