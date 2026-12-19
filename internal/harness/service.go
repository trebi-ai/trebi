package harness

import (
	"cmp"
	"os"
	"path/filepath"

	"github.com/BurntSushi/toml"
	agentwire "github.com/trebi-ai/agent-wire"
)

// ModelService is a model service that speaks the API of a harness vendor.
// Service in this package is the harness auth service.
type ModelService struct {
	// ID is the id in the vendor config, such as "ZAI".
	ID      string `json:"id"`
	Label   string `json:"label"`
	Address string `json:"address"` // the base URL of the API
	Model   string `json:"model"`
}

// ReadMachineService gives the model service that the base harness name uses
// on this machine, or nil when the harness asks the vendor itself. Only
// codex names its service in a config file.
func ReadMachineService(name string) *ModelService {
	if name != "codex" {
		return nil
	}
	var cfg struct {
		ModelProvider  string `toml:"model_provider"`
		Model          string `toml:"model"`
		ModelProviders map[string]struct {
			Name    string `toml:"name"`
			BaseURL string `toml:"base_url"`
		} `toml:"model_providers"`
	}
	dir := agentwire.UserConfigDir(agentwire.Codex, UserHome(), os.Getenv)
	if _, err := toml.DecodeFile(filepath.Join(dir, "config.toml"), &cfg); err != nil {
		return nil
	}
	if cfg.ModelProvider == "" || cfg.ModelProvider == "openai" {
		return nil
	}
	// A missing provider table gives the id as the label and no address.
	p := cfg.ModelProviders[cfg.ModelProvider]
	return &ModelService{
		ID: cfg.ModelProvider, Label: cmp.Or(p.Name, cfg.ModelProvider), Address: p.BaseURL, Model: cfg.Model,
	}
}
