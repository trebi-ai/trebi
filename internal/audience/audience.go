// Package audience owns the people of a room. Each chat row keeps the id of
// the audience that heard it, and a reader with a viewer audience reads a row
// only when the audience of the row covers the viewer. It imports store and
// notify.
package audience

import (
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

	"github.com/trebi-ai/trebi/internal/notify"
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
	// ErrRoleInvalid reports a role that is neither admin nor member.
	ErrRoleInvalid = errors.New("role: use admin or member")
	// ErrPeopleUnread is a workspace file that does not load, so its people are not known.
	ErrPeopleUnread = errors.New("the people of a workspace do not load")
)

// Role is the part a person has in a workspace.
type Role string

// The roles of a person. An admin gets the alerts of the workspace.
const (
	RoleAdmin  Role = "admin"
	RoleMember Role = "member"
)

// ParseRole reads a role. "" is member, and case does not matter.
func ParseRole(s string) (Role, error) {
	switch r := Role(strings.ToLower(strings.TrimSpace(s))); r {
	case "", RoleMember:
		return RoleMember, nil
	case RoleAdmin:
		return RoleAdmin, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrRoleInvalid, s)
	}
}

// Member is one person key:
//   - <connection id>:<person id>, a channel identity
//   - email:<address>, lowercase
//   - admins, the people at the UI and CLI of this machine: the persons with
//     the admin role
//   - household, each person of the workspace
//   - room:<connection id>/<room id>, a room whose members are unknown
//   - person:<name>, one person: the result of resolution, and the stored
//     member of an app chat of a person
type Member string

// RoomMember is the pseudo member of a room whose members the connector does
// not report.
func RoomMember(instance, room string) Member {
	return Member(prefixRoom + instance + "/" + room)
}

// ChannelMember is the member of one person on a connection.
func ChannelMember(instance, id string) Member { return Member(instance + ":" + id) }

// PersonMember is the member of one person, by name.
func PersonMember(name string) Member { return Member(prefixPerson + name) }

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

// Person links the ids of one person across channels and gives the role of
// the person in the workspace. Each id uses the syntax of a contacts entry:
// <connection slug>:<id> or an email address. Notify is the order and the
// settings of the person; nil is the default.
type Person struct {
	Name string   `yaml:"name" json:"name"`
	IDs  []string `yaml:"ids" json:"ids"`
	// Role is admin or member. A person with no role is a member.
	Role Role `yaml:"role,omitempty" json:"role"`
	// Notify is the notification order of the person. Nil is the default.
	Notify *notify.Rail `yaml:"notify,omitempty" json:"notify,omitempty"`
}

// Admin reports whether the person has the admin role.
func (p Person) Admin() bool { return p.Role == RoleAdmin }

// AdminPerson is one admin person with addr as its only id. The name is
// name, or the local part of addr. The caller checks the address.
func AdminPerson(name, addr string) Person {
	if name = strings.TrimSpace(name); name == "" {
		name, _, _ = strings.Cut(strings.TrimSpace(addr), "@")
	}
	return Person{Name: name, IDs: []string{addr}, Role: RoleAdmin}
}

// Address returns the first email address of the person, or "".
func (p Person) Address() string {
	for _, id := range p.IDs {
		if _, _, isChannel := strings.Cut(id, ":"); !isChannel && strings.Contains(id, "@") {
			return strings.ToLower(strings.TrimSpace(id))
		}
	}
	return ""
}

// ChannelID returns the id of the person on the connection via, or "".
func (p Person) ChannelID(via string) string {
	for _, id := range p.IDs {
		if slug, rest, ok := strings.Cut(strings.TrimSpace(id), ":"); ok && slug == via && rest != "" {
			return rest
		}
	}
	return ""
}

// People resolves the member keys of one workspace to persons.
type People struct {
	byID    map[Member]string // linked id -> person name
	persons []Person          // in the order of the workspace, each with a role
	admins  []Member          // the admin persons, resolved
	all     []Member          // each person, resolved
}

// NewPeople builds the people of a workspace. The admins are the persons
// with the admin role. connID maps a connection slug to its id; a slug that
// it does not know stays as written.
func NewPeople(persons []Person, connID func(slug string) string) People {
	p := People{byID: map[Member]string{}}
	for _, person := range persons {
		person.Name = strings.TrimSpace(person.Name)
		if person.Name == "" {
			continue
		}
		if person.Role != RoleAdmin {
			person.Role = RoleMember
		}
		for _, id := range person.IDs {
			if m := idMember(id, connID); m != "" {
				p.byID[m] = person.Name
			}
		}
		m := Member(prefixPerson + person.Name)
		p.all = append(p.all, m)
		if person.Admin() {
			p.admins = append(p.admins, m)
		}
		p.persons = append(p.persons, person)
	}
	p.admins = normalMembers(p.admins)
	p.all = normalMembers(p.all)
	return p
}

// Lookup finds a person by name. Case does not matter.
func (p People) Lookup(name string) (Person, bool) {
	for _, person := range p.persons {
		if strings.EqualFold(person.Name, strings.TrimSpace(name)) {
			return person, true
		}
	}
	return Person{}, false
}

// ByLogin finds the first person with the network login: an id
// tailscale:<login>, or an email address equal to it. Case does not matter.
func (p People) ByLogin(login string) (Person, bool) {
	if login == "" {
		return Person{}, false
	}
	for _, person := range p.persons {
		for _, id := range person.IDs {
			id = strings.TrimSpace(id)
			if kind, rest, ok := strings.Cut(id, ":"); ok {
				if !strings.EqualFold(kind, "tailscale") {
					continue
				}
				id = rest
			} else if !strings.Contains(id, "@") {
				continue
			}
			if strings.EqualFold(id, login) {
				return person, true
			}
		}
	}
	return Person{}, false
}

// AdminNames lists the names of the admin persons, in the order of the
// workspace.
func (p People) AdminNames() []string {
	var out []string
	for _, person := range p.persons {
		if person.Admin() {
			out = append(out, person.Name)
		}
	}
	return out
}

// Persons lists the people in the order of the workspace.
func (p People) Persons() []Person { return slices.Clone(p.persons) }

// Resolve maps each linked id to person:<name>, admins to the admin persons,
// and household to each person. An id with no link stays. Resolve is
// idempotent.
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

// peopleSource reads the persons of a workspace, each with a role.
// *workspaces.Service satisfies it.
type peopleSource interface {
	PeopleOf(ctx context.Context, workspaceID string) ([]Person, error)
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
		return NewPeople(nil, s.connID), nil
	}
	persons, err := s.people.PeopleOf(ctx, workspaceID)
	if err != nil {
		return People{}, fmt.Errorf("people of %s: %w", workspaceID, err)
	}
	return NewPeople(persons, s.connID), nil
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

// PlacePeople lists the names of the persons in the current member set of
// the place: the people in the chat now, not each person that the place
// ever had. The tokens admins and household and each linked id resolve with
// the people of the workspace. A place with no audience gives ErrNotFound.
func (s *Service) PlacePeople(ctx context.Context, workspaceID string, place Place) ([]string, error) {
	cur, err := s.Current(ctx, place)
	if err != nil {
		return nil, err
	}
	people, err := s.People(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, member := range people.Resolve(cur).Members {
		if name, ok := strings.CutPrefix(string(member), prefixPerson); ok && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out, nil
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

// Room is one room of a workspace with its kind, its current audience, and
// its share. journal.PlaceLabel gives its name.
type Room struct {
	Place
	Kind string
	// ConversationID is the newest conversation of the room: the UI chat
	// itself, else the conversation of a channel window. "" for none.
	ConversationID string
	Audience       *Audience // nil before the first stamp
	Share          *Share    // nil when the room is private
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
		if r.Kind, err = s.roomKind(ctx, p); err != nil {
			return nil, err
		}
		if r.ConversationID, err = s.roomConversation(ctx, workspaceID, p); err != nil {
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

// roomConversation returns the newest conversation of the workspace in a
// room, or "".
func (s *Service) roomConversation(ctx context.Context, workspaceID string, place Place) (string, error) {
	if place.Instance == InstanceUI {
		return place.Room, nil
	}
	var id string
	err := s.st.DB().QueryRowContext(ctx, `SELECT cc.conversation_id FROM conversation_channels cc
		JOIN conversations c ON c.id = cc.conversation_id WHERE c.workspace_id = ? AND cc.instance = ? AND cc.room = ?
		ORDER BY c.updated_at DESC, c.id DESC LIMIT 1`, workspaceID, place.Instance, place.Room).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// roomKind returns the kind of a room: trebi for a UI chat, else the kind
// that the newest events of the room report.
func (s *Service) roomKind(ctx context.Context, place Place) (string, error) {
	if place.Instance == InstanceUI {
		return KindTrebi, nil
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT COALESCE(raw_json, '') FROM events WHERE instance = ? AND room = ?
		ORDER BY received_at DESC LIMIT 20`, place.Instance, place.Room)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	kind := ""
	for rows.Next() && kind == "" {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return "", err
		}
		var ev struct {
			Room struct {
				Kind string `json:"kind"`
			} `json:"room"`
		}
		if json.Unmarshal([]byte(raw), &ev) == nil {
			kind = ev.Room.Kind
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if kind == "dm" {
		return KindDirect, nil
	}
	return KindGroup, nil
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
