package runs

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"github.com/trebi-ai/trebi/internal/job"
)

// webhookConnector is the trigger connector of a hosted webhook event.
const webhookConnector = "webhook"

// Access is the set of connections that one run can use. The kit gives
// full access. The connection whose event started the run gives read-only
// access when the kit does not name it.
type Access struct {
	Connectors []string // kit: connection ids and slugs
	Trigger    string   // connection id or slug of the read grant; "" when none
	// Send is the send mode of each connection id that can send.
	Send map[string]job.SendMode
}

// Checked reports that Trebi checks the recipients of the connection in
// this run: the run has no tool of it that sends on its own.
func (a Access) Checked(connID string) bool { return a.Send[connID] == job.SendTrebi }

// InKit reports whether the kit names the connection.
func (a Access) InKit(id, slug string) bool {
	return slices.ContainsFunc(a.Connectors, func(n string) bool { return n == id || n == slug })
}

// Granted reports whether the run reads the connection through the grant.
func (a Access) Granted(id, slug string) bool {
	return a.Trigger != "" && (a.Trigger == id || a.Trigger == slug) && !a.InKit(id, slug)
}

// Allows reports whether the run can call an operation of the connection.
func (a Access) Allows(id, slug string, readOnly bool) bool {
	return a.InKit(id, slug) || (readOnly && a.Granted(id, slug))
}

// grantable reports whether a trigger connector can give a read grant.
// Email and webhook events have no connection.
func grantable(connector string) bool {
	return connector != "" && connector != job.EmailConnector && connector != webhookConnector
}

// RunAccess reads the access of a run from its row. The grant is not
// stored: it comes from the trigger connector on each check.
func (s *Service) RunAccess(ctx context.Context, runID string) Access {
	var conns, trig, send sql.NullString
	if err := s.st.DB().QueryRowContext(ctx, `SELECT connectors_json, trigger_connector, send_json FROM runs WHERE id = ?`, runID).Scan(&conns, &trig, &send); err != nil {
		return Access{}
	}
	var a Access
	if send.Valid {
		_ = json.Unmarshal([]byte(send.String), &a.Send) // a bad row has no modes
	}
	if conns.Valid {
		_ = json.Unmarshal([]byte(conns.String), &a.Connectors) // a bad row has no kit
	}
	if grantable(trig.String) {
		a.Trigger = trig.String
	}
	return a
}

// triggerConnector is the trigger connector of a launch. A reopened run
// keeps the trigger of its row, so the grant matches the check.
func (s *Service) triggerConnector(ctx context.Context, opts LaunchOpts) string {
	if opts.ReopenRunID != "" {
		return s.RunAccess(ctx, opts.ReopenRunID).Trigger
	}
	if opts.Trigger != nil && grantable(opts.Trigger.Connector) {
		return opts.Trigger.Connector
	}
	return ""
}

// AccessEntry is one connection that a run can use.
type AccessEntry struct {
	ID       string `json:"id"`
	Slug     string `json:"slug"`
	Title    string `json:"title"`
	ReadOnly bool   `json:"read_only,omitempty"`
}

// recordAccess keeps the connections of one launch on the run. The apps of the run are no connections: they stay out.
func (s *Service) recordAccess(ctx context.Context, runID string, actions []ConnectorAction) {
	list := make([]AccessEntry, 0, len(actions))
	for _, a := range actions {
		if !a.App {
			list = append(list, AccessEntry{ID: a.ID, Slug: a.Slug, Title: a.Title, ReadOnly: a.ReadOnly})
		}
	}
	if len(list) == 0 {
		return
	}
	s.AddEvent(ctx, runID, "access", "runner", map[string]any{"connectors": list})
}

// RecordRefused keeps the connection that Trebi refused on the live command,
// check or action try of the run. A run with no such try does not change.
func (s *Service) RecordRefused(ctx context.Context, runID string, c AccessEntry) {
	_, err := s.st.DB().ExecContext(ctx, `UPDATE run_steps SET refused_json = ? WHERE run_id = ? AND status = ? AND type IN (?, ?, ?)`,
		stepJSON(c), runID, string(StepRunning), string(job.StepCommand), string(job.StepCheck), string(job.StepAction))
	if err != nil {
		s.log.Warn("record a refused connection", "run_id", runID, "connection", c.Slug, "err", err)
	}
}

// stepRefused reads the refusal of one try. RecordRefused writes it while the
// loop holds an older copy of the row.
func (s *Service) stepRefused(ctx context.Context, row RunStep) *AccessEntry {
	var raw string
	err := s.st.DB().QueryRowContext(ctx, `SELECT refused_json FROM run_steps WHERE run_id = ? AND step_id = ? AND try = ?`,
		row.RunID, row.StepID, row.Try).Scan(&raw)
	if err != nil {
		s.log.Warn("read the refused connection of a step", "run_id", row.RunID, "step", row.StepID, "err", err)
	}
	return parseRefused(raw)
}

func parseRefused(raw string) *AccessEntry {
	var e *AccessEntry
	_ = json.Unmarshal([]byte(raw), &e) // an empty text is no refusal
	return e
}

// fillAccess reads the access of the last launch of a run.
func (s *Service) fillAccess(ctx context.Context, r *Run) {
	var raw string
	err := s.st.DB().QueryRowContext(ctx, `SELECT detail_json FROM run_events WHERE run_id = ? AND kind = 'access'
		ORDER BY id DESC LIMIT 1`, r.ID).Scan(&raw)
	if err != nil {
		return
	}
	var d struct {
		Connectors []AccessEntry `json:"connectors"`
	}
	if json.Unmarshal([]byte(raw), &d) == nil {
		r.Access = d.Connectors
	}
}
