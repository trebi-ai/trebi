package drafts

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/decisions"
	"github.com/trebi-ai/trebi/internal/files"
	"github.com/trebi-ai/trebi/internal/hometest"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/waittest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

func TestMain(m *testing.M) { hometest.Main(m) }

type fakeAsker struct {
	reply string
	calls atomic.Int32
}

func (f *fakeAsker) Ask(context.Context, string) (decisions.Result, error) {
	f.calls.Add(1)
	return decisions.Result{Raw: []byte(f.reply)}, nil
}

const agentReply = "Here it is:\n```json\n" + `{"name":"invoices","title":"Invoices","description":"Ask about invoices.",
"instructions":"Sort the invoices.","people":["Fritz","Emma"],
"jobs":[{"name":"weekly","title":"Weekly","schedule":"0 9 * * 1","prompt":"Sort them.","thread":"other"}]}` + "\n```\n"

type fixture struct {
	*Service
	ask  *fakeAsker
	ws   string
	root string
}

func (f *fixture) done(t *testing.T, d Draft, err error) Draft {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	waittest.Until(t, "draft end", func() bool {
		d, err = f.Get(t.Context(), d.ID)
		if err != nil {
			t.Fatal(err)
		}
		return d.Status != StatusDrafting
	})
	return d
}

func (f *fixture) read(t *testing.T, rel string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.root, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestAcceptAgent(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	d, err := f.ProposeAgent(ctx, f.ws, "An agent for my invoices.", "")
	d = f.done(t, d, err)
	if d.Status != StatusReady || d.Agent.Name != "invoices" || d.Agent.Jobs[0].Thread != "" {
		t.Fatalf("draft = %+v %+v", d, d.Agent)
	}
	if _, err := os.Stat(filepath.Join(f.root, "agents")); !os.IsNotExist(err) {
		t.Fatalf("a proposal wrote files: %v", err)
	}

	p := *d.Agent
	p.Name = "bills"
	res, err := f.Accept(ctx, d.ID, "", "", &p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Agent != "bills" || !slices.Equal(res.Jobs, []string{"bills/weekly"}) {
		t.Fatalf("result = %+v", res)
	}
	if got := f.read(t, "agents/bills/AGENT.md"); !strings.Contains(got, "emma@example.com") {
		t.Fatalf("AGENT.md = %s", got)
	}
	if got := f.read(t, "agents/bills/weekly/JOB.md"); !strings.Contains(got, "0 9 * * 1") || strings.Contains(got, "thread:") {
		t.Fatalf("JOB.md = %s", got)
	}
	people, err := f.Workspaces.AgentPeople(ctx, f.ws, "bills")
	if err != nil || !slices.Contains(people, "Emma") {
		t.Fatalf("people = %v, %v", people, err)
	}
	conv, err := f.Conversations.Get(ctx, res.Conversation)
	if err != nil || conv.OperatorName != "bills" {
		t.Fatalf("thread = %+v, %v", conv, err)
	}
	if _, err := f.Accept(ctx, d.ID, "", "", nil, nil); !errors.Is(err, ErrNotReady) {
		t.Fatalf("second accept = %v", err)
	}
}

func TestProposeAgentFails(t *testing.T) {
	for name, reply := range map[string]string{
		"no object":          "I cannot help.",
		"not a person":       `{"name":"a1","instructions":"x","people":["Zed"]}`,
		"reserved name":      `{"name":"assistant","instructions":"x","people":["Fritz"]}`,
		"person with no ids": `{"name":"a1","instructions":"x","people":["Noid"]}`,
		"bad schedule":       `{"name":"a1","instructions":"x","people":["Fritz"],"jobs":[{"name":"j","schedule":"@daily","prompt":"p"}]}`,
		"path in job name":   `{"name":"a1","instructions":"x","people":["Fritz"],"jobs":[{"name":"../j","prompt":"p"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.ask.reply = reply
			d, err := f.ProposeAgent(t.Context(), f.ws, "words", "")
			d = f.done(t, d, err)
			if d.Status != StatusFailed || d.Error == "" || d.Agent != nil || f.ask.calls.Load() != 1 {
				t.Fatalf("draft = %+v, calls %d", d, f.ask.calls.Load())
			}
		})
	}
}

func TestMemberMakesAgentOnlyForSelf(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	if _, err := f.ProposeAgent(ctx, f.ws, "words", "Stranger"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("stranger = %v", err)
	}
	d, err := f.ProposeAgent(ctx, f.ws, "words", "Emma")
	d = f.done(t, d, err)
	if d.Status != StatusReady || !slices.Equal(d.Agent.People, []string{"Emma"}) {
		t.Fatalf("draft = %+v %+v", d, d.Agent)
	}
	p := *d.Agent
	p.People = []string{"Emma", "Fritz"}
	if _, err := f.Accept(ctx, d.ID, "Emma", "", &p, nil); !errors.Is(err, ErrForbidden) {
		t.Fatalf("more people = %v", err)
	}
	res, err := f.Accept(ctx, d.ID, "Emma", conversations.PersonKeyPrefix("Emma"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	conv, err := f.Conversations.Get(ctx, res.Conversation)
	if err != nil || !strings.HasPrefix(conv.Key, conversations.PersonKeyPrefix("Emma")) {
		t.Fatalf("thread = %+v, %v", conv, err)
	}
}

func TestJobDraftFromThread(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	d, err := f.ProposeAgent(ctx, f.ws, "words", "")
	d = f.done(t, d, err)
	p := *d.Agent
	p.People = []string{"Fritz"}
	res, err := f.Accept(ctx, d.ID, "", "", &p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.Conversations.AppendUser(ctx, res.Conversation, conversations.UserTurn{Text: "List the open invoices."}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ProposeJob(ctx, res.Conversation, "daily", "Emma"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member of another agent = %v", err)
	}
	plain, err := f.Conversations.Create(ctx, conversations.CreateOpts{Workspace: f.ws, OriginChannel: conversations.ChannelUI})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.ProposeJob(ctx, plain.ID, "daily", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("assistant chat = %v", err)
	}

	f.ask.reply = `{"name":"open-invoices","title":"Open invoices","schedule":"0 8 * * *","prompt":"List the open invoices."}`
	jd, err := f.ProposeJob(ctx, res.Conversation, "daily", "")
	jd = f.done(t, jd, err)
	if jd.Status != StatusReady || jd.Job.Thread != res.Conversation {
		t.Fatalf("draft = %+v %+v", jd, jd.Job)
	}
	jp := *jd.Job
	jp.Thread = plain.ID
	out, err := f.Accept(ctx, jd.ID, "", "", nil, &jp)
	if err != nil {
		t.Fatal(err)
	}
	if out.Job != "invoices/open-invoices" || out.Conversation != res.Conversation {
		t.Fatalf("result = %+v", out)
	}
	if got := f.read(t, "agents/invoices/open-invoices/JOB.md"); !strings.Contains(got, "thread: "+res.Conversation) {
		t.Fatalf("JOB.md = %s", got)
	}
}

func TestDraftsExpire(t *testing.T) {
	f := newFixture(t)
	d, err := f.ProposeAgent(t.Context(), f.ws, "words", "")
	d = f.done(t, d, err)
	f.now = func() time.Time { return time.Now().Add(lifetime + time.Hour) }
	if _, err := f.Accept(t.Context(), d.ID, "", "", nil, nil); !errors.Is(err, ErrExpired) {
		t.Fatalf("accept = %v", err)
	}
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	wss := workspaces.New(st)
	root := t.TempDir()
	ws, err := wss.AddWith(t.Context(), workspaces.AddOpts{Path: root, Name: "drafts-ws", People: []audience.Person{
		{Name: "Fritz", IDs: []string{"fritz@example.com"}, Role: audience.RoleAdmin},
		{Name: "Emma", IDs: []string{"emma@example.com"}, Role: audience.RoleMember},
		{Name: "Noid", Role: audience.RoleMember},
	}})
	if err != nil {
		t.Fatal(err)
	}
	ask := &fakeAsker{reply: agentReply}
	s := New(Deps{Store: st, Ask: ask, Workspaces: wss, Files: files.New(0),
		Conversations: conversations.New(st).WithWorkspaces(wss)})
	t.Cleanup(s.Close)
	return &fixture{Service: s, ask: ask, ws: ws.ID, root: ws.Path}
}
