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
	Log  bool // ops log (always true for registry entries)
}

// Synthetic bus-only topic (never stored, never logged).
const TopicSystemReset = "system.reset"

// AllEvents is the single source of truth. Lint tests assert bus topics ⊆ this set.
func AllEvents() []EventMeta { //nolint:funlen // static data table
	return []EventMeta{
		// system
		{Name: "system.started", Bus: true, Log: true},
		{Name: "system.stopping", Bus: true, Log: true},
		{Name: "system.drain.entered", Bus: true, Log: true},
		{Name: "system.drain.progress", Bus: true, Log: true},
		{Name: "system.drain.ready", Bus: true, Log: true},
		{Name: "system.drain.cancelled", Bus: true, Log: true},
		{Name: "system.notifications_requested", Bus: true, Log: true},
		{Name: "system.notifications_changed", Bus: true, Log: true},
		{Name: "system.mcp_client_added", Bus: true, Log: true},
		{Name: "system.file_limit", Bus: false, Log: true},
		{Name: "onboarding.updated", Bus: true, Log: true},
		{Name: "doctor.fix_applied", Bus: false, Log: true},
		{Name: "folderenv.loaded", Bus: false, Log: true},
		// api
		{Name: "api.request", Bus: false, Log: true},
		{Name: "api.auth_failed", Bus: false, Log: true},
		// workspace
		{Name: "workspace.created", Bus: true, Log: true},
		{Name: "workspace.updated", Bus: true, Log: true},
		{Name: "workspace.move", Bus: true, Log: true},
		{Name: "workspace.deleted", Bus: true, Log: true},
		{Name: "workspace.watch_failed", Bus: false, Log: true},
		// linked folder (folder on this machine linked to a workspace)
		{Name: "folder.created", Bus: true, Log: true},
		{Name: "folder.updated", Bus: true, Log: true},
		{Name: "folder.deleted", Bus: true, Log: true},
		{Name: "folder_apps.updated", Bus: true, Log: true},
		// machine
		{Name: "machine.created", Bus: true, Log: true},
		{Name: "machine.updated", Bus: true, Log: true},
		{Name: "machine.deleted", Bus: true, Log: true},
		// tools of this machine and the asks of runs that wait for a tool
		{Name: "tool.updated", Bus: true, Log: true},
		{Name: "tool_ask.created", Bus: true, Log: true},
		{Name: "tool_ask.updated", Bus: true, Log: true},
		// assistant sessions (plan 2026-09-26 F.4)
		{Name: "assistant.settings.updated", Bus: true, Log: true},
		{Name: "assistant.session.started", Bus: false, Log: true},
		{Name: "assistant.session.closed", Bus: false, Log: true},
		{Name: "assistant.permission.timeout", Bus: false, Log: true},
		// agent (folder-scoped operator, AGENT.md)
		{Name: "agent.created", Bus: true, Log: true},
		{Name: "agent.updated", Bus: true, Log: true},
		{Name: "agent.renamed", Bus: true, Log: true},
		{Name: "agent.deleted", Bus: true, Log: true},
		{Name: "agent.woken", Bus: false, Log: true},
		{Name: "agent.escalated", Bus: true, Log: true},
		{Name: "agent.parse_failed", Bus: false, Log: true},
		{Name: "proposal.created", Bus: true, Log: true},
		{Name: "proposal.decided", Bus: true, Log: true},
		// agent chains (plan 2026-10-06 agent chains, Part J)
		{Name: "chain.created", Bus: true, Log: true},
		{Name: "chain.updated", Bus: true, Log: true},
		{Name: "chain.limited", Bus: true, Log: true},
		{Name: "chain.stopped", Bus: true, Log: true},
		{Name: "chain.hop_refused", Bus: false, Log: true},
		{Name: "hop.created", Bus: true, Log: true},
		{Name: "hop.updated", Bus: true, Log: true},
		// job
		{Name: "job.created", Bus: true, Log: true},
		{Name: "job.updated", Bus: true, Log: true},
		{Name: "job.renamed", Bus: true, Log: true},
		{Name: "job.moved", Bus: true, Log: true},
		{Name: "job.deleted", Bus: true, Log: true},
		{Name: "job.parse_failed", Bus: false, Log: true},
		{Name: "job.id_assigned", Bus: true, Log: true},
		// the change records of the step jobs: a write by an agent or the assistant, then Keep or Undo
		{Name: "job.change.created", Bus: true, Log: true},
		{Name: "job.change.kept", Bus: true, Log: true},
		{Name: "job.change.undone", Bus: true, Log: true},
		// routing (routes files)
		{Name: "routing.updated", Bus: true, Log: true},
		{Name: "memory.updated", Bus: false, Log: true},
		{Name: "memory.reset", Bus: false, Log: true},
		{Name: "memory.context_set", Bus: false, Log: true},
		{Name: "memory.lesson_added", Bus: false, Log: true},
		{Name: "memory.lesson_removed", Bus: false, Log: true},
		{Name: "memory.invalid", Bus: true, Log: true},
		{Name: "memory.valid", Bus: true, Log: true},
		// journal notes and the one-time import of the old MEMORY.md Log
		{Name: "note.created", Bus: true, Log: true},
		{Name: "note.deleted", Bus: true, Log: true},
		{Name: "journal.imported", Bus: false, Log: true},
		// open questions to people
		{Name: "question.created", Bus: true, Log: true},
		{Name: "question.updated", Bus: true, Log: true},
		// follow-ups
		{Name: "follow_up.created", Bus: true, Log: true},
		{Name: "follow_up.updated", Bus: true, Log: true},
		{Name: "follow_up.fired", Bus: true, Log: true},
		{Name: "follow_up.canceled", Bus: true, Log: true},
		// state
		{Name: "state.changed", Bus: true, Log: true},
		{Name: "state.swept", Bus: false, Log: true},
		// agent templates: the entity is the template, or the linked agent or job
		{Name: "template.created", Bus: true, Log: true},
		{Name: "template.updated", Bus: true, Log: true},
		{Name: "template.deleted", Bus: true, Log: true},
		{Name: "template.linked", Bus: true, Log: true},
		{Name: "template.unlinked", Bus: true, Log: true},
		{Name: "template.installed", Bus: true, Log: true},
		{Name: "template.update.available", Bus: true, Log: true},
		{Name: "template.updated.version", Bus: true, Log: true},
		// file
		{Name: "file.created", Bus: true, Log: true},
		{Name: "file.updated", Bus: true, Log: true},
		{Name: "file.deleted", Bus: true, Log: true},
		// artifact (plan 2026-10-10-artifacts)
		{Name: "artifact.created", Bus: true, Log: true},
		{Name: "artifact.updated", Bus: true, Log: true},
		{Name: "artifact.renamed", Bus: true, Log: true},
		{Name: "artifact.deleted", Bus: true, Log: true},
		{Name: "artifact.data_changed", Bus: true, Log: true},
		{Name: "artifact.compacted", Bus: false, Log: true},
		{Name: "artifact.called", Bus: true, Log: true},
		{Name: "artifact_comment.created", Bus: true, Log: true},
		{Name: "artifact_comment.updated", Bus: true, Log: true},
		{Name: "artifact_comment.deleted", Bus: true, Log: true},
		{Name: "artifact_share.created", Bus: true, Log: true},
		{Name: "artifact_share.updated", Bus: true, Log: true},
		{Name: "artifact_share.deleted", Bus: true, Log: true},
		{Name: "share_password.created", Bus: true, Log: true},
		{Name: "share_password.updated", Bus: true, Log: true},
		{Name: "share_password.deleted", Bus: true, Log: true},
		// apps: the install and the check of one version of an app. Log only: the UI follows the artifact.* frames of the save.
		{Name: "app.installed", Bus: true, Log: true},
		{Name: "app.install_failed", Bus: true, Log: true},
		{Name: "app.checked", Bus: false, Log: true},
		// apps: the change of the record tables. A failure rides the bus.
		{Name: "app.records_migrated", Bus: false, Log: true},
		{Name: "app.records_migration_failed", Bus: true, Log: true},
		// apps: the app address. Log only: nothing in the store changes.
		{Name: "apps.listen_failed", Bus: false, Log: true},
		{Name: "apps.request_refused", Bus: false, Log: true},
		{Name: "apps.network_failed", Bus: false, Log: true},
		{Name: "apps.network_applied", Bus: false, Log: true},
		// The state of the service of an app rides the bus. Its start, its exit, and its stops are log only.
		{Name: "app.state", Bus: true, Log: true},
		{Name: "app.started", Bus: false, Log: true},
		{Name: "app.exit", Bus: false, Log: true},
		{Name: "app.restarted", Bus: false, Log: true},
		{Name: "app.stopped", Bus: false, Log: true},
		// The activity of an app rides the bus as a thin frame: the page refetches the activity.
		{Name: "app.opened", Bus: true, Log: true},
		{Name: "app.tool_run", Bus: true, Log: true},
		{Name: "app.record_written", Bus: true, Log: true},
		{Name: "app.operation_called", Bus: true, Log: true},
		{Name: "app.data_restored", Bus: true, Log: true},
		{Name: "app.schedule_run", Bus: true, Log: true},
		{Name: "app.schedule_skipped", Bus: true, Log: true},
		{Name: "app.notice", Bus: true, Log: true},
		{Name: "app.events_delivered", Bus: false, Log: true},
		{Name: "app.events_skipped", Bus: true, Log: true},
		{Name: "app.activity", Bus: true, Log: true},
		{Name: "app.design_changed", Bus: true, Log: true},
		{Name: "app.record_created", Bus: true, Log: true},
		{Name: "app.record_changed", Bus: true, Log: true},
		{Name: "app.record_removed", Bus: true, Log: true},
		// The approval of an app rides the bus as a thin frame: the page of the app refetches its approval.
		{Name: "app.approval_requested", Bus: true, Log: true},
		{Name: "app.approval_decided", Bus: true, Log: true},
		// The security review of an app rides the bus as a thin frame: the page of the app refetches it. It holds no text of the AI.
		{Name: "app.review_changed", Bus: true, Log: true},
		// The apps of a run that a launch could not read stay out of that launch. Log only.
		{Name: "app.actions_skipped", Bus: false, Log: true},
		{Name: "decision.made", Bus: true, Log: true},
		// run
		{Name: "request.created", Bus: true, Log: true},
		{Name: "request.updated", Bus: true, Log: true},
		{Name: "request.answered", Bus: true, Log: true},
		{Name: "request.expired", Bus: true, Log: true},
		{Name: "request.dismissed", Bus: true, Log: true},
		{Name: "request.cancelled", Bus: true, Log: true},
		{Name: "request.delivered", Bus: true, Log: true},
		{Name: "request.delivery_failed", Bus: true, Log: true},
		// The results of the calls that an answer planned changed. The page refetches them.
		{Name: "request.results", Bus: true, Log: true},
		// A call spent the approval of one form. Log only: the form change rides request.updated.
		{Name: "request.approval_used", Bus: false, Log: true},
		{Name: "run.created", Bus: true, Log: true},
		// A run ended with outputs that do not fit their fields.
		{Name: "outputs.invalid", Bus: true, Log: true},
		{Name: "run.updated", Bus: true, Log: true},
		{Name: "run.completed", Bus: false, Log: true},
		{Name: "run.failed", Bus: true, Log: true},
		{Name: "run.killed", Bus: false, Log: true},
		{Name: "run.resumed", Bus: false, Log: true},
		{Name: "run.replayed", Bus: false, Log: true},
		{Name: "run.nudged", Bus: false, Log: true},
		{Name: "run.coalesced", Bus: false, Log: true},
		{Name: "run.parked", Bus: false, Log: true},
		{Name: "run.resume_exhausted", Bus: true, Log: true},
		{Name: "run.auto_resumed", Bus: false, Log: true},
		{Name: "run.event", Bus: true, Log: true},
		// Step runs: a try starts, writes output, and ends. A false when: gate or check ends a run as skipped.
		{Name: "run.step.started", Bus: true, Log: true},
		// A Prompt step starts a child run.
		{Name: "step.child_started", Bus: true, Log: true},
		{Name: "step.job_queued", Bus: true, Log: true},
		// A step asks a person and waits for the answer.
		{Name: "step.asked", Bus: true, Log: true},
		{Name: "run.step.output", Bus: true, Log: true},
		{Name: "run.step.ended", Bus: true, Log: true},
		{Name: "run.skipped", Bus: true, Log: true},
		// schedule
		{Name: "schedule.updated", Bus: true, Log: true},
		{Name: "schedule.fired", Bus: false, Log: true},
		{Name: "schedule.catch_up", Bus: true, Log: true},
		{Name: "schedule.catch_up_skipped", Bus: true, Log: true},
		{Name: "schedule.paused", Bus: false, Log: true},
		// dispatch
		{Name: "event.created", Bus: true, Log: true},
		{Name: "event.routed", Bus: true, Log: true},
		// pause
		{Name: "pause.created", Bus: true, Log: true},
		{Name: "pause.updated", Bus: true, Log: true},
		{Name: "pause.ended", Bus: true, Log: true},
		// queue
		{Name: "queue.updated", Bus: true, Log: true},
		{Name: "queue.enqueued", Bus: false, Log: true},
		{Name: "queue.claimed", Bus: false, Log: true},
		{Name: "queue.blocked", Bus: false, Log: true},
		{Name: "queue.done", Bus: false, Log: true},
		{Name: "queue.dead", Bus: false, Log: true},
		{Name: "queue.pruned", Bus: false, Log: true},
		// connector
		{Name: "connector.created", Bus: true, Log: true},
		{Name: "connector.updated", Bus: true, Log: true},
		{Name: "connector.deleted", Bus: true, Log: true},
		{Name: "connector.started", Bus: false, Log: true},
		{Name: "connector.stopped", Bus: false, Log: true},
		{Name: "connector.restarted", Bus: false, Log: true},
		{Name: "connector.exit", Bus: false, Log: true},
		{Name: "connector.operation_called", Bus: false, Log: true},
		{Name: "connector.grant_skipped", Bus: false, Log: true},
		{Name: "connector.unhealthy", Bus: true, Log: true},
		{Name: "connector.recovered", Bus: true, Log: true},
		{Name: "connector.catchup.started", Bus: true, Log: true},
		{Name: "connector.catchup.completed", Bus: true, Log: true},
		{Name: "connector.catchup.skipped", Bus: true, Log: true},
		{Name: "connector.parse_error", Bus: false, Log: true},
		{Name: "connector.status", Bus: true, Log: true},
		{Name: "connector.auth.required", Bus: true, Log: true},
		{Name: "connector.auth.completed", Bus: true, Log: true},
		{Name: "connector.mcp", Bus: false, Log: true},
		{Name: "connector.subscriptions.synced", Bus: true, Log: true},
		{Name: "connector.webhook.rejected", Bus: false, Log: true},
		{Name: "connector.webhook.dropped", Bus: false, Log: true},
		{Name: "connector.installed", Bus: true, Log: true},
		{Name: "connector.install.step", Bus: true, Log: true},
		{Name: "connector.update.available", Bus: true, Log: true},
		{Name: "connector.updated.version", Bus: true, Log: true},
		{Name: "connector.package.installed", Bus: true, Log: true},
		{Name: "connector.package.kept", Bus: true, Log: true},
		// harness/auth
		{Name: "harness.updated", Bus: true, Log: true},
		{Name: "harness.created", Bus: true, Log: true},
		{Name: "harness.deleted", Bus: true, Log: true},
		{Name: "harness.installed", Bus: false, Log: true},
		{Name: "harness.pinned", Bus: false, Log: true},
		{Name: "harness.limit_exceeded", Bus: true, Log: true},
		{Name: "harness.limit_cleared", Bus: true, Log: true},
		{Name: "harness.backup_used", Bus: true, Log: true},
		{Name: "harness.usage_updated", Bus: true, Log: true},
		{Name: "auth.probe.failed", Bus: true, Log: true},
		{Name: "harness.login.updated", Bus: true, Log: true},
		// skills
		{Name: "skill.created", Bus: true, Log: true},
		{Name: "skill.updated", Bus: true, Log: true},
		{Name: "skill.deleted", Bus: true, Log: true},
		{Name: "skill.moved", Bus: true, Log: true},
		{Name: "skill.builtin_failed", Bus: false, Log: true},
		{Name: "skill.usage_failed", Bus: false, Log: true},
		// secrets/config
		{Name: "secret.updated", Bus: true, Log: true},
		{Name: "secret.deleted", Bus: true, Log: true},
		{Name: "secret.pending", Bus: true, Log: true},
		{Name: "secret.requested", Bus: true, Log: true},
		{Name: "secret.referenced_missing", Bus: false, Log: true},
		{Name: "secret.too_short_to_redact", Bus: false, Log: true},
		{Name: "secret.redact_incomplete", Bus: false, Log: true},
		{Name: "config.updated", Bus: true, Log: true},
		// conversations
		{Name: "conversation.created", Bus: true, Log: true},
		{Name: "conversation.updated", Bus: true, Log: true},
		{Name: "conversation.deleted", Bus: true, Log: true},
		{Name: "conversation.switched", Bus: false, Log: true},
		{Name: "conversation.demarcated", Bus: false, Log: true},
		{Name: "conversation.activity", Bus: true, Log: true},
		// drafts of an agent or a job
		{Name: "draft.updated", Bus: true, Log: true},
		// rooms: the shared setting and the audience fill of old rows
		{Name: "room.updated", Bus: true, Log: true},
		{Name: "audience.filled", Bus: false, Log: true},
		// outbox (plan 2026-09-28 A.2)
		{Name: "outbox.queued", Bus: true, Log: true},
		// outbox.sending is the claim of a row by the worker. No service logs
		// it: outbox.sent or outbox.failed follows each claim.
		{Name: "outbox.sending", Bus: true, Log: true},
		{Name: "outbox.held", Bus: true, Log: true},
		{Name: "outbox.released", Bus: true, Log: true},
		{Name: "outbox.sent", Bus: true, Log: true},
		{Name: "outbox.failed", Bus: true, Log: true},
		{Name: "outbox.canceled", Bus: true, Log: true},
		// agent
		{Name: "session.state", Bus: true, Log: true},
		// alerts/inbox
		{Name: "alert.raised", Bus: true, Log: true},
		{Name: "alert.suppressed", Bus: true, Log: true},
		{Name: "alert.delivered", Bus: true, Log: true},
		{Name: "inbox.created", Bus: true, Log: true},
		{Name: "inbox.updated", Bus: true, Log: true},
		{Name: "inbox.resolved", Bus: false, Log: true},
		// approvals
		{Name: "approval.created", Bus: true, Log: true},
		{Name: "approval.decided", Bus: true, Log: true},
		// email
		{Name: "email.sent", Bus: true, Log: true},
		{Name: "email.received", Bus: true, Log: true},
		{Name: "email.held", Bus: true, Log: true},
		{Name: "email.updated", Bus: true, Log: true},
		// bus
		{Name: "bus.pruned", Bus: false, Log: true},
		{Name: "runs.pruned", Bus: false, Log: true},
		{Name: "runs.skips_pruned", Bus: false, Log: true},
		{Name: "runs.tests_pruned", Bus: false, Log: true},
		{Name: "bus.slow_consumer", Bus: false, Log: true},
		// cloud
		{Name: "cloud.linked", Bus: true, Log: true},
		{Name: "cloud.unlinked", Bus: true, Log: true},
		{Name: "cloud.link_requested", Bus: true, Log: true},
		{Name: "cloud.link_failed", Bus: true, Log: true},
		{Name: "cloud.connected", Bus: true, Log: true},
		{Name: "cloud.disconnected", Bus: true, Log: true},
		{Name: "cloud.push_failed", Bus: false, Log: true},
		{Name: "cloud.mcp_request", Bus: false, Log: true},
		{Name: "cloud.mcp_held", Bus: false, Log: true},
		{Name: "cloud.endpoint_switched", Bus: true, Log: true},
		// mobile (plan 2026-10-09)
		{Name: "mobile.paired", Bus: true, Log: true},
		{Name: "mobile.updated", Bus: true, Log: true},
		{Name: "mobile.removed", Bus: true, Log: true},
		{Name: "mobile.connected", Bus: true, Log: true},
		{Name: "mobile.disconnected", Bus: true, Log: true},
		{Name: "mobile.pair.pending", Bus: true, Log: true},
		// the password and the signed-in browsers of a person
		{Name: "sign_in.updated", Bus: true, Log: true},
		{Name: "cloud.entitlement", Bus: true, Log: true},
		// hosted webhooks
		{Name: "hook.created", Bus: true, Log: true},
		{Name: "hook.deleted", Bus: true, Log: true},
		{Name: "hook.received", Bus: true, Log: true},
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
