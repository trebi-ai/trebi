package config

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultDecisionsTimeout = 20 * time.Second
	DefaultArtifactsBytes   = 25 << 20
	DefaultArtifactsKeep    = 10
	DefaultArtifactsSnaps   = 2160 * time.Hour
)

// Decider values of decisions.decider.
var deciderValues = []string{"auto", "harness", "native", "off"} //nolint:gochecknoglobals // static value list, never mutated

var decisionKindRE = regexp.MustCompile(`^[a-z][a-z0-9_.]{0,63}$`)

// DecisionsConfig is the decisions block: which model answers the safety
// questions, for example on a reply from a new sender.
type DecisionsConfig struct {
	Decider string                  `yaml:"decider,omitempty"` // auto | harness | native | off
	Timeout string                  `yaml:"timeout,omitempty"`
	Model   string                  `yaml:"model,omitempty"`
	Samples int                     `yaml:"samples,omitempty"`
	Kinds   map[string]DecisionKind `yaml:"kinds,omitempty"`
}

// DecisionKind overrides the decider of one policy.
type DecisionKind struct {
	Decider   string  `yaml:"decider,omitempty"`
	Samples   int     `yaml:"samples,omitempty"`
	HoldBelow float64 `yaml:"hold_below,omitempty"`
}

// TimeoutDuration is the time limit of one decision.
func (d DecisionsConfig) TimeoutDuration() time.Duration {
	return positiveDuration(d.Timeout, DefaultDecisionsTimeout)
}

// ArtifactsConfig is the artifacts block.
type ArtifactsConfig struct {
	MaxBytes      int64  `yaml:"max_bytes,omitempty"`
	KeepVersions  int    `yaml:"keep_versions,omitempty"`
	KeepSnapshots string `yaml:"keep_snapshots,omitempty"`
}

// KeepSnapshotsDuration is how long an old data version of a dataset stays.
func (a ArtifactsConfig) KeepSnapshotsDuration() time.Duration {
	return positiveDuration(a.KeepSnapshots, DefaultArtifactsSnaps)
}

// deciderErr checks one decider value; empty is the default.
func deciderErr(key, v string) error {
	if v != "" && !slices.Contains(deciderValues, v) {
		return fmt.Errorf("%s: %q not in [%s]", key, v, strings.Join(deciderValues, ", "))
	}
	return nil
}

// durationErr checks one positive duration value; empty is the default.
func durationErr(key, v string) error { return positive("20s")(key, v) }

func (e *ConfigError) checkDecisions(d DecisionsConfig, a ArtifactsConfig) {
	errs := []error{deciderErr("decisions.decider", d.Decider), durationErr("decisions.timeout", d.Timeout),
		durationErr("artifacts.keep_snapshots", a.KeepSnapshots)}
	if d.Samples < 0 || d.Samples > 9 {
		e.add("decisions.samples", "must be 0 to 9")
	}
	for k, v := range d.Kinds {
		errs = append(errs, deciderErr("decisions.kinds."+k+".decider", v.Decider))
		if v.HoldBelow < 0 || v.HoldBelow > 1 {
			e.add("decisions.kinds."+k+".hold_below", "must be 0 to 1")
		}
	}
	for _, err := range errs {
		if err != nil {
			key, msg, _ := strings.Cut(err.Error(), ": ")
			e.add(key, msg)
		}
	}
	if a.MaxBytes < 0 {
		e.add("artifacts.max_bytes", "must be >= 0")
	}
	if a.KeepVersions < 0 {
		e.add("artifacts.keep_versions", "must be >= 0")
	}
}

// setDecisionKind sets decisions.kinds.<kind>.<field>. The kind name has
// dots, so the field is the last part.
func (c *Config) setDecisionKind(rest, v string) error {
	i := strings.LastIndex(rest, ".")
	if i < 0 || !decisionKindRE.MatchString(rest[:i]) {
		return fmt.Errorf("decisions.kinds.%s: want decisions.kinds.<kind>.<decider|samples|hold_below>", rest)
	}
	kind, field := rest[:i], rest[i+1:]
	k := c.Decisions.Kinds[kind]
	if err := k.set("decisions.kinds."+rest, field, v); err != nil {
		return err
	}
	if c.Decisions.Kinds == nil {
		c.Decisions.Kinds = map[string]DecisionKind{}
	}
	if k == (DecisionKind{}) {
		delete(c.Decisions.Kinds, kind)
	} else {
		c.Decisions.Kinds[kind] = k
	}
	return nil
}

func (k *DecisionKind) set(key, field, v string) error {
	switch field {
	case "decider":
		k.Decider = v
		return deciderErr(key, v)
	case "samples":
		n, err := strconv.Atoi(cmp.Or(v, "0"))
		if err != nil || n < 0 || n > 9 {
			return fmt.Errorf("%s: want 0 to 9", key)
		}
		k.Samples = n
	case "hold_below":
		f, err := strconv.ParseFloat(cmp.Or(v, "0"), 64)
		if err != nil || f < 0 || f > 1 {
			return fmt.Errorf("%s: want 0 to 1", key)
		}
		k.HoldBelow = f
	default:
		return fmt.Errorf("%s: unknown field %s", key, field)
	}
	return nil
}

func (l *pathEntryList) addDecisionKinds(cfg *Config) {
	for _, k := range slices.Sorted(maps.Keys(cfg.Decisions.Kinds)) {
		v := cfg.Decisions.Kinds[k]
		l.add("decisions.kinds."+k+".decider", v.Decider, "")
		l.add("decisions.kinds."+k+".samples", strconv.Itoa(v.Samples), "")
		l.add("decisions.kinds."+k+".hold_below", strconv.FormatFloat(v.HoldBelow, 'f', -1, 64), "")
	}
}
