package config

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// SecretsConfig holds what agents may do with the secrets of the Trebi store.
type SecretsConfig struct {
	// Actions maps an action (list, set, update, delete, use) to on, ask, or off.
	Actions map[string]string `yaml:"actions,omitempty"`
}

// secretActionNames are the actions that the user can set.
func secretActionNames() []string { return []string{"delete", "list", "set", "update", "use"} }

func (e *ConfigError) checkSecrets(s SecretsConfig) {
	for _, k := range slices.Sorted(maps.Keys(s.Actions)) {
		if !slices.Contains(secretActionNames(), k) {
			e.add("secrets.actions", fmt.Sprintf("%q is not an action; use %s", k, strings.Join(secretActionNames(), ", ")))
		} else if v := s.Actions[k]; v != "on" && v != "ask" && v != "off" {
			e.add("secrets.actions", fmt.Sprintf("%s must be on, ask, or off", k))
		}
	}
}

// setSecretsKey handles secrets.* keys; handled=false when path is not one.
func (c *Config) setSecretsKey(path, value string) (handled bool, err error) {
	if path != "secrets.actions" {
		return false, nil
	}
	if clearOrValue(value) == "" {
		c.Secrets.Actions = nil
		return true, nil
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(value), &m); err != nil {
		return true, fmt.Errorf(`secrets.actions: want a JSON object such as {"set":"ask"}: %w`, err)
	}
	next := SecretsConfig{Actions: m}
	var ce ConfigError
	ce.checkSecrets(next)
	if len(ce.Errors) > 0 {
		return true, fmt.Errorf("%s: %s", ce.Errors[0].Field, ce.Errors[0].Msg)
	}
	c.Secrets = next
	return true, nil
}

func (l *pathEntryList) addSecrets(cfg *Config) {
	v := ""
	if len(cfg.Secrets.Actions) > 0 {
		b, _ := json.Marshal(cfg.Secrets.Actions) // a string map always marshals
		v = string(b)
	}
	l.add("secrets.actions", v, "")
}

// SecretActionStore reads and writes the action states of the Trebi store in
// config.yaml.
type SecretActionStore struct{}

// Actions returns the states that the user set. A fault reads as no states.
func (SecretActionStore) Actions() map[string]string {
	c, err := Load()
	if err != nil || c == nil {
		return nil
	}
	return maps.Clone(c.Secrets.Actions)
}

// SetActions replaces the states in config.yaml.
func (SecretActionStore) SetActions(m map[string]string) error {
	c, err := Load()
	if err != nil {
		return err
	}
	c.Secrets.Actions = maps.Clone(m)
	if len(m) == 0 {
		c.Secrets.Actions = nil
	}
	return c.Save()
}
