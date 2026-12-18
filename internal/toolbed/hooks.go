package toolbed

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	atb "github.com/trebi-ai/agent-toolbed"
	tbh "github.com/trebi-ai/agent-toolbed/harness"
)

// hookTarget is the hook of one harness: its SessionStart entry.
type hookTarget interface {
	Name() string
	Status(ctx context.Context) (tbh.HookStatus, error)
	Add(ctx context.Context) (tbh.HookStatus, error)
	Remove(ctx context.Context) (tbh.HookStatus, error)
}

// HookState is the state of the toggle "Use these tools in Claude and Codex
// outside Trebi". It is the live state of the hooks, not a stored value.
type HookState struct {
	State        string        `json:"state"`
	Harnesses    []HarnessHook `json:"harnesses"`
	ShellCommand string        `json:"shell_command"`
}

// HarnessHook is the hook state of one harness.
type HarnessHook struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// Toggle states.
const (
	HooksOn          = "on"
	HooksOff         = "off"
	HooksPartial     = "partial"
	HooksUnavailable = "unavailable"
)

// Hooks gives the state of the harness hooks.
func (s *Service) Hooks(ctx context.Context) (HookState, error) {
	out := HookState{Harnesses: []HarnessHook{},
		ShellCommand: filepath.Join(s.home.Bin(), atb.SelfCommand) + " hook add --shell zsh"}
	on, usable := 0, 0
	for _, t := range s.hooks {
		st, err := t.Status(ctx)
		if err != nil {
			return HookState{}, fmt.Errorf("hook %s: %w", t.Name(), err)
		}
		state := HooksOff
		switch st.State {
		case tbh.HookUntested:
			state = HooksUnavailable
		case tbh.HookInstalled:
			state, on = HooksOn, on+1
		}
		if state != HooksUnavailable {
			usable++
		}
		out.Harnesses = append(out.Harnesses, HarnessHook{Name: t.Name(), State: state})
	}
	switch {
	case usable == 0:
		out.State = HooksUnavailable
	case on == 0:
		out.State = HooksOff
	case on == usable:
		out.State = HooksOn
	default:
		out.State = HooksPartial
	}
	return out, nil
}

// SetHooks adds or removes the hook of each harness that can take it. It
// never edits a shell file.
func (s *Service) SetHooks(ctx context.Context, on bool) (HookState, error) {
	var errs []error
	for _, t := range s.hooks {
		st, err := t.Status(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("hook %s: %w", t.Name(), err))
			continue
		}
		if st.State == tbh.HookUntested {
			continue
		}
		op := t.Remove
		if on {
			op = t.Add
		}
		if _, err := op(ctx); err != nil {
			errs = append(errs, fmt.Errorf("hook %s: %w", t.Name(), err))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return HookState{}, err
	}
	s.emit(ctx, "tool.updated", "tool", "")
	return s.Hooks(ctx)
}

// libHook runs the hook of one harness through the public harness package
// of the library.
type libHook struct {
	svc  *Service
	name tbh.ID
}

func (s *Service) libHooks() []hookTarget {
	return []hookTarget{&libHook{svc: s, name: tbh.Claude}, &libHook{svc: s, name: tbh.Codex}}
}

func (h *libHook) Name() string { return string(h.name) }

func (h *libHook) Status(ctx context.Context) (tbh.HookStatus, error) {
	return h.run(ctx, func(hk *tbh.Hooks, sel tbh.HookSelect) ([]tbh.HookStatus, error) {
		return hk.Status(ctx, sel)
	})
}

func (h *libHook) Add(ctx context.Context) (tbh.HookStatus, error) {
	return h.run(ctx, func(hk *tbh.Hooks, sel tbh.HookSelect) ([]tbh.HookStatus, error) {
		return hk.Add(ctx, sel)
	})
}

func (h *libHook) Remove(ctx context.Context) (tbh.HookStatus, error) {
	return h.run(ctx, func(hk *tbh.Hooks, sel tbh.HookSelect) ([]tbh.HookStatus, error) {
		return hk.Remove(ctx, sel)
	})
}

func (h *libHook) run(ctx context.Context, op func(*tbh.Hooks, tbh.HookSelect) ([]tbh.HookStatus, error)) (tbh.HookStatus, error) {
	b, err := atb.Open(ctx, atb.Options{
		Home: h.svc.home.Dir(), Layers: h.svc.layerFiles(), UserHome: userHome(), Path: h.svc.opts.Path,
		Getenv: func(k string) string {
			if k == envReadOnly || k == envHome {
				return ""
			}
			return os.Getenv(k)
		},
		Name: atb.SelfCommand, Self: h.svc.self(), Logger: h.svc.log,
	})
	if err != nil {
		return tbh.HookStatus{}, err
	}
	rows, err := op(b.Hooks(), tbh.HookSelect{Harnesses: []tbh.ID{h.name}})
	if err != nil {
		return tbh.HookStatus{}, err
	}
	if len(rows) != 1 {
		return tbh.HookStatus{}, fmt.Errorf("hook %s: got %d rows", h.name, len(rows))
	}
	if rows[0].Error != "" {
		return rows[0], errors.New(rows[0].Error)
	}
	return rows[0], nil
}
