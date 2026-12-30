package config

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"gopkg.in/yaml.v3"
)

// AddMissing puts the settings of another machine in the config file. A value
// that the file sets stays, but for one that is the built-in default, because
// each save writes these too. A section that is not valid here stays out, and
// the error names it. It tells if the file changed.
func AddMissing(from map[string]any) (changed bool, err error) {
	cfg, err := Load()
	if err != nil {
		return false, err
	}
	here, err := cfg.tree()
	if err != nil {
		return false, err
	}
	builtin := defaultConfig()
	builtin.applyDefaults()
	defaults, err := builtin.tree()
	if err != nil {
		return false, err
	}
	var errs []error
	for _, key := range slices.Sorted(maps.Keys(from)) {
		next := maps.Clone(here)
		next[key] = addMissing(here[key], defaults[key], from[key])
		if reflect.DeepEqual(next[key], here[key]) {
			continue
		}
		data, err := yaml.Marshal(next)
		if err != nil {
			return false, err
		}
		trial := defaultConfig()
		if err := decodeConfig(data, trial); err != nil {
			errs = append(errs, fmt.Errorf("setting %s: %w", key, err))
			continue
		}
		trial.applyDefaults()
		if err := trial.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("setting %s: %w", key, err))
			continue
		}
		cfg, here, changed = trial, next, true
	}
	if changed {
		errs = append(errs, cfg.Save())
	}
	return changed, errors.Join(errs...)
}

func addMissing(here, builtin, from any) any {
	add, ok := from.(map[string]any)
	if !ok {
		if here == nil || reflect.DeepEqual(here, builtin) {
			return from
		}
		return here
	}
	have, ok := here.(map[string]any)
	if here != nil && !ok {
		return here
	}
	defaults, _ := builtin.(map[string]any)
	out := maps.Clone(have)
	if out == nil {
		out = map[string]any{}
	}
	for k, v := range add {
		out[k] = addMissing(have[k], defaults[k], v)
	}
	return out
}

// tree gives the config as the maps of its file.
func (c *Config) tree() (map[string]any, error) {
	data, err := yaml.Marshal(c)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	return out, yaml.Unmarshal(data, &out)
}
