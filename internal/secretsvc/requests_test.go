package secretsvc

import (
	"context"
	"errors"
	"os"
	"strconv"
	"testing"

	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/secrets"
)

// fakeRequests is an Inbox in memory.
type fakeRequests struct {
	n      int
	reqs   map[string]*RequestInfo
	settle []string
}

func newFakeRequests() *fakeRequests { return &fakeRequests{reqs: map[string]*RequestInfo{}} }

func (f *fakeRequests) CreateSecret(_ context.Context, by Actor, o RequestOpts) (string, error) {
	if by.RunID == "" {
		return "", ErrNoRun
	}
	f.n++
	id := "REQ" + strconv.Itoa(f.n)
	f.reqs[id] = &RequestInfo{ID: id, Type: o.Type, Open: true, RunID: by.RunID, Actor: by.Name, Ask: o.Ask}
	return id, nil
}

func (f *fakeRequests) Settle(_ context.Context, id string, approved bool, _ string) error {
	r, ok := f.reqs[id]
	if !ok || !r.Open {
		return ErrNoRequest
	}
	r.Open = false
	f.settle = append(f.settle, id+":"+strconv.FormatBool(approved))
	return nil
}

func (f *fakeRequests) Info(_ context.Context, id string) (RequestInfo, error) {
	r, ok := f.reqs[id]
	if !ok {
		return RequestInfo{}, ErrNoRequest
	}
	return *r, nil
}

func (f *fakeRequests) OpenSecrets(context.Context) ([]RequestInfo, error) {
	var out []RequestInfo
	for _, r := range f.reqs {
		if r.Open {
			out = append(out, *r)
		}
	}
	return out, nil
}

var agent = Actor{Kind: "agent", RunID: "run1", Name: "Researcher"}

func newAsk(t *testing.T) (*Service, *fakeProvider, *fakeRequests) {
	t.Helper()
	f := newFake("bitwarden")
	s, _ := newService(t, f)
	rq := newFakeRequests()
	s.SetRequests(rq)
	return s, f, rq
}

func TestActionDefaults(t *testing.T) {
	s, _, _ := newAsk(t)
	want := map[secrets.Action]manifest.OpState{
		secrets.ActionResolve: manifest.OpOn, secrets.ActionList: manifest.OpOn, secrets.ActionSet: manifest.OpAsk,
		secrets.ActionUpdate: manifest.OpAsk, secrets.ActionDelete: manifest.OpOff, secrets.ActionUse: manifest.OpAsk,
		secrets.ActionReveal: manifest.OpOff,
	}
	for _, src := range []string{secrets.SourceTrebi, "bitwarden"} {
		views, err := s.Actions(context.Background(), src)
		if err != nil || len(views) != len(want) {
			t.Fatalf("%s: %v %v", src, views, err)
		}
		for _, v := range views {
			if v.State != want[v.Action] || v.Default != want[v.Action] {
				t.Errorf("%s %s: %+v", src, v.Action, v)
			}
			if v.Fixed != (v.Action == secrets.ActionResolve || v.Action == secrets.ActionReveal) {
				t.Errorf("%s %s fixed: %v", src, v.Action, v.Fixed)
			}
		}
	}
	ctx := context.Background()
	if err := s.SetAction(ctx, "bitwarden", secrets.ActionReveal, manifest.OpOn); !errors.Is(err, ErrFixedAction) {
		t.Fatalf("fixed: %v", err)
	}
	if err := s.SetAction(ctx, "bitwarden", secrets.ActionSet, "maybe"); !errors.Is(err, ErrBadState) {
		t.Fatalf("state: %v", err)
	}
	if err := s.SetAction(ctx, "bitwarden", secrets.ActionDelete, manifest.OpAsk); err != nil {
		t.Fatal(err)
	}
	views, _ := s.Actions(ctx, "bitwarden")
	for _, v := range views {
		if v.Action == secrets.ActionDelete && v.State != manifest.OpAsk {
			t.Fatalf("delete: %+v", v)
		}
	}
}

func TestGateUserAlwaysOn(t *testing.T) {
	s, _, _ := newAsk(t)
	ctx := context.Background()
	for _, by := range []Actor{{}, {Kind: "mobile"}} {
		if st, err := s.Gate(ctx, by, "bitwarden", secrets.ActionDelete); err != nil || st != manifest.OpOn {
			t.Fatalf("%+v: %v %v", by, st, err)
		}
	}
	for _, by := range []Actor{agent, {Kind: "assistant"}, {Kind: "remote"}} {
		st, err := s.Gate(ctx, by, "bitwarden", secrets.ActionDelete)
		var off *secrets.ActionOffError
		if !errors.As(err, &off) || st != manifest.OpOff || !errors.Is(err, secrets.ErrActionOff) {
			t.Fatalf("%+v: %v %v", by, st, err)
		}
	}
	if st, err := s.Gate(ctx, agent, "bitwarden", secrets.ActionSet); err != nil || st != manifest.OpAsk {
		t.Fatalf("set: %v %v", st, err)
	}
}

func TestSaveAskWritesPendingFile0600(t *testing.T) {
	s, _, rq := newAsk(t)
	ctx := context.Background()
	const val = "pending-value-1"
	out, err := s.Save(ctx, "NEWKEY", SaveIn{Value: val}, agent)
	if err != nil || out.State != secrets.OutcomePending || out.RequestID == "" {
		t.Fatalf("%+v %v", out, err)
	}
	fi, err := os.Stat(s.dir.PendingDir() + "/" + out.RequestID)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file: %v %v", fi, err)
	}
	if s.dir.Has("NEWKEY") {
		t.Fatal("the value is saved before approval")
	}
	r := rq.reqs[out.RequestID]
	if r.Ask.Action != secrets.ActionSet || r.Ask.Names[0] != "NEWKEY" {
		t.Fatalf("%+v", r.Ask)
	}
	// An agent without a run cannot ask.
	if _, err := s.Save(ctx, "OTHER", SaveIn{Value: val}, Actor{Kind: "assistant"}); !errors.Is(err, ErrNoRun) {
		t.Fatalf("assistant: %v", err)
	}
	// Off refuses.
	if _, err := s.Delete(ctx, "NEWKEY", false, agent); !errors.Is(err, secrets.ErrActionOff) {
		t.Fatalf("delete: %v", err)
	}
	// On saves at once, with no request.
	s.SetTrebiActions(&memActions{})
	if err := s.SetAction(ctx, secrets.SourceTrebi, secrets.ActionSet, manifest.OpOn); err != nil {
		t.Fatal(err)
	}
	if o, err := s.Save(ctx, "DIRECT", SaveIn{Value: val}, agent); err != nil || o.State != secrets.OutcomeSaved || !s.dir.Has("DIRECT") {
		t.Fatalf("on: %+v %v", o, err)
	}
}

type memActions struct{ m map[string]string }

func (a *memActions) Actions() map[string]string           { return a.m }
func (a *memActions) SetActions(m map[string]string) error { a.m = m; return nil }

func TestDecidedApproveMovesValue(t *testing.T) {
	s, f, rq := newAsk(t)
	ctx := context.Background()
	out, err := s.Save(ctx, "K1", SaveIn{Value: "v-approved", Source: "bitwarden", Folder: "Dev"}, agent)
	if err != nil || out.State != secrets.OutcomePending {
		t.Fatalf("%+v %v", out, err)
	}
	info, _ := rq.Info(ctx, out.RequestID)
	if err := s.RequestDecided(ctx, Decided{RequestInfo: info, Approved: true}); err != nil {
		t.Fatal(err)
	}
	if f.sources["bitwarden"].items["Dev/K1"] != "v-approved" {
		t.Fatalf("provider: %v", f.sources["bitwarden"].items)
	}
	if ids, _ := s.dir.PendingIDs(); len(ids) != 0 {
		t.Fatalf("file stays: %v", ids)
	}
	var n int
	if err := s.st.DB().QueryRow(`SELECT COUNT(*) FROM secret_activity WHERE name='K1' AND kind IN ('request','approve','set')`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("activity: %d %v", n, err)
	}
}

func TestDecidedRejectDeletesFile(t *testing.T) {
	s, f, rq := newAsk(t)
	ctx := context.Background()
	out, err := s.Save(ctx, "K2", SaveIn{Value: "v-rejected"}, agent)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := rq.Info(ctx, out.RequestID)
	if err := s.RequestDecided(ctx, Decided{RequestInfo: info}); err != nil {
		t.Fatal(err)
	}
	if ids, _ := s.dir.PendingIDs(); len(ids) != 0 {
		t.Fatalf("file stays: %v", ids)
	}
	if s.dir.Has("K2") || len(f.sources["bitwarden"].items) != 0 {
		t.Fatal("value saved")
	}
	var n int
	if err := s.st.DB().QueryRow(`SELECT COUNT(*) FROM secret_activity WHERE kind='decline'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("decline: %d %v", n, err)
	}
}

func TestSweepPending(t *testing.T) {
	s, _, rq := newAsk(t)
	ctx := context.Background()
	open, _ := s.Save(ctx, "K3", SaveIn{Value: "a"}, agent)
	closed, _ := s.Save(ctx, "K4", SaveIn{Value: "b"}, agent)
	rq.reqs[closed.RequestID].Open = false
	if err := s.dir.SetPending("GONE", "c"); err != nil {
		t.Fatal(err)
	}
	if err := s.SweepPending(ctx); err != nil {
		t.Fatal(err)
	}
	ids, _ := s.dir.PendingIDs()
	if len(ids) != 1 || ids[0] != open.RequestID {
		t.Fatalf("left: %v", ids)
	}
}

func TestListFolderScope(t *testing.T) {
	s, f, _ := newAsk(t)
	ctx := context.Background()
	f.set("bitwarden", "Dev/A", "va")
	f.set("bitwarden", "Private/B", "vb")
	f.mu.Lock()
	f.sources["bitwarden"].src.HasFolders = true
	f.sources["bitwarden"].src.Folders = []string{"Dev"}
	f.mu.Unlock()
	page, err := s.Items(ctx, "bitwarden", secrets.ItemFilter{}, agent)
	if err != nil || len(page.Items) != 1 || page.Items[0].Ref != "Dev/A" {
		t.Fatalf("scoped: %+v %v", page, err)
	}
	all, err := s.Items(ctx, "bitwarden", secrets.ItemFilter{Unscoped: true}, Actor{})
	if err != nil || len(all.Items) != 2 {
		t.Fatalf("unscoped user: %+v %v", all, err)
	}
	if all, _ = s.Items(ctx, "bitwarden", secrets.ItemFilter{Unscoped: true}, agent); len(all.Items) != 1 {
		t.Fatalf("an agent cannot skip the scope: %+v", all)
	}
	// List is off for the agent.
	if err := s.SetAction(ctx, "bitwarden", secrets.ActionList, manifest.OpOff); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Items(ctx, "bitwarden", secrets.ItemFilter{}, agent); !errors.Is(err, secrets.ErrActionOff) {
		t.Fatalf("items: %v", err)
	}
	if _, err := s.List(ctx, secrets.Filter{Source: "bitwarden"}, agent); !errors.Is(err, secrets.ErrActionOff) {
		t.Fatalf("list: %v", err)
	}
	if _, err := s.Items(ctx, "bitwarden", secrets.ItemFilter{}, Actor{}); err != nil {
		t.Fatalf("user: %v", err)
	}
}

func TestSetFolders(t *testing.T) {
	s, f, _ := newAsk(t)
	ctx := context.Background()
	if err := s.SetFolders(ctx, "bitwarden", []string{"Dev"}); !errors.Is(err, ErrNoFolders) {
		t.Fatalf("no folders: %v", err)
	}
	f.mu.Lock()
	f.sources["bitwarden"].src.HasFolders = true
	f.mu.Unlock()
	if err := s.SetFolders(ctx, "bitwarden", []string{"Dev"}); !errors.Is(err, ErrUnknownFolder) {
		t.Fatalf("unknown: %v", err)
	}
}

func TestFulfilUseExisting(t *testing.T) {
	s, _, rq := newAsk(t)
	ctx := context.Background()
	if err := s.dir.Set("OLD", "old-value"); err != nil {
		t.Fatal(err)
	}
	id, err := s.Request(ctx, agent, "WANTED", "to call the API", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Fulfil(ctx, id, "OTHER", SaveIn{Value: "x"}, ""); !errors.Is(err, ErrNotAsk) {
		t.Fatalf("name: %v", err)
	}
	if err := s.Fulfil(ctx, id, "WANTED", SaveIn{}, "OLD"); err != nil {
		t.Fatal(err)
	}
	if v, err := s.dir.Get("WANTED"); err != nil || v != "old-value" {
		t.Fatalf("copy: %v %v", v, err)
	}
	if rq.reqs[id].Open {
		t.Fatal("request is open")
	}
	if err := s.Fulfil(ctx, id, "WANTED", SaveIn{Value: "x"}, ""); !errors.Is(err, ErrRequestClosed) {
		t.Fatalf("closed: %v", err)
	}
	if _, err := s.Request(ctx, agent, "W2", "", ""); !errors.Is(err, ErrNeedReason) {
		t.Fatalf("reason: %v", err)
	}
	if _, err := s.Request(ctx, Actor{Kind: "assistant"}, "W2", "why", ""); !errors.Is(err, ErrNoRun) {
		t.Fatalf("assistant: %v", err)
	}
}

func TestPruneActivity(t *testing.T) {
	s, clk := newService(t, nil)
	ctx := context.Background()
	s.logActivity(ctx, "OLD", secrets.SourceTrebi, secrets.ActivityRead, secrets.Use{})
	clk.add(100 * 24 * 3600e9)
	s.logActivity(ctx, "NEW", secrets.SourceTrebi, secrets.ActivityRead, secrets.Use{})
	n, err := s.PruneActivity(ctx, ActivityKeep)
	if err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
}
