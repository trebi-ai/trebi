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

// actionsJSON is the shown value of secrets.actions.
func (s SecretsConfig) actionsJSON() string {
	if len(s.Actions) == 0 {
		return ""
	}
	b, _ := json.Marshal(s.Actions) // a string map always marshals
	return string(b)
}

func (s *SecretsConfig) setActions(value string) error {
	if clearOrValue(value) == "" {
		s.Actions = nil
		return nil
	}
	var next SecretsConfig
	if err := json.Unmarshal([]byte(value), &next.Actions); err != nil {
		return fmt.Errorf(`secrets.actions: want a JSON object such as {"set":"ask"}: %w`, err)
	}
	var ce ConfigError
	if ce.checkSecrets(next); len(ce.Errors) > 0 {
		return fmt.Errorf("%s: %s", ce.Errors[0].Field, ce.Errors[0].Msg)
	}
	*s = next
	return nil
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
