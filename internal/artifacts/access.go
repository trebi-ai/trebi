package artifacts

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
)

// States of the access of an artifact to one operation.
const (
	AccessPending = "pending"
	AccessAllowed = "allowed"
	AccessDenied  = "denied"
)

// Modes of an allowed write operation. ModeAsk shows the confirm dialog of
// the page host. ModeAllow runs the write with no dialog. The mode never
// changes the gate of the operation of the connection.
const (
	ModeAsk   = "ask"
	ModeAllow = "allow"
)

var (
	ErrPendingAccess = errors.New("the access of this artifact to an operation waits for the user")
	ErrNotAllowed    = errors.New("the user did not allow this artifact to use the operation")
	ErrDenied        = errors.New("the user did not allow this call")
)

// Grant is the access of one artifact to one operation, with the labels and
// the gate for the person.
type Grant struct {
	Connection       string           `json:"connection"`
	ConnectionLabel  string           `json:"connection_label"`
	Operation        string           `json:"operation"`
	OperationLabel   string           `json:"operation_label"`
	Write            bool             `json:"write"`
	State            string           `json:"state"`
	Mode             string           `json:"mode"`
	Gate             manifest.OpState `json:"gate,omitempty"`
	RequestedVersion int              `json:"requested_version"`
	DecidedBy        string           `json:"decided_by,omitempty"`
	DecidedAt        *time.Time       `json:"decided_at,omitempty"`
}

// opField is one operation of a manifest with the field that names it.
type opField struct {
	OpRef
	field string
}

// withFields names each operation of ops with the field of the manifest that
// declares it. core.RequiredOps and opFields read the manifest in the same
// order and skip the same references.
func withFields(ops []OpRef, m *Manifest) []opField {
	fields := opFields(m)
	out := make([]opField, len(ops))
	for i, op := range ops {
		out[i] = opField{OpRef: op}
		if i < len(fields) {
			out[i].field = fields[i]
		}
	}
	return out
}

// opFields lists the manifest field of each operation that a manifest names,
// in the order of core.RequiredOps: the read list, the write list, then the
// dataset sources.
func opFields(m *Manifest) []string {
	var fields []string
	var lists map[string][]json.RawMessage
	if raw, ok := m.Capabilities[string(core.CapConnectors)]; ok {
		_ = json.Unmarshal(raw, &lists)
	}
	for _, kind := range []string{"read", "write"} {
		for i := range lists[kind] {
			fields = append(fields, fmt.Sprintf("manifest.capabilities.connectors.%s[%d]", kind, i))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(m.Datasets)) {
		var ds struct {
			Source json.RawMessage `json:"source"`
		}
		if json.Unmarshal(m.Datasets[name], &ds) != nil || len(ds.Source) == 0 || ds.Source[0] != '{' {
			continue
		}
		fields = append(fields, "manifest.datasets."+name+".source")
	}
	return fields
}

// checkOps checks that each operation exists and that each read operation is
// read-only.
func (s *Service) checkOps(ctx context.Context, ws string, ops []opField) error {
	if s.ops == nil {
		return nil
	}
	var errs []FieldError
	lists := map[string][]connectors.OperationView{}
	listErr := map[string]error{}
	for i, op := range ops {
		field := fmt.Sprintf("operations[%d]", i)
		if op.field != "" {
			field = op.field
		}
		list, seen := lists[op.Connection]
		if !seen && listErr[op.Connection] == nil {
			var err error
			if list, err = s.ops.List(ctx, ws, op.Connection, false); err != nil {
				listErr[op.Connection] = err
			}
			lists[op.Connection] = list
		}
		if err := listErr[op.Connection]; err != nil {
			errs = append(errs, FieldError{Field: field + ".connection", Message: err.Error()})
			continue
		}
		at := slices.IndexFunc(list, func(o connectors.OperationView) bool { return o.Name == op.Operation && !o.Tool })
		switch {
		case at < 0:
			errs = append(errs, FieldError{Field: field + ".operation",
				Message: fmt.Sprintf("%s has no operation %s", op.Connection, op.Operation)})
		case !op.Write && !list[at].ReadOnly:
			errs = append(errs, FieldError{Field: field + ".operation",
				Message: fmt.Sprintf("%s of %s is not read-only", op.Operation, op.Connection)})
		}
	}
	if len(errs) > 0 {
		return &InvalidError{Fields: errs}
	}
	return nil
}

// unrecorded keeps the operations that artifact id has no access row for.
// The row of an operation exists only after a check, so a later save does
// not check it again.
func (s *Service) unrecorded(ctx context.Context, tx *sql.Tx, id string, ops []opField) ([]opField, error) {
	if id == "" {
		return ops, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT connection, operation FROM artifact_access WHERE artifact_id=?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	have := map[string]bool{}
	for rows.Next() {
		var c, o string
		if err := rows.Scan(&c, &o); err != nil {
			return nil, err
		}
		have[c+"."+o] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(ops), func(op opField) bool { return have[op.Key()] }), nil
}

// requestAccess records the operations of version n. A save of the user
// allows each operation. A save of any other writer adds each new operation
// as pending and returns those; an operation that has a row keeps its state.
func (s *Service) requestAccess(ctx context.Context, tx *sql.Tx, a *Artifact, n int, ops []OpRef, o Origin) ([]OpRef, error) {
	ts := fmtTime(s.now())
	seen := map[string]int{}
	var uniq []OpRef
	for _, op := range ops {
		if at, ok := seen[op.Key()]; ok {
			uniq[at].Write = uniq[at].Write || op.Write
			continue
		}
		seen[op.Key()] = len(uniq)
		uniq = append(uniq, op)
	}
	var added []OpRef
	for _, op := range uniq {
		if o.Kind == OriginUser {
			_, err := tx.ExecContext(ctx, `INSERT INTO artifact_access (artifact_id, connection, operation, write, state, requested_version,
  decided_by, decided_at, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?)
  ON CONFLICT (artifact_id, connection, operation) DO UPDATE SET state=excluded.state, decided_by=excluded.decided_by,
  decided_at=excluded.decided_at, updated_at=excluded.updated_at`,
				a.ID, op.Connection, op.Operation, op.Write, AccessAllowed, n, OriginUser, ts, ts, ts)
			if err != nil {
				return nil, err
			}
			continue
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO artifact_access (artifact_id, connection, operation, write, state, requested_version,
  created_at, updated_at) VALUES (?,?,?,?,?,?,?,?) ON CONFLICT (artifact_id, connection, operation) DO NOTHING`,
			a.ID, op.Connection, op.Operation, op.Write, AccessPending, n, ts, ts)
		if err != nil {
			return nil, err
		}
		if c, _ := res.RowsAffected(); c > 0 {
			added = append(added, op)
		}
	}
	return added, nil
}

func accessSubject(id string) string { return "artifact/" + id + "/access" }

// raiseAccess raises the inbox item for the pending operations of a. The
// body lists every pending operation, so a second raise keeps it complete.
func (s *Service) raiseAccess(ctx context.Context, a *Artifact) {
	if s.alerts == nil {
		return
	}
	grants, err := s.Access(ctx, a.ID)
	if err != nil {
		s.log.Warn("artifact access item", "artifact_id", a.ID, "err", err)
		return
	}
	var labels, lines []string
	for _, g := range grants {
		if g.State != AccessPending {
			continue
		}
		if !slices.Contains(labels, g.ConnectionLabel) {
			labels = append(labels, g.ConnectionLabel)
		}
		verb := "Can read"
		if g.Write {
			verb = "Can change"
		}
		lines = append(lines, fmt.Sprintf("%s: %s, %s", verb, g.ConnectionLabel, g.OperationLabel))
	}
	if len(lines) == 0 {
		return
	}
	opts := alerts.RaiseOpts{Kind: alerts.KindArtifactAccess, Subject: accessSubject(a.ID), WorkspaceID: a.Workspace,
		Title: fmt.Sprintf("Allow %s to use %s?", a.Title, strings.Join(labels, ", ")), Body: strings.Join(lines, "\n")}
	if a.OwnerKind != OwnerAssistant {
		opts.JobID = a.OwnerID
		opts.For.Agent = a.OwnerID
	}
	if _, err := s.alerts.Raise(ctx, opts); err != nil {
		s.log.Warn("artifact access item", "artifact_id", a.ID, "err", err)
	}
}

// resolveAccess closes the inbox item of id when no operation is pending.
func (s *Service) resolveAccess(ctx context.Context, id string) {
	if s.alerts == nil {
		return
	}
	var n int
	if err := s.st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM artifact_access WHERE artifact_id=? AND state=?`, id, AccessPending).Scan(&n); err != nil || n > 0 {
		return
	}
	if err := s.alerts.ResolveSubject(ctx, accessSubject(id), "decided"); err != nil {
		s.log.Warn("artifact access resolve", "artifact_id", id, "err", err)
	}
}

const accessSelect = `SELECT connection, operation, write, state, mode, requested_version, decided_by, decided_at
  FROM artifact_access WHERE artifact_id=?`

func scanGrant(row scanner) (Grant, error) {
	var g Grant
	var decided string
	if err := row.Scan(&g.Connection, &g.Operation, &g.Write, &g.State, &g.Mode, &g.RequestedVersion, &g.DecidedBy, &decided); err != nil {
		return Grant{}, err
	}
	if decided != "" {
		t := parseTime(decided)
		g.DecidedAt = &t
	}
	g.ConnectionLabel, g.OperationLabel = g.Connection, g.Operation
	return g, nil
}

// Access lists the access rows of id with their labels and gates.
func (s *Service) Access(ctx context.Context, id string) ([]Grant, error) {
	a, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	rows, err := s.st.DB().QueryContext(ctx, accessSelect+` ORDER BY connection, operation`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Grant{}
	for rows.Next() {
		g, err := scanGrant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	s.label(ctx, a.Workspace, out)
	return out, nil
}

// label sets the labels and the gate of each grant. A connection that does
// not resolve keeps its names.
func (s *Service) label(ctx context.Context, ws string, grants []Grant) {
	if s.ops == nil {
		return
	}
	for i := range grants {
		g := &grants[i]
		if t := s.ops.Title(g.Connection); t != "" {
			g.ConnectionLabel = t
		}
		ops, err := s.ops.List(ctx, ws, g.Connection, false)
		if err != nil {
			continue
		}
		if at := slices.IndexFunc(ops, func(o connectors.OperationView) bool { return o.Name == g.Operation }); at >= 0 {
			g.OperationLabel, g.Gate = ops[at].Label, ops[at].State
			if g.OperationLabel == "" {
				g.OperationLabel = g.Operation
			}
		}
	}
}

// DecideAccessOpts is one decision. Ops empty means every pending operation.
// ErrAppAccess: the artifact is an app. The approval of the app decides its connection operations; the access routes do not.
var ErrAppAccess = errors.New("this artifact is an app; allow or deny the app instead")

type DecideAccessOpts struct {
	Allow bool
	Ops   []OpRef
	By    string
	// App is true when the decision comes from the approval of an app. That is the one path for an app.
	App bool
}

// appAccessRefusal gives ErrAppAccess when the artifact has a row in apps.
func (s *Service) appAccessRefusal(ctx context.Context, a Artifact) error {
	app, err := s.hasAppRow(ctx, a.ID)
	if err != nil || !app {
		return err
	}
	return fmt.Errorf("%w: trebi app allow %s", ErrAppAccess, a.Name)
}

// DecideAccess allows or denies operations of id, bumps the revision, and
// closes the inbox item when nothing is pending.
func (s *Service) DecideAccess(ctx context.Context, id string, o DecideAccessOpts) ([]Grant, error) {
	a, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if !o.App {
		if err := s.appAccessRefusal(ctx, a); err != nil {
			return nil, err
		}
	}
	state := AccessDenied
	if o.Allow {
		state = AccessAllowed
	}
	by := o.By
	if by == "" {
		by = OriginUser
	}
	a.Revision++
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		ts := fmtTime(s.now())
		set := `UPDATE artifact_access SET state=?, decided_by=?, decided_at=?, updated_at=? WHERE artifact_id=?`
		if len(o.Ops) == 0 {
			if _, err := tx.ExecContext(ctx, set+` AND state=?`, state, by, ts, ts, id, AccessPending); err != nil {
				return err
			}
		}
		for i, op := range o.Ops {
			res, err := tx.ExecContext(ctx, set+` AND connection=? AND operation=?`, state, by, ts, ts, id, op.Connection, op.Operation)
			if err != nil {
				return err
			}
			if c, _ := res.RowsAffected(); c == 0 {
				return invalid(fmt.Sprintf("operations[%d]", i), "%s is not an operation of this artifact", op.Key())
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE artifacts SET revision=? WHERE id=?`, a.Revision, id)
		return err
	}, s.event("artifact.updated", "updated", &a, a.LatestVersion))
	if err != nil {
		return nil, err
	}
	s.resolveAccess(ctx, id)
	return s.Access(ctx, id)
}

// SetAccessOpts changes one operation. State is allowed or denied. Mode is
// ask or allow, and only a write operation has one. An empty field stays.
type SetAccessOpts struct {
	Connection, Operation, State, Mode, By string
}

func (o SetAccessOpts) check() error {
	switch o.State {
	case "", AccessAllowed, AccessDenied:
	default:
		return invalid("state", "must be %s or %s", AccessAllowed, AccessDenied)
	}
	switch o.Mode {
	case "", ModeAsk, ModeAllow:
	default:
		return invalid("mode", "must be %s or %s", ModeAsk, ModeAllow)
	}
	if o.State == "" && o.Mode == "" {
		return invalid("state", "give a state or a mode")
	}
	return nil
}

// SetAccess changes the state or the mode of one operation of id.
func (s *Service) SetAccess(ctx context.Context, id string, o SetAccessOpts) (Grant, error) {
	a, err := s.Get(ctx, id)
	if err != nil {
		return Grant{}, err
	}
	if err := o.check(); err != nil {
		return Grant{}, err
	}
	cur, err := scanGrant(s.st.DB().QueryRowContext(ctx, accessSelect+` AND connection=? AND operation=?`, id, o.Connection, o.Operation))
	if errors.Is(err, sql.ErrNoRows) {
		return Grant{}, ErrNotFound
	}
	if err != nil {
		return Grant{}, err
	}
	if o.Mode != "" && !cur.Write {
		return Grant{}, invalid("mode", "%s.%s only reads data; a mode applies to a write operation", o.Connection, o.Operation)
	}
	// The state of a pending operation of an app is the decision of a person on the app approval. A mode is not a decision.
	if o.State != "" && cur.State == AccessPending {
		if err := s.appAccessRefusal(ctx, a); err != nil {
			return Grant{}, err
		}
	}
	by := o.By
	if by == "" {
		by = OriginUser
	}
	a.Revision++
	_, err = s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
		ts := fmtTime(s.now())
		if o.State != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE artifact_access SET state=?, decided_by=?, decided_at=?, updated_at=?
  WHERE artifact_id=? AND connection=? AND operation=?`, o.State, by, ts, ts, id, o.Connection, o.Operation); err != nil {
				return err
			}
		}
		if o.Mode != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE artifact_access SET mode=?, updated_at=? WHERE artifact_id=? AND connection=? AND operation=?`,
				o.Mode, ts, id, o.Connection, o.Operation); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE artifacts SET revision=? WHERE id=?`, a.Revision, id)
		return err
	}, s.event("artifact.updated", "updated", &a, a.LatestVersion))
	if err != nil {
		return Grant{}, err
	}
	s.resolveAccess(ctx, id)
	g, err := scanGrant(s.st.DB().QueryRowContext(ctx, accessSelect+` AND connection=? AND operation=?`, id, o.Connection, o.Operation))
	if err != nil {
		return Grant{}, err
	}
	one := []Grant{g}
	s.label(ctx, a.Workspace, one)
	return one[0], nil
}

// allowed returns the grant of op when the user allowed it. An operation
// with no row is not declared by any version.
func (s *Service) allowed(ctx context.Context, id string, op OpRef) (Grant, error) {
	g, err := scanGrant(s.st.DB().QueryRowContext(ctx, accessSelect+` AND connection=? AND operation=?`, id, op.Connection, op.Operation))
	if errors.Is(err, sql.ErrNoRows) {
		return Grant{}, &NotDeclaredError{Capability: "connectors", Name: op.Key()}
	}
	if err != nil {
		return Grant{}, err
	}
	switch g.State {
	case AccessAllowed:
		return g, nil
	case AccessDenied:
		return Grant{}, ErrNotAllowed
	}
	return Grant{}, ErrPendingAccess
}
