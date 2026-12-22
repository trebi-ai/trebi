package apps

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi/internal/apps/records"
)

// OnSpec is one entry of the on block: the events that the app gets, and the tool or the path of the service that takes them.
type OnSpec struct {
	Events []string `json:"events"`
	Call   string   `json:"call,omitempty"`
	Tool   string   `json:"tool,omitempty"`
}

// EventFrame is one event as an app gets it. It is thin: the app reads the record with the records of the other app.
type EventFrame struct {
	Seq    int64           `json:"seq"`
	Topic  string          `json:"topic"`
	Entity string          `json:"entity,omitempty"`
	ID     string          `json:"id,omitempty"`
	Action string          `json:"action,omitempty"`
	Attrs  json.RawMessage `json:"attrs,omitempty"`
	At     time.Time       `json:"at"`
}

const (
	maxOn          = 10
	eventRunFailed = "run.failed"
	eventCallLimit = time.Minute
)

var eventRE = regexp.MustCompile(`^app\.(\*|[a-z0-9][a-z0-9_-]*)\.(\*|[a-z0-9][a-z0-9_-]*)\.(\*|` +
	records.EmitCreated + `|` + records.EmitChanged + `|` + records.EmitRemoved + `)$`)

// checkOn checks the on block.
func (m Manifest) checkOn() []core.FieldError {
	var errs []core.FieldError
	if len(m.On) > maxOn {
		errs = append(errs, core.FieldError{Field: "manifest.on", Message: fmt.Sprintf("has %d entries; the limit is %d", len(m.On), maxOn)})
	}
	for i, o := range m.On {
		add := func(field, msg string) {
			errs = append(errs, core.FieldError{Field: fmt.Sprintf("manifest.on[%d].%s", i, field), Message: msg})
		}
		if len(o.Events) == 0 {
			add("events", "name at least one event")
		}
		for _, p := range o.Events {
			if p != eventRunFailed && !eventRE.MatchString(p) {
				add("events", fmt.Sprintf("%q must be %s or app.<app>.<type>.<action>, such as app.car-care.service.*", p, eventRunFailed))
			}
		}
		switch {
		case (o.Tool == "") == (o.Call == ""):
			add("tool", "give one of tool and call")
		case o.Tool != "" && !slices.ContainsFunc(m.Tools, func(t Tool) bool { return t.Name == o.Tool }):
			add("tool", fmt.Sprintf("the app has no tool %q", o.Tool))
		case o.Call != "" && !m.routed(o.Call):
			add("call", fmt.Sprintf("%q must be a path under one of service.routes", o.Call))
		}
	}
	return errs
}

// ownEvent reports whether the pattern reads only the records of the app name. That needs no approval.
func ownEvent(pattern, name string) bool { return strings.HasPrefix(pattern, "app."+name+".") }

// Patterns gives the events of the entry that the app name can get: its own records, and the events that a person allowed.
func (o OnSpec) Patterns(name string, granted []string) []string {
	return slices.DeleteFunc(slices.Clone(o.Events), func(p string) bool {
		return !ownEvent(p, name) && !slices.Contains(granted, p)
	})
}

// Matches reports whether one of the patterns names the event.
func (f EventFrame) Matches(patterns []string) bool {
	if f.Topic == eventRunFailed {
		return slices.Contains(patterns, eventRunFailed)
	}
	action, ok := strings.CutPrefix(f.Topic, "app.record_")
	var attrs struct{ App, Type string }
	if !ok || json.Unmarshal(f.Attrs, &attrs) != nil {
		return false
	}
	return slices.ContainsFunc(patterns, func(p string) bool {
		part := strings.Split(p, ".")
		return len(part) == 4 && (part[1] == "*" || part[1] == attrs.App) && (part[2] == "*" || part[2] == attrs.Type) &&
			(part[3] == "*" || part[3] == action)
	})
}

// eventLines is the line of the Inbox item for the events that an app wants to see. titles names the apps.
func eventLines(patterns []string, titles map[string]string) string {
	var see []string
	for _, p := range patterns {
		what := "runs that fail in this workspace"
		if p != eventRunFailed {
			name := strings.Split(p, ".")[1]
			what = "record changes of " + cmp.Or(titles[name], name)
			if name == "*" {
				what = "record changes of each app in this workspace"
			}
		}
		see = appendNew(see, what)
	}
	return lineEvents + strings.Join(see, "; ")
}

// DeliverEvents gives the frames to the tool or to the service of one on entry of a. A tool reads them as JSON on its input. Errors: ErrAppStopped, the errors of RunTool and of the service, and an error for a tool or a service that fails.
func (s *Service) DeliverEvents(ctx context.Context, backend backends, a App, on OnSpec, frames []EventFrame) error {
	switch {
	case s.sup != nil && s.sup.heldWorkspace(a):
		return errAppHeld
	case a.Stopped:
		return ErrAppStopped
	}
	body, err := json.Marshal(map[string]any{"events": frames})
	if err != nil {
		return err
	}
	if on.Tool != "" {
		res, err := s.RunTool(ctx, a.ArtifactID, on.Tool, Caller{Events: true}, bytes.NewReader(body))
		if err == nil && res.ExitCode != 0 {
			err = fmt.Errorf("the tool %s ended with code %d", on.Tool, res.ExitCode)
		}
		if err != nil {
			return err
		}
	} else {
		ctx, cancel := context.WithTimeout(ctx, eventCallLimit)
		defer cancel()
		header := http.Header{"X-Trebi-Events": {"1"}, "Content-Type": {"application/json"}}
		if err := a.post(ctx, backend, on.Call, header, body); err != nil {
			return err
		}
	}
	s.log.InfoContext(ctx, "app.events_delivered", "artifact_id", a.ArtifactID, "name", a.Name, "workspace", a.Workspace, "count", len(frames))
	return nil
}
