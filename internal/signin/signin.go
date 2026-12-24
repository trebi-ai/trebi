// Package signin keeps the passwords of the people and the browsers that are
// signed in to the apps of this machine. A person is one name on the machine,
// with no regard for case.
package signin

import (
	"cmp"
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/store"
)

const (
	keptLife    = 30 * 24 * time.Hour
	browserLife = 12 * time.Hour // a browser that does not keep the sign-in
	seenEvery   = time.Hour

	// The limits of the tries in tryWindow: for one client and one name, and for one client.
	tryWindow   = 15 * time.Minute
	triesOne    = 10
	triesClient = 50
	// hashChecks is the number of password checks that run at the same time.
	hashChecks = 2

	hashName   = "pbkdf2-sha256"
	hashRounds = 600_000
	// noHash matches no password. A check against it costs the same time as a real one.
	noHash = hashName + "$600000$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

	timeFormat = time.RFC3339
	// topic is the bus event of a change of a sign-in.
	topic = "sign_in.updated"
)

// Errors of the sign-in.
var (
	ErrPersonUnknown = errors.New("no workspace has this person")
	ErrWrongPassword = errors.New("this password is not correct")
	ErrNoSession     = errors.New("no signed-in browser")
)

// peopleFinder says whether a workspace holds a person. *workspaces.Service implements it.
type peopleFinder interface {
	PersonKnown(ctx context.Context, name string) (known bool, err error)
}

// Session is a signed-in browser. A guest session has an ArtifactID and no Person.
type Session struct {
	ID         string    `json:"id"`
	Person     string    `json:"-"` // lower case
	ArtifactID string    `json:"-"`
	Browser    string    `json:"browser"`
	Kept       bool      `json:"kept"`
	CreatedAt  time.Time `json:"created_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// PasswordState says whether a password is set, and who set or removed it last.
type PasswordState struct {
	Set       bool   `json:"set"`
	ChangedAt string `json:"changed_at,omitempty"`
	ChangedBy string `json:"changed_by,omitempty"`
}

// State is the sign-in of one person.
type State struct {
	Person   string        `json:"person"`
	Password PasswordState `json:"password"`
	Browsers []Session     `json:"browsers"`
}

// Try is one try to sign in.
type Try struct {
	Client   string // the login of the private network, or empty
	Person   string
	Password string
	Browser  string
	Keep     bool
	Guest    *GuestTry // set: the password is of an app
}

// GuestTry is the app of a guest, with the hash of its password.
type GuestTry struct{ ArtifactID, Hash string }

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Service owns the person_passwords and browser_sessions tables.
type Service struct {
	st      *store.Store
	people  peopleFinder
	log     *slog.Logger
	now     func() time.Time
	limits  artifacts.Limiter
	hashing chan struct{}
}

// New makes the sign-in service.
func New(st *store.Store, people peopleFinder, log *slog.Logger) *Service {
	return &Service{st: st, people: people, log: log.With("source", "signin"), now: time.Now,
		hashing: make(chan struct{}, hashChecks)}
}

// State gives the password state and the signed-in browsers of person. Errors: ErrPersonUnknown.
func (s *Service) State(ctx context.Context, person string) (State, error) {
	if err := s.known(ctx, person); err != nil {
		return State{}, err
	}
	key := strings.ToLower(person)
	out := State{Person: person, Browsers: []Session{}}
	var hash string
	err := s.st.DB().QueryRowContext(ctx, `SELECT hash, changed_at, changed_by FROM person_passwords WHERE person = ?`, key).
		Scan(&hash, &out.Password.ChangedAt, &out.Password.ChangedBy)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return State{}, fmt.Errorf("password of %s: %w", person, err)
	}
	out.Password.Set = hash != ""
	rows, err := s.st.DB().QueryContext(ctx, sessionSelect+` WHERE person = ? AND expires_at > ? ORDER BY last_seen_at DESC, id DESC`,
		key, s.stamp())
	if err != nil {
		return State{}, fmt.Errorf("browsers of %s: %w", person, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		sess, err := scanSession(rows.Scan)
		if err != nil {
			return State{}, err
		}
		out.Browsers = append(out.Browsers, sess)
	}
	return out, rows.Err()
}

// WithPassword gives the names of names that have a password, in their order.
func (s *Service) WithPassword(ctx context.Context, names []string) ([]string, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT person FROM person_passwords WHERE hash != ''`)
	if err != nil {
		return nil, fmt.Errorf("list the passwords: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var set []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		set = append(set, name)
	}
	var out []string
	for _, n := range names {
		if slices.Contains(set, strings.ToLower(n)) {
			out = append(out, n)
		}
	}
	return out, rows.Err()
}

// SetPassword stores the password of person and ends all sessions of the
// person. An empty password makes one, and only then generated is not empty.
// Errors: ErrPersonUnknown, *artifacts.InvalidError on password.
func (s *Service) SetPassword(ctx context.Context, person, password, by string) (generated string, err error) {
	if err := s.known(ctx, person); err != nil {
		return "", err
	}
	if password == "" {
		if generated, err = artifacts.GeneratePassword(); err != nil {
			return "", err
		}
		password = generated
	} else if err := artifacts.CheckPasswordValue(password); err != nil {
		return "", err
	}
	hash, err := HashPassword(password)
	if err != nil {
		return "", err
	}
	key := strings.ToLower(person)
	err = s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		var revision int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO person_passwords (person, hash, changed_at, changed_by, revision) VALUES (?,?,?,?,1)
  ON CONFLICT (person) DO UPDATE SET hash = excluded.hash, changed_at = excluded.changed_at, changed_by = excluded.changed_by,
  revision = person_passwords.revision + 1 RETURNING revision`, key, hash, s.stamp(), by).Scan(&revision); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM browser_sessions WHERE person = ?`, key); err != nil {
			return err
		}
		_, err := store.AppendInTx(tx, event(key, "password_set", revision))
		return err
	})
	if err != nil {
		return "", fmt.Errorf("set the password of %s: %w", person, err)
	}
	return generated, nil
}

// RemovePassword removes the password of person and ends all sessions of the person. Errors: ErrPersonUnknown.
func (s *Service) RemovePassword(ctx context.Context, person string) error {
	if err := s.known(ctx, person); err != nil {
		return err
	}
	return s.remove(ctx, strings.ToLower(person))
}

// PeopleRemoved removes the password and the sessions of each name that no
// workspace holds. A name stays when a workspace file does not load.
func (s *Service) PeopleRemoved(ctx context.Context, names []string) error {
	var errs []error
	for _, name := range names {
		known, err := s.people.PersonKnown(ctx, name)
		if err != nil {
			s.log.WarnContext(ctx, "password kept", "person", name, "err", err)
			continue
		}
		if !known {
			errs = append(errs, s.remove(ctx, strings.ToLower(name)))
		}
	}
	return errors.Join(errs...)
}

// SignIn checks the password of a person, or of an app when t.Guest is set,
// and makes a session. It also deletes the expired sessions. Errors:
// ErrWrongPassword, also for an unknown person and for no password;
// *artifacts.RateLimitError.
func (s *Service) SignIn(ctx context.Context, t Try) (string, Session, error) {
	key, hash, err := s.check(ctx, t)
	if err != nil {
		return "", Session{}, err
	}
	token := make([]byte, 32)
	_, _ = rand.Read(token) // crypto/rand.Read never fails
	secret := base64.RawURLEncoding.EncodeToString(token)
	now, life := s.now().UTC().Truncate(time.Second), browserLife
	if t.Keep {
		life = keptLife
	}
	sess := Session{ID: "brs_" + strings.ToLower(ulid.Make().String()), Person: key, Browser: t.Browser, Kept: t.Keep,
		CreatedAt: now, LastSeenAt: now, ExpiresAt: now.Add(life)}
	if t.Guest != nil {
		sess.ArtifactID = t.Guest.ArtifactID
	}
	err = s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		// A password can change during the check. Then this try is for the old one.
		current, err := s.storedHash(ctx, tx, key, t.Guest)
		if err != nil {
			return err
		}
		if current != hash {
			return ErrWrongPassword
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM browser_sessions WHERE expires_at <= ?`, s.stamp()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO browser_sessions (id, token_sha256, person, artifact_id, browser, kept, created_at, last_seen_at, expires_at)
  VALUES (?,?,?,?,?,?,?,?,?)`, sess.ID, tokenSum(secret), sess.Person, store.NullStr(sess.ArtifactID), sess.Browser, sess.Kept,
			sess.CreatedAt.Format(timeFormat), sess.LastSeenAt.Format(timeFormat), sess.ExpiresAt.Format(timeFormat)); err != nil {
			return err
		}
		if key == "" {
			return nil
		}
		_, err = store.AppendInTx(tx, event(key, "signed_in", 0))
		return err
	})
	if err != nil {
		return "", Session{}, fmt.Errorf("sign in: %w", err)
	}
	return secret, sess, nil
}

// Session finds the session of token that did not expire. It writes the time of the use at most once an hour. Errors: ErrNoSession.
func (s *Service) Session(ctx context.Context, token string) (Session, error) {
	if token == "" {
		return Session{}, ErrNoSession
	}
	x, err := scanSession(s.st.DB().QueryRowContext(ctx, sessionSelect+` WHERE token_sha256 = ? AND expires_at > ?`,
		tokenSum(token), s.stamp()).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrNoSession
	}
	if err != nil {
		return Session{}, fmt.Errorf("read a session: %w", err)
	}
	if now := s.now().UTC(); now.Sub(x.LastSeenAt) >= seenEvery {
		if _, err := s.st.DB().ExecContext(ctx, `UPDATE browser_sessions SET last_seen_at = ? WHERE id = ?`, s.stamp(), x.ID); err != nil {
			s.log.WarnContext(ctx, "session last seen", "err", err)
		} else {
			x.LastSeenAt = now.Truncate(time.Second)
		}
	}
	return x, nil
}

// SignOut ends the session id of person, or all sessions of person when id is empty. Errors: ErrPersonUnknown, ErrNoSession.
func (s *Service) SignOut(ctx context.Context, person, id string) error {
	if err := s.known(ctx, person); err != nil {
		return err
	}
	key := strings.ToLower(person)
	err := s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		query, args := `DELETE FROM browser_sessions WHERE person = ?`, []any{key}
		if id != "" {
			query, args = query+` AND id = ?`, append(args, id)
		}
		res, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			if id != "" {
				return ErrNoSession
			}
			return nil
		}
		_, err = store.AppendInTx(tx, event(key, "signed_out", 0))
		return err
	})
	if err != nil {
		return fmt.Errorf("sign out %s: %w", person, err)
	}
	return nil
}

// EndToken ends the session of token, when there is one.
func (s *Service) EndToken(ctx context.Context, token string) error {
	err := s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		var person string
		err := tx.QueryRowContext(ctx, `DELETE FROM browser_sessions WHERE token_sha256 = ? RETURNING person`, tokenSum(token)).Scan(&person)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && person == "") {
			return nil
		}
		if err != nil {
			return err
		}
		_, err = store.AppendInTx(tx, event(person, "signed_out", 0))
		return err
	})
	if err != nil {
		return fmt.Errorf("sign out: %w", err)
	}
	return nil
}

// known gives ErrPersonUnknown for a name that no workspace holds. A workspace file that does not load holds no name here.
func (s *Service) known(ctx context.Context, person string) error {
	ok, err := s.people.PersonKnown(ctx, person)
	if err != nil && !errors.Is(err, audience.ErrPeopleUnread) {
		return fmt.Errorf("person %s: %w", person, err)
	}
	if !ok {
		return fmt.Errorf("%q: %w", person, ErrPersonUnknown)
	}
	return nil
}

func (s *Service) remove(ctx context.Context, key string) error {
	err := s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		var revision int64
		err := tx.QueryRowContext(ctx, `UPDATE person_passwords SET hash = '', changed_at = ?, changed_by = '', revision = revision + 1
  WHERE person = ? AND hash != '' RETURNING revision`, s.stamp(), key).Scan(&revision)
		had := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM browser_sessions WHERE person = ?`, key); err != nil {
			return err
		}
		if !had {
			return nil
		}
		_, err = store.AppendInTx(tx, event(key, "password_removed", revision))
		return err
	})
	if err != nil {
		return fmt.Errorf("remove the password of %s: %w", key, err)
	}
	return nil
}

// check applies the limits of the tries, and compares the password of t. It gives the person of the session, empty for a guest, and the hash that matched.
func (s *Service) check(ctx context.Context, t Try) (key, hash string, err error) {
	key = strings.ToLower(t.Person)
	subject := "person|" + key
	if t.Guest != nil {
		key, subject = "", "app|"+t.Guest.ArtifactID
	}
	// The client comes first: a client over its limit adds no more keys.
	if err := s.limits.Allow(t.Client, triesClient, tryWindow); err != nil {
		return "", "", err
	}
	if err := s.limits.Allow(t.Client+"|"+subject, triesOne, tryWindow); err != nil {
		return "", "", err
	}
	if hash, err = s.storedHash(ctx, s.st.DB(), key, t.Guest); err != nil {
		return "", "", err
	}
	select {
	case s.hashing <- struct{}{}:
	case <-ctx.Done():
		return "", "", ctx.Err()
	}
	ok := passwordMatches(cmp.Or(hash, noHash), t.Password)
	<-s.hashing
	if !ok || hash == "" {
		return "", "", ErrWrongPassword
	}
	return key, hash, nil
}

// storedHash is the hash of the person key, or of the app of guest. It is "" when there is none.
func (s *Service) storedHash(ctx context.Context, q querier, key string, guest *GuestTry) (string, error) {
	var hash string
	var err error
	if guest == nil {
		err = q.QueryRowContext(ctx, `SELECT hash FROM person_passwords WHERE person = ?`, key).Scan(&hash)
	} else {
		var raw string
		var app struct{ Hash string }
		err = q.QueryRowContext(ctx, `SELECT guest_password_json FROM apps WHERE artifact_id = ?`, guest.ArtifactID).Scan(&raw)
		if err == nil {
			err = json.Unmarshal([]byte(raw), &app)
		}
		// The caller read the app before this try. Another hash is a new password.
		if app.Hash == guest.Hash {
			hash = app.Hash
		}
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("read a password: %w", err)
	}
	return hash, nil
}

// stamp is the time of now as the store keeps it. The width is fixed, so the text order is the time order.
func (s *Service) stamp() string { return s.now().UTC().Format(timeFormat) }

// EndGuestsTx ends the guest sessions of an app.
func EndGuestsTx(ctx context.Context, tx *sql.Tx, artifactID string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM browser_sessions WHERE artifact_id = ?`, artifactID)
	return err
}

// HashPassword gives the text that keeps password: the algorithm, the rounds, the salt and the hash.
func HashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt) // crypto/rand.Read never fails
	key, err := pbkdf2.Key(sha256.New, password, salt, hashRounds, sha256.Size)
	if err != nil {
		return "", fmt.Errorf("hash a password: %w", err)
	}
	enc := base64.RawStdEncoding
	return strings.Join([]string{hashName, strconv.Itoa(hashRounds), enc.EncodeToString(salt), enc.EncodeToString(key)}, "$"), nil
}

// passwordMatches reports whether password gives hash.
func passwordMatches(hash, password string) bool {
	parts := strings.Split(hash, "$")
	if len(parts) != 4 || parts[0] != hashName {
		return false
	}
	rounds, err := strconv.Atoi(parts[1])
	salt, serr := base64.RawStdEncoding.DecodeString(parts[2])
	want, werr := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || serr != nil || werr != nil || len(want) == 0 {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, rounds, len(want))
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}

const sessionSelect = `SELECT id, person, coalesce(artifact_id, ''), browser, kept, created_at, last_seen_at, expires_at FROM browser_sessions`

func scanSession(scan func(...any) error) (Session, error) {
	var x Session
	var created, seen, expires string
	if err := scan(&x.ID, &x.Person, &x.ArtifactID, &x.Browser, &x.Kept, &created, &seen, &expires); err != nil {
		return Session{}, err
	}
	x.CreatedAt, x.LastSeenAt, x.ExpiresAt = store.ParseTS(created), store.ParseTS(seen), store.ParseTS(expires)
	return x, nil
}

func event(person, change string, revision int64) store.BusEvent {
	return store.BusEvent{Topic: topic, Entity: "person", EntityID: person, Action: "updated", Revision: revision,
		Attrs: map[string]any{"person": person, "change": change}}
}

func tokenSum(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
