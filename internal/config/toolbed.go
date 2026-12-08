package config

import (
	"fmt"
	"strconv"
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

// setToolbedKey handles toolbed.* keys; handled=false when path is not one.
func (c *Config) setToolbedKey(path, value string) (handled bool, err error) {
	switch path {
	case "toolbed.strict_path":
		b, err := parseBoolish(value)
		if err != nil {
			return true, fmt.Errorf("toolbed.strict_path: %w", err)
		}
		c.Toolbed.StrictPath = &b
		return true, nil
	case "toolbed.check_interval":
		v := strings.TrimSpace(value)
		if v != "" {
			if d, err := time.ParseDuration(v); err != nil || d <= 0 {
				return true, fmt.Errorf("%s: want a positive duration, for example 5m", path)
			}
		}
		c.Toolbed.CheckInterval = v
		return true, nil
	}
	return false, nil
}

func (l *pathEntryList) addToolbed(cfg *Config) {
	l.add("toolbed.strict_path", strconv.FormatBool(cfg.Toolbed.Strict()), "false")
	l.add("toolbed.check_interval", cfg.Toolbed.CheckIntervalDuration().String(), DefaultToolsCheckInterval.String())
}
