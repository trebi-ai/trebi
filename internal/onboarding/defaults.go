package onboarding

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// DefaultWorkspaceName is the name of the folder that setup makes under the
// workspaces root.
const DefaultWorkspaceName = "Personal"

// adminError is an ErrInvalid with its own text.
type adminError string

func (e adminError) Error() string        { return string(e) }
func (e adminError) Is(target error) bool { return target == ErrInvalid }

// ErrAdminRequired reports that Personal must be made and no valid admin is given.
var ErrAdminRequired error = adminError("admin: give your email; you become the admin of Personal")

// Defaults is the result of ApplyDefaults.
type Defaults struct {
	Workspace *workspaces.Workspace `json:"workspace"`
	Harness   string                `json:"harness,omitempty"` // the harness that is on, or "" when 0 or 2+ are logged in
	Choose    bool                  `json:"choose"`            // true: the UI shows the AI screen
}

// HarnessSwitch is the harness side of the defaults.
type HarnessSwitch interface {
	// LoggedIn lists the harnesses with a working login.
	LoggedIn(ctx context.Context) ([]string, error)
	// TurnOn turns a harness on with the shared login. It is a no-op for a
	// harness that is already on.
	TurnOn(ctx context.Context, name string) error
}

// ApplyDefaults makes the defaults that need no screen: the Personal
// workspace, and the harness when exactly one is logged in. A second call
// makes nothing new. The admin address makes the first person of Personal,
// with the admin role. It is needed when Personal does not exist yet. When
// Personal exists, the person with that address gets the admin role.
func (s *Service) ApplyDefaults(ctx context.Context, ws *workspaces.Service, h HarnessSwitch, admin string) (Defaults, error) {
	var out Defaults
	st, err := s.Get(ctx)
	if err != nil {
		return out, err
	}
	if out.Workspace, err = s.defaultWorkspace(ctx, ws, st, admin); err != nil {
		return out, err
	}
	names, err := h.LoggedIn(ctx)
	if err != nil {
		return out, fmt.Errorf("list logged-in harnesses: %w", err)
	}
	out.Choose = len(names) != 1
	if out.Choose {
		return out, nil
	}
	if err := h.TurnOn(ctx, names[0]); err != nil {
		return out, fmt.Errorf("turn on %s: %w", names[0], err)
	}
	out.Harness = names[0]
	return out, nil
}

// defaultWorkspace returns the stored workspace, or makes it when the state
// has none or the user deleted it. The first person of a new workspace is
// the admin; the local part of the address is the name.
func (s *Service) defaultWorkspace(ctx context.Context, ws *workspaces.Service, st State, admin string) (*workspaces.Workspace, error) {
	if st.WorkspaceID != "" {
		w, err := ws.Get(ctx, st.WorkspaceID)
		if err == nil {
			return s.promoteAdmin(ctx, ws, w, admin)
		}
		if !errors.Is(err, sql.ErrNoRows) && !errors.Is(err, workspaces.ErrNotFound) {
			return nil, err
		}
	}
	if strings.TrimSpace(admin) == "" {
		return nil, ErrAdminRequired
	}
	w, err := ws.AddWith(ctx, workspaces.AddOpts{Name: DefaultWorkspaceName, Create: true, People: []audience.Person{audience.AdminPerson("", admin)}})
	if err != nil && w == nil {
		return nil, err
	}
	// A rebuild error leaves the workspace registered. Keep it and log.
	if err != nil {
		s.log.Warn("onboarding.workspace_index", "err", err)
	}
	if _, err := s.setWorkspace(ctx, w.ID); err != nil {
		return nil, err
	}
	return w, nil
}

// promoteAdmin gives the person with the admin address the admin role of w.
// A person that w does not hold joins as an admin; the local part of the
// address is the name.
func (s *Service) promoteAdmin(ctx context.Context, ws *workspaces.Service, w *workspaces.Workspace, admin string) (*workspaces.Workspace, error) {
	if strings.TrimSpace(admin) == "" {
		return w, nil
	}
	has := func(ids []string) bool {
		return slices.ContainsFunc(ids, func(id string) bool { return strings.EqualFold(strings.TrimSpace(id), strings.TrimSpace(admin)) })
	}
	for _, p := range w.People {
		if !has(p.IDs) {
			continue
		}
		if p.Admin() {
			return w, nil
		}
		role := audience.RoleAdmin
		if _, err := ws.UpdatePerson(ctx, w.ID, p.Name, workspaces.PersonPatch{Role: &role}); err != nil {
			return nil, err
		}
		return ws.Get(ctx, w.ID)
	}
	people := append(slices.Clone(w.People), audience.AdminPerson("", admin))
	if _, err := ws.Patch(ctx, w.ID, workspaces.Patch{People: &people}); err != nil {
		return nil, err
	}
	return ws.Get(ctx, w.ID)
}
