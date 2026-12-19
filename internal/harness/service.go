package harness

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	agentwire "github.com/trebi-ai/agent-wire"

	config "github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/secrets"
)

// ServiceRow is the service object of a harness row and of the machine
// route. Key tells that the key of the service is saved or is on this
// machine. The key itself is never a field.
type ServiceRow struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Address string `json:"address"` // the base URL of the API
	Model   string `json:"model"`
	Speaks  string `json:"speaks"`
	Key     bool   `json:"key"`
}

// ServiceInput is the service of a new variant or of a patch. A nil Key
// keeps a saved key, or takes the key of the machine setup.
type ServiceInput struct {
	ID      string  `json:"id"`
	Label   string  `json:"label"`
	Address string  `json:"address"`
	Model   string  `json:"model"`
	Speaks  string  `json:"speaks"`
	Key     *string `json:"key,omitempty"`
}

// codexSpeaks is the API of a codex provider table with no wire_api.
const codexSpeaks = "responses"

// modelsFile is the product file of the model catalog of a service variant,
// relative to its home.
const modelsFile = "models.json"

// maxCatalogBytes bounds the model catalog of the machine setup that a
// variant takes.
const maxCatalogBytes = 16 << 20

// codexModelsJSON is the model catalog of a codex service with one model.
// The model is its slug and its display name.
const codexModelsJSON = `{"models":[{"slug":%[1]s,"display_name":%[1]s,"default_reasoning_level":"medium",` +
	`"supported_reasoning_levels":[{"effort":"none","description":"No reasoning"},{"effort":"low","description":"Light reasoning"},` +
	`{"effort":"medium","description":"Medium reasoning"},{"effort":"high","description":"Deep reasoning"},{"effort":"xhigh","description":"Deepest reasoning"}],` +
	`"shell_type":"shell_command","visibility":"list","supported_in_api":true,"priority":0,"base_instructions":"",` +
	`"supports_reasoning_summaries":true}]}`

// ReadMachineService gives the model service that the base harness name uses
// on this machine, or nil when the harness asks the vendor itself. Only
// codex names its service in a config file.
func ReadMachineService(name string) *ServiceRow {
	if name != "codex" {
		return nil
	}
	m, ok := readMachineCodex()
	if !ok {
		return nil
	}
	row := m.row()
	return &row
}

// MachineService gives the model service that the base harness name uses on
// this machine. Key is true when this machine holds the key of the service.
// Another base than codex gives ErrUnsupported.
func MachineService(name string) (*ServiceRow, error) {
	if name != "codex" {
		return nil, fmt.Errorf("%w: only codex names a service in its machine setup", ErrUnsupported)
	}
	m, ok := readMachineCodex()
	if !ok {
		return nil, nil
	}
	row := m.row()
	row.Key = machineKeyValue(m) != ""
	return &row, nil
}

// VariantService gives the service of the pin of a variant, or nil for a
// base harness and for a variant with no service. ServiceOf also gives
// the service of the machine setup for the base codex; this function does not.
func VariantService(cfg *config.Config, name string) *config.HarnessService {
	if cfg.HarnessBase(name) == name {
		return nil
	}
	p := cfg.Tools.Pin(name)
	if p == nil {
		return nil
	}
	return p.Service
}

// ServiceOf gives the service that a run of name speaks to, or nil when the
// run asks the vendor of its base. A variant gives the service of its
// config. Codex with a shared login, the base or a variant with no service
// of its own, gives the service of the machine setup.
func ServiceOf(cfg *config.Config, name string) *ServiceRow {
	base := cfg.HarnessBase(name)
	if base == name {
		if name != "codex" || AuthModeFromConfig(cfg, name) == AuthModeSeparate {
			return nil
		}
		row, err := MachineService(name)
		if err != nil {
			return nil
		}
		return row
	}
	s := VariantService(cfg, name)
	if s == nil {
		// A codex variant with a shared login runs in the user folder, so it
		// speaks to the service of the machine setup.
		if base == "codex" && AuthModeFromConfig(cfg, name) != AuthModeSeparate {
			row, err := MachineService(base)
			if err != nil {
				return nil
			}
			return row
		}
		return nil
	}
	return &ServiceRow{
		ID: s.ID, Label: cmp.Or(s.Label, s.ID), Address: s.Address, Model: s.Model,
		Speaks: serviceSpeaks(s, base),
		Key:    secrets.HomeDir().Has(secretName(name, ServiceKeyEnv(base))),
	}
}

// ServiceModels gives the product files of the home of a service variant, by
// path relative to the home. A harness with no service gives nil. OpenCode
// reads its service from a file that agentcli writes.
func ServiceModels(cfg *config.Config, name string) map[string][]byte {
	base := cfg.HarnessBase(name)
	s := VariantService(cfg, name)
	if s == nil {
		return nil
	}
	var b []byte
	switch base {
	case "codex":
		b = codexCatalog(s)
	case "pi", "omp":
		m := map[string]any{"providers": map[string]any{s.ID: map[string]any{
			"name": cmp.Or(s.Label, s.ID), "baseUrl": s.Address, "api": serviceSpeaks(s, base),
			"apiKey": "${" + ServiceKeyEnv(base) + "}",
			"models": []map[string]string{{"id": s.Model, "name": s.Model}},
		}}}
		out, err := json.Marshal(m)
		if err != nil {
			return nil
		}
		b = append(out, '\n')
	default:
		return nil
	}
	return map[string][]byte{modelsFile: b}
}

// machineCodex is the model service that the Codex config of the user names.
type machineCodex struct {
	provider, model string
	name, address   string
	wireAPI, envKey string
	// catalog is the file of the model catalog, or "".
	catalog string
}

func (m machineCodex) row() ServiceRow {
	return ServiceRow{ID: m.provider, Label: m.name, Address: m.address, Model: m.model, Speaks: m.wireAPI}
}

// readMachineCodex reads the service that the user config of Codex names.
// ok is false when the config asks OpenAI itself or does not parse.
func readMachineCodex() (m machineCodex, ok bool) {
	var cfg struct {
		ModelProvider  string `toml:"model_provider"`
		Model          string `toml:"model"`
		ModelCatalog   string `toml:"model_catalog_json"`
		ModelProviders map[string]struct {
			Name    string `toml:"name"`
			BaseURL string `toml:"base_url"`
			WireAPI string `toml:"wire_api"`
			EnvKey  string `toml:"env_key"`
		} `toml:"model_providers"`
	}
	dir := codexHome()
	if _, err := toml.DecodeFile(filepath.Join(dir, "config.toml"), &cfg); err != nil {
		return machineCodex{}, false
	}
	if cfg.ModelProvider == "" || cfg.ModelProvider == "openai" {
		return machineCodex{}, false
	}
	// A missing provider table gives the id as the label and no address.
	p := cfg.ModelProviders[cfg.ModelProvider]
	return machineCodex{
		provider: cfg.ModelProvider, model: cfg.Model,
		name: cmp.Or(p.Name, cfg.ModelProvider), address: p.BaseURL,
		wireAPI: cmp.Or(p.WireAPI, codexSpeaks), envKey: p.EnvKey,
		catalog: joinIfRelative(dir, cfg.ModelCatalog),
	}, true
}

// codexHome is the machine Codex home: $CODEX_HOME, else the user folder.
func codexHome() string {
	return agentwire.UserConfigDir(agentwire.Codex, UserHome(), os.Getenv)
}

func joinIfRelative(dir, path string) string {
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(dir, path)
}

// machineKeyValue gives the key of the machine setup m, or "" when this
// machine holds none. The value goes to the secret store only: it is never
// logged and never leaves the daemon.
func machineKeyValue(m machineCodex) string {
	for _, k := range []string{m.envKey, "OPENAI_API_KEY"} {
		if k != "" {
			if v := strings.TrimSpace(os.Getenv(k)); v != "" {
				return v
			}
		}
	}
	b, err := os.ReadFile(filepath.Join(codexHome(), "auth.json"))
	if err != nil {
		return ""
	}
	var auth struct {
		OpenAIKey string `json:"OPENAI_API_KEY"`
	}
	if json.Unmarshal(b, &auth) != nil {
		return ""
	}
	return strings.TrimSpace(auth.OpenAIKey)
}

// sameAddress tells that two service addresses are equal. The case and a
// trailing slash do not count.
func sameAddress(a, b string) bool {
	return strings.EqualFold(strings.TrimRight(a, "/"), strings.TrimRight(b, "/"))
}

// serviceSpeaks gives the API that the service s of base speaks. An empty
// value is the first of config.ServiceSpeaks.
func serviceSpeaks(s *config.HarnessService, base string) string {
	if s.Speaks != "" {
		return s.Speaks
	}
	if all := config.ServiceSpeaks(base); len(all) > 0 {
		return all[0]
	}
	return ""
}

// serviceNeedsOwnLogin reports that a service on a variant of base needs a
// login of its own. The visor gives codex and omp the home of the user when
// their login is shared, so the variant would have no folder for the files
// of the service.
func serviceNeedsOwnLogin(base string) bool { return base == "codex" || base == "omp" }

// codexCatalog is the model catalog of a codex service variant. A variant
// that is the machine setup takes the catalog of the machine when that file
// exists. Each other variant has one model.
func codexCatalog(s *config.HarnessService) []byte {
	if m, ok := readMachineCodex(); ok && m.catalog != "" && sameAddress(m.address, s.Address) {
		if st, err := os.Stat(m.catalog); err == nil && st.Mode().IsRegular() && st.Size() <= maxCatalogBytes {
			if b, err := os.ReadFile(m.catalog); err == nil {
				return b
			}
		}
	}
	q := strconv.Quote(s.Model)
	return []byte(fmt.Sprintf(codexModelsJSON, q))
}

// applyService sets the service in on pin, or removes the service when in
// is nil. It fills ID and Speaks, writes the key secret, and points the
// service key env of the base at that secret. A nil Key keeps the value that
// the env holds, or takes the key of the machine setup when the variant is
// that setup. A service on codex or omp gives the variant a login of its
// own. It returns the secret to drop after the config is saved, when the
// service goes away.
func applyService(name, base string, pin *config.ToolPin, in *ServiceInput) (drop []string, err error) {
	key := ServiceKeyEnv(base)
	if in == nil {
		return removeService(name, key, pin), nil
	}
	if key == "" {
		return nil, fmt.Errorf("%w: a variant of %s takes no service", ErrUnsupported, base)
	}
	s, machine, err := fillService(name, base, in)
	if err != nil {
		return nil, err
	}
	if err := saveServiceKey(name, key, pin, machine, in.Key); err != nil {
		return nil, err
	}
	// A nil Key keeps the value that the env holds, saved or plain.
	if in.Key != nil || pin.Env[key] == "" {
		if pin.Env == nil {
			pin.Env = map[string]string{}
		}
		pin.Env[key] = "secret:" + secretName(name, key)
	}
	if serviceNeedsOwnLogin(base) {
		pin.Auth = AuthModeSeparate
	}
	pin.Service = &s
	return nil, nil
}

// removeService clears the service of pin and the reference to its key. It
// returns the secret to drop after the config is saved.
func removeService(name, key string, pin *config.ToolPin) (drop []string) {
	pin.Service = nil
	ref := "secret:" + secretName(name, key)
	if pin.Env[key] == ref {
		delete(pin.Env, key)
		drop = append(drop, secretName(name, key))
	}
	if len(pin.Env) == 0 {
		pin.Env = nil
	}
	return drop
}

// fillService gives the service of in with ID, Label, and Speaks filled. A
// service with no ID that is the machine setup of codex takes the id of the
// machine. machine is that setup, or nil.
func fillService(name, base string, in *ServiceInput) (s config.HarnessService, machine *machineCodex, err error) {
	s = config.HarnessService{
		ID: strings.TrimSpace(in.ID), Label: strings.TrimSpace(in.Label), Address: strings.TrimSpace(in.Address),
		Model: strings.TrimSpace(in.Model), Speaks: strings.TrimSpace(in.Speaks),
	}
	if m, ok := readMachineCodex(); ok && base == "codex" && sameAddress(m.address, s.Address) {
		machine = &m
	}
	if s.ID == "" {
		s.ID = name
		if machine != nil && config.ValidServiceID(machine.provider) {
			s.ID = machine.provider
		}
	}
	s.Label = cmp.Or(s.Label, s.ID)
	s.Speaks = serviceSpeaks(&s, base)
	if err := s.Validate(base); err != nil {
		return s, nil, fmt.Errorf("%w: service: %w", ErrInvalid, err)
	}
	return s, machine, nil
}

// saveServiceKey writes the key of the service into its secret. A nil key
// keeps the value that the env holds. The variant that is the machine setup
// takes the key of the machine when it holds no key.
func saveServiceKey(name, key string, pin *config.ToolPin, machine *machineCodex, k *string) error {
	ref := "secret:" + secretName(name, key)
	saved := pin.Env[key] != "" && (pin.Env[key] != ref || secrets.HomeDir().Has(secretName(name, key)))
	value := ""
	switch {
	case k != nil:
		if value = strings.TrimSpace(*k); value == "" {
			return fmt.Errorf("%w: the key of the service has no value", ErrInvalid)
		}
	case machine != nil && !saved:
		value = machineKeyValue(*machine)
	}
	if value == "" {
		return nil
	}
	return secrets.Set(secretName(name, key), value)
}

// writeServiceModels writes the product files of the service of name into
// its home, so that they exist before the first home build. A harness whose
// service went away loses models.json there, so that the visor links the
// file of the user again.
func (s *Service) writeServiceModels(cfg *config.Config, name string) error {
	dir := config.HarnessDir(name)
	files := ServiceModels(cfg, name)
	if VariantService(cfg, name) != nil && len(files) == 0 {
		return nil // the base of this service writes no file here
	}
	if len(files) > 0 {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		var errs []error
		for _, rel := range slices.Sorted(maps.Keys(files)) {
			errs = append(errs, WriteFileIfChanged(filepath.Join(dir, rel), files[rel], 0o600))
		}
		return errors.Join(errs...)
	}
	err := os.Remove(filepath.Join(dir, modelsFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// dropServiceConfig removes the keys of a service that went away from the
// config.toml in the home of a codex variant. The visor sets those keys at
// each home build, and it sets them again only for a variant with a
// service. The model keys go back to the values of the machine setup when
// that setup asks OpenAI. Else they go.
func dropServiceConfig(name string, old *config.HarnessService) {
	path := filepath.Join(config.HarnessDir(name), "config.toml")
	b, err := os.ReadFile(path)
	if err != nil {
		return // no home file: the next build makes one without the service
	}
	// A dot in the id makes a nested table. A quoted segment keeps the id whole.
	table := "model_providers." + old.ID
	if strings.Contains(old.ID, ".") {
		table = `model_providers."` + old.ID + `"`
	}
	keys := []string{"model_provider", "model_catalog_json", table + ".name", table + ".base_url", table + ".wire_api", table + ".env_key"}
	drop := []string{"model", "models.default"}
	var set []agentwire.HomeKey
	if model, def, ok := userCodexModels(); ok {
		drop = nil
		for k, v := range map[string]string{"model": model, "models.default": def} {
			if v == "" {
				drop = append(drop, k)
				continue
			}
			set = append(set, agentwire.HomeKey{Key: k, Value: v})
		}
	}
	out, err := agentwire.DropKeys("toml", b, slices.Concat(keys, drop))
	if err != nil {
		return
	}
	if len(set) > 0 {
		if out, err = agentwire.SetKeys(path, out, set); err != nil {
			return
		}
	}
	_ = WriteFileIfChanged(path, out, 0o600) // the home keeps its keys: the next build sets them again
}

// userCodexModels gives the model and the model default of the machine Codex
// config. ok is false when that config names another service or does not
// parse.
func userCodexModels() (model, def string, ok bool) {
	if ReadMachineService("codex") != nil {
		return "", "", false
	}
	var cfg struct {
		Model  string `toml:"model"`
		Models struct {
			Default string `toml:"default"`
		} `toml:"models"`
	}
	if _, err := toml.DecodeFile(filepath.Join(codexHome(), "config.toml"), &cfg); err != nil {
		return "", "", false
	}
	return cfg.Model, cfg.Models.Default, true
}

// dropServiceHome removes what the service old left in the home of a
// variant of base, after the service went away.
func dropServiceHome(name, base string, old *config.HarnessService) {
	switch base {
	case "codex":
		dropServiceConfig(name, old)
	case "pi", "omp":
		dropServiceDefault(name, old)
	}
}

// dropServiceDefault removes the model default that a service set in the
// settings.json of a pi or omp variant, when it still names that service.
func dropServiceDefault(name string, old *config.HarnessService) {
	path := filepath.Join(config.HarnessDir(name), "settings.json")
	b, err := os.ReadFile(path)
	if err != nil {
		return // no settings: the next launch makes them without the service
	}
	m := map[string]any{}
	if json.Unmarshal(b, &m) != nil {
		return
	}
	changed := false
	for k, v := range map[string]any{"defaultProvider": old.ID, "defaultModel": old.Model} {
		if m[k] == v {
			delete(m, k)
			changed = true
		}
	}
	if !changed {
		return
	}
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return
	}
	_ = WriteFileIfChanged(path, append(out, '\n'), 0o644) // the settings keep their other keys
}
