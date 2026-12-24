package harness

import (
	"fmt"
	"slices"

	"github.com/trebi-ai/trebi/internal/config"
)

// The values of a preference. A nil value is a preference that the harness
// does not have.
const (
	PreferenceOn     = "on"
	PreferenceOff    = "off"
	PreferenceSame   = "same"   // a variant follows its base
	PreferenceAlways = "always" // Trebi cannot turn it off
)

// Preferences tells which parts of the user's own setup the runs of a harness
// use.
func Preferences(cfg *config.Config, name string) map[string]*string {
	base := cfg.HarnessBase(name)
	out := map[string]*string{}
	for _, pref := range preferenceNames() {
		out[pref] = nil
		if base == "omp" {
			always := PreferenceAlways // omp reads its settings itself
			out[pref] = &always
			continue
		}
		keys := preferences()[base][pref]
		if len(keys) == 0 {
			continue
		}
		v := PreferenceOff
		switch {
		case base != name && !slices.ContainsFunc(keys, func(k string) bool { return cfg.HasResourceMode(name, k) }):
			v = PreferenceSame
		case slices.ContainsFunc(keys, func(k string) bool { return cfg.ResourceMode(name, k) == "inherit" }):
			v = PreferenceOn
		}
		out[pref] = &v
	}
	return out
}

// PreferenceError is a refused preference. Field names it.
type PreferenceError struct{ Field, Message string }

func (e *PreferenceError) Error() string { return e.Message }

// preferences gives the bridge resources of each preference, by base harness.
func preferences() map[string]map[string][]string {
	opencode := map[string][]string{"prefs": {"config"}, "plugins": {"plugins"}}
	return map[string]map[string][]string{
		"claude": {
			"prefs": {"settings_prefs"}, "local": {"settings_local"}, "plugins": {"plugins", "plugin_enablement"},
			"hooks": {"hooks"}, "commands": {"commands", "agents", "rules"}, "status_line": {"status_line"},
		},
		"codex":     {"prefs": {"config_prefs"}, "hooks": {"hooks"}, "commands": {"prompts"}},
		"grok":      {"prefs": {"config_prefs"}, "plugins": {"plugins"}},
		"opencode":  opencode,
		"opencode2": opencode,
		"cursor":    {"commands": {"rules"}},
		"pi":        {"prefs": {"themes", "models"}, "commands": {"prompts"}},
	}
}

func preferenceNames() []string {
	return []string{"prefs", "local", "plugins", "hooks", "commands", "status_line"}
}

// preferenceMode gives the resources of a preference and the mode to store
// for value.
func preferenceMode(cfg *config.Config, name, pref, value string) (keys []string, mode string, err error) {
	refuse := func(format string, args ...any) ([]string, string, error) {
		return nil, "", &PreferenceError{Field: "preferences." + pref, Message: fmt.Sprintf(format, args...)}
	}
	base := cfg.HarnessBase(name)
	if !slices.Contains(preferenceNames(), pref) {
		return refuse("unknown preference %q", pref)
	}
	if keys = preferences()[base][pref]; len(keys) == 0 {
		return refuse("%s does not have this preference", Label(name))
	}
	switch value {
	case PreferenceOn:
		return keys, "inherit", nil
	case PreferenceOff:
		return keys, "false", nil
	case PreferenceSame:
		if base == name {
			return refuse("only a harness that you made can follow another harness")
		}
		return keys, "", nil
	}
	return refuse("the value of a preference is on, off, or same")
}
