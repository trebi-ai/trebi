//go:build live_uv

package apps

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/waittest"
)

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
