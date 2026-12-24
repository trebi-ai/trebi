package config

import (
	"os"
	"path/filepath"
	"testing"
)

// TestConnectorsRegistriesOverride proves an explicit list replaces the
// default and is validated.
func TestConnectorsRegistriesOverride(t *testing.T) {
	dir := withTempBase(t)
	yaml := `
connectors:
  registries:
    - { name: official, url: https://registry.modelcontextprotocol.io }
    - { name: internal, url: https://mcp.internal.example }
`
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Connectors.Registries) != 2 || cfg.Connectors.Registries[1].Name != "internal" {
		t.Fatalf("registries = %+v", cfg.Connectors.Registries)
	}
}
