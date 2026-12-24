package conversations_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/trebi-ai/trebi/internal/conversations"
)

func TestReactions(t *testing.T) {
	t.Parallel()
	var (
		owner = conversations.Reactor{Who: conversations.ReactorOwner, Name: "Fritz", OnChannel: true}
		emma  = conversations.Reactor{Who: conversations.PersonReactor("Emma"), Name: "Emma", OnChannel: true}
		leo   = conversations.Reactor{Who: conversations.PersonReactor("Leo"), Name: "Leo"}
	)
	type step struct {
		by      conversations.Reactor
		emoji   string
		account conversations.AccountChange
		added   bool
		want    []string // name and emoji of each reaction, * marks the own one
		err     error
	}
	for name, steps := range map[string][]step{
		"add, replace, same, remove": {
			{by: owner, emoji: "👍", account: conversations.AccountChange{After: "👍"}, added: true, want: []string{"Fritz👍*"}},
			{by: owner, emoji: "❤️", account: conversations.AccountChange{Before: "👍", After: "❤️"}, added: true, want: []string{"Fritz❤️*"}},
			{by: owner, emoji: "❤️", account: conversations.AccountChange{Before: "❤️", After: "❤️"}, want: []string{"Fritz❤️*"}},
			{by: owner, account: conversations.AccountChange{Before: "❤️"}},
		},
		"two persons with one emoji": {
			{by: owner, emoji: "👍", account: conversations.AccountChange{After: "👍"}, added: true, want: []string{"Fritz👍*"}},
			{by: emma, emoji: "👍", account: conversations.AccountChange{Before: "👍", After: "👍"}, added: true, want: []string{"Fritz👍", "Emma👍*"}},
			{by: owner, account: conversations.AccountChange{Before: "👍", After: "👍"}, want: []string{"Emma👍"}},
			{by: emma, account: conversations.AccountChange{Before: "👍"}},
		},
		"a member stays out of the channel": {
			{by: leo, emoji: "😂", added: true, want: []string{"Leo😂*"}},
		},
		"not one emoji": {
			{by: owner, emoji: "yes", err: conversations.ErrValidation},
			{by: owner, emoji: "👍 👍", err: conversations.ErrValidation},
			{by: owner, emoji: "+1", err: conversations.ErrValidation},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			svc, conv, msg := reactChat(t)
			for i, s := range steps {
				res, err := svc.React(t.Context(), conv, msg, s.by, s.emoji)
				if !errors.Is(err, s.err) {
					t.Fatalf("step %d: %v", i, err)
				}
				if s.err != nil {
					continue
				}
				var got []string
				for _, r := range res.Message.Reactions {
					mine := ""
					if r.Mine {
						mine = "*"
					}
					got = append(got, r.Name+r.Emoji+mine)
				}
				if res.Account != s.account || (res.Added != "") != s.added || !slices.Equal(got, s.want) {
					t.Fatalf("step %d: account %+v added %q reactions %v", i, res.Account, res.Added, got)
				}
			}
		})
	}
	svc, conv, msg := reactChat(t)
	if _, err := svc.React(t.Context(), conv, "01NONE", owner, "👍"); !errors.Is(err, conversations.ErrNotFound) {
		t.Fatalf("unknown message: %v", err)
	}
	res, err := svc.React(t.Context(), conv, msg, owner, "👍")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(t.Context(), conv); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := svc.ReactionByID(t.Context(), res.Added); ok || err != nil {
		t.Fatalf("a deleted chat keeps a reaction: %v", err)
	}
}

func TestLastUserMessageReaction(t *testing.T) {
	t.Parallel()
	svc := testSvc(t)
	ctx := t.Context()
	c, err := svc.Create(ctx, conversations.CreateOpts{Workspace: "ws", OriginChannel: "whatsapp"})
	if err != nil {
		t.Fatal(err)
	}
	room := conversations.Address{Connector: "whatsapp", Instance: "con_wa", Room: "r1"}
	want := func(step string, addr conversations.Address, text string) {
		t.Helper()
		m, err := svc.LastUserMessage(ctx, c.ID)
		if err != nil || m == nil || m.Address != addr || m.Text != text || m.Role != conversations.RoleUser {
			t.Fatalf("%s: %+v %v", step, m, err)
		}
	}
	note := func(addr conversations.Address, text string) {
		t.Helper()
		if err := svc.NoteReaction(ctx, c.ID, addr, text); err != nil {
			t.Fatal(err)
		}
	}
	note(room, "Ana reacted 👍")
	want("a chat with no message", room, "Ana reacted 👍")
	if _, _, err := svc.AppendUser(ctx, c.ID, conversations.UserTurn{Text: "from the app"}); err != nil {
		t.Fatal(err)
	}
	want("a later message", conversations.Address{}, "from the app")
	note(room, "Ana reacted ❤️")
	want("a later reaction", room, "Ana reacted ❤️")
}

// reactChat is one app chat with one user message.
func reactChat(t *testing.T) (*conversations.Service, string, string) {
	t.Helper()
	svc := testSvc(t)
	c, err := svc.Create(t.Context(), conversations.CreateOpts{Workspace: "ws", OriginChannel: conversations.ChannelUI})
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := svc.AppendUser(t.Context(), c.ID, conversations.UserTurn{Text: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	return svc, c.ID, m.ID
}
