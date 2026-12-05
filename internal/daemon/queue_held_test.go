package daemon_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/daemon"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// TestOutboxWorkerExpiresHeld: the worker cancels a held send that waits
// longer than the TTL and closes its inbox item. A fresh held send stays.
func TestOutboxWorkerExpiresHeld(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	cp := daemon.New(st, daemon.Options{OutboxInterval: 20 * time.Millisecond})

	held := func() outbox.Row {
		t.Helper()
		r, err := cp.Outbox.Enqueue(ctx, outbox.Row{
			Kind: outbox.KindChannel, Purpose: outbox.PurposeReply, WorkspaceID: "ws1",
			Instance: "chat", Room: "u1", Body: "hi", HoldReason: outbox.HoldNotInContacts,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cp.Alerts.RaiseSendHeld(ctx, connectors.HeldSend{OutboxID: r.ID, WorkspaceID: "ws1"}); err != nil {
			t.Fatal(err)
		}
		return r
	}
	old, fresh := held(), held()
	if _, err := st.DB().ExecContext(ctx, `UPDATE outbox SET created_at=? WHERE id=?`,
		time.Now().Add(-outbox.HeldTTL-time.Hour).UTC().Format("2006-01-02T15:04:05.000Z07:00"), old.ID); err != nil {
		t.Fatal(err)
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cp.Start(runCtx)
	defer cp.Stop()

	done := func(id string) bool {
		var at sql.NullString
		err := st.DB().QueryRowContext(ctx, `SELECT done_at FROM inbox_items WHERE subject=?`, "send/held/"+id).Scan(&at)
		return err == nil && at.Valid
	}
	waittest.Until(t, "inbox item of the expired send closes", func() bool { return done(old.ID) })
	got, err := cp.Outbox.Get(ctx, old.ID)
	if err != nil || got.Status != outbox.StatusCanceled || got.ErrorMessage != outbox.ReasonExpired {
		t.Fatalf("expired row %+v, %v", got, err)
	}
	if r, _ := cp.Outbox.Get(ctx, fresh.ID); r.Status != outbox.StatusPending || done(fresh.ID) {
		t.Fatalf("fresh row %+v", r)
	}
}
