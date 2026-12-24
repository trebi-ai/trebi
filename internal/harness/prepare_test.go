package harness

import (
	"os"
	"testing"

	config "github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/home"
)

func TestWriteSecretEnv_Mode0600(t *testing.T) {
	home.SetBase(t.TempDir())
	defer home.SetBase("")
	if err := os.MkdirAll(config.SecretsDir(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := WriteSecretEnv("claude", map[string]string{"ANTHROPIC_API_KEY": "sekrit"}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(config.SecretEnvPath("claude"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0600 {
		t.Fatalf("got mode %o", st.Mode().Perm())
	}
	env, err := LoadSecretEnv("claude")
	if err != nil || env["ANTHROPIC_API_KEY"] != "sekrit" {
		t.Fatalf("%v %v", env, err)
	}
}
