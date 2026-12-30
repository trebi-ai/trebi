package backup_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/backup"
	"github.com/trebi-ai/trebi/internal/moves"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/waittest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// text1 reads one text from the store.
func (f *fixture) text1(q string) (out string) {
	f.t.Helper()
	f.must(f.st.DB().QueryRow(q).Scan(&out))
	return out
}

// empty checks that a restore left nothing of the workspace on this machine.
func (f *fixture) empty() {
	f.t.Helper()
	left, err := filepath.Glob(filepath.Join(f.root, "*"))
	f.must(err)
	hidden, err := filepath.Glob(filepath.Join(f.root, ".*"))
	f.must(err)
	if n := f.text1(`SELECT COUNT(*) FROM workspaces`); n != "0" || len(left)+len(hidden) > 0 {
		f.t.Errorf("%s workspaces and the folders %v %v are here", n, left, hidden)
	}
	f.free()
}

func TestTakeBeforeRows(t *testing.T) {
	a, dir := newRestoreFixture(t)
	want := a.state(dir)
	a.exec(`INSERT INTO cloud_hooks (id, workspace_id, label, url, created_at) VALUES ('h1', 'ws_1', 'a', 'u', '2026-12-01T10:00:00Z'), ('h2', 'ws_1', 'b', 'u', '2026-12-01T10:00:00Z')`)
	a.exec(`INSERT INTO cloud_addresses (id, workspace_id, address, local_part, created_at) VALUES ('ad1', 'ws_1', 'work-x@a.b', 'work-x', '2026-12-01T10:00:00Z')`)
	a.exec(`INSERT INTO email_addresses (workspace_id, local_part, domain, created_at) VALUES ('ws_1', 'work-x', 'a.b', '2026-12-01T10:00:00Z')`)
	a.cloud.Place("h1", "dev_1")
	a.cloud.Place("address@ws_1", "dev_1")
	a.done(a.run("ws_1"))

	b := a.nextMachine()
	req := backup.RestoreRequest{Items: []backup.RestoreItem{{Set: "ws_1"}}}
	if fault := b.refused(req, backup.CodeTaken); fault.Machine != "Mini" || !fault.Online {
		t.Errorf("fault = %+v", fault)
	}
	req.TakeOver = true

	a.cloud.SetNoTake(true)
	if op := b.restore(req); op.State != backup.OpFailed {
		t.Errorf("with no take-over: %+v", op)
	}
	b.empty()
	if a.cloud.OwnerOf("ws_1") != "" || a.cloud.PlaceOf("h1") != "dev_1" {
		t.Error("the old machine lost the workspace")
	}
	a.cloud.SetNoTake(false)

	b.crash("taken", req)
	b.empty()
	if a.cloud.OwnerOf("ws_1") != "dev_2" {
		t.Error("the take-over did not come before the rows")
	}

	b.done(b.restore(req))
	b.same(b.state(b.text1(`SELECT path FROM workspaces`)), want)
	if got := b.text1(`SELECT (SELECT COUNT(*) FROM cloud_hooks) || ' ' || (SELECT COUNT(*) FROM cloud_addresses) || ' ' || (SELECT COUNT(*) FROM email_addresses)`); got != "2 1 1" {
		t.Errorf("webhooks and addresses = %s", got)
	}
	// The machine that has the workspace asks nobody.
	b.done(b.restore(backup.RestoreRequest{Items: req.Items}))
}

// TestTakeWithoutAddress: an address that did not come stays out, so the
// workspace gets a new one.
func TestTakeWithoutAddress(t *testing.T) {
	a, _ := newRestoreFixture(t)
	a.exec(`INSERT INTO cloud_addresses (id, workspace_id, address, local_part, created_at) VALUES ('ad1', 'ws_1', 'work-x@a.b', 'work-x', '2026-12-01T10:00:00Z')`)
	a.exec(`INSERT INTO email_addresses (workspace_id, local_part, domain, created_at) VALUES ('ws_1', 'work-x', 'a.b', '2026-12-01T10:00:00Z')`)
	a.done(a.run("ws_1"))
	b := a.nextMachine()
	b.done(b.restore(backup.RestoreRequest{Items: []backup.RestoreItem{{Set: "ws_1"}}, TakeOver: true}))
	if got := b.text1(`SELECT (SELECT COUNT(*) FROM cloud_addresses) || ' ' || (SELECT COUNT(*) FROM email_addresses)`); got != "0 0" {
		t.Errorf("addresses = %s", got)
	}
	if n := b.needs()["addresses Work ws_1"]; n.Count != 1 || n.Done {
		t.Errorf("needs = %+v", b.needs())
	}
}

// mover gives the service that moves the workspaces of this machine.
func (f *fixture) mover(dial moves.Dialer) *moves.Service {
	s := moves.New(f.st, workspaces.New(f.st).WithRoot(f.root), moves.Options{
		Home: f.home, Secrets: secrets.Dir(filepath.Join(f.home, "secrets")), Dial: dial, Now: f.clock,
		Machines: f.opts.Machines.(moves.Machines), Cloud: f.opts.Cloud.(moves.Cloud), Apps: f.work, Runs: runsOf{f.work}, Chats: chatsOf{f.work},
		Tell: func(_ context.Context, id, name, machine string) {
			f.work.calls = append(f.work.calls, id+" on "+machine)
		},
	})
	f.t.Cleanup(s.Close)
	return s
}

type handlerTransport struct{ http.Handler }

func (h handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Result(), nil
}

// TestMoveBackIsNotArchived: B takes the workspace from A, and later moves it
// back. A check on A during the Move and after it keeps the new copy.
func TestMoveBackIsNotArchived(t *testing.T) {
	ctx := context.Background()
	a, _ := newRestoreFixture(t)
	a.done(a.run("ws_1"))
	b := a.nextMachine()
	b.done(b.restore(backup.RestoreRequest{Items: []backup.RestoreItem{{Set: "ws_1"}}, TakeOver: true}))
	_, err := b.svc.StartWorkspaces(ctx)
	b.must(err)

	a.use()
	onA := a.mover(nil)
	live := func() string {
		return a.text1(`SELECT COUNT(*) FROM workspaces WHERE id = 'ws_1' AND archived_at IS NULL`)
	}
	a.must(onA.CheckTaken(ctx))
	if live() != "0" {
		t.Fatal("A still runs the workspace")
	}
	a.must(workspaces.New(a.st).Remove(ctx, "ws_1", false))
	a.exec(`DELETE FROM runs`) // a Move does not go over the history of an old copy

	during := errors.New("no check")
	b.use()
	b.exec(`INSERT INTO machines (id, name, device_id, is_self, created_at, updated_at) VALUES ('mch_a', 'Mini', 'dev_1', 0, 't', 't')`)
	onB := b.mover(func(context.Context, string) (http.RoundTripper, error) {
		return handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			res, err := onA.Import(ctx, r.Body)
			if err != nil {
				during = err
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			during = onA.CheckTaken(ctx)       // the cloud still names B
			_ = json.NewEncoder(w).Encode(res) // the mover sees a short body
		})}, nil
	})
	mv, err := onB.Start(ctx, "ws_1", "mch_a", moves.StartOpts{})
	b.must(err)
	waittest.Until(t, "the Move", func() bool {
		mv, err = onB.Get(ctx, "ws_1", mv.ID)
		return err != nil || mv.Phase == moves.PhaseDone || mv.Phase == moves.PhaseFailed
	})
	if err != nil || mv.Phase != moves.PhaseDone || during != nil {
		t.Fatalf("Move = %+v, check in it: %v, err %v", mv, during, err)
	}
	a.setClock(a.clock().Add(time.Hour))
	a.must(onA.CheckTaken(ctx))
	a.must(onA.Gate(ctx, "ws_1"))
	if live() != "1" {
		t.Error("A archived the workspace that came back")
	}
}
