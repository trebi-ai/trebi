package connectors_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/registry"
	"github.com/trebi-ai/trebi/internal/routing"
	"github.com/trebi-ai/trebi/internal/routing/routingtest"
)

type peopleOf []audience.Person

func (p peopleOf) PeopleOf(context.Context, string) ([]audience.Person, error) { return p, nil }

// TestRecordEventReaction: a reaction of a channel shows on the chat row of
// its message, with or without a trigger. A removal starts nothing.
func TestRecordEventReaction(t *testing.T) {
	ctx := context.Background()
	st, ws, svc := openStack(t)
	wsPath := filepath.Join(home.Base(), "ws")
	agent := filepath.Join(wsPath, "agents", "ops", "AGENT.md")
	if err := os.MkdirAll(filepath.Dir(agent), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agent, []byte("---\nharness: fake\n---\n\nOps.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, slug := range []string{"demo", "mine"} {
		routingtest.Write(t, wsPath, slug, routing.File{Routes: []routing.Route{{Agent: "ops", Gets: routing.GetsEveryMessage}}})
	}
	w, err := ws.Add(ctx, wsPath, "ws")
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.RebuildIndex(ctx, w); err != nil {
		t.Fatal(err)
	}
	// "demo" speaks as a bot, and "mine" speaks as the person.
	svc.WithInstall(connectors.InstallConfig{Catalog: fakeCatalog{
		versions: []registry.IndexVersion{{Version: "1.0.0"}},
		files: func(v string) map[string]string {
			return map[string]string{"trebi-connector.yaml": `schema: trebi-connector/1
name: demo
title: Demo
description: A demo chat.
version: 1.0.0
events:
  protocol: trebi-connector/1
  command: sleep 60
  types: [{type: message}, {type: reaction}, {type: reaction.removed}]
channel:
  speaks_as: bot
`}
		},
	}})
	bot, err := svc.Install(ctx, connectors.InstallRequest{Name: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	own, err := svc.Create(ctx, connectors.Connection{Type: "mine", Slug: "mine", From: connectors.FromInline, Manifest: &manifest.Manifest{
		Schema: manifest.SchemaID, Name: "mine", Title: "Mine", Description: "Test chat", Version: "1.0.0",
		Events:  &manifest.Events{Protocol: manifest.ProtocolConnector, Command: "sleep 60", Types: []manifest.EventType{{Type: "message"}}},
		Channel: &manifest.Channel{},
	}})
	if err != nil {
		t.Fatal(err)
	}
	convs := conversations.New(st)
	convs.BindOwner(func() string { return "Fritz" })
	convs.WithAudience(audience.New(st, peopleOf{{Name: "Ana", IDs: []string{bot.ID + ":u1"}}}, func(s string) string { return s }))
	svc.BindReactions(convs)

	inject := func(slug string, ev protocol.Event) string {
		t.Helper()
		ev.TS = "2026-12-20T10:00:00Z"
		ev.Room = &protocol.Room{ID: "r1", Kind: protocol.RoomDM}
		id, err := svc.InjectEvent(ctx, slug, ev)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	react := func(slug, id, typ, target, emoji string, sender protocol.Sender) {
		t.Helper()
		inject(slug, protocol.Event{ID: id, Type: typ, ReplyTo: target, Text: emoji, Sender: &sender})
	}
	// chat makes one conversation with the message that event src of the
	// channel stored, and one answer that went out as answer.
	chat := func(c connectors.Connection, src, answer string) string {
		t.Helper()
		conv, err := convs.Create(ctx, conversations.CreateOpts{Workspace: w.ID, OriginChannel: c.Slug})
		if err != nil {
			t.Fatal(err)
		}
		addr := conversations.Address{Connector: c.Slug, Instance: c.ID, Room: "r1"}
		event := inject(c.Slug, protocol.Event{ID: src, Type: "message", Text: "hi", Sender: &protocol.Sender{ID: "u1"}})
		if _, _, err := convs.AppendUser(ctx, conv.ID, conversations.UserTurn{Text: "hi", Address: addr, IdempotencyKey: event}); err != nil {
			t.Fatal(err)
		}
		reply, err := convs.AppendAssistant(ctx, conv.ID, 1, "hello")
		if err != nil {
			t.Fatal(err)
		}
		if err := convs.LinkSent(ctx, reply.ID, addr, []string{answer}); err != nil {
			t.Fatal(err)
		}
		return conv.ID
	}
	botChat, ownChat := chat(bot, "in-1", "out-1"), chat(own, "in-2", "out-2")
	// shows is the reactions of the user row and of the answer; * marks the
	// reaction of the owner.
	shows := func(step, conv, want string) {
		t.Helper()
		msgs, err := convs.ListMessages(ctx, conv, conversations.MessageListOpts{Who: conversations.ReactorOwner})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, m := range msgs {
			row := []string{m.Role}
			for _, r := range m.Reactions {
				mine := ""
				if r.Mine {
					mine = "*"
				}
				row = append(row, r.Name+r.Emoji+mine)
			}
			got = append(got, strings.Join(row, " "))
		}
		slices.Sort(got)
		if joined := strings.Join(got, "; "); joined != want {
			t.Fatalf("%s: %q, want %q", step, joined, want)
		}
	}
	queued := func() (n int) {
		t.Helper()
		if err := st.DB().QueryRow(`SELECT COUNT(*) FROM event_queue`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	messages := queued()
	react("demo", "e1", "reaction", "in-1", "👍", protocol.Sender{ID: "u1"})
	if queued() == messages {
		t.Fatal("the route takes no reaction, so the removal check proves nothing")
	}
	react("demo", "e2", "reaction", "out-1", "❤️", protocol.Sender{ID: "u2", Name: "Leo"})
	shows("to a message and to an answer", botChat, "assistant Leo❤️; user Ana👍")
	react("demo", "e3", "reaction", "out-1", "🙏", protocol.Sender{ID: "bot", Self: true})
	react("demo", "e4", "reaction", "unknown", "🙏", protocol.Sender{ID: "u1"})
	shows("own bot reaction and unknown id", botChat, "assistant Leo❤️; user Ana👍")

	before := queued()
	react("demo", "e5", "reaction.removed", "in-1", "", protocol.Sender{ID: "u1"})
	shows("removed", botChat, "assistant Leo❤️; user")
	if n := queued(); n != before {
		t.Fatalf("a removal queued %d items", n-before)
	}

	react("mine", "e6", "reaction", "out-2", "✅", protocol.Sender{ID: "me", Self: true})
	shows("own reaction as the person", ownChat, "assistant Fritz✅*; user")
}
