package config

import (
	"strings"
	"time"
)

const (
	DefaultRequestsExpireAfter = 168 * time.Hour
	DefaultRequestsRetain      = 720 * time.Hour
)

// RequestsConfig holds the timers of job requests to a person.
type RequestsConfig struct {
	ExpireAfter string `yaml:"expire_after,omitempty"` // duration; default 168h
	Retain      string `yaml:"retain,omitempty"`       // duration; default 720h
}

func positiveDuration(raw string, def time.Duration) time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(raw)); err == nil && d > 0 {
		return d
	}
	return def
}

// ExpireAfterDuration is how long a request waits for an answer.
func (r RequestsConfig) ExpireAfterDuration() time.Duration {
	return positiveDuration(r.ExpireAfter, DefaultRequestsExpireAfter)
}

// RetainDuration is how long a closed request keeps its report snapshot.
func (r RequestsConfig) RetainDuration() time.Duration {
	return positiveDuration(r.Retain, DefaultRequestsRetain)
}

func (e *ConfigError) checkRequests(r RequestsConfig) {
	for _, f := range []struct{ key, v string }{{"requests.expire_after", r.ExpireAfter}, {"requests.retain", r.Retain}} {
		if strings.TrimSpace(f.v) == "" {
			continue
		}
		if d, err := time.ParseDuration(strings.TrimSpace(f.v)); err != nil || d <= 0 {
			e.add(f.key, "want a positive duration, for example 168h")
		}
	}
}
