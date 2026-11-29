package requests

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/secretsvc"
	"github.com/trebi-ai/trebi/internal/tools"
)

type countDecider struct {
	mu sync.Mutex
	n  int
}

func (c *countDecider) RequestDecided(context.Context, Request) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
	return nil
}

func (c *countDecider) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

func secretForm(name string) FormOpts {
	return FormOpts{Type: TypeSecret, Title: "Ask for " + name, Payload: Payload{Secret: &secrets.Ask{Names: []string{name}, Reason: "to call the API"}}}
}

func TestDeciderBySource(t *testing.T) {
	h := newHarness(t)
	chain, sec := &countDecider{}, &countDecider{}
	h.svc.WithDecider(SourceChain, chain)
	h.svc.WithDecider(SourceSecret, sec)
	actor := h.run(t, "r1")
	r, err := h.svc.CreateSecret(context.Background(), actor, CreateOpts{Forms: []FormOpts{secretForm("API_KEY")}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Conclude(context.Background(), r.ID, DecisionReject, nil); err != nil {
		t.Fatal(err)
	}
	if sec.count() != 1 || chain.count() != 0 {
		t.Fatalf("secret %d, chain %d", sec.count(), chain.count())
	}
}

func TestAnswerRefusesSecretSubmit(t *testing.T) {
	h := newHarness(t)
	actor := h.run(t, "r1")
	r, err := h.svc.CreateSecret(context.Background(), actor, CreateOpts{Forms: []FormOpts{secretForm("API_KEY")}})
	if err != nil {
		t.Fatal(err)
	}
	in := AnswerIn{By: ByUser, Via: ViaUI, Forms: []FormAnswerIn{{Idx: r.Forms[0].Idx, FormAnswer: FormAnswer{Decision: DecisionSubmit}}}}
	if _, err := h.svc.Answer(context.Background(), r.ID, in, 0); err == nil {
		t.Fatal("a public submit of a secret form must fail")
	}
	got, _ := h.svc.Get(context.Background(), r.ID)
	if !got.Open() {
		t.Fatal("the request closed")
	}
}

func TestCreateSecretNeedsPlan(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if _, err := h.svc.CreateSecret(ctx, tools.Actor{Kind: "job"}, CreateOpts{Forms: []FormOpts{secretForm("K")}}); !errors.Is(err, ErrNotRun) {
		t.Fatalf("no run: %v", err)
	}
	actor := h.run(t, "r1")
	h.grant.ok.Store(false)
	if _, err := h.svc.CreateSecret(ctx, actor, CreateOpts{Forms: []FormOpts{secretForm("K")}}); !errors.Is(err, ErrPlan) {
		t.Fatalf("plan: %v", err)
	}
}

func TestRequestValueNeverInRequestsTable(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	dir := secrets.Dir(t.TempDir())
	sec := secretsvc.New(h.st, dir, nil, nil)
	NewSecretBridge(h.svc, sec).Wire()
	h.run(t, "r1")
	const val = "zq9-never-in-table-value"
	by := secretsvc.Actor{Kind: "agent", RunID: "r1", Name: "mail"}
	out, err := sec.Save(ctx, "API_KEY", secretsvc.SaveIn{Value: val}, by)
	if err != nil || out.State != secrets.OutcomePending {
		t.Fatalf("%+v %v", out, err)
	}
	if _, err := h.svc.Conclude(ctx, out.RequestID, DecisionApprove, nil); err != nil {
		t.Fatal(err)
	}
	if !dir.Has("API_KEY") {
		t.Fatal("the secret is not saved after the approval")
	}
	rows, err := h.st.DB().QueryContext(ctx, `SELECT * FROM requests`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		for i, v := range vals {
			if strings.Contains(toString(v), val) {
				t.Fatalf("the value is in column %s", cols[i])
			}
		}
	}
}

func toString(v any) string {
	switch x := v.(type) {
	case []byte:
		return string(x)
	case string:
		return x
	}
	return ""
}
