package config

import (
	"fmt"
	"strconv"
)

// UpdateConfig is the update block: how this copy of Trebi gets new versions.
type UpdateConfig struct {
	// Auto false stops the automatic install. Nil is on.
	Auto *bool `yaml:"auto,omitempty"`
}

// AutoOn reports whether Trebi installs a new version by itself.
func (u UpdateConfig) AutoOn() bool { return u.Auto == nil || *u.Auto }

// setUpdateKey handles update.* keys; handled=false when path is not one.
func (c *Config) setUpdateKey(path, value string) (handled bool, err error) {
	if path != "update.auto" {
		return false, nil
	}
	c.Update.Auto = nil
	if value == "" {
		return true, nil
	}
	on, err := parseBoolish(value)
	if err != nil {
		return true, fmt.Errorf("%s: %w", path, err)
	}
	// An older Trebi refuses an unknown key, so the file has it only when it is off.
	if !on {
		c.Update.Auto = &on
	}
	return true, nil
}

func (l *pathEntryList) addUpdate(cfg *Config) {
	l.add("update.auto", strconv.FormatBool(cfg.Update.AutoOn()), "true")
}
