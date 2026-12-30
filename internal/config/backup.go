package config

import (
	"cmp"
	"time"
)

// DefaultBackupAt is the time of day of the backup.
const DefaultBackupAt = "03:00"

const (
	clockLayout = "15:04"
	clockWant   = "want a time of day, for example 03:00"
)

// BackupConfig is the nightly backup to Trebi Cloud.
type BackupConfig struct {
	Enabled *bool  `yaml:"enabled,omitempty"` // default false
	At      string `yaml:"at,omitempty"`      // local time of day; default 03:00
}

// On reports whether the user turned the backup on.
func (b BackupConfig) On() bool { return b.Enabled != nil && *b.Enabled }

// Clock gives the hour and the minute of the backup.
func (b BackupConfig) Clock() (hour, minute int) {
	at, err := time.Parse(clockLayout, cmp.Or(b.At, DefaultBackupAt))
	if err != nil {
		at, _ = time.Parse(clockLayout, DefaultBackupAt) // a constant
	}
	return at.Hour(), at.Minute()
}

func (e *ConfigError) checkBackup(b BackupConfig) {
	if _, err := time.Parse(clockLayout, b.At); err != nil && b.At != "" {
		e.add("backup.at", clockWant)
	}
}
