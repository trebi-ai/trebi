package toolbed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	atb "github.com/trebi-ai/agent-toolbed"
	atbcli "github.com/trebi-ai/agent-toolbed/cli"
)

// hookStatus is the state of one hook target, as the library CLI gives it.
type hookStatus struct {
	Target string `json:"target"`
	File   string `json:"file"`
	State  string `json:"state"`
	Note   string `json:"note,omitempty"`
	Error  string `json:"error,omitempty"`
}

// Hook target states of the library.
const (
	hookInstalled = "installed"
	hookUntested  = "untested"
)

// hookTarget is the hook of one harness: its SessionStart entry.
type hookTarget interface {
	Name() string
	Status(ctx context.Context) (hookStatus, error)
	Add(ctx context.Context) (hookStatus, error)
	Remove(ctx context.Context) (hookStatus, error)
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
		case hookUntested:
			state = HooksUnavailable
		case hookInstalled:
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
		if st.State == hookUntested {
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

// cliHook runs the hook command of the library CLI in this process. The
// library keeps its hook targets internal, so the CLI is the public way.
type cliHook struct {
	svc     *Service
	harness string
}

func (s *Service) cliHooks() []hookTarget {
	return []hookTarget{&cliHook{svc: s, harness: "claude"}, &cliHook{svc: s, harness: "codex"}}
}

func (h *cliHook) Name() string { return h.harness }

func (h *cliHook) Status(ctx context.Context) (hookStatus, error) { return h.run(ctx, "status") }
func (h *cliHook) Add(ctx context.Context) (hookStatus, error)    { return h.run(ctx, "add") }
func (h *cliHook) Remove(ctx context.Context) (hookStatus, error) { return h.run(ctx, "remove") }

func (h *cliHook) run(ctx context.Context, op string) (hookStatus, error) {
	var stdout, stderr bytes.Buffer
	code := atbcli.Run(ctx, h.svc.cliOptions(&stdout, &stderr),
		[]string{atb.SelfCommand, "--json", "--yes", "hook", op, "--harness", h.harness})
	var rows []hookStatus
	if err := json.Unmarshal(stdout.Bytes(), &rows); err != nil || len(rows) != 1 {
		return hookStatus{}, fmt.Errorf("hook %s exit %d: %s", op, code, strings.TrimSpace(stderr.String()))
	}
	if rows[0].Error != "" {
		return rows[0], errors.New(rows[0].Error)
	}
	return rows[0], nil
}

// cliOptions are the options of the library CLI in the daemon: the toolbed
// home, the Trebi layer, and the env of the daemon with no read-only switch.
func (s *Service) cliOptions(stdout, stderr *bytes.Buffer) atbcli.Options {
	return atbcli.Options{
		Name: atb.SelfCommand, Home: s.home.Dir(), Build: s.opts.Build, Layers: s.layerFiles(), Self: s.self(),
		Stdin: strings.NewReader(""), Stdout: stdout, Stderr: stderr,
		Getenv: func(k string) string {
			if k == envReadOnly || k == envHome {
				return ""
			}
			return os.Getenv(k)
		},
	}
}
