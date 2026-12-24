package alerts_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/store"
)

// inboxFixture raises one open approval and two health items.
type inboxFixture struct {
	svc                    *alerts.Service
	st                     *store.Store
	approval, usage, limit string
}

func newInboxFixture(t *testing.T) inboxFixture {
	t.Helper()
	svc, st := testSvc(t, alerts.Options{})
	ctx := context.Background()
	f := inboxFixture{svc: svc, st: st}
	var err error
	if f.approval, err = svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindWaiting, Subject: "run/r1", RunID: "r1", Title: "Agent waiting"}); err != nil {
		t.Fatal(err)
	}
	if f.usage, err = svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindUsageWarning, Subject: "harness/a", Title: "usage"}); err != nil {
		t.Fatal(err)
	}
	if f.limit, err = svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindLimitExceeded, Harness: "grok", Title: "limit"}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f inboxFixture) get(t *testing.T, id string) *alerts.InboxItem {
	t.Helper()
	it, err := f.svc.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return it
}

func (f inboxFixture) apply(t *testing.T, op alerts.InboxOp, sel alerts.InboxSelector) alerts.InboxApplyResult {
	t.Helper()
	res, err := f.svc.Apply(context.Background(), op, sel)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func ids(v ...string) alerts.InboxSelector { return alerts.InboxSelector{IDs: v} }

func TestInboxApply(t *testing.T) {
	t.Parallel()
	health := &alerts.InboxFilter{Kind: alerts.InboxHealth}
	tests := []struct {
		name  string
		setup func(t *testing.T, f inboxFixture)
		op    alerts.InboxOp
		sel   func(f inboxFixture) alerts.InboxSelector
		want  func(f inboxFixture) []string // updated ids, sorted
		check func(t *testing.T, f inboxFixture)
	}{
		{
			name: "read on ids",
			op:   alerts.OpRead, sel: func(f inboxFixture) alerts.InboxSelector { return ids(f.usage) },
			want: func(f inboxFixture) []string { return []string{f.usage} },
			check: func(t *testing.T, f inboxFixture) {
				if it := f.get(t, f.usage); !it.Read || it.ReadAt == nil || it.Done || it.Revision != 2 {
					t.Fatalf("%+v", it)
				}
				if f.get(t, f.limit).Read {
					t.Fatal("other item read")
				}
			},
		},
		{
			name:  "read on a filter",
			op:    alerts.OpRead,
			sel:   func(inboxFixture) alerts.InboxSelector { return alerts.InboxSelector{Filter: health} },
			want:  func(f inboxFixture) []string { return sorted(f.usage, f.limit) },
			check: func(t *testing.T, f inboxFixture) { mustRead(t, f, f.approval, false) },
		},
		{
			name:  "read skips rows that are read",
			setup: func(t *testing.T, f inboxFixture) { f.apply(t, alerts.OpRead, ids(f.usage)) },
			op:    alerts.OpRead,
			sel:   func(f inboxFixture) alerts.InboxSelector { return ids(f.usage, f.limit) },
			want:  func(f inboxFixture) []string { return []string{f.limit} },
		},
		{
			name:  "unread on ids",
			setup: func(t *testing.T, f inboxFixture) { f.apply(t, alerts.OpRead, ids(f.usage)) },
			op:    alerts.OpUnread,
			sel:   func(f inboxFixture) alerts.InboxSelector { return ids(f.usage) },
			want:  func(f inboxFixture) []string { return []string{f.usage} },
			check: func(t *testing.T, f inboxFixture) { mustRead(t, f, f.usage, false) },
		},
		{
			name: "unread on a Done item keeps it Done",
			setup: func(t *testing.T, f inboxFixture) {
				f.apply(t, alerts.OpRead, ids(f.usage))
				f.apply(t, alerts.OpArchive, ids(f.usage))
			},
			op:   alerts.OpUnread,
			sel:  func(f inboxFixture) alerts.InboxSelector { return ids(f.usage) },
			want: func(f inboxFixture) []string { return []string{f.usage} },
			check: func(t *testing.T, f inboxFixture) {
				if it := f.get(t, f.usage); it.Read || !it.Done || it.DoneBy != alerts.DoneByUser {
					t.Fatalf("%+v", it)
				}
			},
		},
		{
			name: "archive on ids",
			op:   alerts.OpArchive, sel: func(f inboxFixture) alerts.InboxSelector { return ids(f.usage) },
			want: func(f inboxFixture) []string { return []string{f.usage} },
			check: func(t *testing.T, f inboxFixture) {
				if it := f.get(t, f.usage); !it.Done || it.DoneAt == nil || it.DoneBy != alerts.DoneByUser || it.Read {
					t.Fatalf("%+v", it)
				}
			},
		},
		{
			name: "archive on a filter",
			op:   alerts.OpArchive, sel: func(inboxFixture) alerts.InboxSelector { return alerts.InboxSelector{Filter: health} },
			want: func(f inboxFixture) []string { return sorted(f.usage, f.limit) },
		},
		{
			name:  "unarchive on ids",
			setup: func(t *testing.T, f inboxFixture) { f.apply(t, alerts.OpArchive, ids(f.usage)) },
			op:    alerts.OpUnarchive,
			sel:   func(f inboxFixture) alerts.InboxSelector { return ids(f.usage) },
			want:  func(f inboxFixture) []string { return []string{f.usage} },
			check: func(t *testing.T, f inboxFixture) {
				if it := f.get(t, f.usage); it.Done || it.DoneAt != nil || it.DoneBy != "" {
					t.Fatalf("%+v", it)
				}
			},
		},
		{
			name:  "unarchive on the Done view",
			setup: func(t *testing.T, f inboxFixture) { f.apply(t, alerts.OpArchive, ids(f.usage, f.limit)) },
			op:    alerts.OpUnarchive,
			sel: func(inboxFixture) alerts.InboxSelector {
				return alerts.InboxSelector{Filter: &alerts.InboxFilter{View: alerts.ViewDone}}
			},
			want: func(f inboxFixture) []string { return sorted(f.usage, f.limit) },
		},
		{
			name: "archive of an open approval without confirm changes nothing",
			op:   alerts.OpArchive,
			sel:  func(inboxFixture) alerts.InboxSelector { return alerts.InboxSelector{Filter: &alerts.InboxFilter{}} },
			want: func(inboxFixture) []string { return nil },
			check: func(t *testing.T, f inboxFixture) {
				for _, id := range []string{f.approval, f.usage, f.limit} {
					if f.get(t, id).Done {
						t.Fatalf("%s archived", id)
					}
				}
			},
		},
		{
			name: "archive of an open approval with confirm",
			op:   alerts.OpArchive,
			sel: func(f inboxFixture) alerts.InboxSelector {
				return alerts.InboxSelector{IDs: []string{f.approval}, Confirm: true}
			},
			want: func(f inboxFixture) []string { return []string{f.approval} },
			check: func(t *testing.T, f inboxFixture) {
				if it := f.get(t, f.approval); !it.Done || it.NeedsAction {
					t.Fatalf("%+v", it)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newInboxFixture(t)
			if tt.setup != nil {
				tt.setup(t, f)
			}
			res := f.apply(t, tt.op, tt.sel(f))
			got := slices.Sorted(slices.Values(res.Updated))
			if want := tt.want(f); !slices.Equal(got, want) {
				t.Fatalf("updated %v want %v", got, want)
			}
			if tt.check != nil {
				tt.check(t, f)
			}
		})
	}
}

func TestInboxApplyPending(t *testing.T) {
	t.Parallel()
	f := newInboxFixture(t)
	res := f.apply(t, alerts.OpArchive, ids(f.approval, f.usage))
	if len(res.Updated) != 0 || len(res.Pending) != 1 {
		t.Fatalf("%+v", res)
	}
	p := res.Pending[0]
	if p.ID != f.approval || p.Kind != alerts.InboxApproval || p.AlertKind != string(alerts.KindWaiting) || p.RunID != "r1" {
		t.Fatalf("pending %+v", p)
	}
	reminder, err := f.svc.Raise(context.Background(), alerts.RaiseOpts{Kind: alerts.KindRequestReminder, RequestID: "req1"})
	if err != nil {
		t.Fatal(err)
	}
	if res = f.apply(t, alerts.OpArchive, ids(reminder)); len(res.Updated) != 0 || len(res.Pending) != 1 {
		t.Fatalf("reminder %+v", res)
	}
}

func TestInboxApplyErrors(t *testing.T) {
	t.Parallel()
	f := newInboxFixture(t)
	many := make([]string, alerts.MaxApplyIDs+1)
	for i := range many {
		many[i] = fmt.Sprintf("id%d", i)
	}
	tests := []struct {
		name string
		op   alerts.InboxOp
		sel  alerts.InboxSelector
		want error
	}{
		{"unknown op", "resolve", ids(f.usage), alerts.ErrInvalid},
		{"bus-only op", alerts.OpPrune, ids(f.usage), alerts.ErrInvalid},
		{"neither ids nor filter", alerts.OpRead, alerts.InboxSelector{}, alerts.ErrInvalid},
		{"ids and filter", alerts.OpRead, alerts.InboxSelector{IDs: []string{f.usage}, Filter: &alerts.InboxFilter{}}, alerts.ErrInvalid},
		{"too many ids", alerts.OpRead, alerts.InboxSelector{IDs: many}, alerts.ErrInvalid},
		{"bad view", alerts.OpRead, alerts.InboxSelector{Filter: &alerts.InboxFilter{View: "all"}}, alerts.ErrInvalid},
		{"bad kind", alerts.OpRead, alerts.InboxSelector{Filter: &alerts.InboxFilter{Kind: "spam"}}, alerts.ErrInvalid},
		{"unknown id", alerts.OpRead, ids(f.usage, "01MISSING"), alerts.ErrNotFound},
	}
	for _, tt := range tests {
		if _, err := f.svc.Apply(context.Background(), tt.op, tt.sel); !errors.Is(err, tt.want) {
			t.Fatalf("%s: err %v want %v", tt.name, err, tt.want)
		}
	}
	mustRead(t, f, f.usage, false)
}

func lastInboxUpdate(t *testing.T, st *store.Store) alerts.InboxUpdate {
	t.Helper()
	evs, err := st.ListBus(context.Background(), 0, []string{"inbox.updated"}, 1000)
	if err != nil || len(evs) == 0 {
		t.Fatalf("bus %v %v", evs, err)
	}
	var u alerts.InboxUpdate
	if err := json.Unmarshal(evs[len(evs)-1].Attrs, &u); err != nil {
		t.Fatal(err)
	}
	return u
}

func TestRaiseAfterArchive(t *testing.T) {
	t.Parallel()
	f := newInboxFixture(t)
	ctx := context.Background()
	again, err := f.svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindUsageWarning, Subject: "harness/a", Title: "usage"})
	if err != nil || again != f.usage {
		t.Fatalf("raise while open: %s want %s (%v)", again, f.usage, err)
	}
	f.apply(t, alerts.OpArchive, ids(f.usage))
	fresh, err := f.svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindUsageWarning, Subject: "harness/a", Title: "usage"})
	if err != nil || fresh == f.usage {
		t.Fatalf("raise after archive: %s (%v)", fresh, err)
	}
	if it := f.get(t, fresh); it.Done || it.Read {
		t.Fatalf("%+v", it)
	}
}

func TestInboxPrune(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 8, 28, 12, 0, 0, 0, time.UTC)
	svc, st := testSvc(t, alerts.Options{DoneRetention: 24 * time.Hour, Now: func() time.Time { return now }})
	ctx := context.Background()
	raise := func(subject string) string {
		id, err := svc.Raise(ctx, alerts.RaiseOpts{Kind: alerts.KindUsageWarning, Subject: subject, Title: subject})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	old, recent, open := raise("old"), raise("recent"), raise("open")
	if _, err := svc.Apply(ctx, alerts.OpArchive, ids(old, recent)); err != nil {
		t.Fatal(err)
	}
	setDone := func(id string, at time.Time) {
		if _, err := st.DB().Exec(`UPDATE inbox_items SET done_at=?, created_at=? WHERE id=?`,
			at.Format(time.RFC3339Nano), at.Add(-time.Hour).Format(time.RFC3339Nano), id); err != nil {
			t.Fatal(err)
		}
	}
	setDone(old, now.Add(-48*time.Hour))
	setDone(recent, now.Add(-time.Hour))
	if _, err := st.DB().Exec(`UPDATE inbox_items SET created_at=? WHERE id=?`, now.Add(-90*24*time.Hour).Format(time.RFC3339Nano), open); err != nil {
		t.Fatal(err)
	}
	n, err := svc.Prune(ctx, now)
	if err != nil || n != 1 {
		t.Fatalf("pruned %d %v", n, err)
	}
	if _, err := svc.Get(ctx, old); !errors.Is(err, alerts.ErrNotFound) {
		t.Fatalf("old item stays: %v", err)
	}
	for _, id := range []string{recent, open} {
		if _, err := svc.Get(ctx, id); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
	}
	if ev := lastInboxUpdate(t, st); ev.Op != alerts.OpPrune || !slices.Equal(ev.IDs, []string{old}) || ev.Count != 1 {
		t.Fatalf("%+v", ev)
	}
}

func mustRead(t *testing.T, f inboxFixture, id string, want bool) {
	t.Helper()
	if got := f.get(t, id).Read; got != want {
		t.Fatalf("%s read %v want %v", id, got, want)
	}
}

func sorted(v ...string) []string { return slices.Sorted(slices.Values(v)) }
