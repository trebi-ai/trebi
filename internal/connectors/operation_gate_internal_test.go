package connectors

import (
	"context"
	"encoding/base64"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

type gateStub struct {
	decision contacts.Decision
	seen     []contacts.Target
	held     []HeldSend
}

func (g *gateStub) CheckSend(_ context.Context, _ string, _ workspaces.Sender, targets []contacts.Target) (contacts.Policy, contacts.Verdict, error) {
	g.seen = targets
	return contacts.Policy{Agent: "scout"}, contacts.Verdict{Decision: g.decision, Outside: targets}, nil
}

func (g *gateStub) RaiseHeld(_ context.Context, h HeldSend) (string, error) {
	g.held = append(g.held, h)
	return "in_1", nil
}

type queueStub struct{ rows []outbox.Row }

func (q *queueStub) Enqueue(_ context.Context, r outbox.Row) (outbox.Row, error) {
	r.ID = "ob_1"
	q.rows = append(q.rows, r)
	return r, nil
}

func (q *queueStub) EnqueueBatch(_ context.Context, _ outbox.Pace, rows []outbox.Row) (string, []outbox.Row, error) {
	for i := range rows {
		rows[i].ID, rows[i].BatchID = "ob_batch_1_"+strconv.Itoa(i), "ob_batch_1"
		q.rows = append(q.rows, rows[i])
	}
	return "ob_batch_1", rows, nil
}

func TestOperationGateReadsMime(t *testing.T) {
	t.Parallel()
	op := manifest.Operation{Name: "send", Recipient: &manifest.Recipient{Fields: []string{"to"}, Kind: manifest.RecipientAddress, Mime: "raw"}}
	raw := base64.URLEncoding.EncodeToString([]byte("To: a@b.co\r\nCc: C <c@d.co>\r\n\r\nhi"))
	call := CallOpts{Workspace: "w", Operation: "send", Input: map[string]any{"raw": raw}, Caller: &Caller{Sender: workspaces.Sender{Agent: "scout"}}}
	res := Resolved{ID: "cn_1", Slug: "gmail", Title: "Gmail"}

	gate, queue := &gateStub{decision: contacts.DecisionHold}, &queueStub{}
	err := NewOperations(nil, nil, nil, gate, queue).checkRecipients(context.Background(), call, res, op)
	var held *HeldError
	if !errors.As(err, &held) || held.OutboxID != "ob_1" {
		t.Fatalf("err = %v, want HeldError", err)
	}
	var addrs []string
	for _, tg := range gate.seen {
		if !tg.Addr || tg.Via != "gmail" {
			t.Errorf("target %+v is not a gmail address", tg)
		}
		addrs = append(addrs, tg.To)
	}
	if !slices.Equal(addrs, []string{"a@b.co", "c@d.co"}) {
		t.Fatalf("targets = %v", addrs)
	}
	if row := queue.rows[0]; row.Recipients != "a@b.co, c@d.co" || row.Agent != "scout" {
		t.Fatalf("row = %+v", row)
	}
	if h := gate.held[0]; !h.Names.Email || h.Default != contacts.ScopeContact {
		t.Fatalf("held = %+v", h)
	}

	gate = &gateStub{decision: contacts.DecisionRefuse}
	err = NewOperations(nil, nil, nil, gate, queue).checkRecipients(context.Background(), call, res, op)
	var refused *RecipientError
	if !errors.As(err, &refused) {
		t.Fatalf("err = %v, want RecipientError", err)
	}
	if len(gate.seen) != 2 {
		t.Fatalf("refuse checked %d targets", len(gate.seen))
	}
}

func TestOperationGateBadMime(t *testing.T) {
	t.Parallel()
	op := manifest.Operation{Name: "send", Recipient: &manifest.Recipient{Fields: []string{"to"}, Kind: manifest.RecipientAddress, Mime: "raw"}}
	call := CallOpts{Workspace: "w", Input: map[string]any{"raw": "%%%"}, Caller: &Caller{}}
	gate := &gateStub{decision: contacts.DecisionSend}
	err := NewOperations(nil, nil, nil, gate, &queueStub{}).checkRecipients(context.Background(), call, Resolved{Slug: "gmail"}, op)
	var me *manifest.MimeError
	if !errors.As(err, &me) || me.Field != "raw" || !strings.Contains(err.Error(), "raw") {
		t.Fatalf("err = %v", err)
	}
	if gate.seen != nil {
		t.Fatal("the gate ran on a bad mime value")
	}
}
