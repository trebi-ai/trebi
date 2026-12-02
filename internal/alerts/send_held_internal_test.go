package alerts

import (
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/contacts"
	"github.com/trebi-ai/trebi/internal/outbox"
)

func TestSendHeldActionsLevels(t *testing.T) {
	t.Parallel()
	all := []contacts.Scope{contacts.ScopeContact, contacts.ScopeParent, contacts.ScopeConnection}
	cases := []struct {
		name    string
		h       connectors.HeldSend
		kinds   []string
		labels  []string
		buttons []string
		def     string
	}{
		{
			name: "bot channel",
			h: connectors.HeldSend{OutboxID: "ob 1", Scopes: all, Default: contacts.ScopeParent,
				Names: connectors.HeldNames{Contact: "#general", Parent: "Acme", Connection: "Discord", RoomWord: "channel", ParentWord: "server"}},
			kinds:   []string{ActionSendRelease, ActionSendAllowContact, ActionSendAllowParent, ActionSendAllowConnection, ActionSendCancel},
			labels:  []string{"Send once", "This channel (#general)", "All channels in Acme", "All channels of Discord", "Do not send"},
			buttons: []string{"Send once", "Send and allow #general", "Send and allow Acme", "Send and allow Discord", "Do not send"},
			def:     "send_allow_parent",
		},
		{
			name: "dm",
			h: connectors.HeldSend{OutboxID: "ob1", Scopes: []contacts.Scope{contacts.ScopeContact}, Default: contacts.ScopeContact,
				Names: connectors.HeldNames{Contact: "Ana", DM: true}},
			kinds:   []string{ActionSendRelease, ActionSendAllowContact, ActionSendCancel},
			labels:  []string{"Send once", "This person (Ana)", "Do not send"},
			buttons: []string{"Send once", "Send and allow Ana", "Do not send"},
			def:     "send_allow_contact",
		},
		{
			name: "email",
			h: connectors.HeldSend{OutboxID: "ob1", Scopes: []contacts.Scope{contacts.ScopeContact, contacts.ScopeParent}, Default: contacts.ScopeParent,
				Names: connectors.HeldNames{Contact: "a@acme.com", Parent: "acme.com", Email: true}},
			kinds:   []string{ActionSendRelease, ActionSendAllowContact, ActionSendAllowParent, ActionSendCancel},
			labels:  []string{"Send once", "This address (a@acme.com)", "Anyone at acme.com", "Do not send"},
			buttons: []string{"Send once", "Send and allow a@acme.com", "Send and allow acme.com", "Do not send"},
			def:     "send_allow_parent",
		},
		{
			name:    "no names",
			h:       connectors.HeldSend{OutboxID: "ob1", Scopes: all, Default: contacts.ScopeContact},
			kinds:   []string{ActionSendRelease, ActionSendAllowContact, ActionSendAllowParent, ActionSendAllowConnection, ActionSendCancel},
			labels:  []string{"Send once", "This chat", "All chats in this group", "All chats of this connection", "Do not send"},
			buttons: []string{"Send once", "Send and add to contacts", "Send and allow the group", "Send and allow the connection", "Do not send"},
			def:     "send_allow_contact",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			acts := sendHeldActions(tc.h)
			var kinds []string
			var labels, buttons []string
			defaults := 0
			for _, a := range acts {
				kinds = append(kinds, a.Kind)
				labels = append(labels, a.Label)
				buttons = append(buttons, a.Button)
				if a.Default {
					defaults++
					if a.Kind != tc.def {
						t.Errorf("default is %s, want %s", a.Kind, tc.def)
					}
				}
			}
			if defaults != 1 || !slices.Equal(kinds, tc.kinds) || !slices.Equal(labels, tc.labels) || !slices.Equal(buttons, tc.buttons) {
				t.Fatalf("actions %+v", acts)
			}
			if got := acts[0].Route; got != "/v1/outbox/"+strings.ReplaceAll(tc.h.OutboxID, " ", "%20")+"/release?scope=once" {
				t.Errorf("route %s", got)
			}
		})
	}
}

func TestSendHeldActionsCutLongName(t *testing.T) {
	t.Parallel()
	name := strings.Repeat("é", 60)
	acts := sendHeldActions(connectors.HeldSend{OutboxID: "o", Scopes: []contacts.Scope{contacts.ScopeContact}, Names: connectors.HeldNames{Contact: name}})
	want := "Send and allow " + strings.Repeat("é", 40) + "…"
	if acts[1].Button != want {
		t.Fatalf("button %q", acts[1].Button)
	}
}

func TestPlural(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"channel": "channels", "chat": "chats", "box": "boxes", "": ""} {
		if got := plural(in); got != want {
			t.Errorf("plural(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSendFailedTextNamesRoom(t *testing.T) {
	t.Parallel()
	row := outbox.Row{Place: &outbox.Place{RoomName: "#general"}}
	title, _ := sendFailedText(true, row, Names{Agent: "Scout", Connection: "Discord"}, "")
	if title != "Scout could not send the message to #general through Discord" {
		t.Fatalf("title %q", title)
	}
	title, _ = sendFailedText(true, outbox.Row{}, Names{Agent: "Scout", Connection: "Discord"}, "")
	if title != "Scout could not send the message through Discord" {
		t.Fatalf("title %q", title)
	}
}

func TestSendHeldText(t *testing.T) {
	t.Parallel()
	title, body := sendHeldText(connectors.HeldNames{Contact: "#general", RoomWord: "channel"}, Names{Agent: "Scout"})
	if title != "Scout wants to send a message to #general" || body != "The channel is not on the contact list of Scout." {
		t.Fatalf("%q / %q", title, body)
	}
	if title, _ = sendHeldText(connectors.HeldNames{}, Names{}); title != "Message to a new person" {
		t.Fatalf("title %q", title)
	}
}
