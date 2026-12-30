package moves

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/apps"
	"github.com/trebi-ai/trebi/internal/apps/records"
	"github.com/trebi-ai/trebi/internal/chains"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/dispatch"
	"github.com/trebi-ai/trebi/internal/followups"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/proposals"
	"github.com/trebi-ai/trebi/internal/questions"
	"github.com/trebi-ai/trebi/internal/requests"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/state"
	"github.com/trebi-ai/trebi/internal/toolbed"
)

// Rules of a table after a restore from a backup, in tableSpec.restore: the
// SQL that ends the work that waited on that day, or keep with a reason. @now
// is the time of the restore. A move does not run them.
const (
	keep = "keep: "

	keepHistory  = keep + "history; no worker starts work from it"
	keepSettings = keep + "settings; no worker starts work from it"
	keepParent   = keep + "follows its parent row"
	keepCode     = keep + "restoreSchedules or restoreCursors sets it"

	restoreNote = "restored from a backup"

	restoreQueue = `UPDATE event_queue SET status = '` + string(dispatch.QueueDone) + `', result = '` + string(dispatch.ResultSkipped) + `',
		error_message = '` + restoreNote + `', next_attempt_at = NULL, claimed_at = NULL, done_at = @now, updated_at = @now
		WHERE status IN ('` + string(dispatch.QueuePending) + `', '` + string(dispatch.QueueClaimed) + `', '` + string(dispatch.QueueBlocked) + `')`

	restoreOutbox = `UPDATE outbox SET status = '` + string(outbox.StatusCanceled) + `', hold_reason = '', next_attempt_at = NULL, claimed_at = NULL,
		error_message = '` + restoreNote + `', revision = revision + 1
		WHERE status IN ('` + string(outbox.StatusPending) + `', '` + string(outbox.StatusSending) + `')`

	restoreChoices = `UPDATE route_choices SET status = '` + string(connectors.ChoiceClosed) + `', revision = revision + 1, updated_at = @now
		WHERE status IN ('` + string(connectors.ChoiceDeciding) + `', '` + string(connectors.ChoiceWaiting) + `')`

	restoreRequests = `UPDATE requests SET
		status = CASE status WHEN '` + string(requests.StatusPending) + `' THEN '` + string(requests.StatusExpired) + `' ELSE status END,
		delivery_state = CASE WHEN delivery_state IN ('` + string(requests.DeliveryNone) + `', '` + string(requests.DeliveryClaimed) + `') THEN '` + string(requests.DeliveryDelivered) + `' ELSE delivery_state END,
		actions_state = CASE actions_state WHEN '` + string(requests.ActionsRunning) + `' THEN '` + string(requests.ActionsDone) + `' ELSE actions_state END,
		claimed_at = NULL, revision = revision + 1, updated_at = @now
		WHERE status = '` + string(requests.StatusPending) + `' OR delivery_state IN ('` + string(requests.DeliveryNone) + `', '` + string(requests.DeliveryClaimed) + `') OR actions_state = '` + string(requests.ActionsRunning) + `'`

	restoreChains = `UPDATE chains SET status = '` + chains.StatusStopped + `', stopped_by = 'system', stop_reason = '` + restoreNote + `', revision = revision + 1, updated_at = @now
		WHERE status IN ('` + chains.StatusOpen + `', '` + chains.StatusHeld + `')`

	restoreHops = `UPDATE chain_hops SET
		status = CASE WHEN status IN ('` + string(chains.HopHeld) + `', '` + string(chains.HopQueued) + `', '` + string(chains.HopRunning) + `') THEN '` + string(chains.HopStopped) + `' ELSE status END,
		delivery_state = CASE WHEN kind = '` + string(chains.KindReply) + `' AND delivery_state IN ('` + chains.DeliveryNone + `', '` + chains.DeliveryClaimed + `') THEN '` + chains.DeliveryDropped + `' ELSE delivery_state END,
		claimed_at = NULL, revision = revision + 1, updated_at = @now
		WHERE status IN ('` + string(chains.HopHeld) + `', '` + string(chains.HopQueued) + `', '` + string(chains.HopRunning) + `')
		OR kind = '` + string(chains.KindReply) + `' AND delivery_state IN ('` + chains.DeliveryNone + `', '` + chains.DeliveryClaimed + `')`

	restoreToolAsks = `UPDATE tool_asks SET status = '` + toolbed.AskDismissed + `', answered_at = @now, revision = revision + 1 WHERE status = '` + toolbed.AskOpen + `';
		UPDATE tool_asks SET delivery_state = '` + toolbed.DeliveryDelivered + `', claimed_at = NULL, revision = revision + 1
		WHERE delivery_state <> '` + toolbed.DeliveryDelivered + `'`

	restoreApprovals = `UPDATE approvals SET status = 'expired', decided_at = @now, revision = revision + 1 WHERE status = 'pending'`

	restoreRuns = `UPDATE runs SET status = '` + string(runs.StatusFailed) + `', end_reason = '` + string(runs.EndRestored) + `', ended_at = COALESCE(ended_at, @now),
		revision = revision + 1, updated_at = @now
		WHERE status IN ('` + string(runs.StatusRunning) + `', '` + string(runs.StatusParked) + `')`

	restoreTurns = `UPDATE run_turns SET status = '` + string(runs.StatusFailed) + `', end_reason = '` + string(runs.EndRestored) + `', ended_at = @now
		WHERE ended_at IS NULL`

	restoreSteps = `UPDATE run_steps SET status = '` + string(runs.StepFailed) + `', end_reason = '` + string(runs.StepEndLost) + `', ended_at = COALESCE(ended_at, @now), waiting = 0, retry_at = NULL
		WHERE status = '` + string(runs.StepRunning) + `' OR retry_at IS NOT NULL OR waiting <> 0`

	// A time of these tables has more than one format, so the dates compare as numbers.
	restoreFollowUps = `UPDATE follow_ups SET state = '` + string(followups.StateSkipped) + `', close_reason = 'restored', closed_at = @now, claimed_at = NULL,
		revision = revision + 1, updated_at = @now
		WHERE state = '` + string(followups.StateWaiting) + `' AND julianday(due_at) <= julianday(@now);
		UPDATE follow_ups SET claimed_at = NULL WHERE state = '` + string(followups.StateWaiting) + `'`

	restoreReminders = `UPDATE app_reminders SET state = '` + apps.ReminderMissed + `', updated_at = @now
		WHERE state = '` + apps.ReminderPending + `' AND julianday(due_at) <= julianday(@now)`

	restoreInboxPeople = `UPDATE inbox_people SET state = '` + alerts.RailDone + `', next_at = NULL WHERE state IN ('` + alerts.RailOpen + `', '` + alerts.RailDaily + `') OR next_at IS NOT NULL`

	restoreInbox = `UPDATE inbox_items SET done_at = @now, done_by = '` + alerts.DoneBySystem + `', revision = revision + 1, updated_at = @now
		WHERE done_at IS NULL AND (COALESCE(run_id, '') <> '' OR COALESCE(request_id, '') <> '' OR email_message_id <> ''
		OR id IN (SELECT inbox_id FROM outbox WHERE inbox_id IS NOT NULL)
		OR kind IN ('` + string(alerts.KindSendHeld) + `', '` + string(alerts.KindSendFailed) + `', '` + string(alerts.KindEmailHeld) + `', '` + string(alerts.KindRouteWait) + `',
			'` + string(alerts.KindToolNeeded) + `', '` + string(alerts.KindAgentProposal) + `', '` + string(alerts.KindQuestion) + `', '` + string(alerts.KindChainLimited) + `'));
		UPDATE inbox_items SET escalates_at = NULL WHERE escalates_at IS NOT NULL`

	restoreQuestions = `UPDATE questions SET status = '` + string(questions.StatusExpired) + `', close_reason = '` + restoreNote + `', closed_at = @now, revision = revision + 1, updated_at = @now
		WHERE status = '` + string(questions.StatusOpen) + `'`

	restoreProposals = `UPDATE agent_proposals SET status = '` + string(proposals.StatusStale) + `', decided_at = @now, revision = revision + 1 WHERE status = '` + string(proposals.StatusPending) + `'`
)

// rules ends the work that waited in the staged rows.
func (u *unpacker) rules(ctx context.Context, db *sql.DB) error {
	seq, err := u.st.LatestSeq(ctx)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC()
	for _, sp := range tables {
		if strings.HasPrefix(sp.restore, keep) {
			continue
		}
		if _, err := tx.ExecContext(ctx, sp.restore, sql.Named("now", now.Format(time.RFC3339))); err != nil {
			return fmt.Errorf("rule of %s: %w", sp.name, err)
		}
	}
	if err := u.schedules.SetNextFuture(ctx, tx, u.restore.ws, now); err != nil {
		return err
	}
	if err := u.restoreCursors(ctx, tx, seq); err != nil {
		return err
	}
	return tx.Commit()
}

// restoreCursors puts each reader of an app at the end of what it reads, so
// no old change goes out again.
func (u *unpacker) restoreCursors(ctx context.Context, tx *sql.Tx, seq int64) error {
	if _, err := tx.ExecContext(ctx, `UPDATE app_feed_cursors SET change_seq = ? WHERE consumer LIKE ?`, seq, apps.OnConsumer+"%"); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT artifact_id, manifest_json FROM apps`)
	if err != nil {
		return err
	}
	manifests := map[string]string{}
	for rows.Next() {
		var id, manifest string
		if err := rows.Scan(&id, &manifest); err != nil {
			return errors.Join(err, rows.Close())
		}
		manifests[id] = manifest
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for id, manifest := range manifests {
		head, err := u.feedHead(ctx, id, manifest)
		if err != nil {
			return fmt.Errorf("records of the app %s: %w", id, err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE app_feed_cursors SET change_seq = ? WHERE artifact_id = ? AND consumer NOT LIKE ?`, head, id, apps.OnConsumer+"%"); err != nil {
			return err
		}
	}
	return nil
}

// feedHead gives the last change of the staged records of an app, or 0.
func (u *unpacker) feedHead(ctx context.Context, id, manifest string) (int64, error) {
	name := recordsFile(manifest)
	if !slices.Contains(u.apps, id) || !filepath.IsLocal(name) {
		return 0, nil
	}
	pth := filepath.Join(u.restore.staged(u.appData(homeDirs()[5], id)), name)
	if is, err := sqliteFile(pth); errors.Is(err, fs.ErrNotExist) || err == nil && !is {
		return 0, nil
	} else if err != nil {
		return 0, err
	}
	file := url.URL{Scheme: "file", Path: pth, RawQuery: "mode=ro&immutable=1"}
	db, err := sql.Open("sqlite", file.String())
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var tables int
	var head int64
	err = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = '_trebi_changes'`).Scan(&tables)
	if err == nil && tables > 0 {
		err = db.QueryRowContext(ctx, `SELECT `+records.HeadQuery).Scan(&head)
	}
	return head, err
}

// deleteRows deletes the rows of a workspace, children first. The row of the
// workspace stays, and so do rows that another workspace can use. stay names
// the tables that stay as they are.
func deleteRows(ctx context.Context, tx *sql.Tx, wsID string, stay []string) error {
	if err := unindex(ctx, tx, wsID); err != nil {
		return err
	}
	for _, sp := range slices.Backward(tables) {
		if sp.ignore || slices.Contains(stay, sp.name) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM main.`+sp.name+` WHERE `+sp.where, sp.args(wsID)...); err != nil {
			return fmt.Errorf("delete from %s: %w", sp.name, err)
		}
	}
	return nil
}

// unindex takes the rows of a workspace out of the search indexes.
func unindex(ctx context.Context, tx *sql.Tx, wsID string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO journal_fts (journal_fts, rowid, text) SELECT 'delete', seq, text FROM main.journal WHERE `+byWS, wsID); err != nil {
		return err
	}
	return unindexState(ctx, tx, inOwners, wsID, wsID)
}

func unindexState(ctx context.Context, tx *sql.Tx, where string, args ...any) error {
	rows, err := tx.QueryContext(ctx, `SELECT rowid, key, value FROM main.state_rows WHERE `+where, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	del, err := tx.PrepareContext(ctx, `INSERT INTO state_fts (state_fts, rowid, key, body) VALUES ('delete', ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer del.Close()
	for rows.Next() {
		var id int64
		var key, value string
		if err := rows.Scan(&id, &key, &value); err != nil {
			return err
		}
		if _, err := del.ExecContext(ctx, id, key, state.FTSBody(value)); err != nil {
			return err
		}
	}
	return rows.Err()
}

// dropOrphans deletes the rows of tables that no archive holds and whose
// artifact did not come back. Foreign keys are off, so nothing cascades.
func dropOrphans(ctx context.Context, tx *sql.Tx) error {
	for _, table := range []string{"artifact_shares", "app_reviews", "browser_sessions"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM main.`+table+` WHERE artifact_id IS NOT NULL AND artifact_id NOT IN (SELECT id FROM main.artifacts)`); err != nil {
			return err
		}
	}
	return nil
}
