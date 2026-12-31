package config

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"strings"

	agentwire "github.com/trebi-ai/agent-wire"
	"gopkg.in/yaml.v3"
)

// Key types in the config schema.
const (
	TypeString   = "string"
	TypeInt      = "int"
	TypeBool     = "bool"
	TypeDuration = "duration"
	TypeList     = "list"
	TypeMap      = "map"
	TypeJSON     = "json"
)

// SecretMask replaces a secret value in the YAML view. A PATCH with this
// value keeps the stored value.
const SecretMask = "***"

// Schema describes every settable config key for an editor.
type Schema struct {
	Sections []SchemaSection `json:"sections"`
	Keys     []SchemaKey     `json:"keys"`
}

// SchemaSection is one top-level block of config.yaml.
type SchemaSection struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

// SchemaKey is one dotted key. Restart is true when the daemon reads the key
// only at start.
type SchemaKey struct {
	Key         string   `json:"key"`
	Section     string   `json:"section"`
	Type        string   `json:"type"`
	Enum        []string `json:"enum,omitempty"`
	Default     string   `json:"default"`
	Description string   `json:"description"`
	Secret      bool     `json:"secret"`
	Restart     bool     `json:"restart"`
}

// keyMeta is the schema data that PathEntry does not carry.
type keyMeta struct {
	typ     string
	enum    []string
	secret  bool
	restart bool
}

// NewSchema builds the schema from the built-in key list.
func NewSchema() Schema {
	sc := Schema{Sections: schemaSections(), Keys: []SchemaKey{}}
	for _, e := range (*Config)(nil).PathEntries(nil) {
		m := schemaMeta(e.Key)
		def := e.Default
		if def == "-" {
			def = ""
		}
		sc.Keys = append(sc.Keys, SchemaKey{
			Key: e.Key, Section: strings.SplitN(e.Key, ".", 2)[0], Type: m.typ, Enum: m.enum,
			Default: def, Description: e.Description, Secret: m.secret, Restart: m.restart,
		})
	}
	return sc
}

// Key returns the schema row of key.
func (s Schema) Key(key string) (SchemaKey, bool) {
	for _, k := range s.Keys {
		if k.Key == key {
			return k, true
		}
	}
	return SchemaKey{}, false
}

// Draft is a config change that is checked but never saved.
type Draft struct {
	Set   map[string]string
	Unset []string
	YAML  *string
}

// Check applies the draft to a copy of config.yaml and validates the result.
// With YAML set, the text replaces the file. It writes nothing.
func (d Draft) Check() []FieldError {
	cfg := defaultConfig()
	data := []byte{}
	if d.YAML != nil {
		data = []byte(*d.YAML)
	} else if b, err := os.ReadFile(ConfigPath()); err == nil {
		data = b
	} else if !os.IsNotExist(err) {
		return []FieldError{{Msg: err.Error()}}
	}
	if err := decodeConfig(data, cfg); err != nil {
		return []FieldError{{Msg: err.Error()}}
	}
	var errs []FieldError
	for _, k := range d.Unset {
		if err := cfg.UnsetPath(k); err != nil {
			errs = append(errs, FieldError{Field: k, Msg: err.Error()})
		}
	}
	for k, v := range d.Set {
		if err := cfg.SetPath(k, v); err != nil {
			errs = append(errs, FieldError{Field: k, Msg: err.Error()})
		}
	}
	cfg.applyDefaults()
	err := cfg.Validate()
	var ce *ConfigError
	switch {
	case errors.As(err, &ce):
		errs = append(errs, ce.Errors...)
	case err != nil:
		errs = append(errs, FieldError{Msg: err.Error()})
	}
	return errs
}

// RedactedYAML returns config.yaml with each secret value masked, and the
// SHA-256 of the file bytes. A missing file gives empty text.
func RedactedYAML() (text, hash string, err error) {
	data, err := os.ReadFile(ConfigPath())
	if os.IsNotExist(err) {
		data, err = nil, nil
	}
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256(data)
	hash = hex.EncodeToString(sum[:])
	if len(strings.TrimSpace(string(data))) == 0 {
		return string(data), hash, nil
	}
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return "", "", err
	}
	if !maskSecrets(&root, "") {
		return string(data), hash, nil
	}
	out, err := yaml.Marshal(&root)
	if err != nil {
		return "", "", err
	}
	return string(out), hash, nil
}

// maskSecrets masks the scalar values of secret keys under n. It reports
// whether it changed a value.
func maskSecrets(n *yaml.Node, prefix string) bool {
	if n.Kind == yaml.DocumentNode {
		changed := false
		for _, c := range n.Content {
			changed = maskSecrets(c, prefix) || changed
		}
		return changed
	}
	if n.Kind != yaml.MappingNode {
		return false
	}
	changed := false
	for i := 0; i+1 < len(n.Content); i += 2 {
		key := n.Content[i].Value
		if prefix != "" {
			key = prefix + "." + key
		}
		v := n.Content[i+1]
		if schemaMeta(key).secret && v.Kind == yaml.ScalarNode && v.Value != "" {
			v.Value, v.Style, v.Tag = SecretMask, 0, "!!str"
			changed = true
			continue
		}
		changed = maskSecrets(v, key) || changed
	}
	return changed
}

func schemaSections() []SchemaSection {
	return []SchemaSection{
		{ID: "defaults", Title: "Defaults", Description: "Defaults for jobs and runs"},
		{ID: "api", Title: "API", Description: "HTTP bind address and TLS"},
		{ID: "apps", Title: "Apps", Description: "The address of apps, the private network, and the check of an app version on save"},
		{ID: "terminal", Title: "Terminal", Description: "macOS terminal for run attach"},
		{ID: "tools", Title: "Tools", Description: "Harness pins and resource bridge"},
		{ID: "harness", Title: "Harness", Description: "Run runtime"},
		{ID: "toolbed", Title: "Tools of runs", Description: "The tools that a run sees, and the check for changed tools"},
		{ID: "notify", Title: "Notifications", Description: "Global alert route, alert levels, and escalation delays"},
		{ID: "files", Title: "Files", Description: "Workspace file limits"},
		{ID: "uploads", Title: "Images", Description: "Size limit of images added to messages"},
		{ID: "workspaces", Title: "Workspaces", Description: "Workspace root directory"},
		{ID: "assistant", Title: "Assistant", Description: "Workspace assistant settings"},
		{ID: "email", Title: "Email", Description: "Mail channel through the trebi-mail Worker"},
		{ID: "cloud", Title: "Cloud", Description: "Hosted account link"},
		{ID: "mobile", Title: "Phones and tablets", Description: "Connection from phones and tablets on the same network"},
		{ID: "connectors", Title: "Connectors", Description: "MCP registries for the connector catalog"},
		{ID: "requests", Title: "Requests", Description: "How long a job waits for a person's answer"},
		{ID: "secrets", Title: "Secrets", Description: "What agents may do with the secrets in Trebi"},
		{ID: "inbox", Title: "Inbox", Description: "How long Done items stay in the inbox"},
		{ID: "decisions", Title: "Safety checks", Description: "The model that checks email replies for risk"},
		{ID: "artifacts", Title: "Artifacts", Description: "Size and history limits of artifacts"},
		{ID: "ui", Title: "Web address", Description: "The address of the Trebi UI in alert mail links"},
		{ID: "backup", Title: "Backups", Description: "The locked backup of each night in Trebi Cloud"},
		{ID: "update", Title: "Updates", Description: "How Trebi gets new versions of the app"},
		{ID: "user", Title: "You", Description: "Your name, time zone, and interests"},
	}
}

// schemaMeta returns the type, enum, secret, and restart data of key.
func schemaMeta(key string) keyMeta {
	if k := findKey(key); k != nil {
		return k.meta
	}
	parts := strings.Split(key, ".")
	if len(parts) >= 3 && parts[0] == "tools" {
		tool, rest := parts[1], strings.Join(parts[2:], ".")
		switch {
		case rest == "auth":
			return keyMeta{typ: TypeString, enum: []string{"shared", "separate"}}
		case rest == "enabled":
			return keyMeta{typ: TypeBool}
		case rest == "updates":
			return keyMeta{typ: TypeString, enum: []string{"auto", "keep"}}
		case rest == "runtime":
			return keyMeta{typ: TypeString, enum: []string{"cli", "tui"}}
		case rest == "approval":
			return keyMeta{typ: TypeString, enum: []string{"ask", "auto"}}
		case rest == "pause_at":
			return keyMeta{typ: TypeString} // "off" or a number from 1 to 100
		case rest == "backup":
			return keyMeta{typ: TypeString} // a harness name, or empty
		case rest == "effort":
			return keyMeta{typ: TypeString, enum: agentwire.Efforts(agentwire.Harness(tool), "")}
		case strings.HasPrefix(rest, "bridge.resources."):
			return keyMeta{typ: TypeString, enum: []string{"inherit", "off", "own"}}
		case strings.HasPrefix(rest, "compat.claude."):
			return keyMeta{typ: TypeBool}
		}
	}
	return keyMeta{typ: TypeString}
}
