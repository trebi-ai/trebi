package registry

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/config"
)

// entryFor loads one fixture entry through the real client so the tests read
// the same shapes the registry serves.
func entryFor(t *testing.T, name, version string) Entry {
	t.Helper()
	srv := fixtureServer(t, nil)
	svc := New(Config{Registries: []config.Registry{{Name: "official", URL: srv.URL}}})
	entry, err := svc.Get(context.Background(), "official", name, version)
	if err != nil {
		t.Fatal(err)
	}
	return entry
}

func TestDefinitionNPM(t *testing.T) {
	entry := entryFor(t, "ai.adtest/adtest-mcp", "1.1.0")
	def, inputs, err := entry.Manifest(InstallOpts{Name: "adtest", Package: 0, Remote: -1, Env: map[string]string{
		"ADTEST_API_KEY":         "key-1",
		"ADTEST_API_BASE":        "https://api.example",
		"ADTEST_POLL_TIMEOUT_MS": "1000",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if def.Name != "adtest" {
		t.Fatalf("name = %q", def.Name)
	}
	mcp := def.Actions.MCP
	if mcp == nil || mcp.Command != "npx" {
		t.Fatalf("mcp = %+v", mcp)
	}
	if want := []string{"-y", "adtest-mcp@1.1.0"}; !reflect.DeepEqual(mcp.Args, want) {
		t.Fatalf("args = %v", mcp.Args)
	}
	if mcp.Env["ADTEST_API_KEY"] != "${ADTEST_API_KEY}" || mcp.Env["ADTEST_API_BASE"] != "${ADTEST_API_BASE}" {
		t.Fatalf("env = %v", mcp.Env)
	}
	if inputs["ADTEST_API_KEY"] != "key-1" || inputs["ADTEST_API_BASE"] != "https://api.example" {
		t.Fatalf("inputs = %v", inputs)
	}
	secret := map[string]bool{}
	for _, in := range def.Setup.Inputs {
		secret[in.Name] = in.Secret
	}
	if !secret["ADTEST_API_KEY"] || secret["ADTEST_API_BASE"] {
		t.Fatalf("setup inputs = %+v", def.Setup.Inputs)
	}
	if def.Version != "1.1.0" {
		t.Fatalf("version = %q", def.Version)
	}
	if err := def.Validate(); err != nil {
		t.Fatal(err)
	}
}

// TestDefinitionKeepsSecretReference proves a given secret: value goes into
// the inputs as it is (P1-32).
func TestDefinitionKeepsSecretReference(t *testing.T) {
	entry := entryFor(t, "ai.adtest/adtest-mcp", "1.1.0")
	_, inputs, err := entry.Manifest(InstallOpts{Name: "adtest", Package: 0, Remote: -1, Env: map[string]string{
		"ADTEST_API_KEY": "secret:shared_key",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if got := inputs["ADTEST_API_KEY"]; got != "secret:shared_key" {
		t.Fatalf("inputs = %v", inputs)
	}
}

// templatedRemote is a remote with a URL variable and a secret header input.
func templatedRemote(url string) Entry {
	return Entry{Registry: "official", Server: ServerJSON{
		Name: "acme/tenant", Version: "1.0.0",
		Remotes: []Remote{{
			Type: "streamable-http", URL: url,
			Variables: map[string]Input{"tenant": {IsRequired: true}},
			Headers: []KeyValue{
				{Name: "Authorization", Input: Input{Value: "Bearer {api_key}", Variables: map[string]Input{
					"api_key": {IsRequired: true, IsSecret: true},
				}}},
				{Name: "X-Region", Input: Input{Default: "eu"}},
			},
		}},
	}}
}

func TestDefinitionRemoteInputs(t *testing.T) {
	entry := templatedRemote("https://mcp.acme.example/{tenant}")
	def, inputs, err := entry.Manifest(InstallOpts{Name: "acme", Package: -1, Remote: 0, Env: map[string]string{
		"tenant": "t1", "api_key": "k-1",
	}})
	if err != nil {
		t.Fatal(err)
	}
	m := def.Actions.MCP
	if m.URL != "https://mcp.acme.example/t1" {
		t.Fatalf("url = %q", m.URL)
	}
	if m.Headers["Authorization"] != "${AUTHORIZATION}" || m.Headers["X-Region"] != "${X_REGION}" {
		t.Fatalf("headers = %v", m.Headers)
	}
	if inputs["AUTHORIZATION"] != "Bearer k-1" || inputs["X_REGION"] != "eu" {
		t.Fatalf("inputs = %v", inputs)
	}
	for _, in := range def.Setup.Inputs {
		if in.Name == "AUTHORIZATION" && !in.Secret {
			t.Fatalf("setup inputs = %+v", def.Setup.Inputs)
		}
	}

	// The full header value can come as a secret reference.
	_, inputs, err = entry.Manifest(InstallOpts{Name: "acme", Package: -1, Remote: 0, Env: map[string]string{
		"tenant": "t1", "Authorization": "secret:gh_auth",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if inputs["AUTHORIZATION"] != "secret:gh_auth" {
		t.Fatalf("inputs = %v", inputs)
	}
}

// dockerEntry follows the "Complex Docker Server" example of the registry
// server.json docs: the tag sits in the identifier, and runtimeArguments
// and a value hint take inputs.
func dockerEntry() Entry {
	return Entry{Registry: "official", Server: ServerJSON{
		Name: "io.github.example/database-manager", Version: "3.1.0",
		Packages: []Package{{
			RegistryType: "oci", Identifier: "docker.io/example/database-manager-mcp:3.1.0",
			RuntimeHint: "docker", Transport: &Transport{Type: "stdio"},
			RuntimeArguments: []Argument{
				{Type: "named", Name: "--network", Input: Input{Value: "host"}},
				{Type: "named", Name: "-e", Input: Input{Value: "DB_TYPE={db_type}", Variables: map[string]Input{
					"db_type": {IsRequired: true, Choices: []string{"postgres", "mysql"}},
				}}},
			},
			PackageArguments: []Argument{
				{Type: "named", Name: "--host", Input: Input{Default: "localhost", IsRequired: true}},
				{Type: "named", Name: "--port", Input: Input{Format: "number"}},
				{Type: "positional", ValueHint: "database_name", Input: Input{Description: "Database"}},
			},
			EnvironmentVariables: []KeyValue{
				{Name: "DB_PASSWORD", Input: Input{IsRequired: true, IsSecret: true}},
				{Name: "SSL_MODE", Input: Input{Default: "prefer"}},
			},
		}},
	}}
}

func TestDefinitionDockerArguments(t *testing.T) {
	def, inputs, err := dockerEntry().Manifest(InstallOpts{Name: "db", Package: 0, Remote: -1, Env: map[string]string{
		"db_type": "postgres", "database_name": "prod", "DB_PASSWORD": "pw", "EXTRA": "1",
	}})
	if err != nil {
		t.Fatal(err)
	}
	m := def.Actions.MCP
	want := []string{
		"run", "-i", "--rm", "--network=host", "-e", "DB_TYPE=postgres",
		"-e", "DB_PASSWORD", "-e", "EXTRA", "-e", "SSL_MODE",
		"docker.io/example/database-manager-mcp:3.1.0", "--host=localhost", "prod",
	}
	if m.Command != "docker" || !reflect.DeepEqual(m.Args, want) {
		t.Fatalf("command = %q args = %v", m.Command, m.Args)
	}
	if m.Env["DB_PASSWORD"] != "${DB_PASSWORD}" || inputs["DB_PASSWORD"] != "pw" || inputs["SSL_MODE"] != "prefer" || inputs["EXTRA"] != "1" {
		t.Fatalf("env = %v inputs = %v", m.Env, inputs)
	}

	_, _, err = dockerEntry().Manifest(InstallOpts{Name: "db", Package: 0, Remote: -1, Env: map[string]string{
		"DB_PASSWORD": "pw",
	}})
	if !errors.Is(err, ErrMissingInput) || !strings.Contains(err.Error(), "database_name") || !strings.Contains(err.Error(), "db_type") {
		t.Fatalf("err = %v", err)
	}
}
