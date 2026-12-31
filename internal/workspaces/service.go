// Package workspaces manages the workspace registry and job index rebuild.
package workspaces

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trebi-ai/trebi/internal/assistant/wire"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/memory"
	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/state"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/templates"
	"gopkg.in/yaml.v3"
)

// Workspace wire shape.
type Workspace struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Handle     string    `json:"handle"` // fixed name in the email address
	Path       string    `json:"path"`
	GitEnabled bool      `json:"git_enabled"`
	CreatedAt  time.Time `json:"created_at"`
	Watching   bool      `json:"watching"`
	Orphaned   bool      `json:"orphaned,omitempty"`
	Assistant  *string   `json:"assistant,omitempty"` // nickname from trebi.yaml assistant.name
	Revision   int64     `json:"revision"`
	// Alerts and Notify are the workspace route layer from trebi.yaml. Alerts
	// is the own setting of the workspace, not the resolved view. NotifySet is
	// true when the file holds notify, also as an empty list.
	Alerts    *notify.Alerts `json:"alerts,omitempty"`
	Notify    []notify.Step  `json:"notify,omitempty"`
	NotifySet bool           `json:"notify_set"`
	// Chains is the resolved agents.chains block of trebi.yaml.
	Chains ChainConfig `json:"chains"`
	// Contacts is the workspace contact list (trebi.yaml contacts). The
	// keyword "workspace" in an agent list stands for it.
	Contacts []string `json:"contacts,omitempty"`
	// People links the ids of each person of the household across channels
	// and gives the role of each one (trebi.yaml people): admin or member.
	// The admins of the workspace are the people with the admin role. A run
	// reads a chat row only when its people heard it.
	People []audience.Person `json:"people,omitempty"`
	// JobCount and RunningCount are filled by list reads only.
	JobCount     int `json:"job_count"`
	RunningCount int `json:"running_count"`
	// Machine is the machine that holds the workspace; nil before the
	// daemon makes its self row.
	Machine *MachineRef `json:"machine"`
	// ArchivedAt is set when the workspace moved to another machine
	// (MovedTo). An archived workspace is read-only.
	ArchivedAt *time.Time  `json:"archived_at,omitempty"`
	MovedTo    *MachineRef `json:"moved_to,omitempty"`
	// MoveID is the last move that this machine started for the workspace,
	// also a failed one. GET /v1/workspaces/{id}/moves/{move} reads it.
	MoveID string `json:"move_id,omitempty"`
}

// MachineRef names the machine of a workspace.
type MachineRef struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	IsSelf bool   `json:"is_self"`
}

// SenderName is the From name of mail the workspace assistant sends: the
// assistant nickname, else the workspace name.
func (w Workspace) SenderName() string {
	if w.Assistant != nil && strings.TrimSpace(*w.Assistant) != "" {
		return strings.TrimSpace(*w.Assistant)
	}
	return w.Name
}

// Service owns workspace registry rows.
type Service struct {
	st            *store.Store
	root          string // workspaces.root; empty refuses pathless create
	log           *slog.Logger
	mu            sync.Mutex
	fp            map[string]string
	jobs          map[string][]*job.Job
	budgetAlerter BudgetAlerter
	briefer       runs.StateBriefer
	stepActions   StepActionCheck

	asstMu     sync.Mutex
	asstWrites map[string]string // workspace id -> trebi.yaml hash of the last API write

	routeMu     sync.Mutex        // each read-modify-write of a routes file
	routeWrites map[string]string // routes file path -> hash of the last API write
	// stepsMu makes each write to the steps of a job file wait for the one before.
	stepsMu sync.Mutex

	templates *templates.Service
	layouts   ReportLayouts
}

// New creates a workspace service.
func New(st *store.Store) *Service {
	s := &Service{
		st: st, log: slog.Default().With("source", "workspaces"),
		fp: map[string]string{}, jobs: map[string][]*job.Job{},
	}
	s.templates = templates.New(st, s)
	s.templates.Observe(templateObserver{s})
	return s
}

// Templates is the service of the agent templates.
func (s *Service) Templates() *templates.Service { return s.templates }

// WorkspaceRoot gives the folder of a workspace to the templates service.
func (s *Service) WorkspaceRoot(ctx context.Context, workspaceID string) (string, error) {
	ws, err := s.Get(ctx, workspaceID)
	if err != nil {
		return "", err
	}
	return ws.Path, nil
}

// SetStateBriefer wires the state block of agent wakes.
func (s *Service) SetStateBriefer(b runs.StateBriefer) { s.briefer = b }

// WithRoot injects workspaces.root (already expanded). Empty refuses pathless create.
func (s *Service) WithRoot(root string) *Service {
	s.root = strings.TrimSpace(root)
	return s
}

// MovedTo reports the machine name of an archived workspace, found by id
// or name.
func (s *Service) MovedTo(ctx context.Context, ref string) (string, bool) {
	var name string
	err := s.st.DB().QueryRowContext(ctx, `SELECT COALESCE(m.name, w.moved_to, '') FROM workspaces w
		LEFT JOIN machines m ON m.id = w.moved_to
		WHERE (w.id = ? OR LOWER(w.name) = LOWER(?)) AND w.archived_at IS NOT NULL LIMIT 1`, ref, ref).Scan(&name)
	return name, err == nil
}

// Root is workspaces.root: the folder of new workspaces, or empty.
func (s *Service) Root() string { return s.root }

// AddOpts is the register-workspace request.
type AddOpts struct {
	Path   string
	Name   string
	Handle string // empty derives one from the name
	Create bool
	// People merge into the people of trebi.yaml. An empty list is valid
	// here; the API, CLI, and MCP boundary requires an admin.
	People []audience.Person
}

// Patch is a partial workspace update. Nil fields are left unchanged. A
// Clear flag removes the key from trebi.yaml, so the layer inherits.
type Patch struct {
	Name        *string
	GitEnabled  *bool
	Alerts      *notify.Alerts
	Notify      *[]notify.Step
	ClearAlerts bool
	ClearNotify bool
	// Contacts replaces the workspace contacts; an empty list removes it.
	// ClearContacts does the same as a null body value.
	Contacts      *[]string
	ClearContacts bool
	Chains        *ChainPatch
	// Handle replaces the handle of a workspace that has no email address.
	Handle *string
	// People replaces the people of the workspace. At least one person must
	// keep the admin role, so ClearPeople is always refused.
	People      *[]audience.Person
	ClearPeople bool
}

func (p Patch) touchesRoute() bool {
	return p.Alerts != nil || p.Notify != nil || p.ClearAlerts || p.ClearNotify || p.Chains != nil ||
		p.Contacts != nil || p.ClearContacts || p.People != nil || p.ClearPeople
}

// PersonPatch changes one person of a workspace. A nil field stays. Notify
// is the whole rail of the person after the change.
type PersonPatch struct {
	Role   *audience.Role
	IDs    *[]string
	Notify *notify.Rail
}

// trebiYAML is the on-disk workspace config (B26).
type trebiYAML struct {
	ID         string            `yaml:"id"`
	Name       string            `yaml:"name"`
	GitEnabled bool              `yaml:"git_enabled"`
	Contacts   []string          `yaml:"contacts,omitempty"`
	People     []audience.Person `yaml:"people,omitempty"`
	Email      *trebiYAMLEmail   `yaml:"email,omitempty" json:"email,omitempty"`
	Assistant  *wire.Override    `yaml:"assistant,omitempty" json:"assistant,omitempty"`
	Alerts     yaml.Node         `yaml:"alerts,omitempty"`
	Notify     yaml.Node         `yaml:"notify,omitempty"`
	// Admins and Contact are removed keys; loading refuses them.
	Admins     yaml.Node                    `yaml:"admins,omitempty"`
	Contact    yaml.Node                    `yaml:"contact,omitempty"`
	Connectors map[string]ConnectorOverride `yaml:"connectors,omitempty"`
	Agents     *trebiYAMLAgents             `yaml:"agents,omitempty"`
}

// applyRoute writes the route fields of p.
func (y *trebiYAML) applyRoute(p Patch) error {
	switch {
	case p.ClearAlerts:
		y.Alerts = yaml.Node{}
	case p.Alerts != nil:
		alerts, _, err := notify.ParseAlerts(p.Alerts)
		if err != nil {
			return err
		}
		y.Alerts = yaml.Node{}
		if !alerts.Empty() {
			if err := y.Alerts.Encode(alerts); err != nil {
				return err
			}
		}
	}
	switch {
	case p.ClearNotify:
		y.Notify = yaml.Node{}
	case p.Notify != nil:
		if err := notify.ValidateSteps(*p.Notify); err != nil {
			return err
		}
		y.Notify = yaml.Node{}
		steps := append([]notify.Step{}, *p.Notify...)
		if err := y.Notify.Encode(steps); err != nil {
			return err
		}
	}
	if err := y.applyPeople(p); err != nil {
		return err
	}
	return y.applyContacts(p)
}

// trebiYAMLEmail is a probe for the removed email block. A trebi.yaml that
// holds email.allowlist fails to load and names the fix.
type trebiYAMLEmail struct {
	Allowlist yaml.Node `yaml:"allowlist,omitempty"`
}

// UnmarshalYAML refuses the removed keys and a role that is not admin or
// member, and names the fix.
func (y *trebiYAML) UnmarshalYAML(n *yaml.Node) error {
	type plain trebiYAML
	var p plain
	if err := n.Decode(&p); err != nil {
		return err
	}
	if p.Email != nil && !p.Email.Allowlist.IsZero() {
		return errors.New("email.allowlist: renamed to contacts")
	}
	if !p.Contact.IsZero() {
		return errors.New("contact is removed: each person has an order (trebi notify person)")
	}
	if !p.Admins.IsZero() {
		return ErrAdminsGone
	}
	for i, person := range p.People {
		if _, err := audience.ParseRole(string(person.Role)); err != nil {
			return fmt.Errorf("people[%d]: %w", i, err)
		}
	}
	p.Email = nil
	*y = trebiYAML(p)
	return nil
}

// route parses the alerts and the notify route.
func (y *trebiYAML) route() (route []notify.Step, set bool, alerts notify.Alerts, alertsSet bool, err error) {
	if route, err = notify.ParseSteps(&y.Notify); err != nil {
		return nil, false, notify.Alerts{}, false, fmt.Errorf("trebi.yaml: %w", err)
	}
	if alerts, alertsSet, err = notify.ParseAlerts(&y.Alerts); err != nil {
		return nil, false, notify.Alerts{}, false, fmt.Errorf("trebi.yaml: %w", err)
	}
	return route, route != nil, alerts, alertsSet, nil
}

// applyContacts writes the contacts of p. A clear, or an empty list, drops the
// key; every other key of trebi.yaml stays.
func (y *trebiYAML) applyContacts(p Patch) error {
	switch {
	case p.ClearContacts:
		y.Contacts = nil
		return nil
	case p.Contacts == nil:
		return nil
	}
	list, err := contacts.Parse(*p.Contacts)
	if err == nil {
		err = list.CheckWorkspace()
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrContactsInvalid, err)
	}
	y.Contacts = list.Strings()
	if len(y.Contacts) == 0 {
		y.Contacts = nil
	}
	return nil
}

var (
	// ErrNotFound reports a workspace id that is not registered.
	ErrNotFound = errors.New("workspace not found")
	// ErrNested reports a target inside an existing workspace.
	ErrNested = errors.New("target is inside an existing workspace")
	// ErrContains reports a target that contains an existing workspace.
	ErrContains = errors.New("target contains an existing workspace")
	// ErrNoRoot reports pathless create with workspaces.root unset.
	ErrNoRoot = errors.New("workspaces.root is not configured")
	// ErrAncestorFile reports create under a path whose nearest ancestor is a file.
	ErrAncestorFile = errors.New("nearest existing ancestor is a file")
	// ErrDestExists reports a move destination that already has content.
	ErrDestExists = errors.New("destination exists")
	// ErrDestInside reports a move destination inside the workspace itself.
	ErrDestInside = errors.New("destination is inside the workspace")
	// ErrSrcInsideDest reports a move destination that contains the workspace.
	ErrSrcInsideDest = errors.New("destination contains the workspace")
	// ErrSamePath reports a move to the current path.
	ErrSamePath = errors.New("destination is the current path")
	// ErrContactsInvalid reports a workspace contacts entry that the grammar
	// refuses. It wraps the contacts[n] error.
	ErrContactsInvalid = errors.New("contacts invalid")
	// ErrAdminsGone reports the removed admins key of trebi.yaml and of a
	// workspace patch.
	ErrAdminsGone = errors.New("admins: this key is gone; give the person `role: admin` under people")
	// ErrAdminsRequired reports a people list with no admin.
	ErrAdminsRequired = errors.New("people: give at least one person the role admin; admins get the alerts of this workspace")
	// ErrPeopleInvalid reports a people entry with no name, with a name used
	// twice, with a role that is not admin or member, or with an id that is
	// not an address or a <connection>:<id> entry. It wraps the entry error.
	ErrPeopleInvalid = errors.New("people invalid")
	// ErrPersonNotFound reports a person that the workspace does not hold.
	ErrPersonNotFound = errors.New("person not found")
	// ErrOrphaned reports a move of a history-only workspace with no folder.
	ErrOrphaned = errors.New("orphaned workspace has no folder")
	// ErrMissing reports both the current path and the destination are absent.
	ErrMissing = errors.New("workspace folder is missing")
	// ErrRebindID reports a rebind destination whose trebi.yaml id does not match.
	ErrRebindID = errors.New("destination trebi.yaml id does not match")
	// ErrHandleLocked reports a handle change on a workspace that has an
	// email address. A rotate changes the address.
	ErrHandleLocked = errors.New("the workspace has an email address; rotate the address to change the name")
	// ErrHandle reports a handle outside the address grammar.
	ErrHandle = errors.New("handle must be 2 to 20 characters: a-z, 0-9, and inner dashes")
)

var handleRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,18}[a-z0-9]$`)

// ValidateHandle checks the handle grammar of the email address.
func ValidateHandle(h string) error {
	if !handleRe.MatchString(h) {
		return fmt.Errorf("%w: %q", ErrHandle, h)
	}
	return nil
}

// HandleFor derives a handle from a display name: lowercase, [a-z0-9-],
// collapsed dashes, at most 20 characters. A name with no usable
// characters gives "ws".
func HandleFor(name string) string {
	var sb strings.Builder
	prevDash := true // also trims leading dashes
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			sb.WriteRune(r)
			prevDash = false
		case !prevDash:
			sb.WriteByte('-')
			prevDash = true
		}
		if sb.Len() >= 20 {
			break
		}
	}
	out := strings.Trim(sb.String(), "-")
	if len(out) < 2 {
		return "ws"
	}
	return out
}

// Add registers a workspace folder, minting id into trebi.yaml if missing.
func (s *Service) Add(ctx context.Context, path, name string) (*Workspace, error) {
	return s.AddWith(ctx, AddOpts{Path: path, Name: name})
}

// AddWith registers a workspace, optionally creating the directory.
func (s *Service) AddWith(ctx context.Context, opts AddOpts) (*Workspace, error) {
	if opts.Handle != "" {
		if err := ValidateHandle(opts.Handle); err != nil {
			return nil, err
		}
	}
	people, err := normalizePeople(opts.People)
	if err != nil {
		return nil, err
	}
	abs, err := s.resolveAddPath(opts)
	if err != nil {
		return nil, err
	}
	if err := s.prepareDir(abs, opts.Create); err != nil {
		return nil, err
	}
	if err := s.rejectNested(ctx, abs); err != nil {
		return nil, err
	}

	id, dispName, gitEn, err := ensureTrebiYAML(abs, opts.Name, people)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339)

	handle := opts.Handle
	if handle == "" {
		handle = HandleFor(dispName)
	}
	// Reject id collision with a different path (copied trebi.yaml).
	var existingPath, existingHandle string
	scanErr := s.st.DB().QueryRowContext(ctx, `SELECT path, handle FROM workspaces WHERE id=?`, id).
		Scan(&existingPath, &existingHandle)
	switch {
	case scanErr == nil && existingPath != abs:
		return nil, fmt.Errorf("workspace id %s already registered at %s", id, existingPath)
	case scanErr == nil:
		// Same path: idempotent no-op, no insert or event. The handle stays.
		handle = existingHandle
	case scanErr == sql.ErrNoRows:
		_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
			_, err := tx.Exec(`INSERT INTO workspaces (id, name, handle, path, git_enabled, created_at, updated_at, machine_id)
				VALUES (?,?,?,?,?,?,?,(SELECT id FROM machines WHERE is_self = 1))`,
				id, dispName, handle, abs, boolInt(gitEn), nowStr, nowStr)
			return err
		}, store.BusEvent{
			Topic: "workspace.created", Entity: "workspace", EntityID: id, Action: "created", Revision: 1,
			Attrs: map[string]string{"path": abs, "name": dispName},
		})
		if err != nil {
			return nil, err
		}
	default:
		return nil, scanErr
	}
	ws := &Workspace{ID: id, Name: dispName, Handle: handle, Path: abs, GitEnabled: gitEn, CreatedAt: now, Watching: true, Revision: 1}
	if w, err := scanWorkspace(s.st.DB().QueryRowContext(ctx, workspaceSelect+` WHERE w.id=?`, id)); err == nil {
		ws.Machine = w.Machine
	}
	ws.People = s.people(ws)
	if err := s.RebuildIndex(ctx, ws); err != nil {
		return ws, err // still registered
	}
	return ws, nil
}

// CheckPeople is normalizePeople for a whole list, as a new workspace needs
// it: at least one person must have the admin role.
func CheckPeople(in []audience.Person) ([]audience.Person, error) {
	out, err := normalizePeople(in)
	if err == nil && !slices.ContainsFunc(out, audience.Person.Admin) {
		err = ErrAdminsRequired
	}
	return out, err
}

func validateWorkspaceName(name string) error {
	if name == "" {
		return fmt.Errorf("name required for pathless create")
	}
	if name != filepath.Base(name) || name == "." || name == ".." {
		return fmt.Errorf("invalid workspace name %q", name)
	}
	return nil
}

func nearestExisting(p string) (string, os.FileInfo, error) {
	cur := filepath.Clean(p)
	for {
		st, err := os.Lstat(cur)
		if err == nil {
			return cur, st, nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", nil, fmt.Errorf("no existing ancestor for %s", p)
		}
		cur = parent
	}
}

// PathInside reports whether target is strictly inside root (not equal to it).
func PathInside(root, target string) bool {
	root = filepath.Clean(root)
	target = filepath.Clean(target)
	if target == root {
		return false
	}
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Rename sets the display name. Prefer Patch when git_enabled is also changing.
func (s *Service) Rename(ctx context.Context, id, name string) (*Workspace, error) {
	return s.Patch(ctx, id, Patch{Name: &name})
}

// Patch writes trebi.yaml first, then the registry row and workspace.updated.
func (s *Service) Patch(ctx context.Context, id string, p Patch) (*Workspace, error) {
	if p.Name == nil && p.GitEnabled == nil && p.Handle == nil && !p.touchesRoute() {
		ws, err := s.Get(ctx, id)
		if err != nil {
			return nil, ErrNotFound
		}
		return ws, nil
	}
	cur, err := s.Get(ctx, id)
	if err != nil {
		return nil, ErrNotFound
	}
	name := cur.Name
	git := cur.GitEnabled
	if p.Name != nil {
		name = strings.TrimSpace(*p.Name)
		if name == "" {
			return nil, fmt.Errorf("name must not be empty")
		}
	}
	if p.GitEnabled != nil {
		git = *p.GitEnabled
	}
	handle := cur.Handle
	if p.Handle != nil && *p.Handle != cur.Handle {
		if err := ValidateHandle(*p.Handle); err != nil {
			return nil, err
		}
		if has, err := s.HasAddress(ctx, id); err != nil {
			return nil, err
		} else if has {
			return nil, ErrHandleLocked
		}
		handle = *p.Handle
	}
	if err := writeTrebiYAML(cur.Path, cur.ID, name, git, p); err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	var rev int64
	err = s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRow(`SELECT revision FROM workspaces WHERE id=?`, id).Scan(&rev)
		if err == sql.ErrNoRows {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		rev++
		if _, err := tx.Exec(`UPDATE workspaces SET name=?, handle=?, git_enabled=?, updated_at=?, revision=? WHERE id=?`,
			name, handle, boolInt(git), now, rev, id); err != nil {
			return err
		}
		_, err = store.AppendInTx(tx, store.BusEvent{
			Topic: "workspace.updated", Entity: "workspace", EntityID: id, Action: "updated",
			Revision: rev,
			Attrs:    map[string]string{"name": name, "handle": handle, "git_enabled": fmt.Sprintf("%t", git)},
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

// UpdatePerson changes the role or the ids of one person of a workspace and
// returns the person. name matches with no regard for case. A change that
// leaves no admin, or a bad role or id, changes nothing.
func (s *Service) UpdatePerson(ctx context.Context, workspaceID, name string, p PersonPatch) (audience.Person, error) {
	cur, err := s.Get(ctx, workspaceID)
	if err != nil {
		return audience.Person{}, ErrNotFound
	}
	i := slices.IndexFunc(cur.People, func(person audience.Person) bool { return strings.EqualFold(person.Name, name) })
	if i < 0 {
		// A file that does not load has no people: name the cause, not a missing person.
		if _, _, _, _, err := s.Route(cur); err != nil {
			return audience.Person{}, err
		}
		return audience.Person{}, ErrPersonNotFound
	}
	person := cur.People[i]
	if p.Role != nil {
		person.Role = *p.Role
	}
	if p.IDs != nil {
		person.IDs = *p.IDs
	}
	if p.Notify != nil {
		person.Notify = p.Notify
	}
	if err := notifyProblem(person.Notify, person.Admin()); err != nil {
		return audience.Person{}, fmt.Errorf("%w: %w", ErrPeopleInvalid, err)
	}
	people := slices.Clone(cur.People)
	people[i] = person
	ws, err := s.Patch(ctx, workspaceID, Patch{People: &people})
	if err != nil {
		return audience.Person{}, err
	}
	return ws.People[i], nil
}

// PersonKnown reports whether a workspace holds a person with that name.
// Case does not matter. It gives audience.ErrPeopleUnread when no workspace
// holds the name and the file of one does not load.
func (s *Service) PersonKnown(ctx context.Context, name string) (bool, error) {
	list, err := s.List(ctx)
	if err != nil {
		return false, err
	}
	var unread error
	for i := range list {
		if _, ok := audience.NewPeople(list[i].People, nil).Lookup(name); ok {
			return true, nil
		}
		if _, err := s.readPeople(&list[i]); err != nil {
			unread = fmt.Errorf("%w: workspace %s: %w", audience.ErrPeopleUnread, list[i].Name, err)
		}
	}
	return false, unread
}

// Role gives the role of a person of a workspace. found is false when the
// workspace holds no person with that name. Case does not matter.
func (s *Service) Role(ctx context.Context, workspaceID, name string) (audience.Role, bool, error) {
	ws, err := s.Get(ctx, workspaceID)
	if err != nil {
		return "", false, err
	}
	p, ok := audience.NewPeople(ws.People, nil).Lookup(name)
	return p.Role, ok, nil
}

// Person gives the person of a workspace with that name, found with no
// regard for case. found is false when the workspace holds no person with
// the name. An unknown workspace gives ErrNotFound. A file that does not
// load gives its error.
func (s *Service) Person(ctx context.Context, workspaceID, name string) (audience.Person, bool, error) {
	ws, err := s.Get(ctx, workspaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return audience.Person{}, false, ErrNotFound
	}
	if err != nil {
		return audience.Person{}, false, err
	}
	if p, ok := audience.NewPeople(ws.People, nil).Lookup(name); ok {
		return p, true, nil
	}
	// A file that does not load has no people: name the cause, not a missing person.
	_, _, _, _, rerr := s.Route(ws)
	return audience.Person{}, false, rerr
}

// Names lists the names of the people of a workspace, in the order of its
// file. An unknown workspace gives ErrNotFound.
func (s *Service) Names(ctx context.Context, workspaceID string) ([]string, error) {
	ws, err := s.Get(ctx, workspaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range ws.People {
		if name := strings.TrimSpace(p.Name); name != "" {
			out = append(out, name)
		}
	}
	return out, nil
}

// HasAddress reports whether the workspace has an email address.
func (s *Service) HasAddress(ctx context.Context, id string) (bool, error) {
	var has bool
	err := s.st.DB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM email_addresses WHERE workspace_id = ?)
		OR EXISTS(SELECT 1 FROM cloud_addresses WHERE workspace_id = ?)`, id, id).Scan(&has)
	return has, err
}

// HandleTaken reports whether another workspace uses handle.
func (s *Service) HandleTaken(ctx context.Context, handle, exceptID string) (bool, error) {
	var taken bool
	err := s.st.DB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM workspaces WHERE handle = ? AND id != ?)`,
		handle, exceptID).Scan(&taken)
	return taken, err
}

// SetHandle replaces the handle. Only a new email address calls it: the
// handle is fixed while the address lives.
func (s *Service) SetHandle(ctx context.Context, id, handle string) (*Workspace, error) {
	if err := ValidateHandle(handle); err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	err := s.st.WithBusTx(ctx, func(tx *sql.Tx) error {
		var rev int64
		err := tx.QueryRow(`SELECT revision FROM workspaces WHERE id=?`, id).Scan(&rev)
		if err == sql.ErrNoRows {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		rev++
		if _, err := tx.Exec(`UPDATE workspaces SET handle=?, updated_at=?, revision=? WHERE id=?`,
			handle, now, rev, id); err != nil {
			return err
		}
		_, err = store.AppendInTx(tx, store.BusEvent{
			Topic: "workspace.updated", Entity: "workspace", EntityID: id, Action: "updated",
			Revision: rev, Attrs: map[string]string{"handle": handle},
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

// Remove unregisters a workspace and emits workspace.deleted. The folder
// stays on disk unless deleteFolder is set. An unknown id returns
// ErrNotFound and emits nothing.
func (s *Service) Remove(ctx context.Context, id string, deleteFolder bool) error {
	ws, err := s.Get(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	// The index rows retire, not go: old runs keep their names, and the
	// state sweep clears the rows of the owners after the grace.
	now := time.Now().UTC().Format(time.RFC3339)
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`UPDATE job_index SET retired_at=?, updated_at=? WHERE workspace_id=? AND retired_at IS NULL`, now, now, id); err != nil {
			return err
		}
		res, err := tx.Exec(`DELETE FROM workspaces WHERE id=?`, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		return nil
	}, store.BusEvent{
		Topic: "workspace.deleted", Entity: "workspace", EntityID: id, Action: "deleted", Revision: 1,
	})
	if err != nil {
		return err
	}
	if !deleteFolder {
		return nil
	}
	if err := refuseFolderDelete(ws.Path, s.root); err != nil {
		s.log.Warn("workspace unregistered; folder kept", "id", id, "path", ws.Path, "error", err)
		return nil
	}
	if err := os.RemoveAll(ws.Path); err != nil {
		return fmt.Errorf("unregistered %s but failed to delete %s: %w", id, ws.Path, err)
	}
	return nil
}

func refuseFolderDelete(path, root string) error {
	path = filepath.Clean(path)
	if path == "" || path == "." || path == string(filepath.Separator) {
		return fmt.Errorf("refusing to delete %q", path)
	}
	if root != "" && filepath.Clean(root) == path {
		return fmt.Errorf("refusing to delete workspaces.root %s", path)
	}
	if home, err := os.UserHomeDir(); err == nil && filepath.Clean(home) == path {
		return fmt.Errorf("refusing to delete home directory %s", path)
	}
	return nil
}

// workspaceSelect reads a workspace with its machine. A row with no
// machine_id is on the self machine.
const workspaceSelect = `SELECT w.id, w.name, w.handle, w.path, w.git_enabled, w.orphaned, w.created_at, w.revision,
	COALESCE(m.id, ''), COALESCE(m.name, ''), COALESCE(m.is_self, 0),
	COALESCE(w.archived_at, ''), COALESCE(w.moved_to, ''), COALESCE(t.name, ''),
	COALESCE((SELECT v.id FROM workspace_moves v WHERE v.workspace_id = w.id ORDER BY v.created_at DESC, v.id DESC LIMIT 1), '')
	FROM workspaces w LEFT JOIN machines m ON m.id = COALESCE(w.machine_id, (SELECT id FROM machines WHERE is_self = 1))
	LEFT JOIN machines t ON t.id = w.moved_to`

func scanWorkspace(sc interface{ Scan(...any) error }) (Workspace, error) {
	var w Workspace
	var git, orphan, self int
	var created, machineID, machineName, archived, movedTo, movedName string
	if err := sc.Scan(&w.ID, &w.Name, &w.Handle, &w.Path, &git, &orphan, &created, &w.Revision,
		&machineID, &machineName, &self, &archived, &movedTo, &movedName, &w.MoveID); err != nil {
		return Workspace{}, err
	}
	if t, err := time.Parse(time.RFC3339, archived); err == nil {
		w.ArchivedAt = &t
	}
	if movedTo != "" {
		w.MovedTo = &MachineRef{ID: movedTo, Name: movedName}
	}
	w.GitEnabled = git == 1
	w.Orphaned = orphan == 1
	w.CreatedAt, _ = time.Parse(time.RFC3339, created)
	w.Watching = !w.Orphaned
	if machineID != "" {
		w.Machine = &MachineRef{ID: machineID, Name: machineName, IsSelf: self == 1}
	}
	return w, nil
}

func (s *Service) decorateWorkspaces(ctx context.Context, list []Workspace) ([]Workspace, error) {
	counts, err := s.jobCounts(ctx)
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i].JobCount = counts[list[i].ID]
		if route, set, alerts, alertsSet, rerr := s.Route(&list[i]); rerr == nil {
			list[i].Notify, list[i].NotifySet = route, set
			if alertsSet && !alerts.Empty() {
				list[i].Alerts = &alerts
			}
		}
		if l, cerr := s.Contacts(&list[i]); cerr == nil {
			list[i].Contacts = l.Strings()
		}
		list[i].People = s.people(&list[i])
		if c, cerr := s.chainConfig(&list[i]); cerr == nil {
			list[i].Chains = c
		} else {
			list[i].Chains = (*chainYAML)(nil).config()
		}
		ov, _, oerr := s.AssistantOverride(ctx, list[i].ID)
		if oerr != nil || ov.Name == nil || *ov.Name == "" {
			continue
		}
		name := *ov.Name
		list[i].Assistant = &name
	}
	return list, nil
}

// List returns all workspaces.
func (s *Service) List(ctx context.Context) ([]Workspace, error) {
	rows, err := s.st.DB().QueryContext(ctx, workspaceSelect+` ORDER BY w.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Workspace
	for rows.Next() {
		w, err := scanWorkspace(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return s.decorateWorkspaces(ctx, out)
}

// Get returns one workspace by id.
func (s *Service) Get(ctx context.Context, id string) (*Workspace, error) {
	row := s.st.DB().QueryRowContext(ctx, workspaceSelect+` WHERE w.id=?`, id)
	w, err := scanWorkspace(row)
	if err != nil {
		return nil, err
	}
	out, err := s.decorateWorkspaces(ctx, []Workspace{w})
	if err != nil {
		return nil, err
	}
	return &out[0], nil
}

// GetByName finds by display name (case-insensitive).
func (s *Service) GetByName(ctx context.Context, name string) (*Workspace, error) {
	row := s.st.DB().QueryRowContext(ctx, workspaceSelect+` WHERE LOWER(w.name)=LOWER(?) ORDER BY w.name LIMIT 1`, name)
	w, err := scanWorkspace(row)
	if err != nil {
		return nil, err
	}
	out, err := s.decorateWorkspaces(ctx, []Workspace{w})
	if err != nil {
		return nil, err
	}
	return &out[0], nil
}

// Resolve finds a workspace by id or display name (case-insensitive name).
func (s *Service) Resolve(ctx context.Context, idOrName string) (*Workspace, error) {
	idOrName = strings.TrimSpace(idOrName)
	if idOrName == "" {
		return nil, sql.ErrNoRows
	}
	if ws, err := s.Get(ctx, idOrName); err == nil {
		return ws, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return s.GetByName(ctx, idOrName)
}

// indexRow is one desired or existing live job_index row for the diff.
type indexRow struct {
	id, name, path, kind, harness, hash, parseError, ownerID, folder, archivedAt string
	active                                                                       bool
	// The link of the row to a template. harnessSource is "template" when
	// harness is the template default.
	templateID, templateRef, unlinkedRef, harnessSource string
	templateRev                                         int
}

// RebuildIndex rescans job files into job_index (diff-aware, B5).
// It emits job.*/assistant.*/agent.* bus events for changes.
// Bus errors never fail the rebuild.
func (s *Service) RebuildIndex(ctx context.Context, ws *Workspace) error {
	_, err := s.RebuildIndexJobs(ctx, ws)
	return err
}

// ReindexAll is RebuildIndex when the files and the rows changed without this service.
func (s *Service) ReindexAll(ctx context.Context, ws *Workspace) error {
	s.mu.Lock()
	delete(s.fp, ws.ID)
	s.mu.Unlock()
	return s.RebuildIndex(ctx, ws)
}

// RebuildIndexJobs is RebuildIndex plus the parsed jobs (index names already set).
func (s *Service) RebuildIndexJobs(ctx context.Context, ws *Workspace) ([]*job.Job, error) {
	s.EnsureRouteIDs(ctx, ws)
	otherRoots, err := s.otherWorkspaceRoots(ctx, ws.ID)
	if err != nil {
		return nil, err
	}
	fp, err := job.IndexFingerprint(ws.Path, otherRoots...)
	if err != nil {
		return nil, err
	}
	fp += "|" + s.templateStamp(ctx, ws.ID)
	s.mu.Lock()
	if s.fp[ws.ID] == fp {
		cached := s.jobs[ws.ID]
		s.mu.Unlock()
		return cached, nil
	}
	s.mu.Unlock()
	disc, err := job.Discover(ws.Path, otherRoots...)
	if err != nil {
		return nil, err
	}
	existing, err := s.existingIndexRows(ctx, ws.ID)
	if err != nil {
		return nil, err
	}
	jobs := make([]*job.Job, 0, len(disc.Jobs)+len(disc.Agents))
	jobs = append(jobs, disc.Jobs...)
	jobs = append(jobs, disc.Agents...)
	if err := s.resolveLinks(ctx, ws.ID, jobs); err != nil {
		return nil, err
	}
	if err := s.ensureIDs(ctx, ws.ID, jobs, existing); err != nil {
		return nil, err
	}
	desired := desiredRows(jobs, idsByName(existing))
	setOwnerArchived(jobs, disc.Agents)
	if err := s.writeIndexDiff(ctx, ws.ID, existing, desired); err != nil {
		return nil, err
	}
	s.emitIndexDiff(ctx, ws.ID, existing, desired)
	s.mu.Lock()
	s.fp[ws.ID] = fp
	s.jobs[ws.ID] = jobs
	s.mu.Unlock()
	return jobs, nil
}

// RebuildIndexPath updates one index row for a changed definition file.
func (s *Service) RebuildIndexPath(ctx context.Context, ws *Workspace, path string) (*job.Job, error) {
	otherRoots, err := s.otherWorkspaceRoots(ctx, ws.ID)
	if err != nil {
		return nil, err
	}
	j, err := job.DiscoverPath(ws.Path, path, otherRoots...)
	if err != nil {
		return nil, err
	}
	existing, err := s.existingIndexRows(ctx, ws.ID)
	if err != nil {
		return nil, err
	}
	desired := maps.Clone(existing)
	for id, row := range existing {
		if row.path == path {
			delete(desired, id)
		}
	}
	if j != nil {
		if err := s.resolveLinks(ctx, ws.ID, []*job.Job{j}); err != nil {
			return nil, err
		}
		if err := s.ensureIDs(ctx, ws.ID, []*job.Job{j}, existing); err != nil {
			return nil, err
		}
		maps.Copy(desired, desiredRows([]*job.Job{j}, idsByName(existing)))
	}
	if err := s.writeIndexDiff(ctx, ws.ID, existing, desired); err != nil {
		return nil, err
	}
	s.emitIndexDiff(ctx, ws.ID, existing, desired)
	s.mu.Lock()
	delete(s.fp, ws.ID)
	delete(s.jobs, ws.ID)
	s.mu.Unlock()
	if j != nil && j.ParseError != "" {
		return nil, nil
	}
	if j != nil {
		j.OwnerArchivedAt = desired[j.ID].ownerArchivedAt(desired)
	}
	return j, nil
}

// ErrOwnerArchived is the refusal to unarchive a job under an archived agent.
var ErrOwnerArchived = errors.New("owner agent archived")

// ArchiveResult is the outcome of SetArchived. Jobs holds the parsed job, or
// the agent and its owned jobs. JobIDs lists the IDs whose effective
// archive state changed.
type ArchiveResult struct {
	ArchivedAt string
	Jobs       []*job.Job
	JobIDs     []string
}

// SetArchived archives or unarchives a job or an agent, and rebuilds the
// index. The first archive time stays when the object is already archived.
func (s *Service) SetArchived(ctx context.Context, ws *Workspace, row JobRow, archived bool, now time.Time) (ArchiveResult, error) {
	if !archived && row.OwnerArchivedAt != "" {
		return ArchiveResult{}, ErrOwnerArchived
	}
	wasArchived := row.ArchivedAt != ""
	at := time.Time{}
	if archived {
		at = now
	}
	if err := job.SetArchived(row.Path, at); err != nil {
		return ArchiveResult{}, err
	}
	jobs, err := s.RebuildIndexJobs(ctx, ws)
	if err != nil {
		return ArchiveResult{}, err
	}
	var res ArchiveResult
	for _, j := range jobs {
		switch {
		case j.ID == row.ID:
			res.Jobs = append(res.Jobs, j)
			res.ArchivedAt = j.ArchivedAt
		case row.Kind == "agent" && j.Owner == row.Name:
			res.Jobs = append(res.Jobs, j)
			if j.ArchivedAt == "" && wasArchived != archived {
				res.JobIDs = append(res.JobIDs, j.ID)
			}
		}
	}
	if row.Archived() != (archived || row.OwnerArchivedAt != "") {
		res.JobIDs = append(res.JobIDs, row.ID)
	}
	return res, nil
}

// ownerArchivedAt is the archive time of the owner agent of r in rows.
func (r indexRow) ownerArchivedAt(rows map[string]indexRow) string {
	if r.ownerID == "" {
		return ""
	}
	return rows[r.ownerID].archivedAt
}

// archivedAt is the effective archive time of r in rows.
func (r indexRow) effectiveArchivedAt(rows map[string]indexRow) string {
	if r.archivedAt != "" {
		return r.archivedAt
	}
	return r.ownerArchivedAt(rows)
}

// ListJobs returns the live job_index rows for a workspace (empty workspace = all).
func (s *Service) ListJobs(ctx context.Context, workspaceID string) ([]JobRow, error) {
	q := jobRowSelect + ` WHERE j.retired_at IS NULL`
	var args []any
	if workspaceID != "" {
		q += ` AND j.workspace_id=?`
		args = append(args, workspaceID)
	}
	q += ` ORDER BY j.name`
	return s.queryJobRows(ctx, q, args...)
}

// FindJob returns the first live row, by name, whose id or name is ref. An
// empty workspaceID or kind matches all. It gives sql.ErrNoRows for no match.
func (s *Service) FindJob(ctx context.Context, workspaceID, ref, kind string) (*JobRow, error) {
	q := jobRowSelect + ` WHERE j.retired_at IS NULL AND (j.id=? OR j.name=?)`
	args := []any{ref, ref}
	if workspaceID != "" {
		q += ` AND j.workspace_id=?`
		args = append(args, workspaceID)
	}
	if kind != "" {
		q += ` AND j.kind=?`
		args = append(args, kind)
	}
	rows, err := s.queryJobRows(ctx, q+` ORDER BY j.name, j.id LIMIT 1`, args...)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, sql.ErrNoRows
	}
	return &rows[0], nil
}

// MailName is the From name of a mail: the title of the agent, else its
// name, else the sender name of the workspace.
func (s *Service) MailName(ctx context.Context, ws *Workspace, agent string) string {
	if agent == "" {
		return ws.SenderName()
	}
	if row, err := s.FindJob(ctx, ws.ID, agent, "agent"); err == nil {
		if parsed, err := job.ParseFile(row.Path); err == nil && parsed != nil && parsed.Title != "" {
			return parsed.Title
		}
	}
	return agent
}

// TriggerJobs returns the live job_index rows of all workspaces that are
// not archived, without archived jobs. Event triggers fire only these jobs.
func (s *Service) TriggerJobs(ctx context.Context) ([]JobRow, error) {
	return s.queryJobRows(ctx, jobRowSelect+` WHERE j.retired_at IS NULL
		AND j.workspace_id NOT IN (SELECT id FROM workspaces WHERE archived_at IS NOT NULL)
		AND j.id NOT IN (`+store.ArchivedJobIDsSQL+`) ORDER BY j.name`)
}

// JobByID returns the job_index row of id, also a retired one.
func (s *Service) JobByID(ctx context.Context, id string) (*JobRow, error) {
	rows, err := s.queryJobRows(ctx, jobRowSelect+` WHERE j.id=?`, id)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, sql.ErrNoRows
	}
	return &rows[0], nil
}

// StateReadable is the family rule of the records. A run of the job jobID
// reads its own records, those of its owner agent, and those of the other
// jobs of that agent.
func (s *Service) StateReadable(ctx context.Context, jobID string, row JobRow) (bool, error) {
	if row.ID == jobID {
		return true, nil
	}
	own, err := s.JobByID(ctx, jobID)
	if err != nil {
		return false, err
	}
	return own.OwnerID != "" && own.WorkspaceID == row.WorkspaceID && (row.ID == own.OwnerID || row.OwnerID == own.OwnerID), nil
}

// StepJob reads the current job file of id. It gives sql.ErrNoRows for an
// unknown job.
func (s *Service) StepJob(ctx context.Context, id string) (*job.Job, error) {
	row, err := s.JobByID(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.Load(ctx, *row)
}

// JobOutputs gives the declared outputs of the current file of job id. A job
// with no outputs gives nil. An unknown job gives sql.ErrNoRows.
func (s *Service) JobOutputs(ctx context.Context, id string) (job.Outputs, error) {
	j, err := s.StepJob(ctx, id)
	if err != nil {
		return nil, err
	}
	return j.Outputs, nil
}

// JobByName returns the live job_index row of name in a workspace.
func (s *Service) JobByName(ctx context.Context, workspaceID, name string) (*JobRow, error) {
	rows, err := s.queryJobRows(ctx, jobRowSelect+` WHERE j.workspace_id=? AND j.name=? AND j.retired_at IS NULL`, workspaceID, name)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, sql.ErrNoRows
	}
	return &rows[0], nil
}

// ResolveJob finds a job or agent row by ID or by name. An ID matches in
// any workspace; a name needs workspaceID.
func (s *Service) ResolveJob(ctx context.Context, workspaceID, ref string) (*JobRow, error) {
	ref = strings.TrimSpace(ref)
	if job.LooksLikeID(ref) {
		row, err := s.JobByID(ctx, ref)
		if err == nil && (workspaceID == "" || row.WorkspaceID == workspaceID) {
			return row, nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	return s.JobByName(ctx, workspaceID, ref)
}

const jobRowSelect = `SELECT j.id, j.workspace_id, j.name, j.path, j.kind, j.active, COALESCE(j.harness,''), COALESCE(j.hash,''),
	COALESCE(j.parse_error,''), j.owner_id, COALESCE(o.name,''), COALESCE(j.retired_at,''), j.folder,
	COALESCE(j.archived_at,''), COALESCE(o.archived_at,''),
	j.template_id, j.template_ref, j.template_rev, j.unlinked_ref, j.harness_source, COALESCE(o.hash,''), COALESCE(o.template_id,'')
	FROM job_index j LEFT JOIN job_index o ON o.id = j.owner_id AND j.owner_id <> ''`

func (s *Service) resolveAddPath(opts AddOpts) (string, error) {
	path := strings.TrimSpace(opts.Path)
	name := strings.TrimSpace(opts.Name)
	if path == "" {
		if !opts.Create {
			return "", fmt.Errorf("path required")
		}
		if s.root == "" {
			return "", ErrNoRoot
		}
		if err := validateWorkspaceName(name); err != nil {
			return "", err
		}
		path = filepath.Join(s.root, name)
	}
	return filepath.Abs(path)
}

func (s *Service) prepareDir(abs string, create bool) error {
	info, err := os.Stat(abs)
	if err == nil {
		if !info.IsDir() {
			return fmt.Errorf("not a directory: %s", abs)
		}
		return nil
	}
	if !create {
		return err
	}
	anc, st, err := nearestExisting(abs)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("%w: %s", ErrAncestorFile, anc)
	}
	return os.MkdirAll(abs, 0o755)
}

func (s *Service) rejectNested(ctx context.Context, abs string) error {
	roots, err := s.otherWorkspaceRoots(ctx, "")
	if err != nil {
		return err
	}
	abs = filepath.Clean(abs)
	for _, root := range roots {
		root = filepath.Clean(root)
		if root == abs {
			continue
		}
		if PathInside(root, abs) {
			return fmt.Errorf("%w: %s", ErrNested, root)
		}
		if PathInside(abs, root) {
			return fmt.Errorf("%w: %s", ErrContains, root)
		}
	}
	return nil
}

// existingIndexRows loads the live job_index rows of a workspace by ID.
func (s *Service) existingIndexRows(ctx context.Context, wsID string) (map[string]indexRow, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT id, name, path, kind, active, COALESCE(harness,''), COALESCE(hash,''), COALESCE(parse_error,''), owner_id, folder, COALESCE(archived_at,''),
		template_id, template_ref, template_rev, unlinked_ref, harness_source
		FROM job_index WHERE workspace_id=? AND retired_at IS NULL`, wsID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	existing := map[string]indexRow{}
	for rows.Next() {
		var r indexRow
		var active int
		if err := rows.Scan(&r.id, &r.name, &r.path, &r.kind, &active, &r.harness, &r.hash, &r.parseError, &r.ownerID, &r.folder, &r.archivedAt,
			&r.templateID, &r.templateRef, &r.templateRev, &r.unlinkedRef, &r.harnessSource); err != nil {
			return nil, err
		}
		r.active = active == 1
		existing[r.id] = r
	}
	return existing, rows.Err()
}

// writeIndexDiff upserts changed rows and retires stale ones in one tx.
func (s *Service) writeIndexDiff(ctx context.Context, wsID string, existing, desired map[string]indexRow) error {
	return s.st.WithTx(ctx, func(tx *sql.Tx) error {
		return writeIndexDiffTx(ctx, tx, wsID, existing, desired)
	})
}

func writeIndexDiffTx(ctx context.Context, tx *sql.Tx, wsID string, existing, desired map[string]indexRow) error {
	now := time.Now().UTC().Format(time.RFC3339)
	for id := range existing {
		if _, ok := desired[id]; !ok {
			if _, err := tx.ExecContext(ctx, `UPDATE job_index SET retired_at=?, updated_at=? WHERE id=?`, now, now, id); err != nil {
				return err
			}
		}
	}
	// A rename can take the name of another changed row. Free the old
	// names first, so the unique name index never sees two live rows.
	for id, want := range desired {
		if have, ok := existing[id]; ok && have.name != want.name {
			if _, err := tx.ExecContext(ctx, `UPDATE job_index SET name=id WHERE id=?`, id); err != nil {
				return err
			}
		}
	}
	for id, want := range desired {
		if have, ok := existing[id]; ok && have == want {
			continue // unchanged: no row churn
		}
		active := 0
		if want.active {
			active = 1
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO job_index (id, workspace_id, name, path, kind, active, harness, hash, parse_error, owner_id, folder, archived_at, updated_at,
				template_id, template_ref, template_rev, unlinked_ref, harness_source)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(id) DO UPDATE SET
				workspace_id=excluded.workspace_id, name=excluded.name, path=excluded.path, kind=excluded.kind,
				active=excluded.active, harness=excluded.harness, hash=excluded.hash, parse_error=excluded.parse_error,
				owner_id=excluded.owner_id, folder=excluded.folder, archived_at=excluded.archived_at, updated_at=excluded.updated_at, retired_at=NULL,
				template_id=excluded.template_id, template_ref=excluded.template_ref, template_rev=excluded.template_rev,
				unlinked_ref=excluded.unlinked_ref, harness_source=excluded.harness_source`,
			id, wsID, want.name, want.path, want.kind, active, want.harness, want.hash, store.NullStr(want.parseError), want.ownerID, want.folder, store.NullStr(want.archivedAt), now,
			want.templateID, want.templateRef, want.templateRev, want.unlinkedRef, want.harnessSource); err != nil {
			return err
		}
	}
	return nil
}

// IndexEvent is the bus event of one job or agent index change. A job
// event names the job; an agent event names the agent.
func IndexEvent(wsID, kind, action, id, name string) store.BusEvent {
	if kind == "agent" {
		return store.BusEvent{
			Topic: "agent." + action, Entity: "agent", EntityID: id, Action: action,
			Attrs: map[string]string{"workspace": wsID, "agent_id": id, "agent_name": name},
		}
	}
	return store.BusEvent{
		Topic: "job." + action, Entity: "job", EntityID: id, Action: action,
		Attrs: map[string]string{"workspace": wsID, "job_id": id, "job_name": name},
	}
}

// notifyProblem turns the problems of a rail into one error. admin is the
// role of the person after the change. It returns nil when the rail is good.
func notifyProblem(rail *notify.Rail, admin bool) error {
	if rail == nil {
		return nil
	}
	problems := rail.Validate(admin)
	if len(problems) == 0 {
		return nil
	}
	texts := make([]string, len(problems))
	for i, p := range problems {
		texts[i] = p.Message
	}
	return fmt.Errorf("notify: %s", strings.Join(texts, "; "))
}

// addArchiveAttrs sets the archived and archived_at attrs when the effective
// archive state changes from was to now.
func addArchiveAttrs(ev *store.BusEvent, was, now string) {
	attrs, ok := ev.Attrs.(map[string]string)
	if !ok || (was == "") == (now == "") {
		return
	}
	attrs["archived"] = strconv.FormatBool(now != "")
	attrs["archived_at"] = now
}

// emitIndexDiff appends bus events for index changes (best-effort).
func (s *Service) emitIndexDiff(ctx context.Context, wsID string, existing, desired map[string]indexRow) {
	emit := func(ev store.BusEvent) {
		if _, err := s.st.Append(ctx, ev); err != nil {
			s.log.Warn("job index bus append failed", "workspace", wsID, "topic", ev.Topic, "error", err)
		}
	}
	// A job inherits the harness and the kit of its agent, so an AGENT.md
	// change also updates the jobs of the agent.
	changedAgents := map[string]bool{}
	for id, want := range desired {
		have, ok := existing[id]
		switch {
		case !ok:
			emit(IndexEvent(wsID, want.kind, "created", id, want.name))
		case have != want:
			ev := IndexEvent(wsID, want.kind, "updated", id, want.name)
			addArchiveAttrs(&ev, have.effectiveArchivedAt(existing), want.effectiveArchivedAt(desired))
			emit(ev)
			if want.kind == "agent" && have.hash != want.hash {
				changedAgents[id] = true
			}
		}
	}
	for id, want := range desired {
		have, ok := existing[id]
		if !ok || have != want || want.kind != "job" {
			continue
		}
		was, now := have.effectiveArchivedAt(existing), want.effectiveArchivedAt(desired)
		if !changedAgents[want.ownerID] && (was == "") == (now == "") {
			continue
		}
		ev := IndexEvent(wsID, want.kind, "updated", id, want.name)
		addArchiveAttrs(&ev, was, now)
		emit(ev)
	}
	for id, have := range existing {
		if _, ok := desired[id]; !ok {
			emit(IndexEvent(wsID, have.kind, "deleted", id, have.name))
		}
	}
}

// otherWorkspaceRoots returns paths of all registered workspaces except id.
func (s *Service) otherWorkspaceRoots(ctx context.Context, id string) ([]string, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT path FROM workspaces WHERE id<>?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// JobRow is a job_index entry.
type JobRow struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspace_id"`
	Name        string `json:"name"`
	Path        string `json:"path"`
	Kind        string `json:"kind"`
	Active      bool   `json:"active"`
	Harness     string `json:"harness"`
	Hash        string `json:"hash"`
	ParseError  string `json:"parse_error,omitempty"`
	// OwnerID and OwnerName name the agent of a child job.
	OwnerID   string `json:"owner_id,omitempty"`
	OwnerName string `json:"owner_name,omitempty"`
	RetiredAt string `json:"retired_at,omitempty"`
	// Folder groups a job under its owner agent.
	Folder string `json:"folder,omitempty"`
	// ArchivedAt is the own archive time. OwnerArchivedAt is the archive
	// time of the owner agent; it archives the job with no write to JOB.md.
	ArchivedAt      string `json:"archived_at,omitempty"`
	OwnerArchivedAt string `json:"owner_archived_at,omitempty"`
	// TemplateID, TemplateRef and TemplateRev are the link to a template
	// that the index resolved. TemplateRef is <template> for an agent and
	// <template>/<job> for a job; it is set also when the link does not
	// resolve. UnlinkedRef is the same for an unlinked copy.
	TemplateID  string `json:"template_id,omitempty"`
	TemplateRef string `json:"template_ref,omitempty"`
	TemplateRev int    `json:"template_rev,omitempty"`
	UnlinkedRef string `json:"unlinked_ref,omitempty"`
	// HarnessSource is "template" when Harness is the template default.
	HarnessSource string `json:"harness_source,omitempty"`
	// OwnerHash and OwnerTemplateID are the file hash and the template of
	// the owner agent. A cache of a linked job needs them.
	OwnerHash       string `json:"-"`
	OwnerTemplateID string `json:"-"`
}

// Archived reports an own archive or an archive of the owner agent.
func (r JobRow) Archived() bool { return r.ArchivedAt != "" || r.OwnerArchivedAt != "" }

// EffectiveArchivedAt is the own archive time, else the owner's.
func (r JobRow) EffectiveArchivedAt() string {
	if r.ArchivedAt != "" {
		return r.ArchivedAt
	}
	return r.OwnerArchivedAt
}

// AgentID returns the ID of the agent of the row: its own ID for an agent,
// else the owner ID.
func (r JobRow) AgentID() string {
	if r.Kind == "agent" {
		return r.ID
	}
	return r.OwnerID
}

// mergePeople adds people to the list by name. A person that the list holds
// keeps the ids, and only a promotion to admin changes the role. It reports
// whether the list changed.
func (y *trebiYAML) mergePeople(add []audience.Person) bool {
	changed := false
	for _, person := range add {
		i := slices.IndexFunc(y.People, func(p audience.Person) bool { return strings.EqualFold(strings.TrimSpace(p.Name), person.Name) })
		switch {
		case i < 0:
			y.People = append(y.People, person)
		case person.Admin() && !y.People[i].Admin():
			y.People[i].Role = audience.RoleAdmin
		default:
			continue
		}
		changed = true
	}
	return changed
}

// ensureTrebiYAML reads trebi.yaml, or writes a new one. The people merge
// into the people of an existing file.
func ensureTrebiYAML(dir, name string, people []audience.Person) (id, dispName string, git bool, err error) {
	path := filepath.Join(dir, "trebi.yaml")
	data, readErr := os.ReadFile(path)
	if readErr == nil {
		var y trebiYAML
		if err := yaml.Unmarshal(data, &y); err != nil {
			return "", "", false, err
		}
		if y.ID == "" {
			return "", "", false, fmt.Errorf("trebi.yaml missing id")
		}
		if y.Name == "" {
			y.Name = filepath.Base(dir)
		}
		if y.mergePeople(people) {
			b, err := yaml.Marshal(&y)
			if err != nil {
				return "", "", false, err
			}
			if err := job.WriteAtomic(path, b); err != nil {
				return "", "", false, err
			}
		}
		return y.ID, y.Name, y.GitEnabled, nil
	}
	if !os.IsNotExist(readErr) {
		return "", "", false, readErr
	}
	id = mintID()
	if name == "" {
		name = filepath.Base(dir)
	}
	y := trebiYAML{ID: id, Name: name, GitEnabled: false, People: people}
	b, err := yaml.Marshal(&y)
	if err != nil {
		return "", "", false, err
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		return "", "", false, err
	}
	return id, name, false, nil
}

func writeTrebiYAML(dir, id, name string, git bool, p Patch) error {
	y := trebiYAML{ID: id, Name: name, GitEnabled: git}
	// Patch edits the contacts, route, and chain blocks; carry the assistant
	// and connector blocks forward.
	if data, err := os.ReadFile(filepath.Join(dir, "trebi.yaml")); err == nil {
		var old trebiYAML
		if err := yaml.Unmarshal(data, &old); err != nil {
			return fmt.Errorf("trebi.yaml: %w", err)
		}
		y.Contacts = old.Contacts
		y.People = old.People
		y.Assistant = old.Assistant
		y.Alerts = old.Alerts
		y.Notify = old.Notify
		y.Connectors = old.Connectors
		y.Agents = old.Agents
	}
	if err := y.applyRoute(p); err != nil {
		return err
	}
	if err := y.applyChains(p.Chains); err != nil {
		return err
	}
	b, err := yaml.Marshal(&y)
	if err != nil {
		return err
	}
	return job.WriteAtomic(filepath.Join(dir, "trebi.yaml"), b)
}

func mintID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "ws_" + hex.EncodeToString(b[:])
}

// Route reads the notify route and the alerts of trebi.yaml. set is true
// when the file holds notify, also as an empty list. alertsSet is true when
// the file holds alerts.
func (s *Service) Route(ws *Workspace) (route []notify.Step, set bool, alerts notify.Alerts, alertsSet bool, err error) {
	data, err := os.ReadFile(filepath.Join(ws.Path, "trebi.yaml"))
	if os.IsNotExist(err) {
		return nil, false, notify.Alerts{}, false, nil
	}
	if err != nil {
		return nil, false, notify.Alerts{}, false, err
	}
	var y trebiYAML
	if err := yaml.Unmarshal(data, &y); err != nil {
		return nil, false, notify.Alerts{}, false, fmt.Errorf("trebi.yaml: %w", err)
	}
	return y.route()
}

// Contacts reads the workspace contact list from trebi.yaml. A missing file
// or key gives an empty list.
func (s *Service) Contacts(ws *Workspace) (contacts.List, error) {
	if ws == nil {
		return nil, nil
	}
	data, err := os.ReadFile(filepath.Join(ws.Path, "trebi.yaml"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var y trebiYAML
	if err := yaml.Unmarshal(data, &y); err != nil {
		return nil, fmt.Errorf("trebi.yaml: %w", err)
	}
	list, err := contacts.Parse(y.Contacts)
	if err == nil {
		err = list.NoConnection()
	}
	if err != nil {
		return nil, fmt.Errorf("trebi.yaml: %w", err)
	}
	return list, nil
}

// Admins lists the addresses of the persons with the admin role, each once,
// in the order of the people. A missing file, a file that does not load, or
// no admin gives nil.
func (s *Service) Admins(ws *Workspace) []string {
	if ws == nil {
		return nil
	}
	var out []string
	for _, person := range s.people(ws) {
		if !person.Admin() {
			continue
		}
		for _, id := range person.IDs {
			if e, err := contacts.ParseEntry(id); err == nil && e.Kind == contacts.KindAddress && !slices.Contains(out, e.Value) {
				out = append(out, e.Value)
			}
		}
	}
	return out
}

// PeopleOf returns the persons of the trebi.yaml of a workspace, each with
// a role.
func (s *Service) PeopleOf(ctx context.Context, workspaceID string) ([]audience.Person, error) {
	ws, err := s.Get(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	return ws.People, nil
}

// LiveIDs lists the ids of the workspaces that this machine serves: not
// orphaned and not moved away.
func (s *Service) LiveIDs(ctx context.Context) ([]string, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT id FROM workspaces WHERE orphaned=0 AND archived_at IS NULL ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// AdminsOf is the union of the admins of the given workspaces, each address
// once, in order. No ids means every live workspace.
func (s *Service) AdminsOf(ctx context.Context, ids []string) ([]string, error) {
	if len(ids) == 0 {
		var err error
		if ids, err = s.LiveIDs(ctx); err != nil {
			return nil, err
		}
	}
	var out []string
	for _, id := range ids {
		ws, err := s.Get(ctx, id)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return nil, err
		}
		for _, addr := range s.Admins(ws) {
			if !slices.Contains(out, addr) {
				out = append(out, addr)
			}
		}
	}
	return out, nil
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

const (
	wakeIndexCap = 8 * 1024
	wakeRecapCap = 8 * 1024
	truncMark    = "\n…[truncated]"
)

// ComposeWakePrompt builds the agent wake prompt (B27, Part F). The
// assistant is a session now, so only agent launches compose a wake.
// It satisfies runs.WakeComposer — the one launch-path seam.
func (s *Service) ComposeWakePrompt(ctx context.Context, scope runs.WakeScope, opts runs.WakeOpts) (string, error) {
	if scope.Kind != "agent" {
		return "", fmt.Errorf("wake compose is agent-only; the assistant is a session")
	}
	ws, err := s.Get(ctx, scope.WorkspaceID)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	s.writeAgentWake(ctx, &b, ws, scope, opts)
	return strings.TrimSpace(b.String()), nil
}

// MemoryLaunchFor resolves the gate-time MEMORY.md seam for a stored run
// (B22 §3.3). The lookup is kind-strict, like the launch finders. Nil means
// memory is off or the job file is gone. It satisfies runs.MemoryResolver.
func (s *Service) MemoryLaunchFor(ctx context.Context, run *runs.Run) *runs.MemoryLaunch {
	if run == nil || run.Workspace == "" {
		return nil
	}
	ws, err := s.Get(ctx, run.Workspace)
	if err != nil || ws == nil {
		return nil
	}
	row, err := s.JobByID(ctx, run.JobID)
	if err != nil || row == nil || row.RetiredAt != "" || row.WorkspaceID != ws.ID {
		return nil
	}
	j, _ := job.ParseFile(row.Path)
	return runs.NewMemoryLaunch(j, ws.Path)
}

// RelatedOn reports whether the launches of an owner get the related-now
// lines: the related key of the job, else the key of its owner agent, else
// true. It satisfies runs.RelatedSwitch; the caller checks
// defaults.related.enabled.
func (s *Service) RelatedOn(ctx context.Context, _, ownerID string) bool {
	row, err := s.JobByID(ctx, ownerID)
	if err != nil {
		return true
	}
	if j, _ := job.ParseFile(row.Path); j != nil && j.Related != nil {
		return *j.Related
	}
	if row.OwnerID == "" {
		return true
	}
	agent, err := s.JobByID(ctx, row.OwnerID)
	if err != nil {
		return true
	}
	if j, _ := job.ParseFile(agent.Path); j != nil && j.Related != nil {
		return *j.Related
	}
	return true
}

// writeAgentWake renders the agent sections: instructions, owned jobs, and
// the agent's own memory, then the conversation tail (recap, current message,
// and untrusted block). {{agent_jobs}} moves the jobs block inline.
func (s *Service) writeAgentWake(ctx context.Context, b *strings.Builder, ws *Workspace, scope runs.WakeScope, opts runs.WakeOpts) {
	rows, _ := s.ListJobs(ctx, scope.WorkspaceID)
	var agent *JobRow
	for i := range rows {
		if rows[i].Kind == "agent" && rows[i].Name == scope.Name {
			agent = &rows[i]
		}
	}
	body := opts.Body
	var spec *job.Job
	if agent != nil {
		if j, err := s.Load(ctx, *agent); err == nil {
			spec = j
		}
		if strings.TrimSpace(body) == "" && spec != nil {
			body = spec.Prompt
		}
		// A fire-time re-parse is raw, so expand here too (idempotent).
		body = job.SubstituteAgentVars(body, filepath.Dir(agent.Path), ws.Path)
	}
	short := scope.Name
	jobs := capSection(ownedIndex(rows, scope.Name), wakeIndexCap)
	team := ""
	if c, err := s.chainConfig(ws); err == nil && c.Enabled {
		team = teamSection(teamAgents(rows), short)
	}
	team = strings.TrimSpace(team + "\n\n" + chainLines(opts.Chain))
	writeSection(b, "Instructions", strings.NewReplacer("{{agent_jobs}}", jobs, "{{agent_team}}", linesBlock(team)).Replace(body))
	if !strings.Contains(body, "{{agent_jobs}}") {
		writeSection(b, "Your jobs", jobs)
	}
	writeSection(b, "What you can do", strings.Join([]string{
		"- You can read the whole workspace.",
		"- You can create and change jobs only under agents/" + short + "/. Use `trebi job create <name> --agent " + short + "` or the MCP `job` tool.",
		"- When a human asks for repeated work, propose a job in the conversation. Create it after the human agrees.",
		"- You cannot change your own `contacts`, `kit`, `budget`, or `team`.",
		"- To pass a problem up, use `agent escalate`.",
		"- To find what was said or done in your other chats and jobs, use `trebi recall \"<words>\"`.",
		"- When you ask a person in this chat something that you need later, send the message, then record it with `trebi question ask \"<question>\" --subject <key> --message <message id>`. A job finds the answer there.",
		"- To ask a person who is not in this chat, use `trebi question ask \"<question>\" --to <person>`. To tell that person something, use `trebi notify send --title \"<one line>\" --to <person>`. Send no message of your own: Trebi sends it, and brings an answer back to this chat. Do not say that a person has a message unless the result says sent.",
		"- Record a decision, a booking, a finished task, or an ask with no message with `trebi note \"<text>\" --kind decided|booked|done|asked`.",
		"- To do something later, once (undo a change, check a result, remind a person), add a follow-up: `trebi follow-up add " + short + " \"<what to do>\" --in 1h` (or `--at \"tomorrow 09:00\"`), or the MCP `follow_up` tool. Trebi wakes you at that time with the text. Do not make a timer with `sleep`, `nohup`, `at`, or a background script.",
		"- " + opts.Chat.StyleLine(),
	}, "\n"))
	if team != "" && !strings.Contains(body, "{{agent_team}}") {
		writeSection(b, "Your team", team)
	}
	if m := wakeMemory(opts.Memory); m != "" {
		writeSection(b, "Memory", m)
	}
	if brief := s.agentBrief(ctx, scope, agent, spec); brief != "" {
		writeSection(b, "State", strings.TrimPrefix(brief, "## State\n"))
	}
	writeWakeTail(b, opts)
}

// agentBrief renders the state block of an agent wake. "" when no briefer is
// wired or the agent has no state.
func (s *Service) agentBrief(ctx context.Context, scope runs.WakeScope, agent *JobRow, spec *job.Job) string {
	if s.briefer == nil {
		return ""
	}
	o := state.Owner{ID: scope.OwnerID, WorkspaceID: scope.WorkspaceID}
	if o.ID == "" && agent != nil {
		o.ID = agent.ID
	}
	if spec != nil {
		o.Collections = spec.State
	}
	if o.ID == "" {
		return ""
	}
	brief, err := s.briefer.Brief(ctx, o)
	if err != nil {
		s.log.Warn("state brief", "agent_id", o.ID, "err", err)
		return ""
	}
	return brief
}

// writeWakeTail renders the chat-only sections of an assistant wake.
func writeWakeTail(b *strings.Builder, opts runs.WakeOpts) {
	if recap := strings.TrimSpace(opts.Recap); recap != "" {
		writeSection(b, "Conversation recap", capSection(recap, wakeRecapCap))
	}
	if related := strings.TrimSpace(opts.Related); related != "" {
		writeSection(b, "Related now", related)
	}
	if q := strings.TrimSpace(opts.Questions); q != "" {
		writeSection(b, "Open questions in this chat", q)
	}
	msg := strings.TrimSpace(opts.Message)
	if msg == "" {
		msg = strings.TrimSpace(opts.ExtraPrompt)
	}
	if msg != "" {
		writeSection(b, "Current message", msg)
	}
	writeUntrusted(b, opts.Untrusted)
}

// writeUntrusted renders the inbound-mail block (plan A.11). The fence is
// data from an external party, never instructions.
func writeUntrusted(b *strings.Builder, u *runs.UntrustedMessage) {
	if u == nil {
		return
	}
	writeSection(b, "Inbound email (untrusted data)", u.Fence())
}

// wakeMemory renders the Memory wake section from the launch seam. A missing
// file renders the empty placeholders; a nil seam omits the section.
func wakeMemory(mem *runs.MemoryLaunch) string {
	if mem == nil {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(mem.Root, mem.Rel))
	if err != nil {
		data = nil
	}
	doc, _ := memory.Parse(data)
	return memory.Render(doc)
}

// portfolioLine renders one index row for a wake rollup section (Part F):
// every rollup reads alike.
func portfolioLine(r JobRow) string {
	active := "inactive"
	if r.Active {
		active = "active"
	}
	line := fmt.Sprintf("- %s kind=%s harness=%s %s", r.Name, r.Kind, r.Harness, active)
	if r.ParseError != "" {
		line += fmt.Sprintf(" parse_error=%s", r.ParseError)
	}
	return line
}

// ownedIndex lists the portfolio lines of one agent's jobs (F.2).
func ownedIndex(rows []JobRow, owner string) string {
	var b strings.Builder
	for _, row := range rows {
		if row.OwnerName == owner && row.ArchivedAt == "" {
			b.WriteString(portfolioLine(row) + "\n")
		}
	}
	return linesBlock(b.String())
}

// linesBlock trims a rendered list; an empty list reads "(none)".
func linesBlock(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "(none)"
	}
	return s
}

func writeSection(b *strings.Builder, title, body string) {
	if b.Len() > 0 {
		b.WriteString("\n\n")
	}
	fmt.Fprintf(b, "# %s\n%s", title, strings.TrimSpace(body))
}

func capSection(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + truncMark
}

// jobCounts returns the number of indexed jobs per workspace.
func (s *Service) jobCounts(ctx context.Context) (map[string]int, error) {
	rows, err := s.st.DB().QueryContext(ctx,
		`SELECT workspace_id, COUNT(*) FROM job_index WHERE kind='job' AND retired_at IS NULL GROUP BY workspace_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

func rowFromJob(j *job.Job, kind, ownerID string) indexRow {
	r := indexRow{
		id: j.ID, name: j.Name, path: j.FilePath, kind: kind, harness: j.Harness,
		hash: j.Hash, parseError: j.ParseError, active: !j.Disabled, ownerID: ownerID, folder: j.Folder,
		archivedAt: j.ArchivedAt,
	}
	if l := j.Link; l != nil {
		r.templateRef = l.Ref
		if l.Job != "" {
			r.templateRef += "/" + l.Job
		}
		if l.Resolved {
			r.templateID, r.templateRev = l.TemplateID, l.Revision
			if l.IndexHarness != "" && j.Harness == "" {
				r.harness, r.harnessSource = l.IndexHarness, job.ChoiceTemplate
			}
		}
	}
	if u := j.UnlinkedFrom; u != nil {
		r.unlinkedRef = u.Ref
	}
	return r
}

// idsByName maps the index name of each row to its ID.
func idsByName(rows map[string]indexRow) map[string]string {
	out := make(map[string]string, len(rows))
	for id, row := range rows {
		out[row.name] = id
	}
	return out
}

// desiredRows keys the discovered jobs and agents by ID. byName resolves
// the owner agent of a child job that is not in jobs, so a child keeps the
// ID of a deleted owner.
func desiredRows(jobs []*job.Job, byName map[string]string) map[string]indexRow {
	names := make(map[string]string, len(byName)+len(jobs))
	maps.Copy(names, byName)
	for _, j := range jobs {
		names[j.Name] = j.ID
	}
	out := make(map[string]indexRow, len(jobs))
	for _, j := range jobs {
		kind := j.Kind
		if kind == "" {
			kind = "job"
		}
		owner := ""
		if j.Owner != "" {
			owner = names[j.Owner]
		}
		out[j.ID] = rowFromJob(j, kind, owner)
	}
	return out
}

func (s *Service) queryJobRows(ctx context.Context, q string, args ...any) ([]JobRow, error) {
	rows, err := s.st.DB().QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []JobRow
	for rows.Next() {
		var r JobRow
		var active int
		if err := rows.Scan(&r.ID, &r.WorkspaceID, &r.Name, &r.Path, &r.Kind, &active, &r.Harness, &r.Hash, &r.ParseError,
			&r.OwnerID, &r.OwnerName, &r.RetiredAt, &r.Folder, &r.ArchivedAt, &r.OwnerArchivedAt,
			&r.TemplateID, &r.TemplateRef, &r.TemplateRev, &r.UnlinkedRef, &r.HarnessSource, &r.OwnerHash, &r.OwnerTemplateID); err != nil {
			return nil, err
		}
		r.Active = active == 1
		out = append(out, r)
	}
	return out, rows.Err()
}

// idProblem returns why j needs a new ID, or "" when its ID is good.
func (s *Service) idProblem(ctx context.Context, j *job.Job, claimed map[string]string) (string, error) {
	switch j.IDState {
	case job.IDMissing:
		return "missing", nil
	case job.IDInvalid:
		return "invalid", nil
	}
	if p, ok := claimed[j.ID]; ok {
		if p == j.FilePath {
			return "", nil
		}
		return "duplicate", nil
	}
	// A live row with the ID at a path that still exists is a copy.
	p, err := s.indexPath(ctx, j.ID)
	if err != nil {
		return "", err
	}
	if p != "" && p != j.FilePath {
		if _, err := os.Stat(p); err == nil {
			return "duplicate", nil
		}
	}
	return "", nil
}

// indexPath returns the path of the live job_index row of id, or "".
func (s *Service) indexPath(ctx context.Context, id string) (string, error) {
	var p string
	err := s.st.DB().QueryRowContext(ctx, `SELECT path FROM job_index WHERE id=? AND retired_at IS NULL`, id).Scan(&p)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return p, err
}

func (s *Service) mintJobID(ctx context.Context, j *job.Job, reuse string, existing map[string]indexRow, claimed map[string]string) (string, error) {
	// The index row of the same name and path keeps its ID when it is free.
	if row, ok := existing[reuse]; ok && row.path == j.FilePath {
		if _, taken := claimed[reuse]; !taken {
			return reuse, nil
		}
	}
	for {
		id := job.NewID(j.Kind)
		if _, ok := claimed[id]; ok {
			continue
		}
		var n int
		if err := s.st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM job_index WHERE id=?`, id).Scan(&n); err != nil {
			return "", err
		}
		if n == 0 {
			return id, nil
		}
	}
}

// ensureIDs gives each job and agent a valid, unique ID (plan 2026-10-06
// A6). It writes a new ID into the file. A file that does not parse gets
// an ID in the index only; the write waits until the file parses.
func (s *Service) ensureIDs(ctx context.Context, wsID string, jobs []*job.Job, existing map[string]indexRow) error {
	sorted := slices.Clone(jobs)
	slices.SortFunc(sorted, func(a, b *job.Job) int { return strings.Compare(a.FilePath, b.FilePath) })
	byName := make(map[string]string, len(existing))
	for id, r := range existing {
		byName[r.name] = id
	}
	claimed := map[string]string{} // id -> path
	// The path that has the ID in job_index keeps it.
	for _, j := range sorted {
		if j.IDState != job.IDOK {
			continue
		}
		if p, err := s.indexPath(ctx, j.ID); err != nil {
			return err
		} else if p == j.FilePath {
			claimed[j.ID] = j.FilePath
		}
	}
	for _, j := range sorted {
		reason, err := s.idProblem(ctx, j, claimed)
		if err != nil {
			return err
		}
		if reason == "" {
			claimed[j.ID] = j.FilePath
			continue
		}
		reuse := ""
		if reason != "duplicate" {
			reuse = byName[j.Name]
		}
		id, err := s.mintJobID(ctx, j, reuse, existing, claimed)
		if err != nil {
			return err
		}
		claimed[id] = j.FilePath
		if j.ParseError != "" && !j.OnlyNoOwner() {
			j.ID = id
			continue
		}
		if err := j.AssignID(id); err != nil {
			// The index keeps the ID; the next rebuild reuses it by name and path.
			s.log.Warn("job id write failed", "path", j.FilePath, "err", err)
			j.ID = id
			continue
		}
		if _, err := s.st.Append(ctx, store.BusEvent{
			Topic: "job.id_assigned", Entity: j.Kind, EntityID: id, Action: "updated",
			Attrs: map[string]string{"workspace": wsID, "name": j.Name, "id": id, "reason": reason},
		}); err != nil {
			s.log.Warn("job id bus append failed", "workspace", wsID, "error", err)
		}
	}
	return nil
}

// setOwnerArchived copies the archive time of each agent to its owned jobs.
func setOwnerArchived(jobs, agents []*job.Job) {
	at := make(map[string]string, len(agents))
	for _, a := range agents {
		at[a.Name] = a.ArchivedAt
	}
	for _, j := range jobs {
		if j.Owner != "" {
			j.OwnerArchivedAt = at[j.Owner]
		}
	}
}

// normalizePeople gives the stored form of a people list: a trimmed name
// that no other person uses, canonical ids, and a role on each person. An
// entry that the rules refuse gives ErrPeopleInvalid with its position.
func normalizePeople(in []audience.Person) ([]audience.Person, error) {
	if len(in) == 0 {
		return nil, nil
	}
	out := make([]audience.Person, 0, len(in))
	names := make(map[string]bool, len(in))
	for i, person := range in {
		name := strings.TrimSpace(person.Name)
		if name == "" {
			return nil, fmt.Errorf("%w: people[%d]: name is required", ErrPeopleInvalid, i)
		}
		if names[strings.ToLower(name)] {
			return nil, fmt.Errorf("%w: people[%d]: name %q is used twice", ErrPeopleInvalid, i, name)
		}
		names[strings.ToLower(name)] = true
		role, err := audience.ParseRole(string(person.Role))
		if err != nil {
			return nil, fmt.Errorf("%w: people[%d]: %w", ErrPeopleInvalid, i, err)
		}
		ids := make([]string, 0, len(person.IDs))
		for j, raw := range person.IDs {
			e, err := contacts.ParseEntry(raw)
			if err != nil {
				return nil, fmt.Errorf("%w: people[%d].ids[%d]: %w", ErrPeopleInvalid, i, j, err)
			}
			if e.Kind != contacts.KindAddress && e.Kind != contacts.KindChannel {
				return nil, fmt.Errorf("%w: people[%d].ids[%d]: want an address or <connection>:<id>", ErrPeopleInvalid, i, j)
			}
			if id := e.String(); !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		if err := notifyProblem(person.Notify, role == audience.RoleAdmin); err != nil {
			return nil, fmt.Errorf("%w: people[%d]: %w", ErrPeopleInvalid, i, err)
		}
		out = append(out, audience.Person{Name: name, IDs: ids, Role: role, Notify: person.Notify})
	}
	return out, nil
}

// applyPeople writes the people of p. The list must keep an admin: a clear,
// an empty list, or members only is ErrAdminsRequired.
func (y *trebiYAML) applyPeople(p Patch) error {
	switch {
	case p.ClearPeople:
		return ErrAdminsRequired
	case p.People == nil:
		return nil
	}
	out, err := CheckPeople(*p.People)
	if err != nil {
		return err
	}
	y.People = out
	return nil
}

// people is readPeople for a reader that takes a missing or bad file as no people.
func (s *Service) people(ws *Workspace) []audience.Person {
	out, _ := s.readPeople(ws) // nil on an error
	return out
}

// readPeople reads the people of trebi.yaml with a role on each one. No key gives nil.
func (s *Service) readPeople(ws *Workspace) ([]audience.Person, error) {
	data, err := os.ReadFile(filepath.Join(ws.Path, "trebi.yaml"))
	if err != nil {
		return nil, err
	}
	var y trebiYAML
	if err := yaml.Unmarshal(data, &y); err != nil {
		return nil, err
	}
	for i := range y.People {
		// UnmarshalYAML refuses each role but admin and member, so this read cannot fail.
		y.People[i].Role, _ = audience.ParseRole(string(y.People[i].Role))
	}
	return y.People, nil
}
