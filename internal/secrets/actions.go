package secrets

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors/manifest"
)

// Action is one thing that an agent can ask to do with the secrets of a source.
type Action string

// Actions. Resolve is always on. Reveal is never on.
const (
	ActionResolve Action = "resolve"
	ActionList    Action = "list"
	ActionSet     Action = "set"
	ActionUpdate  Action = "update"
	ActionDelete  Action = "delete"
	ActionUse     Action = "use"
	ActionReveal  Action = "reveal"
)

// Actions lists every action in display order.
func Actions() []Action {
	return []Action{ActionResolve, ActionList, ActionSet, ActionUpdate, ActionDelete, ActionUse, ActionReveal}
}

// Valid reports whether a is a known action.
func (a Action) Valid() bool {
	for _, x := range Actions() {
		if a == x {
			return true
		}
	}
	return false
}

// Fixed reports whether the user cannot change a.
func (a Action) Fixed() bool { return a == ActionResolve || a == ActionReveal }

// Default is the state of a when the user did not set one.
func (a Action) Default() manifest.OpState {
	switch a {
	case ActionResolve, ActionList:
		return manifest.OpOn
	case ActionDelete, ActionReveal:
		return manifest.OpOff
	}
	return manifest.OpAsk
}

// ActionView is one action of a source with its state.
type ActionView struct {
	Action  Action           `json:"action"`
	State   manifest.OpState `json:"state"`
	Default manifest.OpState `json:"default"`
	Fixed   bool             `json:"fixed"`
}

// ErrActionOff is the error that an ActionOffError unwraps to.
var ErrActionOff = errors.New("this action is off for this source")

// ActionOffError says that a source does not let agents do an action.
type ActionOffError struct {
	Source string
	Title  string
	Action Action
}

func (e *ActionOffError) Error() string {
	what := map[Action]string{
		ActionList:   "see the secret names",
		ActionSet:    "save new secrets",
		ActionUpdate: "change a secret",
		ActionDelete: "delete secrets",
		ActionUse:    "use secrets",
		ActionReveal: "read a value",
	}[e.Action]
	if what == "" {
		what = "do this"
	}
	msg := e.Title + " does not let agents " + what + "."
	if e.Action == ActionSet || e.Action == ActionUpdate {
		msg += " Ask the user, or call secret request."
	} else {
		msg += " Ask the user."
	}
	return msg
}

// Unwrap returns ErrActionOff.
func (e *ActionOffError) Unwrap() error { return ErrActionOff }

// Ask is what a secret request or an approval asks. It holds no value.
type Ask struct {
	Names       []string `json:"names"`
	Source      string   `json:"source,omitempty"`
	Folder      string   `json:"folder,omitempty"`
	Ref         string   `json:"ref,omitempty"`
	Field       string   `json:"field,omitempty"`
	Action      Action   `json:"action,omitempty"`
	Reason      string   `json:"reason,omitempty"`
	RemoveValue bool     `json:"remove_value,omitempty"`
}

// IsExec reports whether the ask is a request to use names in a command.
// An ask that binds an item has a ref.
func (a Ask) IsExec() bool {
	return a.Action == ActionUse && a.Ref == "" && len(a.Names) > 0
}

// Pending is an open request for a secret name.
type Pending struct {
	RequestID string    `json:"request_id"`
	Actor     string    `json:"actor"`
	RunID     string    `json:"run_id,omitempty"`
	At        time.Time `json:"at"`
}

// Outcome states of a write, and of an exec request.
const (
	OutcomeSaved    = "saved"
	OutcomePending  = "pending"
	OutcomeAllowed  = "allowed"
	OutcomeDeclined = "declined"
)

// Outcome is the result of a save or a delete. State is "pending" when the
// source asks the user first.
type Outcome struct {
	State     string
	RequestID string
	Binding   Binding
}

// ReasonPickFolders is the reason of a source that waits for a folder list.
const ReasonPickFolders = "pick folders"

var pendingIDRE = regexp.MustCompile(`^[A-Za-z0-9]{1,64}$`)

const pendingDirName = ".pending"

// PendingDir holds the values that wait for the user. List hides it.
func (d Dir) PendingDir() string { return filepath.Join(string(d), pendingDirName) }

func (d Dir) pendingPath(id string) (string, error) {
	if !pendingIDRE.MatchString(id) {
		return "", fmt.Errorf("bad request id %q", id)
	}
	return filepath.Join(d.PendingDir(), id), nil
}

// SetPending writes the value that waits for request id, mode 0600.
func (d Dir) SetPending(id, value string) error {
	p, err := d.pendingPath(id)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(d.PendingDir(), 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(value), 0o600)
}

// GetPending reads the value that waits for request id.
func (d Dir) GetPending(id string) (Secret, error) {
	p, err := d.pendingPath(id)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	return Secret(b), nil
}

// DeletePending removes the value of request id. A missing file is no error.
func (d Dir) DeletePending(id string) error {
	p, err := d.pendingPath(id)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// PendingIDs lists the request ids that have a pending value.
func (d Dir) PendingIDs() ([]string, error) {
	entries, err := os.ReadDir(d.PendingDir())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		if !e.IsDir() && pendingIDRE.MatchString(e.Name()) {
			ids = append(ids, e.Name())
		}
	}
	return ids, nil
}
