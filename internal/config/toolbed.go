package config

import (
	"strings"
	"time"
)

// DefaultToolsCheckInterval is the cadence of the tool version check.
const DefaultToolsCheckInterval = 5 * time.Minute

// ToolbedConfig is the toolbed block: the run PATH mode and the cadence of
// the tool version check. The key is toolbed, because tools holds the
// harness pins.
type ToolbedConfig struct {
	// StrictPath true gives a run only the tools of its workspace. Nil and
	// false append the tools after the daemon PATH.
	StrictPath    *bool  `yaml:"strict_path,omitempty"`
	CheckInterval string `yaml:"check_interval,omitempty"`
}

// Strict reports whether a run gets the strict PATH.
func (c ToolbedConfig) Strict() bool { return c.StrictPath != nil && *c.StrictPath }

// CheckIntervalDuration is the cadence of the tool version check.
func (c ToolbedConfig) CheckIntervalDuration() time.Duration {
	return positiveDuration(c.CheckInterval, DefaultToolsCheckInterval)
}

func (e *ConfigError) checkToolbed(c ToolbedConfig) {
	if v := strings.TrimSpace(c.CheckInterval); v != "" {
		if d, err := time.ParseDuration(v); err != nil || d <= 0 {
			e.add("toolbed.check_interval", "want a positive duration, for example 5m")
		}
	}
}
