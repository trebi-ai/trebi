package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	config "github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/store"
)

// Patch is a change to the settings of one harness. A nil field stays. An
// empty Model or Effort clears the value.
type Patch struct {
	Enabled  *bool   `json:"enabled,omitempty"`
	AuthMode *string `json:"auth_mode,omitempty"`
	Model    *string `json:"model,omitempty"`
	// PowerModel is the model of a chat with Power on. An empty value sets
	// the default, and "off" sets none.
	PowerModel *string `json:"power_model,omitempty"`
	Effort     *string `json:"effort,omitempty"`
	Approval   *string `json:"approval,omitempty"`
	Updates    *string `json:"updates,omitempty"`
	Version    *string `json:"version,omitempty"`
	// PauseAt is the usage percent that pauses the jobs of the harness
	// (1 to 100); 0 turns the pause off.
	PauseAt *int `json:"pause_at,omitempty"`
	// Backup is the harness that runs the jobs of this harness near a
	// limit. An empty value clears it.
	Backup *string `json:"backup,omitempty"`
	// Label is the display name of a variant.
	Label *string `json:"label,omitempty"`
	// Env changes the env: {KEY: {value, secret} | null}.
	Env map[string]*EnvChange `json:"env,omitempty"`
	// Service sets or changes the service of a variant, and null removes
	// it. Only a variant of a base that takes a service has one.
	Service ServiceChange `json:"service,omitempty"`
	// Compat is {"claude": {"agents": true, "hooks": false, ...}}.
	Compat map[string]map[string]bool `json:"compat,omitempty"`
	// Preferences are the parts of the user's own setup: {"hooks": "on"}.
	Preferences map[string]string `json:"preferences,omitempty"`
}

// ServiceChange is the service field of a patch. The zero value is an
// absent field: it changes nothing. JSON null removes the service, and an
// object sets it.
type ServiceChange json.RawMessage

// UnmarshalJSON stores an object that decodes, and stores JSON null as a
// removal.
func (c *ServiceChange) UnmarshalJSON(b []byte) error {
	if strings.TrimSpace(string(b)) == "null" {
		*c = ServiceChange("null")
		return nil
	}
	var in ServiceInput
	if err := json.Unmarshal(b, &in); err != nil {
		return fmt.Errorf("service: %w", err)
	}
	*c = ServiceChange(bytes.Clone(b))
	return nil
}

// MarshalJSON gives the field as it came.
func (c ServiceChange) MarshalJSON() ([]byte, error) {
	if len(c) == 0 {
		return []byte("null"), nil
	}
	return c, nil
}

// changed reports whether the field sets or removes the service.
func (c ServiceChange) changed() bool { return len(c) > 0 }

// removes reports whether the field is JSON null.
func (c ServiceChange) removes() bool { return strings.TrimSpace(string(c)) == "null" }

// input decodes the service object. An absent field and a removal give nil.
func (c ServiceChange) input() (*ServiceInput, error) {
	if !c.changed() || c.removes() {
		return nil, nil
	}
	var in ServiceInput
	if err := json.Unmarshal(c, &in); err != nil {
		return nil, fmt.Errorf("service: %w", err)
	}
	return &in, nil
}

// ErrDefaultOff refuses to turn off the default harness for new jobs.
var ErrDefaultOff = errors.New("choose another default harness first")

// ErrNoConfigField refuses a setting on a harness with no tools.<name> field.
var ErrNoConfigField = errors.New("this harness has no settings in config.yaml")

// ErrVariantProgram refuses an update setting on a variant: a variant runs
// the program of its base.
var ErrVariantProgram = errors.New("a variant uses the program of its base harness")

// backupError is a refused backup. Its text is for the user.
type backupError string

func (e backupError) Error() string { return string(e) }

func (backupError) Is(target error) bool { return target == ErrInvalid }

// checkBackup refuses a backup that is unknown, is the harness itself, or
// makes a loop.
func checkBackup(cfg *config.Config, name, backup string) error {
	if backup == "" {
		return nil
	}
	switch {
	case backup == name:
		return backupError(Label(name) + " cannot be its own backup.")
	case !slices.Contains(cfg.Tools.Names(), backup):
		return backupError("No harness named " + backup + ".")
	}
	var loop *config.BackupLoopError
	if _, err := cfg.BackupChain(name); errors.As(err, &loop) && loop.Path[len(loop.Path)-1] == name {
		msg := fmt.Sprintf("%s already uses %s as a backup", Label(backup), Label(name))
		if mid := loop.Path[2 : len(loop.Path)-1]; len(mid) > 0 {
			labels := make([]string, len(mid))
			for i, m := range mid {
				labels[i] = Label(m)
			}
			msg += ", through " + strings.Join(labels, ", ")
		}
		return backupError(msg + ". Choose another harness, or pause.")
	}
	return nil
}

// Apply writes p to config.yaml, applies the auth mode and the service, and
// publishes harness.updated. Turning a harness on runs a probe.
//
//nolint:gocyclo // one block for each field of the patch
func (s *Service) Apply(ctx context.Context, name string, p Patch) error {
	if !Known(name) {
		return fmt.Errorf("unknown harness %q", name)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	base := cfg.HarnessBase(name)
	if !config.IsFirstClass(base) {
		return ErrNoConfigField
	}
	if base != name && (p.Updates != nil || p.Version != nil) {
		return ErrVariantProgram
	}
	// Only a variant speaks to a service, and only on a base that takes one.
	if p.Service.changed() {
		if base == name {
			return fmt.Errorf("%w: only a harness that you made has a service", ErrUnsupported)
		}
		if !p.Service.removes() && config.ServiceSpeaks(base) == nil {
			return fmt.Errorf("%w: a variant of %s takes no service", ErrUnsupported, base)
		}
	}
	// The service is nil when the field is absent or is JSON null.
	service, err := p.Service.input()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	attrs := map[string]string{}
	set := func(key, value string) error {
		if err := cfg.SetPath("tools."+name+"."+key, value); err != nil {
			return err
		}
		attrs[key] = value
		return nil
	}
	if p.Label != nil {
		if base == name {
			return fmt.Errorf("%w: only a harness that you made has a label", ErrInvalid)
		}
		if err := set("label", strings.TrimSpace(*p.Label)); err != nil {
			return err
		}
	}
	if p.Enabled != nil {
		if !*p.Enabled && cfg.Defaults.Command == name {
			return ErrDefaultOff
		}
		if err := set("enabled", strconv.FormatBool(*p.Enabled)); err != nil {
			return err
		}
	}
	if p.Model != nil {
		if *p.Model != "" && !config.HarnessSupportsModel(base) {
			return fmt.Errorf("%s takes no model", name)
		}
		if err := set("model", *p.Model); err != nil {
			return err
		}
	}
	if p.PowerModel != nil {
		if err := set("power_model", *p.PowerModel); err != nil {
			return err
		}
	}
	if p.Effort != nil {
		if err := set("effort", *p.Effort); err != nil {
			return err
		}
	}
	if p.Approval != nil {
		if err := set("approval", *p.Approval); err != nil {
			return err
		}
	}
	if p.PauseAt != nil {
		v := "off"
		if *p.PauseAt != 0 {
			v = strconv.Itoa(*p.PauseAt)
		}
		if err := set("pause_at", v); err != nil {
			return fmt.Errorf("%w: pause_at must be 0 (off) or a number from 1 to 100", ErrInvalid)
		}
	}
	if p.Backup != nil {
		b := strings.TrimSpace(*p.Backup)
		if err := set("backup", b); err != nil {
			return err
		}
		if err := checkBackup(cfg, name, b); err != nil {
			return err
		}
	}
	if p.Updates != nil {
		if err := set("updates", *p.Updates); err != nil {
			return err
		}
	}
	if p.Version != nil {
		if err := set("version", *p.Version); err != nil {
			return err
		}
	}
	for vendor, keys := range p.Compat {
		if vendor != "claude" {
			return fmt.Errorf("compat: unknown vendor %q", vendor)
		}
		for k, v := range keys {
			if err := set("compat.claude."+k, strconv.FormatBool(v)); err != nil {
				return err
			}
		}
	}
	for pref, value := range p.Preferences {
		keys, mode, err := preferenceMode(cfg, name, pref, value)
		if err != nil {
			return err
		}
		for _, k := range keys {
			if err := set("bridge.resources."+k, mode); err != nil {
				return err
			}
		}
	}
	if p.AuthMode != nil && *p.AuthMode != AuthModeShared && *p.AuthMode != AuthModeSeparate {
		return fmt.Errorf("auth mode must be shared or separate")
	}
	// The service comes last: it writes its key secret after the other
	// fields passed.
	var drop []string
	var gone *config.HarnessService // the service that goes away
	if p.Service.changed() {
		pin := cfg.Tools.Pin(name)
		gone = pin.Service
		if drop, err = applyService(name, base, pin, service); err != nil {
			return err
		}
		attrs["service"] = ""
		if service != nil {
			attrs["service"] = pin.Service.ID
		}
	}
	if len(attrs) > 0 {
		if err := cfg.Save(); err != nil {
			return err
		}
	}
	s.dropSecrets(drop)
	if service == nil && gone != nil {
		dropServiceHome(name, base, gone)
	}
	if p.Service.changed() {
		if err := s.writeServiceModels(cfg, name); err != nil {
			s.log.Warn("write the files of the service", "harness", name, "error", err)
		}
	}
	if p.Env != nil {
		if err := s.SetEnv(ctx, name, p.Env); err != nil {
			return err
		}
	}
	// The patch sets the mode of the login. A service on codex or omp gives
	// the variant a login of its own: the visor builds its folder.
	mode := ""
	if p.AuthMode != nil {
		mode = *p.AuthMode
	}
	if service != nil && serviceNeedsOwnLogin(base) {
		mode = AuthModeSeparate
	}
	if mode != "" {
		if err := s.persistMode(ctx, name, mode); err != nil {
			return err
		}
	}
	if p.Updates != nil || p.Version != nil {
		mode, version := updatesFromConfig(cfg, name)
		if err := s.SetUpdates(ctx, name, string(mode), version); err != nil && !errors.Is(err, ErrNoVisor) {
			return err
		}
	}
	if p.AuthMode != nil || p.Env != nil || p.Service.changed() || (p.Enabled != nil && *p.Enabled) {
		// Probe publishes harness.updated when the auth state changes. The
		// variants of a base that turns on start to work too.
		probe := []string{name}
		if p.Enabled != nil && *p.Enabled {
			for v, b := range cfg.VariantBases() {
				if b == name {
					probe = append(probe, v)
				}
			}
		}
		for _, n := range probe {
			if _, err := s.Probe(ctx, n, SourceProbe); err != nil {
				s.log.Warn("probe after patch", "harness", n, "error", err)
			}
		}
	}
	if len(attrs) > 0 {
		return s.PublishUpdated(ctx, name, attrs)
	}
	return nil
}

// PublishUpdated appends harness.updated with attrs and the harness name.
func (s *Service) PublishUpdated(ctx context.Context, name string, attrs map[string]string) error {
	a := map[string]string{"harness": name}
	for k, v := range attrs {
		a[k] = v
	}
	_, err := s.st.Append(ctx, store.BusEvent{
		Topic: "harness.updated", Entity: "harness", EntityID: name, Action: "updated", Attrs: a,
	})
	return err
}
