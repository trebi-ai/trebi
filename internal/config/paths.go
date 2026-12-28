package config

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"

	agentwire "github.com/trebi-ai/agent-wire"
	"gopkg.in/yaml.v3"
)

// Path source labels for config show (whether declared in config.yaml).
const (
	PathSourceFile    = "config"  // present in config.yaml
	PathSourceDefault = "default" // built-in when omitted
)

// PathEntry is one row for config show / set (dotted config key).
type PathEntry struct {
	Key         string `json:"key" yaml:"key"`
	Value       string `json:"value" yaml:"value"`
	Source      string `json:"source" yaml:"source"` // config | default
	Default     string `json:"default" yaml:"default"`
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
}

// pathEntryList collects PathEntry rows against a declared-path set.
type pathEntryList struct {
	declared map[string]bool
	entries  []PathEntry
}

// PathKeyDescription returns a short explanation of a dotted config key.
func PathKeyDescription(key string) string {
	if k := findKey(key); k != nil {
		return k.desc
	}
	// tools.<name>.…
	parts := strings.Split(key, ".")
	if len(parts) >= 3 && parts[0] == "tools" {
		tool, rest := parts[1], strings.Join(parts[2:], ".")
		switch rest {
		case "auth":
			return fmt.Sprintf("%s auth mode: shared (user login) or separate", tool)
		case "enabled":
			return fmt.Sprintf("Turn on %s (off until you turn it on)", tool)
		case "updates":
			return fmt.Sprintf("%s updates: auto (Trebi updates it) or keep (Trebi runs a kept copy)", tool)
		case "version":
			return fmt.Sprintf("Kept %s version (keep mode)", tool)
		case "path":
			return fmt.Sprintf("Override binary path for %s (skip store download)", tool)
		case "runtime":
			return fmt.Sprintf("%s run runtime: cli (subprocess wire) or tui (pane)", tool)
		case "approval":
			return fmt.Sprintf("%s tool approval: ask (Trebi asks you) or auto (no approval)", tool)
		case "pause_at":
			return fmt.Sprintf("Pause %s jobs when a usage window reaches this percent (1-100, off; empty = %d)", tool, DefaultPauseAt)
		case "backup":
			return fmt.Sprintf("The harness that runs the jobs of %s when it is near a usage limit (empty = no backup)", tool)
		case "model":
			return fmt.Sprintf("Default %s model, passed as a launch flag (empty = vendor default)", tool)
		case "power_model":
			return fmt.Sprintf("The %s model of a chat with Power on (empty = the default, off = none)", tool)
		case "effort":
			levels := agentwire.Efforts(agentwire.Harness(tool), "")
			if len(levels) > 0 {
				return fmt.Sprintf("Default %s reasoning effort (%s)", tool, strings.Join(levels, "|"))
			}
			if HarnessEffortFreeText(tool) {
				return fmt.Sprintf("Default %s variant name (model-specific, empty = vendor default)", tool)
			}
			return fmt.Sprintf("%s has no effort flag; ignore", tool)
		}
		if strings.HasPrefix(rest, "env.") {
			return fmt.Sprintf("Env for the %s process: %s", tool, strings.TrimPrefix(rest, "env."))
		}
		if k, ok := strings.CutPrefix(rest, "compat.claude."); ok {
			return fmt.Sprintf("%s also reads the Claude %s", tool, k)
		}
		if strings.HasPrefix(rest, "bridge.resources.") {
			rkey := strings.TrimPrefix(rest, "bridge.resources.")
			if d, ok := bridgeResourceDescriptions()[rkey]; ok {
				return d
			}
			return fmt.Sprintf("Bridge resource %q for %s (inherit|false)", rkey, tool)
		}
	}
	return ""
}

// ResourceDefaultInherit is the built-in inherit default for a catalog key
// (matches harness catalogs; kept here to avoid import cycles).
func ResourceDefaultInherit(tool, key string) bool {
	// Defaults false:
	switch tool + "/" + key {
	case "claude/keybindings", "claude/status_line", "claude/hooks", "codex/hooks",
		"grok/marketplace",
		"opencode/config", "opencode2/config":
		return false
	}
	// Known keys default true; unknown false.
	for _, k := range KnownBridgeResources()[tool] {
		if k == key {
			return true
		}
	}
	return false
}

// ResourceMode gives the mode of a resource of the harness name: inherit,
// false, or own. A variant with no entry follows its base.
func (c *Config) ResourceMode(name, key string) string {
	base := c.HarnessBase(name)
	for _, n := range []string{name, base} {
		if m, ok := c.resourceEntry(n, key); ok {
			return m
		}
	}
	if ResourceDefaultInherit(base, key) {
		return "inherit"
	}
	return "false"
}

// HasResourceMode reports whether config.yaml holds a mode for the harness
// name itself.
func (c *Config) HasResourceMode(name, key string) bool {
	_, ok := c.resourceEntry(name, key)
	return ok
}

// resourceEntry gives the mode that config.yaml holds for the harness name.
func (c *Config) resourceEntry(name, key string) (string, bool) {
	if c == nil {
		return "", false
	}
	pin := c.Tools.Pin(name)
	if pin == nil || pin.Bridge == nil {
		return "", false
	}
	raw, ok := pin.Bridge.Resources[key]
	m, _ := NormalizeBridgeMode(raw)
	return m, ok
}

// PathEntries returns all known config paths with effective value and source.
// declared is optional set of dotted paths present in the YAML file.
func (c *Config) PathEntries(declared map[string]bool) []PathEntry {
	if c == nil {
		c = defaultConfig()
		c.applyDefaults()
	}
	if declared == nil {
		declared = map[string]bool{}
	}
	l := &pathEntryList{declared: declared}
	for _, k := range configKeys {
		value, def := k.show(c)
		l.add(k.name, value, def)
		if k.name == "decisions.samples" {
			l.addDecisionKinds(c)
		}
	}
	for _, tool := range c.Tools.Names() {
		l.addTool(c, tool)
	}
	return l.entries
}

// DeclaredPaths returns dotted paths present in config.yaml bytes (mapping keys only).
func DeclaredPaths(data []byte) (map[string]bool, error) {
	out := map[string]bool{}
	if len(bytes.TrimSpace(data)) == 0 {
		return out, nil
	}
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, err
	}
	// Document node → content[0] is the map
	n := &root
	if n.Kind == yaml.DocumentNode && len(n.Content) > 0 {
		n = n.Content[0]
	}
	walkYAMLPaths(n, "", out)
	return out, nil
}

// LoadWithDeclared loads config and the set of paths declared in the file.
func LoadWithDeclared() (*Config, map[string]bool, error) {
	if err := EnsureDirs(); err != nil {
		return nil, nil, err
	}
	cfg := defaultConfig()
	declared := map[string]bool{}
	data, err := os.ReadFile(ConfigPath())
	if err != nil {
		if os.IsNotExist(err) {
			cfg.applyDefaults()
			return cfg, declared, nil
		}
		return nil, nil, err
	}
	declared, err = DeclaredPaths(data)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path.Base(ConfigPath()), err)
	}
	if err := decodeConfig(data, cfg); err != nil {
		return nil, nil, err
	}
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, nil, err
	}
	return cfg, declared, nil
}

// SetPath sets a known dotted config key on c. Does not Save.
func (c *Config) SetPath(path, value string) error {
	if c == nil {
		return fmt.Errorf("nil config")
	}
	path = strings.TrimSpace(path)
	value = strings.TrimSpace(value)
	if path == "" {
		return fmt.Errorf("empty key")
	}
	if k := findKey(path); k != nil {
		return k.set(c, value)
	}
	if field, ok := strings.CutPrefix(path, "defaults.related."); ok {
		return fmt.Errorf("defaults.related.%s: unknown key", field)
	}
	if rest, ok := strings.CutPrefix(path, "decisions.kinds."); ok {
		return c.setDecisionKind(rest, value)
	}
	// tools.<name>.…
	parts := strings.Split(path, ".")
	if len(parts) >= 3 && parts[0] == "tools" {
		tool := parts[1]
		if !IsFirstClass(tool) && c.Tools.Pin(tool) == nil {
			return fmt.Errorf("unknown tool %q", tool)
		}
		rest := strings.Join(parts[2:], ".")
		return c.setToolKey(tool, rest, value)
	}
	return fmt.Errorf("unknown key %q (see trebi config show)", path)
}

// UnsetPath clears a dotted key. assistant.api_key also deletes the secret.
func (c *Config) UnsetPath(path string) error { return c.SetPath(path, "") }

// EntriesToTreeMap nests PathEntries for --tree / nested YAML/JSON.
func EntriesToTreeMap(entries []PathEntry) map[string]any {
	root := map[string]any{}
	for _, e := range entries {
		leaf := map[string]any{
			"value":   e.Value,
			"source":  e.Source,
			"default": e.Default,
		}
		if e.Description != "" {
			leaf["description"] = e.Description
		}
		setNested(root, strings.Split(e.Key, "."), leaf)
	}
	return root
}

// FilterPathEntries keeps entries matching any pattern. Non-glob patterns are
// prefix filters (tools.grok → tools.grok and tools.grok.*); globs use path.Match.
func FilterPathEntries(entries []PathEntry, patterns []string) ([]PathEntry, error) {
	if len(patterns) == 0 {
		return entries, nil
	}
	clean := make([]string, 0, len(patterns))
	for _, p := range patterns {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if isKeyGlob(p) {
			// path.Match validates the pattern even with an empty name.
			if _, err := path.Match(p, ""); err != nil {
				return nil, fmt.Errorf("invalid --key pattern %q: %w", p, err)
			}
		}
		clean = append(clean, p)
	}
	if len(clean) == 0 {
		return entries, nil
	}
	var out []PathEntry
	for _, e := range entries {
		for _, p := range clean {
			ok, err := matchConfigKey(p, e.Key)
			if err != nil {
				return nil, fmt.Errorf("invalid --key pattern %q: %w", p, err)
			}
			if ok {
				out = append(out, e)
				break
			}
		}
	}
	return out, nil
}

func (l *pathEntryList) add(path, value, def string) {
	src := PathSourceDefault
	if l.declared[path] {
		src = PathSourceFile
	}
	if value == "" {
		value = "-"
	}
	if def == "" {
		def = "-"
	}
	l.entries = append(l.entries, PathEntry{
		Key: path, Value: value, Source: src, Default: def,
		Description: PathKeyDescription(path),
	})
}

// addTool adds the tools.<tool> pin and bridge resource rows.
func (l *pathEntryList) addTool(cfg *Config, tool string) {
	prefix := "tools." + tool
	p := cfg.Tools.Pin(tool)
	auth, updates := "shared", "auto"
	ver, path := "", ""
	if p != nil {
		if p.Auth != "" {
			auth = p.Auth
		}
		if p.Updates != "" {
			updates = p.Updates
		}
		ver, path = p.Version, p.Path
	}
	kind := cfg.HarnessBase(tool)
	if kind != tool {
		l.add(prefix+".base", kind, "")
		l.add(prefix+".label", p.Label, "")
	}
	l.add(prefix+".enabled", strconv.FormatBool(cfg.HarnessEnabled(tool)), "false")
	l.add(prefix+".auth", auth, "shared")
	if kind == tool {
		l.add(prefix+".updates", updates, "auto")
		l.add(prefix+".version", ver, "")
		l.add(prefix+".path", path, "")
	}
	rt := ""
	if p != nil {
		rt = p.Runtime
	}
	l.add(prefix+".runtime", rt, "")
	l.add(prefix+".approval", cfg.HarnessApproval(tool), "auto")
	pauseAt := ""
	if p != nil {
		pauseAt = p.PauseAt
	}
	l.add(prefix+".pause_at", pauseAt, "")
	l.add(prefix+".backup", cfg.HarnessBackup(tool), "")

	model, power, effort := "", "", ""
	if p != nil {
		model, power, effort = p.Model, p.PowerModel, p.Effort
	}
	if HarnessSupportsModel(kind) {
		l.add(prefix+".model", model, "")
		l.add(prefix+".power_model", power, "")
	}
	if len(agentwire.Efforts(agentwire.Harness(kind), "")) > 0 || HarnessEffortFreeText(kind) {
		l.add(prefix+".effort", effort, "")
	}
	if p != nil {
		for _, k := range sortedKeys(p.Env) {
			l.add(prefix+".env."+k, p.Env[k], "")
		}
	}

	for _, k := range CompatKeys(tool) {
		def := strconv.FormatBool(k != "hooks")
		l.add(prefix+".compat.claude."+k, strconv.FormatBool(cfg.ClaudeCompat(tool, k)), def)
	}

	for _, key := range KnownBridgeResources()[tool] {
		rpath := prefix + ".bridge.resources." + key
		eff := cfg.ResourceMode(tool, key)
		if eff == "false" {
			eff = "off"
		}
		def := "off"
		if ResourceDefaultInherit(tool, key) {
			def = "inherit"
		}
		l.add(rpath, eff, def)
	}
}

// setRelated sets one defaults.related key. An empty value takes the
// default. The ranges of Validate apply.
func (c *Config) setRelated(field, value string) error {
	path := "defaults.related." + field
	v := strings.TrimSpace(value)
	d := c.Defaults.Related
	ints := map[string]*int{"max_lines": &d.MaxLines, "note_runes": &d.NoteRunes, "rare_min_docs": &d.RareMinDocs,
		"min_normal": &d.MinNormal, "max_terms": &d.MaxTerms}
	ratios := map[string]*float64{"rare_ratio": &d.RareRatio, "common_ratio": &d.CommonRatio}
	switch {
	case field == "enabled":
		d.Enabled = nil
		if v != "" {
			b, err := parseBoolish(path, v)
			if err != nil {
				return err
			}
			d.Enabled = &b
		}
	case field == "window":
		d.Window = v
	case ints[field] != nil:
		n, err := strconv.Atoi(cmp.Or(v, "0"))
		if err != nil {
			return fmt.Errorf("%s: want an integer", path)
		}
		*ints[field] = n
	case ratios[field] != nil:
		f, err := strconv.ParseFloat(cmp.Or(v, "0"), 64)
		if err != nil {
			return fmt.Errorf("%s: want a number above 0 and below 1", path)
		}
		*ratios[field] = f
	}
	ce := &ConfigError{}
	ce.checkRelated(d)
	for _, e := range ce.Errors {
		if e.Field == path {
			return fmt.Errorf("%s: %s", path, e.Msg)
		}
	}
	c.Defaults.Related = d
	return nil
}

// setToolKey handles tools.<tool>.<rest> keys on the tool pin.
func (c *Config) setToolKey(tool, rest, value string) error {
	pin := c.Tools.Pin(tool)
	if pin == nil {
		pin = &ToolPin{}
	}
	kind := c.HarnessBase(tool)
	variant := kind != tool
	switch rest {
	case "label":
		if !variant {
			return fmt.Errorf("tools.%s.label: a built-in harness has no label", tool)
		}
		pin.Label = strings.TrimSpace(value)
	case "updates", "version", "path":
		if variant {
			return fmt.Errorf("tools.%s.%s: a variant uses the program and the updates of %s", tool, rest, kind)
		}
		return c.setToolProgramKey(tool, pin, rest, value)
	case "auth":
		if value != "shared" && value != "separate" {
			return fmt.Errorf("tools.%s.auth: %q not in [shared, separate]", tool, value)
		}
		pin.Auth = value
	case "enabled":
		b, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("tools.%s.enabled: want true or false", tool)
		}
		pin.Enabled = &b
	case "runtime":
		v := strings.ToLower(strings.TrimSpace(value))
		if v != "" && v != "cli" && v != "tui" {
			return fmt.Errorf("tools.%s.runtime: want cli or tui", tool)
		}
		pin.Runtime = v
	case "approval":
		v := strings.ToLower(strings.TrimSpace(value))
		if v != "" && v != "ask" && v != "auto" {
			return fmt.Errorf("tools.%s.approval: want ask or auto", tool)
		}
		pin.Approval = v
	case "pause_at":
		v := strings.ToLower(strings.TrimSpace(value))
		if _, ok := parsePauseAt(v); !ok {
			return fmt.Errorf("tools.%s.pause_at: want off or a number from 1 to 100", tool)
		}
		pin.PauseAt = v
	case "backup":
		pin.Backup = strings.TrimSpace(value)
	case "model":
		if value != "" && !HarnessSupportsModel(kind) {
			return fmt.Errorf("tools.%s.model: %s takes no model flag", tool, tool)
		}
		pin.Model = value
	case "power_model":
		v := strings.TrimSpace(value)
		if strings.EqualFold(v, "off") {
			v = "off"
		}
		pin.PowerModel = v
	case "effort":
		if err := validateEffort(tool, kind, value); err != nil {
			return err
		}
		pin.Effort = value
	default:
		if strings.HasPrefix(rest, "env.") {
			return pin.setEnv(strings.TrimPrefix(rest, "env."), value)
		}
		if k, ok := strings.CutPrefix(rest, "compat.claude."); ok {
			if err := pin.setCompat(kind, k, value); err != nil {
				return err
			}
			c.Tools.SetPin(tool, pin)
			return nil
		}
		if !strings.HasPrefix(rest, "bridge.resources.") {
			return fmt.Errorf("unknown key tools.%s.%s", tool, rest)
		}
		key := strings.TrimPrefix(rest, "bridge.resources.")
		if err := pin.setBridgeResource(kind, key, value); err != nil {
			return err
		}
	}
	c.Tools.SetPin(tool, pin)
	return nil
}

// setToolProgramKey sets the updates, version, or path of a built-in tool.
func (c *Config) setToolProgramKey(tool string, pin *ToolPin, key, value string) error {
	switch key {
	case "updates":
		if value != "" && value != "auto" && value != "keep" {
			return fmt.Errorf("tools.%s.updates: %q not in [auto, keep]", tool, value)
		}
		pin.Updates = value
	case "version":
		pin.Version = value
	case "path":
		pin.Path = value
	}
	c.Tools.SetPin(tool, pin)
	return nil
}

// sortedKeys returns map keys in stable order (config rows read top to bottom).
func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// setCompat sets one Claude compat switch.
func (p *ToolPin) setCompat(tool, key, value string) error {
	if !slices.Contains(CompatKeys(tool), key) {
		return fmt.Errorf("unknown key tools.%s.compat.claude.%s", tool, key)
	}
	b, err := strconv.ParseBool(value)
	if err != nil {
		return fmt.Errorf("tools.%s.compat.claude.%s: want true or false", tool, key)
	}
	if p.Compat == nil {
		p.Compat = &HarnessCompat{}
	}
	if p.Compat.Claude == nil {
		p.Compat.Claude = map[string]bool{}
	}
	p.Compat.Claude[key] = b
	return nil
}

// setEnv sets or clears one harness-process environment variable.
func (p *ToolPin) setEnv(key, value string) error {
	if !ValidEnvKey(key) {
		return fmt.Errorf("invalid env key %q (want [A-Za-z_][A-Za-z0-9_]*)", key)
	}
	if value == "" || value == "-" {
		if p.Env != nil {
			delete(p.Env, key)
			if len(p.Env) == 0 {
				p.Env = nil
			}
		}
		return nil
	}
	if p.Env == nil {
		p.Env = map[string]string{}
	}
	p.Env[key] = value
	return nil
}

// validateEffort checks value against the tool's effort list (or free text).
func validateEffort(tool, kind, value string) error {
	if value == "" || value == "-" {
		return nil
	}
	if HarnessEffortFreeText(kind) {
		if strings.ContainsAny(value, " \t") {
			return fmt.Errorf("tools.%s.effort: %q has whitespace", tool, value)
		}
		return nil
	}
	levels := agentwire.Efforts(agentwire.Harness(kind), "")
	if len(levels) == 0 {
		return fmt.Errorf("tools.%s.effort: %s has no effort flag", tool, tool)
	}
	for _, l := range levels {
		if l == value {
			return nil
		}
	}
	return fmt.Errorf("tools.%s.effort: %q not in [%s]", tool, value, strings.Join(levels, ", "))
}

// setBridgeResource stores a normalized mode for a known resource key. An
// empty value removes the entry.
func (p *ToolPin) setBridgeResource(tool, key, value string) error {
	if !knownResource(tool, key) {
		return fmt.Errorf("tools.%s.bridge.resources.%s: unknown resource (known: %s)",
			tool, key, strings.Join(KnownBridgeResources()[tool], ", "))
	}
	if value == "" {
		if p.Bridge != nil {
			delete(p.Bridge.Resources, key)
		}
		return nil
	}
	norm, ok := NormalizeBridgeMode(value)
	if !ok {
		return fmt.Errorf("mode %q not in [true, false, inherit, link, off, none, own]", value)
	}
	if norm == "own" && !Ownable(tool, key) {
		return fmt.Errorf("tools.%s.bridge.resources.%s: own is only for a config file of a harness", tool, key)
	}
	if p.Bridge == nil {
		p.Bridge = &BridgeConfig{}
	}
	if p.Bridge.Resources == nil {
		p.Bridge.Resources = ResourceModeMap{}
	}
	p.Bridge.Resources[key] = norm
	return nil
}

// bridgeResourceDescriptions documents tools.<t>.bridge.resources.<key>.
func bridgeResourceDescriptions() map[string]string {
	return map[string]string{
		"plugins":           "User plugins tree → harness",
		"plugin_enablement": "enabledPlugins / plugin on-off prefs",
		"settings_prefs":    "User settings minus hooks → harness",
		"settings_local":    "Local settings overlay",
		"commands":          "User slash-commands → harness",
		"agents":            "User agent definitions → harness",
		"rules":             "User rules → harness",
		"hooks":             "User hooks → harness (default off)",
		"keybindings":       "User keybindings (default off)",
		"status_line":       "Status line config (default off)",
		"config_prefs":      "User config prefs (non-hook) → harness",
		"marketplace":       "Grok marketplace plugins (default off)",
		"prompts":           "Codex prompts/skills-like assets",
		"config":            "OpenCode full user config (default off)",
		"settings":          "Copilot settings → harness",
		"cli_config_prefs":  "Cursor CLI config prefs (non-hook) → harness",
		"themes":            "Pi themes → harness",
		"models":            "Pi model definitions → harness",
	}
}

func trimNonEmpty(ss []string) []string {
	out := make([]string, 0, len(ss))
	for _, s := range ss {
		s = strings.TrimSpace(s)
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// parseBoolish reads the switch value of key.
func parseBoolish(key, value string) (bool, error) {
	switch strings.ToLower(value) {
	case "true", "1", "yes", "on":
		return true, nil
	case "false", "0", "no", "off":
		return false, nil
	default:
		return false, fmt.Errorf("%s: %q not a boolean", key, value)
	}
}

// parseList reads the value of key as a JSON string array or a comma list.
// An empty value and "-" give nil; "[]" gives an empty list.
func parseList(key, value string) ([]string, error) {
	if clearOrValue(value) == "" {
		return nil, nil
	}
	if !strings.HasPrefix(value, "[") {
		return trimNonEmpty(strings.Split(value, ",")), nil
	}
	var out []string
	if err := json.Unmarshal([]byte(value), &out); err != nil {
		return nil, fmt.Errorf("%s: want JSON string array: %w", key, err)
	}
	return trimNonEmpty(out), nil
}

// clearOrValue maps empty or "-" to "" for optional string config keys.
func clearOrValue(value string) string {
	if value == "" || value == "-" {
		return ""
	}
	return value
}

func walkYAMLPaths(n *yaml.Node, prefix string, out map[string]bool) {
	if n == nil {
		return
	}
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i].Value
			path := k
			if prefix != "" {
				path = prefix + "." + k
			}
			out[path] = true
			walkYAMLPaths(n.Content[i+1], path, out)
		}
	}
}

func setNested(m map[string]any, parts []string, leaf any) {
	if len(parts) == 0 {
		return
	}
	if len(parts) == 1 {
		m[parts[0]] = leaf
		return
	}
	child, _ := m[parts[0]].(map[string]any)
	if child == nil {
		child = map[string]any{}
		m[parts[0]] = child
	}
	setNested(child, parts[1:], leaf)
}

// isKeyGlob reports whether p uses path.Match metacharacters.
func isKeyGlob(p string) bool {
	return strings.ContainsAny(p, "*?[")
}

// matchConfigKey matches a filter pattern against a dotted config key.
// Non-glob patterns match the key or any key under that path segment.
func matchConfigKey(pattern, key string) (bool, error) {
	if !isKeyGlob(pattern) {
		return key == pattern || strings.HasPrefix(key, pattern+"."), nil
	}
	return path.Match(pattern, key)
}
