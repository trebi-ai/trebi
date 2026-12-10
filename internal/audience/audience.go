// Package audience owns the people of a room. Each chat row keeps the id of
// the audience that heard it, and a reader with a viewer audience reads a row
// only when the audience of the row covers the viewer. It imports only store.
package audience

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/store"
)

// Legacy is the audience of a row from before v98 whose room is unknown. No
// run reads it.
const Legacy = "legacy"

// The member keys that are not a channel or an email identity.
const (
	Admins    Member = "admins"
	Household Member = "household"
)

const (
	prefixEmail  = "email:"
	prefixRoom   = "room:"
	prefixPerson = "person:"
	// InstanceUI is the place instance of a UI, CLI, or artifact chat. Its
	// room is the conversation id.
	InstanceUI = "ui"
)

var (
	// ErrNotFound reports an audience or a place with no row.
	ErrNotFound = errors.New("audience not found")
	// ErrInvalid reports an audience with no members or a place with no room.
	ErrInvalid = errors.New("audience invalid")
)

// Member is one person key:
//   - <connection id>:<person id>, a channel identity
//   - email:<address>, lowercase
//   - admins, the people at the UI and CLI of this machine
//   - household, each person of the workspace
//   - room:<connection id>/<room id>, a room whose members are unknown
//   - person:<name>, only after resolution; never stored
type Member string

// RoomMember is the pseudo member of a room whose members the connector does
// not report.
func RoomMember(instance, room string) Member {
	return Member(prefixRoom + instance + "/" + room)
}

// ChannelMember is the member of one person on a connection.
func ChannelMember(instance, id string) Member { return Member(instance + ":" + id) }

// EmailMember is the member of one email address.
func EmailMember(addr string) Member {
	return Member(prefixEmail + strings.ToLower(strings.TrimSpace(addr)))
}

// Place is a room. Instance is the connection id, or ui for a UI, CLI, or
// artifact conversation (then Room is the conversation id). Both are "" for
// the household.
type Place struct {
	Instance string `json:"instance"`
	Room     string `json:"room"`
}

// UIPlace is the place of a UI, CLI, or artifact conversation.
func UIPlace(conversationID string) Place { return Place{Instance: InstanceUI, Room: conversationID} }

// Audience is the set of people of a place at one time. The row never stores
// Shared; Get and Visible fill it from the share of the room.
type Audience struct {
	ID      string   `json:"id,omitempty"`
	Place   Place    `json:"place"`
	Members []Member `json:"members"`
	Shared  bool     `json:"shared"`
}

// Covers reports whether a reader with the viewer audience may read a row of
// a: the room is shared, or each person of the viewer is a person of a. The
// caller resolves both sides with People.Resolve first. A zero audience
// covers nothing.
func (a Audience) Covers(viewer Audience) bool {
	if a.Shared {
		return true
	}
	if len(viewer.Members) == 0 {
		return false
	}
	for _, m := range viewer.Members {
		if !slices.Contains(a.Members, m) {
			return false
		}
	}
	return true
}

// key is the stored form of the members: sorted, unique, one per line.
func (a Audience) key() string {
	parts := make([]string, len(a.Members))
	for i, m := range a.Members {
		parts[i] = string(m)
	}
	return strings.Join(parts, "\n")
}

// Person links the ids of one person across channels. Each id uses the
// syntax of a contacts entry: <connection slug>:<id> or an email address.
type Person struct {
	Name string   `yaml:"name" json:"name"`
	IDs  []string `yaml:"ids" json:"ids"`
}

// People resolves the member keys of one workspace to persons.
type People struct {
	byID   map[Member]string // linked id -> person name
	admins []Member          // the admins, resolved
	all    []Member          // each person and each admin, resolved
}

// NewPeople builds the people of a workspace. connID maps a connection slug
// to its id; a slug that it does not know stays as written.
func NewPeople(persons []Person, admins []string, connID func(slug string) string) People {
	p := People{byID: map[Member]string{}}
	for _, person := range persons {
		name := strings.TrimSpace(person.Name)
		if name == "" {
			continue
		}
		for _, id := range person.IDs {
			if m := idMember(id, connID); m != "" {
				p.byID[m] = name
			}
		}
		p.all = append(p.all, Member(prefixPerson+name))
	}
	for _, addr := range admins {
		m := Member(prefixEmail + strings.ToLower(strings.TrimSpace(addr)))
		if name, ok := p.byID[m]; ok {
			m = Member(prefixPerson + name)
		}
		p.admins = append(p.admins, m)
	}
	p.admins = normalMembers(p.admins)
	p.all = normalMembers(append(p.all, p.admins...))
	return p
}

// Resolve maps each linked id to person:<name>, admins to the admin persons,
// and household to each person and each admin. An id with no link stays.
// Resolve is idempotent.
func (p People) Resolve(a Audience) Audience {
	out := make([]Member, 0, len(a.Members))
	for _, m := range a.Members {
		switch {
		case m == Admins:
			out = append(out, p.admins...)
		case m == Household:
			out = append(out, p.all...)
		case p.byID[m] != "":
			out = append(out, Member(prefixPerson+p.byID[m]))
		default:
			out = append(out, m)
		}
	}
	a.Members = normalMembers(out)
	return a
}

// Name returns the person name of a member, or "" for an id with no link.
func (p People) Name(m Member) string {
	if name, ok := strings.CutPrefix(string(m), prefixPerson); ok {
		return name
	}
	return p.byID[m]
}

// Visibility is the set of audience ids that one viewer may read.
type Visibility struct {
	all bool
	ids map[string]bool
}

// All reports a reader with no filter.
func (v Visibility) All() bool { return v.all }

// Allows reports whether the viewer may read a row of the audience id. The
// empty id and Legacy pass only with All.
func (v Visibility) Allows(audienceID string) bool {
	if v.all {
		return true
	}
	if audienceID == "" || audienceID == Legacy {
		return false
	}
	return v.ids[audienceID]
}

// IDs lists the visible audience ids, sorted, for an SQL IN list.
func (v Visibility) IDs() []string {
	out := make([]string, 0, len(v.ids))
	for id := range v.ids {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// Where returns the SQL condition that keeps the rows of col that the
// viewer may read. All gives "1=1"; no visible id gives "1=0".
func (v Visibility) Where(col string) (string, []any) {
	if v.all {
		return "1=1", nil
	}
	ids := v.IDs()
	if len(ids) == 0 {
		return "1=0", nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return col + " IN (" + strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") + ")", args
}

// peopleSource reads the persons and the admins of a workspace.
// *workspaces.Service satisfies it.
type peopleSource interface {
	PeopleOf(ctx context.Context, workspaceID string) ([]Person, []string, error)
}

// Service stores the audiences, the room shares, and the fill markers.
type Service struct {
	st     *store.Store
	people peopleSource
	connID func(string) string
	log    *slog.Logger
}

// New builds the audience service. connID maps a connection slug to its id.
func New(st *store.Store, people peopleSource, connID func(slug string) string) *Service {
	return &Service{st: st, people: people, connID: connID, log: slog.Default().With("source", "audience")}
}

// People returns the people of a workspace. No people source gives none.
func (s *Service) People(ctx context.Context, workspaceID string) (People, error) {
	if s.people == nil {
		return NewPeople(nil, nil, s.connID), nil
	}
	persons, admins, err := s.people.PeopleOf(ctx, workspaceID)
	if err != nil {
		return People{}, fmt.Errorf("people of %s: %w", workspaceID, err)
	}
	return NewPeople(persons, admins, s.connID), nil
}

// timeFormat has a fixed width, so the text order is the time order.
const timeFormat = "2006-01-02T15:04:05.000000000Z"

func newID() string {
	var b [10]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails
	return "aud_" + hex.EncodeToString(b[:])
}

// Stamp finds or inserts the audience of the place with the members and
// returns its id. A set that was current before becomes current again.
func (s *Service) Stamp(ctx context.Context, place Place, members []Member) (string, error) {
	a := Audience{Place: place, Members: normalMembers(members)}
	if len(a.Members) == 0 {
		return "", fmt.Errorf("%w: no members", ErrInvalid)
	}
	if cur, err := s.Current(ctx, place); err == nil && cur.key() == a.key() {
		return cur.ID, nil
	} else if err != nil && !errors.Is(err, ErrNotFound) {
		return "", err
	}
	var id string
	err := s.st.DB().QueryRowContext(ctx, `INSERT INTO audiences (id, instance, room, members, created_at) VALUES (?,?,?,?,?)
		ON CONFLICT (instance, room, members) DO UPDATE SET created_at = excluded.created_at
		RETURNING id`, newID(), place.Instance, place.Room, a.key(), time.Now().UTC().Format(timeFormat)).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("stamp audience: %w", err)
	}
	return id, nil
}

// Current returns the newest audience of the place.
func (s *Service) Current(ctx context.Context, place Place) (Audience, error) {
	row := s.st.DB().QueryRowContext(ctx, `SELECT id, instance, room, members FROM audiences
		WHERE instance = ? AND room = ? ORDER BY created_at DESC, id DESC LIMIT 1`, place.Instance, place.Room)
	return scanAudience(row)
}

// Get returns one audience with Shared filled for the workspace.
func (s *Service) Get(ctx context.Context, workspaceID, id string) (Audience, error) {
	a, err := s.byID(ctx, id)
	if err != nil {
		return Audience{}, err
	}
	if a.Place.Room == "" {
		return a, nil
	}
	err = s.st.DB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM room_shares WHERE workspace_id = ? AND instance = ? AND room = ?)`,
		workspaceID, a.Place.Instance, a.Place.Room).Scan(&a.Shared)
	return a, err
}

func scanAudience(row interface{ Scan(...any) error }) (Audience, error) {
	var a Audience
	var key string
	if err := row.Scan(&a.ID, &a.Place.Instance, &a.Place.Room, &key); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Audience{}, ErrNotFound
		}
		return Audience{}, err
	}
	a.Members = parseMembers(key)
	return a, nil
}

// Union stamps the union of the member sets of ids at the place of ids[0].
func (s *Service) Union(ctx context.Context, ids []string) (string, error) {
	if len(ids) == 0 {
		return "", fmt.Errorf("%w: no audience", ErrInvalid)
	}
	var place Place
	var members []Member
	for i, id := range ids {
		a, err := s.byID(ctx, id)
		if err != nil {
			return "", fmt.Errorf("audience %s: %w", id, err)
		}
		if i == 0 {
			place = a.Place
		}
		members = append(members, a.Members...)
	}
	return s.Stamp(ctx, place, members)
}

// Narrow stamps the intersection of two audiences at the place of
// currentID. An empty current gives next, and Legacy stays Legacy. An empty
// intersection gives Legacy, which no run reads.
func (s *Service) Narrow(ctx context.Context, currentID, nextID string) (string, error) {
	switch {
	case currentID == "":
		return nextID, nil
	case currentID == Legacy || nextID == Legacy:
		return Legacy, nil
	case currentID == nextID || nextID == "":
		return currentID, nil
	}
	cur, err := s.byID(ctx, currentID)
	if err != nil {
		return "", fmt.Errorf("audience %s: %w", currentID, err)
	}
	next, err := s.byID(ctx, nextID)
	if err != nil {
		return "", fmt.Errorf("audience %s: %w", nextID, err)
	}
	var both []Member
	for _, m := range cur.Members {
		if slices.Contains(next.Members, m) {
			both = append(both, m)
		}
	}
	if len(both) == 0 {
		return Legacy, nil
	}
	return s.Stamp(ctx, cur.Place, both)
}

// Household stamps the audience of each person of the workspace. A run with
// no room reads with it.
func (s *Service) Household(ctx context.Context) (Audience, error) {
	members := []Member{Household}
	id, err := s.Stamp(ctx, Place{}, members)
	if err != nil {
		return Audience{}, err
	}
	return Audience{ID: id, Members: members}, nil
}

// FillLegacy sets the audience id on the legacy rows of a place, one time
// per place: the events of the room, and the conversations, their messages,
// and their runs when the place is the only channel window of the
// conversation. It returns the count of changed rows; a second call for the
// place returns 0.
func (s *Service) FillLegacy(ctx context.Context, place Place, audienceID string) (int, error) {
	if place.Room == "" || audienceID == "" {
		return 0, fmt.Errorf("%w: a fill needs a room and an audience", ErrInvalid)
	}
	var total int64
	err := s.st.WithTx(ctx, func(tx *sql.Tx) error {
		var done bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM audience_fills WHERE instance = ? AND room = ?)`,
			place.Instance, place.Room).Scan(&done); err != nil || done {
			return err
		}
		const convs = `SELECT cc.conversation_id FROM conversation_channels cc WHERE cc.instance = ? AND cc.room = ?
			AND NOT EXISTS (SELECT 1 FROM conversation_channels o WHERE o.conversation_id = cc.conversation_id
				AND (o.instance <> cc.instance OR o.room <> cc.room))`
		for _, q := range []string{
			`UPDATE events SET audience_id = ? WHERE instance = ? AND room = ? AND audience_id = 'legacy'`,
			`UPDATE conversations SET audience_id = ? WHERE id IN (` + convs + `) AND audience_id = 'legacy'`,
			`UPDATE conversation_messages SET audience_id = ? WHERE conversation_id IN (` + convs + `) AND audience_id = 'legacy'`,
			`UPDATE runs SET audience_id = ? WHERE conversation_id IN (` + convs + `) AND audience_id = 'legacy'`,
		} {
			res, err := tx.ExecContext(ctx, q, audienceID, place.Instance, place.Room)
			if err != nil {
				return err
			}
			n, _ := res.RowsAffected()
			total += n
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO audience_fills (instance, room, audience_id, rows, filled_at) VALUES (?,?,?,?,?)`,
			place.Instance, place.Room, audienceID, total, time.Now().UTC().Format(time.RFC3339))
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("fill legacy rows of %s/%s: %w", place.Instance, place.Room, err)
	}
	if total > 0 {
		s.log.InfoContext(ctx, "audience.filled", "instance", place.Instance, "room", place.Room, "audience", audienceID, "rows", total)
	}
	return int(total), nil
}

// Visible returns the audience ids that the viewer may read in the
// workspace: each audience that covers the viewer once both are resolved
// with the people of the workspace and the shares are filled.
func (s *Service) Visible(ctx context.Context, workspaceID string, viewer Audience) (Visibility, error) {
	people, err := s.People(ctx, workspaceID)
	if err != nil {
		return Visibility{}, err
	}
	shared, err := s.sharedPlaces(ctx, workspaceID)
	if err != nil {
		return Visibility{}, err
	}
	v := people.Resolve(viewer)
	rows, err := s.st.DB().QueryContext(ctx, `SELECT id, instance, room, members FROM audiences`)
	if err != nil {
		return Visibility{}, err
	}
	defer rows.Close()
	out := Visibility{ids: map[string]bool{}}
	for rows.Next() {
		a, err := scanAudience(rows)
		if err != nil {
			return Visibility{}, err
		}
		a.Shared = shared[a.Place]
		if people.Resolve(a).Covers(v) {
			out.ids[a.ID] = true
		}
	}
	return out, rows.Err()
}

// Share is one room of a workspace that its people share with the household.
type Share struct {
	Place
	By string    `json:"shared_by"`
	At time.Time `json:"shared_at"`
}

// Shares lists the shared rooms of a workspace.
func (s *Service) Shares(ctx context.Context, workspaceID string) ([]Share, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT instance, room, shared_by, created_at FROM room_shares
		WHERE workspace_id = ? ORDER BY created_at, instance, room`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Share{}
	for rows.Next() {
		var sh Share
		var at string
		if err := rows.Scan(&sh.Instance, &sh.Room, &sh.By, &at); err != nil {
			return nil, err
		}
		sh.At = store.ParseTS(at)
		out = append(out, sh)
	}
	return out, rows.Err()
}

// SetShared turns the shared setting of a room of the workspace on or off
// and appends room.updated in the same transaction. by names who changed it.
func (s *Service) SetShared(ctx context.Context, workspaceID string, place Place, shared bool, by string) error {
	if place.Instance == "" || place.Room == "" {
		return fmt.Errorf("%w: a share needs a connection and a room", ErrInvalid)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		if !shared {
			_, err := tx.ExecContext(ctx, `DELETE FROM room_shares WHERE workspace_id = ? AND instance = ? AND room = ?`,
				workspaceID, place.Instance, place.Room)
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO room_shares (workspace_id, instance, room, shared_by, created_at) VALUES (?,?,?,?,?)
			ON CONFLICT (workspace_id, instance, room) DO NOTHING`, workspaceID, place.Instance, place.Room, by, now)
		return err
	}, store.BusEvent{
		Topic: "room.updated", Entity: "room", EntityID: place.Instance + "/" + place.Room, Action: "updated",
		Attrs: map[string]any{"workspace": workspaceID, "shared": shared},
	})
	if err != nil {
		return fmt.Errorf("share %s/%s: %w", place.Instance, place.Room, err)
	}
	return nil
}

// The kinds of a room in a room list.
const (
	KindDirect = "direct"
	KindGroup  = "group"
	KindTrebi  = "trebi"
)

// Room is one room of a workspace with its name, its kind, its current
// audience, and its share.
type Room struct {
	Place
	Name     string
	Kind     string
	Audience *Audience // nil before the first stamp
	Share    *Share    // nil when the room is private
}

// Rooms lists the rooms of a workspace: the channel windows of its
// conversations, its UI chats that have an audience, and its shares.
func (s *Service) Rooms(ctx context.Context, workspaceID string) ([]Room, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT cc.instance, cc.room FROM conversation_channels cc
			JOIN conversations c ON c.id = cc.conversation_id WHERE c.workspace_id = ?
		UNION SELECT a.instance, a.room FROM audiences a JOIN conversations c ON c.id = a.room
			WHERE a.instance = ? AND c.workspace_id = ?
		UNION SELECT instance, room FROM room_shares WHERE workspace_id = ?
		ORDER BY 1, 2`, workspaceID, InstanceUI, workspaceID, workspaceID)
	if err != nil {
		return nil, err
	}
	var places []Place
	for rows.Next() {
		var p Place
		if err := rows.Scan(&p.Instance, &p.Room); err != nil {
			rows.Close()
			return nil, err
		}
		places = append(places, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	shares, err := s.Shares(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	out := make([]Room, 0, len(places))
	for _, p := range places {
		r := Room{Place: p}
		if r.Name, r.Kind, err = s.describe(ctx, p); err != nil {
			return nil, err
		}
		if a, err := s.Current(ctx, p); err == nil {
			r.Audience = &a
		} else if !errors.Is(err, ErrNotFound) {
			return nil, err
		}
		for i := range shares {
			if shares[i].Place == p {
				r.Share = &shares[i]
			}
		}
		if r.Audience != nil {
			r.Audience.Shared = r.Share != nil
		}
		out = append(out, r)
	}
	return out, nil
}

// Label is the name of a room: the conversation title for a UI chat, else
// the title of a thread of the room, else the room name of its newest event,
// else the room id.
func (s *Service) Label(ctx context.Context, place Place) string {
	name, _, err := s.describe(ctx, place)
	if err != nil {
		return place.Room
	}
	return name
}

// describe returns the label and the kind of a room.
func (s *Service) describe(ctx context.Context, place Place) (name, kind string, err error) {
	if place.Instance == InstanceUI {
		var title sql.NullString
		err := s.st.DB().QueryRowContext(ctx, `SELECT title FROM conversations WHERE id = ?`, place.Room).Scan(&title)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", "", err
		}
		return cmp.Or(strings.TrimSpace(title.String), place.Room), KindTrebi, nil
	}
	err = s.st.DB().QueryRowContext(ctx, `SELECT title FROM channel_threads WHERE instance = ? AND room = ? AND title <> ''
		ORDER BY CASE WHEN thread = '' THEN 0 ELSE 1 END, last_activity_at DESC LIMIT 1`, place.Instance, place.Room).Scan(&name)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", "", err
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT COALESCE(raw_json, '') FROM events WHERE instance = ? AND room = ?
		ORDER BY received_at DESC LIMIT 20`, place.Instance, place.Room)
	if err != nil {
		return "", "", err
	}
	defer rows.Close()
	for rows.Next() && (name == "" || kind == "") {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return "", "", err
		}
		var ev struct {
			Room struct {
				Name string `json:"name"`
				Kind string `json:"kind"`
			} `json:"room"`
		}
		if json.Unmarshal([]byte(raw), &ev) != nil {
			continue
		}
		name = cmp.Or(name, ev.Room.Name)
		kind = cmp.Or(kind, ev.Room.Kind)
	}
	if err := rows.Err(); err != nil {
		return "", "", err
	}
	if kind == "dm" {
		kind = KindDirect
	} else {
		kind = KindGroup
	}
	return cmp.Or(name, place.Room), kind, nil
}

// normalMembers sorts the members, drops the empty ones, and removes the
// copies.
func normalMembers(in []Member) []Member {
	out := make([]Member, 0, len(in))
	for _, m := range in {
		if m = Member(strings.TrimSpace(string(m))); m != "" {
			out = append(out, m)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func parseMembers(key string) []Member {
	if key == "" {
		return nil
	}
	parts := strings.Split(key, "\n")
	out := make([]Member, len(parts))
	for i, p := range parts {
		out[i] = Member(p)
	}
	return out
}

// idMember maps one id of a person to its member key.
func idMember(id string, connID func(string) string) Member {
	id = strings.TrimSpace(id)
	if slug, rest, ok := strings.Cut(id, ":"); ok && slug != "" && rest != "" {
		if connID != nil {
			if cid := connID(slug); cid != "" {
				slug = cid
			}
		}
		return ChannelMember(slug, rest)
	}
	if strings.Contains(id, "@") {
		return Member(prefixEmail + strings.ToLower(id))
	}
	return ""
}

func (s *Service) byID(ctx context.Context, id string) (Audience, error) {
	row := s.st.DB().QueryRowContext(ctx, `SELECT id, instance, room, members FROM audiences WHERE id = ?`, id)
	return scanAudience(row)
}

func (s *Service) sharedPlaces(ctx context.Context, workspaceID string) (map[Place]bool, error) {
	shares, err := s.Shares(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	out := make(map[Place]bool, len(shares))
	for _, sh := range shares {
		out[sh.Place] = true
	}
	return out, nil
}
