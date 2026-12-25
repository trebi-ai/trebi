package config

import "cmp"

// UpdateConfig is the update block: how this copy of Trebi gets new versions.
type UpdateConfig struct {
	// Auto false stops the automatic install. Nil is on.
	Auto *bool `yaml:"auto,omitempty"`
}

// AutoOn reports whether Trebi installs a new version by itself.
func (u UpdateConfig) AutoOn() bool { return u.Auto == nil || *u.Auto }

// setAuto sets update.auto. An older Trebi refuses an unknown key, so the file has it only when it is off.
func (u *UpdateConfig) setAuto(value string) error {
	u.Auto = nil
	on, err := parseBoolish("update.auto", cmp.Or(value, "true"))
	if err == nil && !on {
		u.Auto = &on
	}
	return err
}
