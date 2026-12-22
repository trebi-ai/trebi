package apps

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// The origins of the tests of the approvals.
var (
	userOrigin  = artifacts.Origin{Kind: artifacts.OriginUser, Author: artifacts.OriginUser, OwnerKind: artifacts.OwnerAssistant}
	agentOrigin = artifacts.Origin{Kind: artifacts.OriginRun, RunID: "run-1", OwnerKind: artifacts.OwnerAssistant}
	// ellisOrigin is a run of the agent ellis, which owns the app.
	ellisOrigin = artifacts.Origin{Kind: artifacts.OriginRun, RunID: "run-1", OwnerKind: artifacts.OwnerAgent, OwnerID: "agt_ellis"}
)

// fakeInbox is the Inbox of a test. It keeps each raise and each resolve. titles maps an agent to its display name. An agent that is not in it has no display name.
type fakeInbox struct {
	mu       sync.Mutex
	got      []alerts.RaiseOpts
	resolved []string
	titles   map[string]string
}

func (f *fakeInbox) Raise(_ context.Context, o alerts.RaiseOpts) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, o)
	return "in_1", nil
}

func (f *fakeInbox) ResolveSubject(_ context.Context, subject, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resolved = append(f.resolved, subject)
	return nil
}

func (f *fakeInbox) OwnerTitle(_ context.Context, _, name string) string {
	return f.titles[name]
}

// items lists the raises that the stand-in got.
func (f *fakeInbox) items() []alerts.RaiseOpts {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.got)
}

// closes lists the subjects that the stand-in resolved.
func (f *fakeInbox) closes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.resolved)
}

// recordingBook is the artifact service with a record of each decision on the connection operations.
type recordingBook struct {
	*artifacts.Service
	decided []artifacts.DecideAccessOpts
}

func (b *recordingBook) DecideAccess(ctx context.Context, id string, o artifacts.DecideAccessOpts) ([]artifacts.Grant, error) {
	b.decided = append(b.decided, o)
	return b.Service.DecideAccess(ctx, id, o)
}

// fakeJobs is the job index of a test: the id of an agent or of a job gives its row. It is the directory of the agents of the apps.
type fakeJobs map[string]*workspaces.JobRow

func (j fakeJobs) JobByID(_ context.Context, id string) (*workspaces.JobRow, error) {
	if r, ok := j[id]; ok {
		return r, nil
	}
	return nil, sql.ErrNoRows
}

// AgentPeople allows no person.
func (j fakeJobs) AgentPeople(context.Context, string, string) ([]string, error) { return nil, nil }

func (j fakeJobs) JobByName(_ context.Context, workspaceID, name string) (*workspaces.JobRow, error) {
	for _, r := range j {
		if r.WorkspaceID == workspaceID && r.Name == name && r.RetiredAt == "" {
			return r, nil
		}
	}
	return nil, sql.ErrNoRows
}

// fakeRefresher is the supervisor of a test. It keeps each app that a decision reached.
type fakeRefresher struct {
	mu        sync.Mutex
	refreshed []string
}

func (f *fakeRefresher) Refresh(_ context.Context, id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refreshed = append(f.refreshed, id)
}

func (f *fakeRefresher) apps() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.refreshed)
}

// openApprovals allows each check: the listener of a test that needs no approval has it.
type openApprovals struct{}

func (openApprovals) Check(context.Context, string, Needs) error { return nil }

// approvalRig is the app services with the approvals: a stand-in for the Inbox, the artifact service as the book, and a stand-in for the supervisor.
type approvalRig struct {
	*appServices
	approvals *Approvals
	inbox     *fakeInbox
	book      *recordingBook
	sup       *fakeRefresher
}

// withApprovals makes the approvals on the rig of a supervisor, with a stand-in for the Inbox, and sets them as the gate of the supervisor.
func (r *supRig) withApprovals(t *testing.T) (*Approvals, *fakeInbox) {
	t.Helper()
	inbox := &fakeInbox{}
	appr := NewApprovals(r.st, r.art, inbox, r.apps).WithRefresher(r.sup)
	r.apps.WithApprovals(appr)
	r.sup.WithGate(appr)
	return appr, inbox
}

func TestNeedsMissing(t *testing.T) {
	t.Parallel()
	onDemand, always := Needs{Service: "on_demand"}, Needs{Service: "always"}
	key := Needs{Secrets: []string{"A"}}
	for _, c := range []struct {
		name             string
		n, granted, want Needs
	}{
		{"always asks for more than on demand", always, onDemand, Needs{Service: "always"}},
		{"on demand is covered by always", onDemand, always, Needs{}},
		{"a new secret", key, Needs{}, key},
		{"the same set", key, key, Needs{}},
		{"a new notify target asks again", Needs{Notify: []string{"Emma", "owner"}}, Needs{Notify: []string{"owner"}}, Needs{Notify: []string{"Emma"}}},
		{"everyone covers each target", Needs{Notify: []string{"Emma", "admins"}}, Needs{Notify: []string{"everyone"}}, Needs{}},
		{"nothing asks for nothing", Needs{}, Needs{}, Needs{}},
		{"each part", Needs{Service: "always", Network: true, Ask: true, Secrets: []string{"A", "B"}},
			Needs{Service: "on_demand", Secrets: []string{"B"}}, Needs{Service: "always", Network: true, Ask: true, Secrets: []string{"A"}}},
	} {
		if got := c.n.Missing(c.granted); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: Missing = %+v, want %+v", c.name, got, c.want)
		}
	}
	if !(Needs{}).Empty() || !key.Missing(key).Empty() || (Needs{Ask: true}).Empty() {
		t.Fatal("Empty is wrong for a part that is not there")
	}
	for _, c := range []struct {
		name       string
		n, o, want Needs
	}{
		{"the wider service", onDemand, always, always},
		{"each secret once", key, Needs{Secrets: []string{"A", "B"}}, Needs{Secrets: []string{"A", "B"}}},
		{"each part", Needs{Network: true}, Needs{Service: "on_demand", Ask: true}, Needs{Service: "on_demand", Network: true, Ask: true}},
	} {
		if got := c.n.Union(c.o); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: Union = %+v, want %+v", c.name, got, c.want)
		}
	}
}

// TestManifestNeeds proves what a description asks for.
func TestManifestNeeds(t *testing.T) {
	t.Parallel()
	for manifest, want := range map[string]Needs{
		pageManifest:    {},
		shopManifest:    {Service: "on_demand", Secrets: []string{"SHOP_KEY"}},
		pulseManifest:   {Service: "always", Ask: true, Secrets: []string{"PULSE_KEY"}},
		designsManifest: {Network: true},
	} {
		m, errs := ParseManifest([]byte(manifest))
		if len(errs) > 0 {
			t.Fatalf("the description %s: %v", manifest, errs)
		}
		if got := m.Needs(); !reflect.DeepEqual(got, want) {
			t.Errorf("Needs() of %s = %+v, want %+v", m.Title, got, want)
		}
	}
}

func TestNeedsLines(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		need Needs
		want []string
	}{
		{Needs{}, []string{}},
		{Needs{Service: "always"}, []string{"Runs on this machine all the time"}},
		{Needs{Service: "on_demand"}, []string{"Starts when someone opens it"}},
		{Needs{Network: true}, []string{"Opens on your private network"}},
		{Needs{Secrets: []string{"SHOP_KEY"}}, []string{"Uses the secret SHOP_KEY"}},
		{Needs{Ask: true}, []string{"Can ask the AI questions"}},
		{Needs{Notify: []string{"Emma", "admins", "everyone", "field:done_by", "members", "owner", "record_owner"}},
			[]string{`Send notices to: Emma, the admins, everyone, the person in the record field "done by", the members, the owner of the record`}},
		{Needs{Service: "always", Network: true, Secrets: []string{"A", "B"}, Ask: true}, []string{
			"Runs on this machine all the time", "Opens on your private network", "Uses the secret A", "Uses the secret B", "Can ask the AI questions"}},
	} {
		if got := c.need.Lines(); !slices.Equal(got, c.want) || got == nil {
			t.Errorf("Lines() of %+v = %q, want %q", c.need, got, c.want)
		}
	}
	for _, line := range (Needs{Service: "always", Network: true, Secrets: []string{"A"}, Ask: true}).Lines() {
		for _, word := range []string{"service", "process", "port", "server", "env", "cli"} {
			if strings.Contains(strings.ToLower(line), word) {
				t.Errorf("the line %q has the word %q", line, word)
			}
		}
	}
}

// TestApprovalsAgentSaveRaises proves the question of a first save by an agent: the save reaches the approvals through Activate, the approval is pending, and one Inbox item asks the person with the display name of the agent.
func TestApprovalsAgentSaveRaises(t *testing.T) {
	jobs := fakeJobs{"agt_ellis": {ID: "agt_ellis", Name: "ellis"}}
	for _, c := range []struct {
		name, title string
		titles      map[string]string
	}{
		{"a display name", "Ellis wants to start a new app", map[string]string{"ellis": "Ellis"}},
		{"no display name", "Ellis wants to start a new app", nil},
		{"another display name", "Ellie wants to start a new app", map[string]string{"ellis": "Ellie"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newApprovalRig(t, true, jobs)
			r.inbox.titles = c.titles
			ctx := context.Background()
			v, err := saveAs(r.appServices, "ws1", shopName, shopFiles(), ellisOrigin)
			if err != nil {
				t.Fatal(err)
			}
			id := v.ArtifactID
			state, granted, requested, version, rev := approvalRow(t, r.appServices, id)
			if state != "pending" || !sameNeeds(granted, Needs{}) || !sameNeeds(requested, Needs{Service: "on_demand", Secrets: []string{"SHOP_KEY"}}) || version != 1 || rev != 1 {
				t.Fatalf("the row: state %q granted %+v requested %+v version %d revision %d", state, granted, requested, version, rev)
			}
			items := r.inbox.items()
			if len(items) != 1 {
				t.Fatalf("%d items, want 1", len(items))
			}
			it := items[0]
			if it.Kind != alerts.KindAppApproval || it.Subject != ApprovalSubject(id) || it.Subject != "app/"+id+"/approval" || it.Title != c.title ||
				it.Body != "Starts when someone opens it\nUses the secret SHOP_KEY" || it.WorkspaceID != "ws1" || it.JobID != "agt_ellis" {
				t.Fatalf("the item: %+v", it)
			}
			if len(it.Actions) != 3 || it.Actions[0].Label != "Allow and start" || it.Actions[2].Label != "Deny" {
				t.Fatalf("the actions: %+v", it.Actions)
			}
			if err := r.approvals.Check(ctx, id, Needs{Service: "on_demand"}); !errors.Is(err, ErrNeedsApproval) {
				t.Fatalf("Check while the approval waits: %v, want ErrNeedsApproval", err)
			}
			if topics := busTopics(t, r.st, id); !slices.Equal(topics, []string{"app.approval_requested"}) {
				t.Fatalf("the events of the app: %v", topics)
			}
		})
	}
}

// TestApprovalsUserSaveAllows proves that a save of a person needs no question: it allows the needs of the version and raises nothing.
func TestApprovalsUserSaveAllows(t *testing.T) {
	r := newApprovalRig(t, true, nil)
	ctx := context.Background()
	v, err := saveAs(r.appServices, "ws1", shopName, shopFiles(), userOrigin)
	if err != nil {
		t.Fatal(err)
	}
	id := v.ArtifactID
	state, granted, requested, version, rev := approvalRow(t, r.appServices, id)
	want := Needs{Service: "on_demand", Secrets: []string{"SHOP_KEY"}}
	if state != "allowed" || !sameNeeds(granted, want) || !sameNeeds(requested, want) || version != 1 || rev != 1 {
		t.Fatalf("the row: state %q granted %+v requested %+v version %d revision %d", state, granted, requested, version, rev)
	}
	if items := r.inbox.items(); len(items) != 0 {
		t.Fatalf("a save of a person raised %d items", len(items))
	}
	if err := r.approvals.Check(ctx, id, want); err != nil {
		t.Fatalf("Check after a save of a person: %v", err)
	}
	app, err := r.apps.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.approvals.CanStart(ctx, app); err != nil {
		t.Fatalf("CanStart after a save of a person: %v", err)
	}
	if topics := busTopics(t, r.st, id); !slices.Equal(topics, []string{"app.approval_decided"}) {
		t.Fatalf("the events of the app: %v", topics)
	}
	// A page that asks for nothing raises no row, whoever saves it.
	notes, err := saveAs(r.appServices, "ws1", "notes", pageFiles(), agentOrigin)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.approvals.Granted(ctx, notes.ArtifactID); err != nil {
		t.Fatal(err)
	}
	if n := approvalRows(t, r.appServices, notes.ArtifactID); n != 0 {
		t.Fatalf("a page that asks for nothing has %d approval rows", n)
	}
}

// TestApprovalsSameNeedsNoQuestion proves that a second version of an agent with the needs that a person allowed raises nothing.
func TestApprovalsSameNeedsNoQuestion(t *testing.T) {
	r := newApprovalRig(t, true, nil)
	ctx := context.Background()
	id := r.pendingShop(t, agentOrigin)
	if _, err := r.approvals.Decide(ctx, id, DecideOpts{Allow: true}); err != nil {
		t.Fatal(err)
	}
	nextVersion(t, r.appServices, id, shopFiles(), artifacts.Origin{Kind: artifacts.OriginRun, RunID: "run-2", OwnerKind: artifacts.OwnerAssistant})
	if items := r.inbox.items(); len(items) != 1 {
		t.Fatalf("the second version raised %d items, want the one of the first", len(items))
	}
	if state, granted, _, _, rev := approvalRow(t, r.appServices, id); state != "allowed" || !sameNeeds(granted, Needs{Service: "on_demand", Secrets: []string{"SHOP_KEY"}}) || rev != 2 {
		t.Fatalf("the row after the second version: state %q granted %+v revision %d", state, granted, rev)
	}
	if err := r.approvals.Check(ctx, id, Needs{Service: "on_demand", Secrets: []string{"SHOP_KEY"}}); err != nil {
		t.Fatalf("Check after an allow: %v", err)
	}
	// A save of a person on top changes nothing and asks nothing.
	nextVersion(t, r.appServices, id, shopFiles(), userOrigin)
	if items := r.inbox.items(); len(items) != 1 {
		t.Fatalf("the save of a person raised %d items", len(items))
	}
}

// TestApprovalsWiderAccessAsksAgain proves that a version with a wider access, or with a new secret, asks again after an allow. The title then names the app.
func TestApprovalsWiderAccessAsksAgain(t *testing.T) {
	for _, c := range []struct {
		name, line string
		change     func(m map[string]any)
	}{
		{"the private network", "Opens on your private network", func(m map[string]any) { m["access"] = "private_network" }},
		{"a new secret", "Uses the secret OTHER_KEY", withSecrets("SHOP_KEY", "OTHER_KEY")},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newApprovalRig(t, true, nil)
			ctx := context.Background()
			id := r.pendingShop(t, agentOrigin)
			if _, err := r.approvals.Decide(ctx, id, DecideOpts{Allow: true}); err != nil {
				t.Fatal(err)
			}
			nextVersion(t, r.appServices, id, shopWith(t, c.change), artifacts.Origin{Kind: artifacts.OriginRun, RunID: "run-2", OwnerKind: artifacts.OwnerAssistant})
			state, granted, requested, version, rev := approvalRow(t, r.appServices, id)
			if state != "pending" || !sameNeeds(granted, Needs{Service: "on_demand", Secrets: []string{"SHOP_KEY"}}) || version != 2 || rev != 3 {
				t.Fatalf("the row: state %q granted %+v requested %+v version %d revision %d", state, granted, requested, version, rev)
			}
			items := r.inbox.items()
			if len(items) != 2 || items[1].Title != "Shop asks for more" || items[1].Body != c.line || items[1].Actions[0].Label != "Allow and start" {
				t.Fatalf("the items: %+v", items)
			}
			ap, err := r.approvals.Get(ctx, id)
			if err != nil || ap.State != ApprovalPending || len(ap.Lines) != 1 || ap.Lines[0] != c.line || ap.RequestedVersion != 2 || ap.DecidedBy != "" || ap.DecidedAt != nil || ap.Revision != 3 {
				t.Fatalf("the approval on the wire: %+v %v", ap, err)
			}
			// The part that a person allowed still works: a part that nobody allowed waits.
			if err := r.approvals.Check(ctx, id, Needs{Service: "on_demand", Secrets: []string{"SHOP_KEY"}}); err != nil {
				t.Fatalf("Check of the allowed part: %v", err)
			}
			if err := r.approvals.Check(ctx, id, Needs{Network: true}); !errors.Is(err, ErrNeedsApproval) {
				t.Fatalf("Check of a part that waits: %v, want ErrNeedsApproval", err)
			}
		})
	}
}

// pendingShop saves the shop as an agent, with its approval pending, and gives the id of the artifact.
func (r *approvalRig) pendingShop(t *testing.T, o artifacts.Origin) string {
	t.Helper()
	v, err := saveAs(r.appServices, "ws1", shopName, shopFiles(), o)
	if err != nil {
		t.Fatal(err)
	}
	if items := r.inbox.items(); len(items) != 1 {
		t.Fatalf("the save raised %d items, want 1", len(items))
	}
	return v.ArtifactID
}

// TestApprovalsDecideAllow proves an allow: it sets the grant, closes the item, decides the connection operations that wait, and reaches the supervisor.
func TestApprovalsDecideAllow(t *testing.T) {
	r := newApprovalRig(t, true, nil)
	ctx := context.Background()
	// The shop reads one operation of a connection, which waits with the service.
	ops := func(m map[string]any) {
		m["capabilities"] = map[string]any{"connectors": map[string]any{"read": []any{map[string]any{"connection": "db", "operation": "query"}}}}
	}
	v, err := saveAs(r.appServices, "ws1", shopName, shopWith(t, ops), agentOrigin)
	if err != nil {
		t.Fatal(err)
	}
	id := v.ArtifactID
	if items := r.inbox.items(); len(items) != 1 || !strings.HasSuffix(items[0].Body, "\nCan read: db, query") {
		t.Fatalf("the item lists the operation that waits: %+v", items)
	}
	ap, err := r.approvals.Get(ctx, id)
	if err != nil || len(ap.Operations) != 1 || ap.Operations[0].Operation != "query" || ap.State != ApprovalPending {
		t.Fatalf("the approval before the decision: %+v %v", ap, err)
	}
	before := ap.Revision
	r.sup.refreshed = nil
	ap, err = r.approvals.Decide(ctx, id, DecideOpts{Allow: true})
	if err != nil {
		t.Fatal(err)
	}
	want := Needs{Service: "on_demand", Secrets: []string{"SHOP_KEY"}}
	if ap.State != ApprovalAllowed || !sameNeeds(ap.Granted, want) || !sameNeeds(ap.Missing, Needs{}) || len(ap.Lines) != 0 || ap.Operations != nil || ap.DecidedBy != artifacts.OriginUser ||
		ap.DecidedAt == nil || ap.Revision != before+1 || ap.ArtifactID != id {
		t.Fatalf("the approval after the allow: %+v", ap)
	}
	if got := r.inbox.closes(); !slices.Equal(got, []string{ApprovalSubject(id)}) {
		t.Fatalf("the closed items: %v", got)
	}
	if len(r.book.decided) != 1 || !r.book.decided[0].Allow || r.book.decided[0].By != artifacts.OriginUser || len(r.book.decided[0].Ops) != 0 {
		t.Fatalf("the decisions on the operations: %+v", r.book.decided)
	}
	if grants, err := r.art.Access(ctx, id); err != nil || len(grants) != 1 || grants[0].State != artifacts.AccessAllowed {
		t.Fatalf("the access rows after the allow: %+v %v", grants, err)
	}
	if got := r.sup.apps(); !slices.Equal(got, []string{id}) {
		t.Fatalf("the supervisor got %v", got)
	}
	if topics := busTopics(t, r.st, id); !slices.Equal(topics, []string{"app.approval_requested", "app.approval_decided"}) {
		t.Fatalf("the events of the app: %v", topics)
	}

	// An app with no connection operation: the access rows are not touched.
	other := strings.ReplaceAll(shopName, "shop", "idle")
	v, err = saveAs(r.appServices, "ws1", other, shopFiles(), agentOrigin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.approvals.Decide(ctx, v.ArtifactID, DecideOpts{Allow: true}); err != nil {
		t.Fatal(err)
	}
	if len(r.book.decided) != 1 || !r.book.decided[0].App {
		t.Fatalf("DecideAccess ran %d times with App %v, want 1 time as the decision of the app", len(r.book.decided), r.book.decided)
	}
}

// TestApprovalsDecideDeny proves a deny: the grant stays, the approval is denied, the item closes, a start is refused, and a version with more needs asks again.
func TestApprovalsDecideDeny(t *testing.T) {
	r := newApprovalRig(t, true, nil)
	ctx := context.Background()
	v, err := saveAs(r.appServices, "ws1", shopName, shopFiles(), userOrigin)
	if err != nil {
		t.Fatal(err)
	}
	id := v.ArtifactID
	nextVersion(t, r.appServices, id, shopWith(t, withSecrets(shopKey, "OTHER_KEY")), artifacts.Origin{Kind: artifacts.OriginRun, RunID: "run-2", OwnerKind: artifacts.OwnerAssistant})
	ap, err := r.approvals.Decide(ctx, id, DecideOpts{Allow: false})
	if err != nil {
		t.Fatal(err)
	}
	granted := Needs{Service: "on_demand", Secrets: []string{"SHOP_KEY"}}
	if ap.State != ApprovalDenied || !sameNeeds(ap.Granted, granted) || ap.DecidedBy != artifacts.OriginUser || len(r.book.decided) != 0 {
		t.Fatalf("the approval after the deny: %+v, decisions %+v", ap, r.book.decided)
	}
	if got := r.inbox.closes(); !slices.Equal(got, []string{ApprovalSubject(id)}) {
		t.Fatalf("the closed items: %v", got)
	}
	app, err := r.apps.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.approvals.Check(ctx, id, Needs{Service: "on_demand", Secrets: []string{"SHOP_KEY", "OTHER_KEY"}}); !errors.Is(err, ErrApprovalDenied) {
		t.Fatalf("Check after a deny: %v, want ErrApprovalDenied", err)
	}
	if err := r.approvals.CanStart(ctx, app); !errors.Is(err, ErrApprovalDenied) {
		t.Fatalf("CanStart after a deny: %v, want ErrApprovalDenied", err)
	}
	// The same needs ask nothing again. More needs ask again.
	nextVersion(t, r.appServices, id, shopWith(t, withSecrets(shopKey, "OTHER_KEY")), artifacts.Origin{Kind: artifacts.OriginRun, RunID: "run-3", OwnerKind: artifacts.OwnerAssistant})
	if items := r.inbox.items(); len(items) != 1 {
		t.Fatalf("the same needs raised %d items", len(items))
	}
	nextVersion(t, r.appServices, id, shopWith(t, func(m map[string]any) {
		withSecrets(shopKey, "OTHER_KEY")(m)
		m["access"] = "private_network"
	}), artifacts.Origin{Kind: artifacts.OriginRun, RunID: "run-4", OwnerKind: artifacts.OwnerAssistant})
	if state, g, _, _, _ := approvalRow(t, r.appServices, id); state != "pending" || !sameNeeds(g, granted) {
		t.Fatalf("after the version with more needs: state %q granted %+v", state, g)
	}
	if items := r.inbox.items(); len(items) != 2 || items[1].Title != "Shop asks for more" || items[1].Body != "Opens on your private network\nUses the secret OTHER_KEY" {
		t.Fatalf("the items: %+v", items)
	}
}

// TestApprovalsDecideNothingPending proves that a decision needs an approval that waits, and that an app that is not there is not found.
func TestApprovalsDecideNothingPending(t *testing.T) {
	r := newApprovalRig(t, true, nil)
	ctx := context.Background()
	v, err := saveAs(r.appServices, "ws1", shopName, shopFiles(), userOrigin)
	if err != nil {
		t.Fatal(err)
	}
	var inv *artifacts.InvalidError
	if _, err := r.approvals.Decide(ctx, v.ArtifactID, DecideOpts{Allow: true}); !errors.As(err, &inv) || len(inv.Fields) != 1 || inv.Fields[0].Field != "decision" {
		t.Fatalf("a decision on an allowed app: %v, want an invalid decision", err)
	}
	notes, err := saveAs(r.appServices, "ws1", "notes", pageFiles(), agentOrigin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.approvals.Decide(ctx, notes.ArtifactID, DecideOpts{Allow: false}); !errors.As(err, &inv) {
		t.Fatalf("a decision on an app that nobody was asked about: %v, want an invalid decision", err)
	}
	if _, err = r.approvals.Decide(ctx, "art_none", DecideOpts{Allow: true}); !errors.Is(err, artifacts.ErrNotFound) {
		t.Fatalf("a decision on an app that is not there: %v, want ErrNotFound", err)
	}
	if _, err = r.approvals.Get(ctx, "art_none"); !errors.Is(err, artifacts.ErrNotFound) {
		t.Fatalf("the approval of an app that is not there: %v, want ErrNotFound", err)
	}
	if got := r.sup.apps(); len(got) != 0 {
		t.Fatalf("a refused decision reached the supervisor: %v", got)
	}
}

// TestApprovalsCanStart proves the gate of the supervisor: it waits, denies, or allows with the state of the approval, and the private network is not a need of a start.
func TestApprovalsCanStart(t *testing.T) {
	r := newApprovalRig(t, true, nil)
	ctx := context.Background()
	id := r.pendingShop(t, agentOrigin)
	app, err := r.apps.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.approvals.CanStart(ctx, app); !errors.Is(err, ErrNeedsApproval) {
		t.Fatalf("CanStart while the approval waits: %v, want ErrNeedsApproval", err)
	}
	if _, err := r.approvals.Decide(ctx, id, DecideOpts{Allow: false}); err != nil {
		t.Fatal(err)
	}
	if err := r.approvals.CanStart(ctx, app); !errors.Is(err, ErrApprovalDenied) {
		t.Fatalf("CanStart after a deny: %v, want ErrApprovalDenied", err)
	}
	// A person saves the shop: the version is allowed. A later version asks for the private network, which is not granted. The service may start.
	nextVersion(t, r.appServices, id, shopFiles(), userOrigin)
	nextVersion(t, r.appServices, id, shopWith(t, func(m map[string]any) { m["access"] = "private_network" }),
		artifacts.Origin{Kind: artifacts.OriginRun, RunID: "run-2", OwnerKind: artifacts.OwnerAssistant})
	app, err = r.apps.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.approvals.CanStart(ctx, app); err != nil {
		t.Fatalf("CanStart with the network not granted: %v, want nil", err)
	}
	if err := r.approvals.Check(ctx, id, Needs{Network: true}); !errors.Is(err, ErrNeedsApproval) {
		t.Fatalf("Check of the network while it waits: %v, want ErrNeedsApproval", err)
	}
	if err := r.approvals.Check(ctx, id, Needs{}); err != nil {
		t.Fatalf("Check of nothing: %v", err)
	}
}

// TestApprovalsRaiseLabel proves that the allow action of the item follows the app: "Allow" for a page that asks for the private network, "Allow and start" for a service.
func TestApprovalsRaiseLabel(t *testing.T) {
	r := newApprovalRig(t, true, nil)
	network := withFile(pageFiles(), "trebi.json", withManifest(t, pageManifest, func(m map[string]any) { m["access"] = "private_network" }))
	notes, err := saveAs(r.appServices, "ws1", "notes", network, agentOrigin)
	if err != nil {
		t.Fatal(err)
	}
	shop, err := saveAs(r.appServices, "ws1", shopName, shopFiles(), agentOrigin)
	if err != nil {
		t.Fatal(err)
	}
	items := r.inbox.items()
	if len(items) != 2 {
		t.Fatalf("%d items, want 2", len(items))
	}
	if it := items[0]; it.Title != "The assistant wants to share Notes on your private network" || it.Body != "Opens on your private network" ||
		it.Actions[0].Label != "Allow" || it.Actions[0].Route != "/v1/apps/"+notes.ArtifactID+"/approval/decide" || !it.Actions[0].Default ||
		it.Actions[1].Route != "/apps/"+notes.ArtifactID+"?tab=settings&details=approval" || it.Actions[1].Label != "Show details" ||
		it.Actions[2].Kind != alerts.ActionDeny || string(it.Actions[2].Body) != `{"decision":"deny"}` {
		t.Fatalf("the item of the page: %+v", it)
	}
	if it := items[1]; it.Title != "The assistant wants to start a new app" || it.Actions[0].Label != "Allow and start" || it.Actions[0].Route != "/v1/apps/"+shop.ArtifactID+"/approval/decide" {
		t.Fatalf("the item of the service: %+v", it)
	}
	// A page that asks for a secret only names the assistant and the new app.
	secret := withFile(pageFiles(), "trebi.json", withManifest(t, pageManifest, func(m map[string]any) { m["secrets"] = []string{"NOTES_KEY"} }))
	if _, err = saveAs(r.appServices, "ws1", "keys", secret, agentOrigin); err != nil {
		t.Fatal(err)
	}
	if items = r.inbox.items(); len(items) != 3 || items[2].Title != "The assistant wants to add a new app" || items[2].Body != "Uses the secret NOTES_KEY" || items[2].Actions[0].Label != "Allow" {
		t.Fatalf("the item of the page with a secret: %+v", items[2:])
	}
}

// TestApprovalsDeleteCascade proves that the approval of an app goes with its artifact.
func TestApprovalsDeleteCascade(t *testing.T) {
	r := newApprovalRig(t, true, nil)
	id := r.pendingShop(t, agentOrigin)
	if n := approvalRows(t, r.appServices, id); n != 1 {
		t.Fatalf("%d approval rows before the delete", n)
	}
	if err := r.art.Delete(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if n := approvalRows(t, r.appServices, id); n != 0 {
		t.Fatalf("%d approval rows stay after the delete", n)
	}
}

// TestApprovalsReconcile proves the question again at the start of the daemon: an app that nobody was asked about is asked, a denied app stays as it is, and an app of a person needs no question.
func TestApprovalsReconcile(t *testing.T) {
	r := newApprovalRig(t, true, nil)
	ctx := context.Background()
	// Three apps saved while no approval was wired: a service of an agent, a page of a person with a service, and a page that asks for nothing.
	r.apps.WithApprovals(nil)
	shop, err := saveAs(r.appServices, "ws1", shopName, shopFiles(), agentOrigin)
	if err != nil {
		t.Fatal(err)
	}
	notes, err := saveAs(r.appServices, "ws1", "notes", pageFiles(), agentOrigin)
	if err != nil {
		t.Fatal(err)
	}
	if n := approvalRows(t, r.appServices, shop.ArtifactID); n != 0 {
		t.Fatalf("%d approval rows while no approval is wired", n)
	}
	r.apps.WithApprovals(r.approvals)
	if err := r.approvals.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if items := r.inbox.items(); len(items) != 1 || items[0].Subject != ApprovalSubject(shop.ArtifactID) || items[0].Title != "The assistant wants to start a new app" {
		t.Fatalf("the items after the start: %+v", items)
	}
	if state, _, _, version, _ := approvalRow(t, r.appServices, shop.ArtifactID); state != "pending" || version != 1 {
		t.Fatalf("the service of an agent after the start: state %q version %d", state, version)
	}
	if n := approvalRows(t, r.appServices, notes.ArtifactID); n != 0 {
		t.Fatalf("a page that asks for nothing has %d rows after the start", n)
	}
	// A second start asks nothing more. A denied app stays as it is.
	if err := r.approvals.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.approvals.Decide(ctx, shop.ArtifactID, DecideOpts{Allow: false}); err != nil {
		t.Fatal(err)
	}
	if err := r.approvals.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if items := r.inbox.items(); len(items) != 1 {
		t.Fatalf("a denied app is asked again: %d items", len(items))
	}
	if state, _, _, _, _ := approvalRow(t, r.appServices, shop.ArtifactID); state != "denied" {
		t.Fatalf("the denied app after the start: state %q", state)
	}
}

// TestApprovalsBeforeReload proves the order of a save: the approval comes before the reload of the supervisor, so a version with a new need does not restart the service until a person allows it.
func TestApprovalsBeforeReload(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	appr, inbox := r.withApprovals(t)
	ctx := context.Background()
	v, err := saveAs(r.appServices, "ws1", shopName, shopWith(t, always), userOrigin)
	if err != nil {
		t.Fatal(err)
	}
	id := v.ArtifactID
	r.waitReady(t, id, 1)

	// A version of an agent with a new secret. The service of the person ends, and the new one does not start.
	r.sec.mu.Lock()
	r.sec.values["OTHER_KEY"] = secrets.Secret("other-value")
	r.sec.mu.Unlock()
	nextVersion(t, r.appServices, id, shopWith(t, func(m map[string]any) {
		always(m)
		withSecrets(shopKey, "OTHER_KEY")(m)
	}), artifacts.Origin{Kind: artifacts.OriginRun, RunID: "run-2", OwnerKind: artifacts.OwnerAssistant})
	st := r.waitState(t, id, StateNeedsApproval)
	if st.PID != 0 {
		t.Fatalf("a process of the refused version runs: %+v", st)
	}
	quiet(300 * time.Millisecond)
	if calls := r.runCalls(t); len(calls) != 1 {
		t.Fatalf("the service of the new version started before its approval: %+v", calls)
	}
	if items := inbox.items(); len(items) != 1 || items[0].Title != "Shop asks for more" || items[0].Body != "Uses the secret OTHER_KEY" {
		t.Fatalf("the item of the new need: %+v", items)
	}
	// The allow starts the new version.
	if _, err := appr.Decide(ctx, id, DecideOpts{Allow: true}); err != nil {
		t.Fatal(err)
	}
	r.waitReady(t, id, 2)
}

// TestSupervisorRefresh proves that the supervisor asks its gate again when the approval of an app changes: an allow starts a service with start always and wakes one with start on_demand, a question stops a service that runs or sleeps, and a deny gives the state stopped with the reason denied.
func TestSupervisorRefresh(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	appr, _ := r.withApprovals(t)
	ctx := context.Background()
	v, err := saveAs(r.appServices, "ws1", shopName, shopWith(t, always), userOrigin)
	if err != nil {
		t.Fatal(err)
	}
	id := v.ArtifactID
	r.waitReady(t, id, 1)
	// rowManifest puts the description of a version with more secrets on the row, as a save does whose install failed after it.
	rowManifest := func(extra ...string) {
		t.Helper()
		raw := shopWith(t, func(m map[string]any) {
			always(m)
			withSecrets(append([]string{shopKey}, extra...)...)(m)
		})["trebi.json"]
		if _, err := r.st.DB().Exec(`UPDATE apps SET manifest_json=? WHERE artifact_id=?`, raw, id); err != nil {
			t.Fatal(err)
		}
	}
	// ask is the approval step of that save.
	ask := func(n int, extra ...string) {
		t.Helper()
		rowManifest(extra...)
		a, err := r.apps.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if err := appr.Saved(ctx, artifactOf(a), artifacts.Version{ArtifactID: id, OriginKind: artifacts.OriginRun, N: n}, a.Manifest); err != nil {
			t.Fatal(err)
		}
	}
	// The question stops the service that runs, and starts nothing on the version that asks.
	ask(2, "OTHER_KEY")
	if st := r.waitState(t, id, StateNeedsApproval); st.PID != 0 {
		t.Fatalf("a process of the service runs at the question: %+v", st)
	}
	quiet(300 * time.Millisecond)
	if calls := r.runCalls(t); len(calls) != 1 {
		t.Fatalf("a process started for the version that asks: %+v", calls)
	}
	// The deny gives the state stopped with the reason denied.
	if _, err := appr.Decide(ctx, id, DecideOpts{Allow: false}); err != nil {
		t.Fatal(err)
	}
	if st := r.waitState(t, id, StateStopped); st.Reason != ReasonDenied {
		t.Fatalf("the service after a deny: %+v", st)
	}
	// A service that starts on demand waits for a person, then sleeps after the allow. Its next version asks, so it waits again: a reload alone does not ask the gate for a service that sleeps. A deny stops it.
	idleFiles := map[string]string{}
	for p, body := range shopFiles() {
		idleFiles[p] = strings.ReplaceAll(body, shopName, "idle")
	}
	idle, err := saveAs(r.appServices, "ws1", "idle", idleFiles, agentOrigin)
	if err != nil {
		t.Fatal(err)
	}
	r.waitState(t, idle.ArtifactID, StateNeedsApproval)
	if _, err := appr.Decide(ctx, idle.ArtifactID, DecideOpts{Allow: true}); err != nil {
		t.Fatal(err)
	}
	if st := r.waitState(t, idle.ArtifactID, StateSleeping); st.Reason != "" {
		t.Fatalf("the service that starts on demand after an allow: %+v", st)
	}
	one := 1
	if _, err := r.art.Put(ctx, artifacts.PutOpts{Workspace: "ws1", ArtifactID: idle.ArtifactID, Base: &one,
		Files:  fileInputs(withFile(idleFiles, "trebi.json", withManifest(t, idleFiles["trebi.json"], withSecrets(shopKey, "IDLE_KEY")))),
		Origin: artifacts.Origin{Kind: artifacts.OriginRun, RunID: "run-2", OwnerKind: artifacts.OwnerAssistant}}); err != nil {
		t.Fatal(err)
	}
	if st := r.waitState(t, idle.ArtifactID, StateNeedsApproval); st.Reason != "" {
		t.Fatalf("the sleeping service at the question of its new version: %+v", st)
	}
	if _, err := appr.Decide(ctx, idle.ArtifactID, DecideOpts{Allow: false}); err != nil {
		t.Fatal(err)
	}
	if st := r.waitState(t, idle.ArtifactID, StateStopped); st.Reason != ReasonDenied {
		t.Fatalf("the service that slept after a deny: %+v", st)
	}
	// A new need asks again for the first app. The allow starts the service that the deny stopped.
	r.sec.mu.Lock()
	r.sec.values["OTHER_KEY"] = secrets.Secret("other-value")
	r.sec.values["THIRD_KEY"] = secrets.Secret("third-value")
	r.sec.mu.Unlock()
	ask(3, "OTHER_KEY", "THIRD_KEY")
	if st := r.sup.Status(id); st.State != StateStopped {
		t.Fatalf("the denied service changed before its allow: %+v", st)
	}
	if _, err := appr.Decide(ctx, id, DecideOpts{Allow: true}); err != nil {
		t.Fatal(err)
	}
	r.waitReady(t, id, 1)
	// A service that runs stops when the gate refuses it. The description of the row asks for one more secret, and the approval is denied by hand: no question comes between.
	rowManifest("OTHER_KEY", "THIRD_KEY", "FOURTH_KEY")
	if _, err := r.st.DB().Exec(`UPDATE app_approvals SET state='denied' WHERE artifact_id=?`, id); err != nil {
		t.Fatal(err)
	}
	if st := r.sup.Status(id); st.State != StateReady {
		t.Fatalf("the service does not run before the refresh: %+v", st)
	}
	r.sup.Refresh(ctx, id)
	if st := r.waitState(t, id, StateStopped); st.Reason != ReasonDenied || st.PID != 0 {
		t.Fatalf("the running service after a refresh that the gate refuses: %+v", st)
	}
	quiet(300 * time.Millisecond)
	if calls := r.runCalls(t); len(calls) != 2 {
		t.Fatalf("the stopped service started again: %+v", calls)
	}
}

// TestListenerNetworkApproval proves that the private network needs the approval of a person: a marked request to an app that waits is 403 needs_approval, an allowed app serves, a denied app is not found, and a request from this machine needs no approval.
func TestListenerNetworkApproval(t *testing.T) {
	l, s, _ := newListener(t, ListenerOptions{})
	appr := NewApprovals(s.st, s.art, &fakeInbox{}, s.apps)
	l.opts.Approvals = appr
	s.apps.WithApprovals(appr)
	ctx := context.Background()
	gallery := saveNetworkApp(t, s)
	closed := saveNetworkAppNamed(t, s, "closed")
	identity := http.Header{"Tailscale-User-Login": {"alice@example.com"}}

	// An app that waits for its approval is not on the network, and it says so.
	if w := serve(l, http.MethodGet, "/_tailnet/apps/gallery/", identity); w.Code != http.StatusForbidden || errorCode(w) != "needs_approval" {
		t.Fatalf("a marked request to an app that waits: %d %q", w.Code, w.Body.String())
	}
	if got := l.NetworkAppURL(ctx, gallery); got != "" {
		t.Fatalf("the address of an app that waits: %q", got)
	}
	// A request from this machine needs no approval.
	for _, p := range []string{"/apps/gallery/", "/_tailnet/apps/designs/"} {
		want := http.StatusOK
		if strings.HasPrefix(p, "/_tailnet/") {
			want = http.StatusNotFound // a local app is not on the network
		}
		if w := serve(l, http.MethodGet, p, nil); w.Code != want {
			t.Fatalf("GET %s: %d %q, want %d", p, w.Code, w.Body.String(), want)
		}
	}
	// An allow puts the app on the network.
	if _, err := appr.Decide(ctx, gallery.ArtifactID, DecideOpts{Allow: true}); err != nil {
		t.Fatal(err)
	}
	if w := serve(l, http.MethodGet, "/_tailnet/apps/gallery/", identity); w.Code != http.StatusOK {
		t.Fatalf("a marked request to an allowed app: %d %q", w.Code, w.Body.String())
	}
	// A denied app does not exist on the network, and it stays on this machine.
	if _, err := appr.Decide(ctx, closed.ArtifactID, DecideOpts{Allow: false}); err != nil {
		t.Fatal(err)
	}
	if w := serve(l, http.MethodGet, "/_tailnet/apps/closed/", identity); w.Code != http.StatusNotFound {
		t.Fatalf("a marked request to a denied app: %d %q", w.Code, w.Body.String())
	}
	if w := serve(l, http.MethodGet, "/apps/closed/", nil); w.Code != http.StatusOK {
		t.Fatalf("a request from this machine to a denied app: %d %q", w.Code, w.Body.String())
	}
	// With no approvals, each app waits.
	l.opts.Approvals = nil
	if w := serve(l, http.MethodGet, "/_tailnet/apps/gallery/", identity); w.Code != http.StatusForbidden || errorCode(w) != "needs_approval" {
		t.Fatalf("a marked request with no approvals: %d %q", w.Code, w.Body.String())
	}
}

// sameNeeds reports whether two needs are the same, secrets in the same order.
func sameNeeds(a, b Needs) bool { return reflect.DeepEqual(a, b) }

// saveAs saves files as the app name of the workspace ws, with the origin o.
func saveAs(s *appServices, ws, name string, files map[string]string, o artifacts.Origin) (artifacts.Version, error) {
	return s.art.Put(context.Background(), artifacts.PutOpts{Workspace: ws, Name: name, Origin: o, Files: fileInputs(files)})
}

// nextVersion saves files as a new version of the app, after its newest version.
func nextVersion(t *testing.T, s *appServices, id string, files map[string]string, o artifacts.Origin) artifacts.Version {
	t.Helper()
	a, err := s.art.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	v, err := s.art.Put(context.Background(), artifacts.PutOpts{Workspace: a.Workspace, ArtifactID: id, Base: &a.LatestVersion, Files: fileInputs(files), Origin: o})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// shopWith is the bundle of the shop with its description changed by change.
func shopWith(t *testing.T, change func(m map[string]any)) map[string]string {
	t.Helper()
	return withFile(shopFiles(), "trebi.json", withManifest(t, shopManifest, change))
}

// withSecrets is the change that sets the secrets of the shop.
func withSecrets(names ...string) func(m map[string]any) {
	return func(m map[string]any) { m["secrets"] = names }
}

// approvalRow reads the row of the approval of an app as the table holds it.
func approvalRow(t *testing.T, s *appServices, id string) (state string, granted, requested Needs, version int, revision int64) {
	t.Helper()
	var g, q string
	if err := s.st.DB().QueryRow(`SELECT state, granted_json, requested_json, requested_version, revision FROM app_approvals WHERE artifact_id=?`, id).
		Scan(&state, &g, &q, &version, &revision); err != nil {
		t.Fatalf("the approval row of %s: %v", id, err)
	}
	if json.Unmarshal([]byte(g), &granted) != nil || json.Unmarshal([]byte(q), &requested) != nil {
		t.Fatalf("the grant %q or the request %q does not parse", g, q)
	}
	return state, granted, requested, version, revision
}

// approvalRows counts the approval rows of an app.
func approvalRows(t *testing.T, s *appServices, id string) int {
	t.Helper()
	var n int
	if err := s.st.DB().QueryRow(`SELECT count(*) FROM app_approvals WHERE artifact_id=?`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// busTopics lists the topics of the approval events of one app on the bus, oldest first.
func busTopics(t *testing.T, st *store.Store, id string) []string {
	t.Helper()
	evs, err := st.ListBus(context.Background(), 0, []string{topicRequested, topicDecided}, 500)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, ev := range evs {
		if ev.Entity == approvalEntity && ev.ID == id {
			out = append(out, ev.Topic)
		}
	}
	return out
}

// artifactOf maps an app row to its artifact, as a save hands it to the approvals.
func artifactOf(a App) artifacts.Artifact {
	return artifacts.Artifact{ID: a.ArtifactID, Workspace: a.Workspace, OwnerKind: artifacts.OwnerAssistant, Title: a.Manifest.Title, LatestVersion: a.Version}
}

// newApprovalRig makes the rig. jobs names the owners of the runs; nil makes each run a run of the assistant.
func newApprovalRig(t *testing.T, withUV bool, jobs fakeJobs) *approvalRig {
	t.Helper()
	s := newAppServicesJobs(t, withUV, Options{}, jobs)
	r := &approvalRig{appServices: s, inbox: &fakeInbox{}, book: &recordingBook{Service: s.art}, sup: &fakeRefresher{}}
	r.approvals = NewApprovals(s.st, r.book, r.inbox, s.apps).WithRefresher(r.sup)
	s.apps.WithApprovals(r.approvals)
	return r
}

// chatAgents is the agents of the apps that name an agent for their chat. harness is the AI program of each one.
type chatAgents struct {
	fakeJobs
	harness *string
}

func (a chatAgents) Load(context.Context, workspaces.JobRow) (*job.Job, error) {
	return &job.Job{Harness: *a.harness}, nil
}

func TestNeedsChat(t *testing.T) {
	ctx := context.Background()
	base := ChatNeed{Harnesses: []string{"claude"}, Models: []string{"sonnet"}, Tools: ChatToolsRead}
	for _, c := range []struct {
		name    string
		change  func(n *ChatNeed)
		missing bool
	}{
		{"the same", func(*ChatNeed) {}, false},
		{"less", func(n *ChatNeed) { n.Models, n.Tools = nil, ChatToolsNone }, false},
		{"a new model", func(n *ChatNeed) { n.Models = []string{"opus"} }, true},
		{"a new AI program", func(n *ChatNeed) { n.Harnesses = []string{"native"} }, true},
		{"the network", func(n *ChatNeed) { n.Network = true }, true},
		{"read to change", func(n *ChatNeed) { n.Tools = ChatToolsChange }, true},
	} {
		want := base
		c.change(&want)
		missing := Needs{Chat: &want}.Missing(Needs{Chat: &base})
		if !missing.Empty() != c.missing {
			t.Errorf("%s: %+v", c.name, missing.Chat)
		}
	}

	r := newApprovalRig(t, false, nil)
	v, err := saveAs(r.appServices, "ws1", "pantry", chatFiles(t, map[string]any{"tools": "read", "network": true}), agentOrigin)
	if err != nil {
		t.Fatal(err)
	}
	items := r.inbox.items()
	if len(items) != 1 {
		t.Fatalf("items %+v", items)
	}
	for _, line := range []string{lineChat + ": Claude", lineChatRead, lineChatNetwork} {
		if !strings.Contains(items[0].Body, line) {
			t.Errorf("no line %q in %q", line, items[0].Body)
		}
	}
	if err := r.approvals.ChatAllowed(ctx, v.ArtifactID, false); !errors.Is(err, ErrNeedsApproval) {
		t.Fatalf("before the answer: %v", err)
	}
	if _, err := r.approvals.Decide(ctx, v.ArtifactID, DecideOpts{Allow: true}); err != nil {
		t.Fatal(err)
	}
	if err := r.approvals.ChatAllowed(ctx, v.ArtifactID, true); err != nil {
		t.Fatal(err)
	}
	more := []any{map[string]any{"harness": "claude", "models": []string{"sonnet", "opus", "haiku"}}}
	nextVersion(t, r.appServices, v.ArtifactID, chatFiles(t, map[string]any{"tools": "read", "network": true, "options": more}), agentOrigin)
	items = r.inbox.items()
	if len(items) != 2 || !strings.Contains(items[1].Body, "haiku") && !strings.Contains(items[1].Body, "Haiku") || strings.Contains(items[1].Body, lineChatRead) {
		t.Fatalf("items %+v", items[1:])
	}
}

func TestNeedsChatOfAgent(t *testing.T) {
	ctx := context.Background()
	harness := "claude"
	r := newApprovalRig(t, false, nil)
	r.approvals.WithAgents(chatAgents{fakeJobs{"a": {WorkspaceID: "ws1", Name: "ellis"}}, &harness})
	raw := `{"schema":"trebi-app/1","kind":"app","title":"Pantry","entry":"index.html","capabilities":{"chat":{"agent":"ellis"}}}`
	v, err := saveAs(r.appServices, "ws1", "pantry", map[string]string{"trebi.json": raw, "index.html": "<!doctype html><title>Pantry</title>"}, agentOrigin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.approvals.Decide(ctx, v.ArtifactID, DecideOpts{Allow: true}); err != nil {
		t.Fatal(err)
	}
	if err := r.approvals.ChatAllowed(ctx, v.ArtifactID, false); err != nil {
		t.Fatal(err)
	}
	harness = "native"
	if err := r.approvals.ChatAllowed(ctx, v.ArtifactID, false); !errors.Is(err, ErrNeedsApproval) {
		t.Fatalf("a new AI program of the agent: %v", err)
	}
}

// TestNeedsEvents proves that only the events of other apps and of runs need an approval, and what the person reads.
func TestNeedsEvents(t *testing.T) {
	m := Manifest{On: []OnSpec{{Events: []string{"run.failed", "app.car-care.service.*"}}, {Events: []string{"app.car-care.*.removed"}}}}
	n := m.Needs()
	n.appTitles = map[string]string{"car-care": "Car care"}
	want := []string{"See: record changes of Car care; runs that fail in this workspace"}
	if got := n.Missing(Needs{}).Lines(); !slices.Equal(got, want) {
		t.Fatalf("lines %q", got)
	}
	if !n.Missing(n.Union(Needs{})).Empty() {
		t.Fatal("a granted need is missing")
	}
	if got := m.On[0].Patterns("car-care", nil); !slices.Equal(got, []string{"app.car-care.service.*"}) {
		t.Fatalf("own events %q", got)
	}
}

func TestNeedsDestructive(t *testing.T) {
	r := newApprovalRig(t, true, nil)
	ctx := context.Background()
	files := shopFiles()
	files["api.json"] = apiDoc("delete", `{"operationId":"clear","summary":"Clear the list"}`)
	v, err := saveAs(r.appServices, "ws1", shopName, files, agentOrigin)
	if err != nil {
		t.Fatal(err)
	}
	id := v.ArtifactID
	ap, err := r.approvals.Get(ctx, id)
	line := "Agents and the chat can delete data with: Clear the list"
	if err != nil || !slices.Equal(ap.Missing.Destructive, []string{"api.clear"}) || !slices.Contains(ap.Lines, line) {
		t.Fatalf("%v %+v", err, ap)
	}
	if ap, err = r.approvals.Decide(ctx, id, DecideOpts{Allow: true}); err != nil || !ap.Missing.Empty() {
		t.Fatalf("%v %+v", err, ap)
	}
	// The same set asks nothing. A new destructive id asks, and the service still starts.
	if _, err := saveAs(r.appServices, "ws1", shopName, withFile(files, "web/more.txt", "x"), agentOrigin); err != nil {
		t.Fatal(err)
	}
	if ap, err = r.approvals.Get(ctx, id); err != nil || ap.State != ApprovalAllowed {
		t.Fatalf("%v %+v", err, ap)
	}
	files["api.json"] = apiDoc("delete", `{"operationId":"purge","summary":"Purge"}`)
	if _, err := saveAs(r.appServices, "ws1", shopName, files, agentOrigin); err != nil {
		t.Fatal(err)
	}
	if ap, err = r.approvals.Get(ctx, id); err != nil || ap.State != ApprovalPending || !slices.Equal(ap.Missing.Destructive, []string{"api.purge"}) {
		t.Fatalf("%v %+v", err, ap)
	}
	a, err := r.apps.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.approvals.CanStart(ctx, a); err != nil {
		t.Fatal(err)
	}
}
