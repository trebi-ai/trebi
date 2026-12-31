package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"
)

// BusEvent is a row pending insert into event_log (within a tx).
type BusEvent struct {
	Topic    string
	TraceID  string
	Entity   string
	EntityID string
	Action   string
	Revision int64
	Attrs    any // marshaled to JSON; nil ok
}

// AppendInTx inserts one bus event inside an existing transaction.
// Caller must hold Store.LockBus() around the whole entity+bus transaction
// when concurrent writers exist, or use Store.Append which locks.
func AppendInTx(tx *sql.Tx, ev BusEvent) (int64, error) {
	if !IsBusTopic(ev.Topic) {
		return 0, fmt.Errorf("unregistered bus topic: %s", ev.Topic)
	}
	var attrsJSON *string
	if ev.Attrs != nil {
		b, err := json.Marshal(ev.Attrs)
		if err != nil {
			return 0, err
		}
		s := string(b)
		attrsJSON = &s
	}
	eventID := ulid.Make().String()
	ts := time.Now().UTC().Format("2006-01-02T15:04:05.000000Z")
	res, err := tx.Exec(`INSERT INTO event_log (event_id, topic, ts, trace_id, entity, entity_id, action, revision, attrs_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		eventID, ev.Topic, ts, NullStr(ev.TraceID), NullStr(ev.Entity), NullStr(ev.EntityID),
		NullStr(ev.Action), nullInt64(ev.Revision), attrsJSON)
	if err != nil {
		return 0, err
	}
	seq, err := res.LastInsertId()
	return seq, err
}

// Append commits a single bus event in its own transaction (serialized).
func (s *Store) Append(ctx context.Context, ev BusEvent) (int64, error) {
	var seq int64
	err := s.WithBusTx(ctx, func(tx *sql.Tx) error {
		var err error
		seq, err = AppendInTx(tx, ev)
		return err
	})
	return seq, err
}

// AppendEntity writes an entity mutation + bus event in one transaction.
func (s *Store) AppendEntity(ctx context.Context, write func(tx *sql.Tx) error, ev BusEvent) (int64, error) {
	var seq int64
	err := s.WithBusTx(ctx, func(tx *sql.Tx) error {
		if err := write(tx); err != nil {
			return err
		}
		var err error
		seq, err = AppendInTx(tx, ev)
		return err
	})
	return seq, err
}

// ListBusOpts filters and orders event_log rows for ListBusWith.
// After/Topics/Limit match ListBus. Since and Desc are extra; Desc must stay
// off on the consumer cursor path (Consume reads oldest-first). A set
// Workspace keeps rows tagged with it plus untagged (global) rows.
type ListBusOpts struct {
	After     int64
	Topics    []string
	Limit     int
	Since     time.Time // inclusive; zero = no lower bound
	Desc      bool      // newest first; default oldest first
	Workspace string    // matches attrs_json $.workspace; missing attr = global
	Exact     bool      // match each topic as is, with no family prefix; uses idx_bus_topic
}

// ListBus returns events with seq > after, optional topic filter (prefix match on families), oldest first.
func (s *Store) ListBus(ctx context.Context, after int64, topics []string, limit int) ([]StreamEvent, error) {
	return s.ListBusWith(ctx, ListBusOpts{After: after, Topics: topics, Limit: limit})
}

// where is the WHERE clause of the topic, time, and workspace filters.
func (opts ListBusOpts) where() (string, []any) {
	q := "seq > ?"
	args := []any{opts.After}
	if len(opts.Topics) > 0 {
		// Match exact or family prefix: "run" matches "run.created"
		var parts []string
		var exact []any
		for _, t := range opts.Topics {
			t = strings.TrimSpace(t)
			if t == "" {
				continue
			}
			if opts.Exact {
				exact = append(exact, t)
				continue
			}
			parts = append(parts, "(topic = ? OR topic LIKE ?)")
			args = append(args, t, t+".%")
		}
		if len(exact) > 0 {
			q += " AND topic IN (?" + strings.Repeat(",?", len(exact)-1) + ")"
			args = append(args, exact...)
		}
		if len(parts) > 0 {
			q += " AND (" + strings.Join(parts, " OR ") + ")"
		}
	}
	if !opts.Since.IsZero() {
		q += " AND ts >= ?"
		args = append(args, opts.Since.UTC().Format("2006-01-02T15:04:05.000000Z"))
	}
	if opts.Workspace != "" {
		// Rows without the attr are global and stay visible (A.1).
		q += ` AND (json_extract(attrs_json, '$.workspace') = ? OR json_extract(attrs_json, '$.workspace') IS NULL)`
		args = append(args, opts.Workspace)
	}
	return q, args
}

// CountBus counts the event_log rows that match opts, grouped by the value of
// one attribute. Rows without the attribute are not counted.
func (s *Store) CountBus(ctx context.Context, opts ListBusOpts, attr string) (map[string]int, error) {
	where, args := opts.where()
	rows, err := s.db.QueryContext(ctx, `SELECT v, COUNT(*) FROM (
		SELECT json_extract(attrs_json, ?) AS v FROM event_log WHERE `+where+`
	) WHERE v IS NOT NULL GROUP BY v`, append([]any{"$." + attr}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("count bus: %w", err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var v string
		var n int
		if err := rows.Scan(&v, &n); err != nil {
			return nil, fmt.Errorf("count bus: %w", err)
		}
		out[v] = n
	}
	return out, rows.Err()
}

// ListBusWith returns event_log rows matching opts.
func (s *Store) ListBusWith(ctx context.Context, opts ListBusOpts) ([]StreamEvent, error) {
	if opts.Limit <= 0 {
		opts.Limit = 100
	}
	where, args := opts.where()
	q := `SELECT seq, event_id, topic, ts, trace_id, entity, entity_id, action, revision, attrs_json
		FROM event_log WHERE ` + where
	if opts.Desc {
		q += " ORDER BY seq DESC LIMIT ?"
	} else {
		q += " ORDER BY seq ASC LIMIT ?"
	}
	args = append(args, opts.Limit)

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []StreamEvent
	for rows.Next() {
		ev, err := scanStreamEvent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// OldestSeq returns the minimum retained seq (0 if empty).
func (s *Store) OldestSeq(ctx context.Context) (int64, error) {
	var v sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MIN(seq) FROM event_log`).Scan(&v)
	if err != nil {
		return 0, err
	}
	if !v.Valid {
		return 0, nil
	}
	return v.Int64, nil
}

// LatestSeq returns the maximum retained seq (0 if empty).
func (s *Store) LatestSeq(ctx context.Context) (int64, error) {
	var v sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(seq) FROM event_log`).Scan(&v); err != nil {
		return 0, err
	}
	return v.Int64, nil
}

// PruneBus deletes event_log rows older than retention.
func (s *Store) PruneBus(ctx context.Context, retention time.Duration) (int64, error) {
	cutoff := time.Now().UTC().Add(-retention).Format("2006-01-02T15:04:05.000000Z")
	res, err := s.db.ExecContext(ctx, `DELETE FROM event_log WHERE ts < ?`, cutoff)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// NullStr maps "" to SQL NULL. One copy for all packages (C6).
func NullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// EpochSQL is the Unix seconds of an RFC3339 text column. It is the one
// SQLite dialect expression in domain SQL; a Postgres port uses
// EXTRACT(EPOCH FROM col) here.
func EpochSQL(col string) string {
	return `CAST(strftime('%s', ` + col + `) AS INTEGER)`
}

// StreamEvent — bus wire frame (§4.2).
type StreamEvent struct {
	Seq      int64           `json:"seq"`
	Topic    string          `json:"topic"`
	TS       time.Time       `json:"ts"`
	TraceID  string          `json:"trace_id,omitempty"`
	Entity   string          `json:"entity,omitempty"`
	ID       string          `json:"id,omitempty"`
	Action   string          `json:"action,omitempty"`
	Revision int64           `json:"revision,omitempty"`
	Attrs    json.RawMessage `json:"attrs,omitempty"`
}

// EventMeta describes one registered event name.
type EventMeta struct {
	Name string
	Bus  bool // also a bus topic (★)
}

// Synthetic bus-only topic (never stored, never logged).
const TopicSystemReset = "system.reset"

// AllEvents is the single source of truth. Lint tests assert bus topics ⊆ this set.
func AllEvents() []EventMeta { //nolint:funlen // static data table
	return []EventMeta{
		// system
		{Name: "system.started", Bus: true},
		{Name: "system.stopping", Bus: true},
		{Name: "system.drain.entered", Bus: true},
		{Name: "system.drain.cancelled", Bus: true},
		{Name: "system.notifications_requested", Bus: true},
		{Name: "system.notifications_changed", Bus: true},
		{Name: "system.mcp_client_added", Bus: true},
		{Name: "system.file_limit", Bus: false},
		{Name: "onboarding.updated", Bus: true},
		{Name: "doctor.fix_applied", Bus: false},
		{Name: "folderenv.loaded", Bus: false},
		{Name: "run.launch", Bus: false},
		// api
		{Name: "api.request", Bus: false},
		// workspace
		{Name: "workspace.created", Bus: true},
		{Name: "workspace.updated", Bus: true},
		{Name: "workspace.move", Bus: true},
		{Name: "workspace.deleted", Bus: true},
		// backup of the workspaces and of this machine
		{Name: "backup.updated", Bus: true},
		{Name: "backup.op", Bus: true},
		// linked folder (folder on this machine linked to a workspace)
		{Name: "folder.created", Bus: true},
		{Name: "folder.updated", Bus: true},
		{Name: "folder.deleted", Bus: true},
		{Name: "folder_apps.updated", Bus: true},
		// machine
		{Name: "machine.created", Bus: true},
		{Name: "machine.updated", Bus: true},
		{Name: "machine.deleted", Bus: true},
		// tools of this machine and the asks of runs that wait for a tool
		{Name: "tool.updated", Bus: true},
		{Name: "tool_ask.created", Bus: true},
		{Name: "tool_ask.updated", Bus: true},
		// assistant sessions (plan 2026-09-26 F.4)
		{Name: "assistant.settings.updated", Bus: true},
		{Name: "assistant.session.started", Bus: false},
		{Name: "assistant.session.closed", Bus: false},
		{Name: "assistant.permission.timeout", Bus: false},
		// agent (folder-scoped operator, AGENT.md)
		{Name: "agent.created", Bus: true},
		{Name: "agent.updated", Bus: true},
		{Name: "agent.renamed", Bus: true},
		{Name: "agent.deleted", Bus: true},
		{Name: "agent.woken", Bus: false},
		{Name: "agent.escalated", Bus: true},
		{Name: "proposal.created", Bus: true},
		{Name: "proposal.decided", Bus: true},
		// agent chains (plan 2026-10-06 agent chains, Part J)
		{Name: "chain.created", Bus: true},
		{Name: "chain.updated", Bus: true},
		{Name: "chain.limited", Bus: true},
		{Name: "chain.stopped", Bus: true},
		{Name: "chain.hop_refused", Bus: false},
		{Name: "hop.created", Bus: true},
		{Name: "hop.updated", Bus: true},
		// job
		{Name: "job.created", Bus: true},
		{Name: "job.updated", Bus: true},
		{Name: "job.renamed", Bus: true},
		{Name: "job.moved", Bus: true},
		{Name: "job.deleted", Bus: true},
		{Name: "job.id_assigned", Bus: true},
		// the change records of the step jobs: a write by an agent or the assistant, then Keep or Undo
		{Name: "job.change.created", Bus: true},
		{Name: "job.change.kept", Bus: true},
		{Name: "job.change.undone", Bus: true},
		// routing (routes files)
		{Name: "routing.updated", Bus: true},
		{Name: "memory.updated", Bus: false},
		{Name: "memory.reset", Bus: false},
		{Name: "memory.context_set", Bus: false},
		{Name: "memory.lesson_added", Bus: false},
		{Name: "memory.lesson_removed", Bus: false},
		{Name: "memory.invalid", Bus: true},
		{Name: "memory.valid", Bus: true},
		// journal notes and the one-time import of the old MEMORY.md Log
		{Name: "note.created", Bus: true},
		{Name: "note.deleted", Bus: true},
		{Name: "journal.imported", Bus: false},
		// open questions to people
		{Name: "question.created", Bus: true},
		{Name: "question.updated", Bus: true},
		// follow-ups
		{Name: "follow_up.created", Bus: true},
		{Name: "follow_up.updated", Bus: true},
		{Name: "follow_up.fired", Bus: true},
		{Name: "follow_up.canceled", Bus: true},
		// state
		{Name: "state.changed", Bus: true},
		{Name: "state.swept", Bus: false},
		// agent templates: the entity is the template, or the linked agent or job
		{Name: "template.created", Bus: true},
		{Name: "template.updated", Bus: true},
		{Name: "template.deleted", Bus: true},
		{Name: "template.linked", Bus: true},
		{Name: "template.unlinked", Bus: true},
		{Name: "template.installed", Bus: true},
		{Name: "template.update.available", Bus: true},
		{Name: "template.updated.version", Bus: true},
		// file
		{Name: "file.created", Bus: true},
		{Name: "file.updated", Bus: true},
		{Name: "file.deleted", Bus: true},
		// artifact (plan 2026-10-10-artifacts)
		{Name: "artifact.created", Bus: true},
		{Name: "artifact.updated", Bus: true},
		{Name: "artifact.renamed", Bus: true},
		{Name: "artifact.deleted", Bus: true},
		{Name: "artifact.data_changed", Bus: true},
		{Name: "artifact.compacted", Bus: false},
		{Name: "artifact.called", Bus: true},
		{Name: "artifact_comment.created", Bus: true},
		{Name: "artifact_comment.updated", Bus: true},
		{Name: "artifact_comment.deleted", Bus: true},
		{Name: "artifact_share.created", Bus: true},
		{Name: "artifact_share.updated", Bus: true},
		{Name: "artifact_share.deleted", Bus: true},
		{Name: "share_password.created", Bus: true},
		{Name: "share_password.updated", Bus: true},
		{Name: "share_password.deleted", Bus: true},
		// apps: the install and the check of one version of an app. Log only: the UI follows the artifact.* frames of the save.
		{Name: "app.installed", Bus: true},
		{Name: "app.install_failed", Bus: true},
		{Name: "app.checked", Bus: false},
		// apps: the change of the record tables. A failure rides the bus.
		{Name: "app.records_migrated", Bus: false},
		{Name: "app.records_migration_failed", Bus: true},
		// apps: the app address. Log only: nothing in the store changes.
		{Name: "apps.listen_failed", Bus: false},
		{Name: "apps.request_refused", Bus: false},
		{Name: "apps.network_failed", Bus: false},
		{Name: "apps.network_applied", Bus: false},
		// The state of the service of an app rides the bus. Its start, its exit, and its stops are log only.
		{Name: "app.state", Bus: true},
		{Name: "app.started", Bus: false},
		{Name: "app.exit", Bus: false},
		{Name: "app.restarted", Bus: false},
		{Name: "app.stopped", Bus: false},
		// The activity of an app rides the bus as a thin frame: the page refetches the activity.
		{Name: "app.opened", Bus: true},
		{Name: "app.tool_run", Bus: true},
		{Name: "app.record_written", Bus: true},
		{Name: "app.operation_called", Bus: true},
		{Name: "app.data_restored", Bus: true},
		{Name: "app.schedule_run", Bus: true},
		{Name: "app.schedule_skipped", Bus: true},
		{Name: "app.notice", Bus: true},
		{Name: "app.events_delivered", Bus: false},
		{Name: "app.events_skipped", Bus: true},
		{Name: "app.activity", Bus: true},
		{Name: "app.design_changed", Bus: true},
		{Name: "app.record_created", Bus: true},
		{Name: "app.record_changed", Bus: true},
		{Name: "app.record_removed", Bus: true},
		// The approval of an app rides the bus as a thin frame: the page of the app refetches its approval.
		{Name: "app.approval_requested", Bus: true},
		{Name: "app.approval_decided", Bus: true},
		// The security review of an app rides the bus as a thin frame: the page of the app refetches it. It holds no text of the AI.
		{Name: "app.review_changed", Bus: true},
		// The apps of a run that a launch could not read stay out of that launch. Log only.
		{Name: "app.actions_skipped", Bus: false},
		{Name: "decision.made", Bus: true},
		// run
		{Name: "request.created", Bus: true},
		{Name: "request.updated", Bus: true},
		{Name: "request.answered", Bus: true},
		{Name: "request.expired", Bus: true},
		{Name: "request.dismissed", Bus: true},
		{Name: "request.cancelled", Bus: true},
		{Name: "request.delivered", Bus: true},
		{Name: "request.delivery_failed", Bus: true},
		// The results of the calls that an answer planned changed. The page refetches them.
		{Name: "request.results", Bus: true},
		// A call spent the approval of one form. Log only: the form change rides request.updated.
		{Name: "request.approval_used", Bus: false},
		{Name: "run.created", Bus: true},
		// A run ended with outputs that do not fit their fields.
		{Name: "outputs.invalid", Bus: true},
		{Name: "run.updated", Bus: true},
		{Name: "run.failed", Bus: true},
		{Name: "run.resume_exhausted", Bus: true},
		{Name: "run.event", Bus: true},
		// Step runs: a try starts, writes output, and ends. A false when: gate or check ends a run as skipped.
		{Name: "run.step.started", Bus: true},
		// A Prompt step starts a child run.
		{Name: "step.child_started", Bus: true},
		{Name: "step.job_queued", Bus: true},
		// A step asks a person and waits for the answer.
		{Name: "step.asked", Bus: true},
		{Name: "run.step.output", Bus: true},
		{Name: "run.step.ended", Bus: true},
		{Name: "run.skipped", Bus: true},
		// schedule
		{Name: "schedule.paused", Bus: false},
		// dispatch
		{Name: "event.created", Bus: true},
		{Name: "event.routed", Bus: true},
		// pause
		{Name: "pause.created", Bus: true},
		{Name: "pause.updated", Bus: true},
		{Name: "pause.ended", Bus: true},
		// queue
		{Name: "queue.updated", Bus: true},
		{Name: "queue.blocked", Bus: false},
		// connector
		{Name: "connector.created", Bus: true},
		{Name: "connector.updated", Bus: true},
		{Name: "connector.deleted", Bus: true},
		{Name: "connector.started", Bus: false},
		{Name: "connector.stopped", Bus: false},
		{Name: "connector.restarted", Bus: false},
		{Name: "connector.exit", Bus: false},
		{Name: "connector.operation_called", Bus: false},
		{Name: "connector.grant_skipped", Bus: false},
		{Name: "connector.unhealthy", Bus: true},
		{Name: "connector.recovered", Bus: true},
		{Name: "connector.catchup.started", Bus: true},
		{Name: "connector.catchup.completed", Bus: true},
		{Name: "connector.catchup.skipped", Bus: true},
		{Name: "connector.parse_error", Bus: false},
		{Name: "connector.status", Bus: true},
		{Name: "connector.auth.required", Bus: true},
		{Name: "connector.auth.completed", Bus: true},
		{Name: "connector.mcp", Bus: false},
		{Name: "connector.subscriptions.synced", Bus: true},
		{Name: "connector.webhook.rejected", Bus: false},
		{Name: "connector.webhook.dropped", Bus: false},
		{Name: "connector.installed", Bus: true},
		{Name: "connector.install.step", Bus: true},
		{Name: "connector.update.available", Bus: true},
		{Name: "connector.updated.version", Bus: true},
		{Name: "connector.package.installed", Bus: true},
		{Name: "connector.package.kept", Bus: true},
		// harness/auth
		{Name: "harness.updated", Bus: true},
		{Name: "harness.created", Bus: true},
		{Name: "harness.deleted", Bus: true},
		{Name: "harness.limit_exceeded", Bus: true},
		{Name: "harness.limit_cleared", Bus: true},
		{Name: "harness.backup_used", Bus: true},
		{Name: "harness.usage_updated", Bus: true},
		{Name: "auth.probe.failed", Bus: true},
		{Name: "harness.login.updated", Bus: true},
		// skills
		{Name: "skill.created", Bus: true},
		{Name: "skill.updated", Bus: true},
		{Name: "skill.deleted", Bus: true},
		{Name: "skill.moved", Bus: true},
		{Name: "skill.builtin_failed", Bus: false},
		{Name: "skill.usage_failed", Bus: false},
		// secrets/config
		{Name: "secret.updated", Bus: true},
		{Name: "secret.deleted", Bus: true},
		{Name: "secret.pending", Bus: true},
		{Name: "secret.requested", Bus: true},
		{Name: "secret.referenced_missing", Bus: false},
		{Name: "secret.too_short_to_redact", Bus: false},
		{Name: "secret.redact_incomplete", Bus: false},
		{Name: "config.updated", Bus: true},
		// conversations
		{Name: "conversation.created", Bus: true},
		{Name: "conversation.updated", Bus: true},
		{Name: "conversation.deleted", Bus: true},
		{Name: "conversation.switched", Bus: false},
		{Name: "conversation.activity", Bus: true},
		// drafts of an agent or a job
		{Name: "draft.updated", Bus: true},
		// rooms: the shared setting and the audience fill of old rows
		{Name: "room.updated", Bus: true},
		{Name: "audience.filled", Bus: false},
		// outbox (plan 2026-09-28 A.2)
		{Name: "outbox.queued", Bus: true},
		// outbox.sending is the claim of a row by the worker. No service logs
		// it: outbox.sent or outbox.failed follows each claim.
		{Name: "outbox.sending", Bus: true},
		{Name: "outbox.held", Bus: true},
		{Name: "outbox.released", Bus: true},
		{Name: "outbox.sent", Bus: true},
		{Name: "outbox.failed", Bus: true},
		{Name: "outbox.canceled", Bus: true},
		// agent
		{Name: "session.state", Bus: true},
		// alerts/inbox
		{Name: "alert.raised", Bus: true},
		{Name: "alert.suppressed", Bus: true},
		{Name: "alert.delivered", Bus: true},
		{Name: "inbox.created", Bus: true},
		{Name: "inbox.updated", Bus: true},
		{Name: "inbox.resolved", Bus: false},
		// approvals
		{Name: "approval.created", Bus: true},
		{Name: "approval.decided", Bus: true},
		// email
		{Name: "email.sent", Bus: true},
		{Name: "email.received", Bus: true},
		{Name: "email.held", Bus: true},
		{Name: "email.updated", Bus: true},
		// bus
		{Name: "bus.pruned", Bus: false},
		{Name: "runs.pruned", Bus: false},
		{Name: "runs.skips_pruned", Bus: false},
		{Name: "runs.tests_pruned", Bus: false},
		// cloud
		{Name: "cloud.linked", Bus: true},
		{Name: "cloud.unlinked", Bus: true},
		{Name: "cloud.link_requested", Bus: true},
		{Name: "cloud.link_failed", Bus: true},
		{Name: "cloud.connected", Bus: true},
		{Name: "cloud.disconnected", Bus: true},
		{Name: "cloud.push_failed", Bus: false},
		{Name: "cloud.mcp_request", Bus: false},
		{Name: "cloud.mcp_held", Bus: false},
		{Name: "cloud.endpoint_switched", Bus: true},
		{Name: "notice.updated", Bus: true},
		// mobile (plan 2026-10-09)
		{Name: "mobile.paired", Bus: true},
		{Name: "mobile.updated", Bus: true},
		{Name: "mobile.removed", Bus: true},
		{Name: "mobile.connected", Bus: true},
		{Name: "mobile.disconnected", Bus: true},
		{Name: "mobile.pair.pending", Bus: true},
		// the password and the signed-in browsers of a person
		{Name: "sign_in.updated", Bus: true},
		{Name: "cloud.entitlement", Bus: true},
		// hosted webhooks
		{Name: "hook.created", Bus: true},
		{Name: "hook.deleted", Bus: true},
		{Name: "hook.received", Bus: true},
	}
}

// eventByName indexes AllEvents for O(1) IsBusTopic / IsRegistered.
var eventByName = func() map[string]EventMeta { //nolint:gochecknoglobals // static registry index, never mutated
	events := AllEvents()
	m := make(map[string]EventMeta, len(events))
	for _, e := range events {
		m[e.Name] = e
	}
	return m
}()

// IsRegistered reports whether name is in the registry (or the synthetic reset).
func IsRegistered(name string) bool {
	if name == TopicSystemReset {
		return true
	}
	_, ok := eventByName[name]
	return ok
}

// IsBusTopic reports whether name may be written to event_log (not system.reset).
func IsBusTopic(name string) bool {
	e, ok := eventByName[name]
	return ok && e.Bus
}

// scanStreamEvent maps one event_log row to a StreamEvent.
func scanStreamEvent(rows *sql.Rows) (StreamEvent, error) {
	var (
		seq                               int64
		eventID, topic, ts                string
		traceID, entity, entityID, action sql.NullString
		revision                          sql.NullInt64
		attrs                             sql.NullString
	)
	if err := rows.Scan(&seq, &eventID, &topic, &ts, &traceID, &entity, &entityID, &action, &revision, &attrs); err != nil {
		return StreamEvent{}, err
	}
	t, _ := time.Parse("2006-01-02T15:04:05.000000Z", ts)
	if t.IsZero() {
		t, _ = time.Parse(time.RFC3339Nano, ts)
	}
	ev := StreamEvent{
		Seq:   seq,
		Topic: topic,
		TS:    t,
	}
	if traceID.Valid {
		ev.TraceID = traceID.String
	}
	if entity.Valid {
		ev.Entity = entity.String
	}
	if entityID.Valid {
		ev.ID = entityID.String
	}
	if action.Valid {
		ev.Action = action.String
	}
	if revision.Valid {
		ev.Revision = revision.Int64
	}
	if attrs.Valid && attrs.String != "" {
		ev.Attrs = json.RawMessage(attrs.String)
	}
	return ev, nil
}

func nullInt64(n int64) any {
	if n == 0 {
		return nil
	}
	return n
}
