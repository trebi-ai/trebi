package apps

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/signin"
	"github.com/trebi-ai/trebi/internal/store"
)

// SetOpenTo sets who can open an app. With everyone off and an empty list, only an admin opens it. Errors: artifacts.ErrNotFound; *artifacts.InvalidError on people[i] for a name that is not in the workspace.
func (s *Service) SetOpenTo(ctx context.Context, id string, to OpenTo) error {
	row, a, err := s.both(ctx, id)
	if err != nil {
		return err
	}
	people, err := s.viewers.peopleOf(ctx, row)
	if err != nil {
		return err
	}
	names := []string{}
	for i, raw := range to.People {
		p, ok := people.Lookup(strings.TrimSpace(raw))
		if !ok {
			return &artifacts.InvalidError{Fields: []artifacts.FieldError{{Field: fmt.Sprintf("people[%d]", i), Message: raw + " is not a person of the workspace of the app"}}}
		}
		if !slices.Contains(names, p.Name) {
			names = append(names, p.Name)
		}
	}
	to.People = names
	raw, err := json.Marshal(to)
	if err != nil {
		return err
	}
	return s.change(ctx, a, func(tx *sql.Tx, _ string) error {
		_, err := tx.ExecContext(ctx, `UPDATE apps SET open_to_json=? WHERE artifact_id=?`, string(raw), id)
		return err
	})
}

// SetGuestPassword sets the password of an app for guests, and ends the guest sessions of the app. An empty password makes one, and only then generated is not empty. Errors: artifacts.ErrNotFound, *artifacts.InvalidError on password.
func (s *Service) SetGuestPassword(ctx context.Context, id, password, by string) (generated string, err error) {
	if password == "" {
		if generated, err = artifacts.GeneratePassword(); err != nil {
			return "", err
		}
		password = generated
	} else if err := artifacts.CheckPasswordValue(password); err != nil {
		return "", err
	}
	hash, err := signin.HashPassword(password)
	if err != nil {
		return "", err
	}
	return generated, s.setGuest(ctx, id, guestPassword{Hash: hash, ChangedAt: time.Now().UTC().Format(time.RFC3339), ChangedBy: by})
}

// RemoveGuestPassword removes the password of an app, and ends the guest sessions of the app. Errors: artifacts.ErrNotFound.
func (s *Service) RemoveGuestPassword(ctx context.Context, id string) error {
	return s.setGuest(ctx, id, guestPassword{})
}

func (s *Service) setGuest(ctx context.Context, id string, guest guestPassword) error {
	_, a, err := s.both(ctx, id)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(guest)
	if err != nil {
		return err
	}
	return s.change(ctx, a, func(tx *sql.Tx, _ string) error {
		if _, err := tx.ExecContext(ctx, `UPDATE apps SET guest_password_json=? WHERE artifact_id=?`, string(raw), id); err != nil {
			return err
		}
		return signin.EndGuestsTx(ctx, tx, id)
	})
}

// ClosedTo gives the artifact ids of the apps that a person cannot open: an app of a workspace with no such person, or one that lists other people. It reads no manifest, so one bad app does not stop it.
func (s *Service) ClosedTo(ctx context.Context, person string) ([]string, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT artifact_id, workspace_id, open_to_json FROM apps ORDER BY artifact_id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var list []App
	for rows.Next() {
		var a App
		var openTo string
		if err := rows.Scan(&a.ArtifactID, &a.Workspace, &openTo); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(openTo), &a.OpenTo); err != nil {
			a.OpenTo = OpenTo{} // a value that does not parse opens for an admin only
		}
		list = append(list, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []string
	workspaces := map[string]audience.People{}
	for _, a := range list {
		people, ok := workspaces[a.Workspace]
		if !ok {
			if people, err = s.viewers.peopleOf(ctx, a); err != nil {
				return nil, err
			}
			workspaces[a.Workspace] = people
		}
		if p, ok := people.Lookup(person); !ok || !a.OpensFor(p) {
			out = append(out, a.ArtifactID)
		}
	}
	return out, nil
}

// guestView is the guest password as a view carries it.
func (a App) guestView() GuestPasswordView {
	return GuestPasswordView{Set: a.guest.Hash != "", ChangedAt: a.guest.ChangedAt}
}

// both reads the row and the artifact of an app. Errors: artifacts.ErrNotFound.
func (s *Service) both(ctx context.Context, id string) (App, artifacts.Artifact, error) {
	row, err := s.Get(ctx, id)
	if err != nil {
		return App{}, artifacts.Artifact{}, err
	}
	a, err := s.artifact(ctx, id)
	return row, a, err
}

// change writes a setting of the app of a. The artifact and the app carry the change: the frame is the event of the artifact, at its new revision. ts is the time of the change.
func (s *Service) change(ctx context.Context, a artifacts.Artifact, write func(tx *sql.Tx, ts string) error) error {
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		if err := write(tx, ts); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE artifacts SET revision=revision+1 WHERE id=?`, a.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE apps SET revision=revision+1, updated_at=? WHERE artifact_id=?`, ts, a.ID)
		return err
	}, store.BusEvent{Topic: "artifact.updated", Entity: "artifact", EntityID: a.ID, Action: "updated", Revision: a.Revision + 1,
		Attrs: map[string]any{"workspace": a.Workspace, "artifact_id": a.ID, "name": a.Name, "version": a.LatestVersion, "kind": string(a.Kind)}})
	return err
}
