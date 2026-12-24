package artifacts

import (
	"context"
	"crypto/rand"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/oklog/ulid/v2"

	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/store"
)

const (
	sharePasswordPrefix = "spw_"
	sharePasswordSecret = "share_password_" // secret name prefix; secrets.OwnerOf marks it as managed
	sharePasswordMax    = 256
	sharePasswordName   = 60
)

// SharePassword is a password that many shares of this machine can use. A
// viewer who types it once opens each of these shares. It never holds the
// value: the value is in the secrets folder. UsedBy counts the shares that use it.
type SharePassword struct {
	ID              string    `json:"id"`
	Name            string    `json:"name"`
	UsedBy          int       `json:"used_by"`
	PasswordVersion int       `json:"password_version"`
	Revision        int64     `json:"revision"`
	ChangedAt       time.Time `json:"changed_at"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`

	cloudID string // the cloud row; empty until a share uses the password
}

// SharePasswordPatch changes a saved password. A nil field keeps its value.
type SharePasswordPatch struct {
	Name     *string
	Password *string
}

// SharePasswords keeps the saved passwords of the shares of this machine.
type SharePasswords struct {
	shares *Shares
	dir    secrets.Dir
	log    *slog.Logger
	mu     sync.Mutex // one writer of the rows and of the cloud ids
}

// NewSharePasswords builds the saved passwords. dir holds their values.
func NewSharePasswords(shares *Shares, dir secrets.Dir) *SharePasswords {
	return &SharePasswords{shares: shares, dir: dir, log: slog.Default().With("source", "share_passwords")}
}

const sharePasswordCols = `p.id, p.name, p.cloud_id, p.password_version, p.revision, p.changed_at, p.created_at, p.updated_at,
  (SELECT count(*) FROM artifact_shares h WHERE h.password_id = p.id AND h.access = 'saved')`

// List returns the saved passwords, sorted by name.
func (p *SharePasswords) List(ctx context.Context) ([]SharePassword, error) {
	rows, err := p.shares.st.DB().QueryContext(ctx, `SELECT `+sharePasswordCols+` FROM share_passwords p ORDER BY lower(p.name), p.id`)
	if err != nil {
		return nil, fmt.Errorf("list the saved passwords: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []SharePassword{}
	for rows.Next() {
		pw, err := scanSharePassword(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, pw)
	}
	return out, rows.Err()
}

// Get returns one saved password by id, else by name with no case.
func (p *SharePasswords) Get(ctx context.Context, ref string) (SharePassword, error) {
	db := p.shares.st.DB()
	pw, err := scanSharePassword(db.QueryRowContext(ctx, `SELECT `+sharePasswordCols+` FROM share_passwords p WHERE p.id = ?`, ref))
	if errors.Is(err, sql.ErrNoRows) {
		pw, err = scanSharePassword(db.QueryRowContext(ctx, `SELECT `+sharePasswordCols+` FROM share_passwords p WHERE lower(p.name) = lower(?)`, ref))
	}
	if errors.Is(err, sql.ErrNoRows) {
		return SharePassword{}, fmt.Errorf("%w: no saved password %q", ErrNotFound, ref)
	}
	return pw, err
}

// Add saves a password. An empty password makes Trebi generate one. Add does
// not call the cloud: the first share that uses the password makes its cloud row.
func (p *SharePasswords) Add(ctx context.Context, name, password string) (SharePassword, error) {
	name = strings.TrimSpace(name)
	if err := checkPasswordName(name); err != nil {
		return SharePassword{}, err
	}
	if password == "" {
		var err error
		if password, err = GeneratePassword(); err != nil {
			return SharePassword{}, err
		}
	} else if err := CheckPasswordValue(password); err != nil {
		return SharePassword{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.checkNameFree(ctx, name, ""); err != nil {
		return SharePassword{}, err
	}
	now := p.shares.now()
	pw := SharePassword{
		ID: sharePasswordPrefix + strings.ToLower(ulid.Make().String()), Name: name, PasswordVersion: 1, Revision: 1,
		ChangedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	if err := p.dir.Set(sharePasswordSecret+pw.ID, password); err != nil {
		return SharePassword{}, fmt.Errorf("save the saved password: %w", err)
	}
	_, err := p.shares.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO share_passwords (id, name, password_version, revision, changed_at, created_at, updated_at)
  VALUES (?,?,?,?,?,?,?)`, pw.ID, pw.Name, pw.PasswordVersion, pw.Revision, fmtTime(now), fmtTime(now), fmtTime(now))
		return err
	}, pw.event("created"))
	if err != nil {
		if derr := p.dir.Delete(sharePasswordSecret + pw.ID); derr != nil {
			p.log.Warn("saved password value left", "id", pw.ID, "err", derr)
		}
		return SharePassword{}, err
	}
	return pw, nil
}

// Change renames a saved password or sets a new value. A rename is local. A
// new value of a password that shares use goes to the cloud first, and ends
// the viewer sessions of these shares. A cloud failure keeps the old value.
// ifRevision 0 skips the revision check.
func (p *SharePasswords) Change(ctx context.Context, ref string, patch SharePasswordPatch, ifRevision int64) (SharePassword, error) {
	if err := patch.check(); err != nil {
		return SharePassword{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	pw, err := p.Get(ctx, ref)
	if err != nil {
		return SharePassword{}, err
	}
	if ifRevision > 0 && ifRevision != pw.Revision {
		return SharePassword{}, ErrConflict
	}
	if patch.Name != nil {
		if err := p.checkNameFree(ctx, *patch.Name, pw.ID); err != nil {
			return SharePassword{}, err
		}
		pw.Name = *patch.Name
	}
	now := p.shares.now()
	var rotated []cloudlink.SharePasswordShare
	if patch.Password != nil {
		if rotated, err = p.rotate(ctx, &pw, *patch.Password); err != nil {
			return SharePassword{}, err
		}
		pw.PasswordVersion++
		pw.ChangedAt = now
	}
	pw.Revision++
	pw.UpdatedAt = now
	targets, err := p.rotatedShares(ctx, pw.ID, rotated)
	if err != nil {
		return SharePassword{}, err
	}
	if err := p.saveChange(ctx, pw, targets, now); err != nil {
		return SharePassword{}, err
	}
	return pw, nil
}

// rotatedShare is one share row whose password version a change raised.
type rotatedShare struct {
	artifact Artifact
	share    *Share
	version  int
}

// Delete removes a saved password that no share uses. The cloud row goes first.
func (p *SharePasswords) Delete(ctx context.Context, ref string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	pw, err := p.Get(ctx, ref)
	if err != nil {
		return err
	}
	if pw.UsedBy > 0 {
		return ErrPasswordInUse
	}
	if pw.cloudID != "" {
		err := p.shares.cloud.DeleteSharePassword(ctx, pw.cloudID)
		var api *cloudlink.APIError
		switch {
		case err == nil, errors.Is(err, cloudlink.ErrNotLinked), errors.As(err, &api) && api.Status == 404:
		case errors.As(err, &api) && api.Code == cloudlink.CodeInUse:
			return ErrPasswordInUse
		default:
			return p.shares.cloudErr(err)
		}
	}
	pw.Revision++
	if _, err := p.shares.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM share_passwords WHERE id=?`, pw.ID)
		return err
	}, pw.event("deleted")); err != nil {
		return err
	}
	if err := p.dir.Delete(sharePasswordSecret + pw.ID); err != nil {
		p.log.Warn("saved password value left", "id", pw.ID, "err", err)
	}
	return nil
}

// Reveal returns the value of a saved password, for a person who copies it.
func (p *SharePasswords) Reveal(ctx context.Context, ref string) (secrets.Secret, error) {
	pw, err := p.Get(ctx, ref)
	if err != nil {
		return "", err
	}
	v, err := p.dir.Get(sharePasswordSecret + pw.ID)
	if err != nil {
		return "", fmt.Errorf("%w: the value of saved password %s is gone", ErrNotFound, pw.Name)
	}
	return v, nil
}

// ensureCloud returns the cloud id of saved password id. It makes the cloud
// row when there is none, or when the cloud does not know stale, the id that
// the caller sent.
func (p *SharePasswords) ensureCloud(ctx context.Context, id, stale string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pw, err := p.Get(ctx, id)
	if err != nil {
		return "", err
	}
	if pw.cloudID != "" && pw.cloudID != stale {
		return pw.cloudID, nil
	}
	v, err := p.dir.Get(sharePasswordSecret + pw.ID)
	if err != nil {
		return "", fmt.Errorf("%w: the value of saved password %s is gone", ErrNotFound, pw.Name)
	}
	rec, err := p.shares.cloud.CreateSharePassword(ctx, cloudlink.SharePasswordRequest{Password: string(v)})
	if err != nil {
		return "", err
	}
	// The cloud id is not part of the object, so the write has no event.
	if _, err := p.shares.st.DB().ExecContext(ctx, `UPDATE share_passwords SET cloud_id=? WHERE id=?`, rec.ID, pw.ID); err != nil {
		return "", err
	}
	return rec.ID, nil
}

// checkNameFree refuses a name that another saved password has.
func (p *SharePasswords) checkNameFree(ctx context.Context, name, self string) error {
	var n int
	err := p.shares.st.DB().QueryRowContext(ctx, `SELECT count(*) FROM share_passwords WHERE lower(name) = lower(?) AND id <> ?`, name, self).Scan(&n)
	if err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("%w: %s", ErrPasswordNameTaken, name)
	}
	return nil
}

func (pw SharePassword) event(action string) store.BusEvent {
	return store.BusEvent{
		Topic: "share_password." + action, Entity: "share_password", EntityID: pw.ID, Action: action, Revision: pw.Revision,
		Attrs: map[string]any{"name": pw.Name, "used_by": pw.UsedBy},
	}
}

//go:embed sharewords.txt
var shareWords string

// GeneratePassword returns four words of the Trebi word list and two digits,
// joined with dashes, such as plum-orbit-carpet-41. With at least 1024 words,
// it has more than 46 bits of chance.
func GeneratePassword() (string, error) {
	var words []string
	for _, line := range strings.Split(shareWords, "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			words = append(words, line)
		}
	}
	pick := func(n int) (int, error) {
		v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
		if err != nil {
			return 0, fmt.Errorf("generate a password: %w", err)
		}
		return int(v.Int64()), nil
	}
	parts := make([]string, 0, 5)
	for range 4 {
		i, err := pick(len(words))
		if err != nil {
			return "", err
		}
		parts = append(parts, words[i])
	}
	d, err := pick(100)
	if err != nil {
		return "", err
	}
	return strings.Join(append(parts, fmt.Sprintf("%02d", d)), "-"), nil
}

func scanSharePassword(row scanner) (SharePassword, error) {
	var pw SharePassword
	var changed, created, updated string
	if err := row.Scan(&pw.ID, &pw.Name, &pw.cloudID, &pw.PasswordVersion, &pw.Revision, &changed, &created, &updated, &pw.UsedBy); err != nil {
		return SharePassword{}, err
	}
	pw.ChangedAt, pw.CreatedAt, pw.UpdatedAt = parseTime(changed), parseTime(created), parseTime(updated)
	return pw, nil
}

// rotate writes the new value of pw and sends it to the cloud when shares use
// it. It returns the shares that the cloud changed. On a cloud error, the old
// value stays. A cloud that lost the row (for example after a link to another
// account) clears the cloud id; the next share that uses it makes a new row.
func (p *SharePasswords) rotate(ctx context.Context, pw *SharePassword, value string) ([]cloudlink.SharePasswordShare, error) {
	name := sharePasswordSecret + pw.ID
	old, err := p.dir.Get(name)
	if err != nil {
		return nil, fmt.Errorf("read the saved password: %w", err)
	}
	if err := p.dir.Set(name, value); err != nil {
		return nil, fmt.Errorf("save the saved password: %w", err)
	}
	if pw.cloudID == "" {
		return nil, nil
	}
	rec, err := p.shares.cloud.ChangeSharePassword(ctx, pw.cloudID, cloudlink.SharePasswordRequest{Password: value})
	var api *cloudlink.APIError
	switch {
	case err == nil:
		return rec.Shares, nil
	case errors.As(err, &api) && api.Status == 404:
		pw.cloudID = ""
		return nil, nil
	}
	if rerr := p.dir.Set(name, string(old)); rerr != nil {
		p.log.Error("restore the saved password", "id", pw.ID, "err", rerr)
	}
	return nil, p.shares.cloudErr(err)
}

// rotatedShares finds the rows of the shares that the cloud changed and that use the saved password.
func (p *SharePasswords) rotatedShares(ctx context.Context, id string, rotated []cloudlink.SharePasswordShare) ([]rotatedShare, error) {
	var out []rotatedShare
	for _, r := range rotated {
		var artifactID string
		err := p.shares.st.DB().QueryRowContext(ctx, `SELECT artifact_id FROM artifact_shares WHERE share_id=? AND password_id=?`,
			r.ID, id).Scan(&artifactID)
		if errors.Is(err, sql.ErrNoRows) {
			continue // a share that this machine no longer keeps
		}
		if err != nil {
			return nil, err
		}
		a, err := p.shares.svc.Get(ctx, artifactID)
		if err != nil {
			return nil, err
		}
		sh, err := p.shares.row(ctx, artifactID)
		if err != nil {
			return nil, err
		}
		out = append(out, rotatedShare{artifact: a, share: &sh, version: r.PasswordVersion})
	}
	return out, nil
}

func checkPasswordName(name string) error {
	if n := utf8.RuneCountInString(name); n == 0 || n > sharePasswordName {
		return invalid("name", "must have 1 to %d characters", sharePasswordName)
	}
	if strings.ContainsFunc(name, unicode.IsControl) {
		return invalid("name", "must not have control characters")
	}
	return nil
}

// CheckPasswordValue checks a password that a person chose. Errors: *InvalidError on password.
func CheckPasswordValue(v string) error {
	if n := utf8.RuneCountInString(v); n < MinSharePassword || n > sharePasswordMax {
		return invalid("password", "must have %d to %d characters", MinSharePassword, sharePasswordMax)
	}
	return nil
}

// check trims the new name and checks the patch.
func (pt SharePasswordPatch) check() error {
	if pt.Name != nil {
		*pt.Name = strings.TrimSpace(*pt.Name)
		if err := checkPasswordName(*pt.Name); err != nil {
			return err
		}
	}
	if pt.Password != nil {
		return CheckPasswordValue(*pt.Password)
	}
	return nil
}

// saveChange writes a changed saved password and the shares that its new value changed, with their events.
func (p *SharePasswords) saveChange(ctx context.Context, pw SharePassword, targets []rotatedShare, now time.Time) error {
	return p.shares.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE share_passwords SET name=?, cloud_id=?, password_version=?, revision=?, changed_at=?, updated_at=?
  WHERE id=?`, pw.Name, pw.cloudID, pw.PasswordVersion, pw.Revision, fmtTime(pw.ChangedAt), fmtTime(now), pw.ID); err != nil {
			return err
		}
		if _, err := store.AppendInTx(tx, pw.event("updated")); err != nil {
			return err
		}
		for _, t := range targets {
			if err := tx.QueryRowContext(ctx, `UPDATE artifact_shares SET password_version=?, revision=revision+1, updated_at=?
  WHERE share_id=? RETURNING revision`, t.version, fmtTime(now), t.share.ID).Scan(&t.share.Revision); err != nil {
				return err
			}
			t.share.PasswordVersion = t.version
			if _, err := store.AppendInTx(tx, p.shares.event("updated", t.artifact, *t.share)); err != nil {
				return err
			}
		}
		return nil
	})
}
