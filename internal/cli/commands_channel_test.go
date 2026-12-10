package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestChannelSendCommand(t *testing.T) {
	dir := t.TempDir()
	textFile := filepath.Join(dir, "msg.txt")
	if err := os.WriteFile(textFile, []byte("from a file"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		args     []string
		env      string
		reply    string
		status   int
		wantBody map[string]any
		wantOut  string
		wantErr  string
	}{
		{
			name: "room", args: []string{"--via", "wa", "--to", "r1", "--text", "hi", "--key", "k1", "-w", "ws1"},
			reply: `{"outbox_id":"ob1","status":"sent","sent":true,"message_ids":["m1"]}`, status: 200,
			wantBody: map[string]any{"workspace": "ws1", "room": "r1", "text": "hi", "key": "k1"}, wantOut: "sent ob1",
		},
		{
			name: "text file and env workspace", args: []string{"--via", "wa", "--person", "u1", "--thread", "t1", "--text-file", textFile, "--format", "markdown"},
			env:   "ws9",
			reply: `{"outbox_id":"ob2","status":"sent","sent":true,"message_ids":[]}`, status: 200,
			wantBody: map[string]any{"workspace": "ws9", "person": "u1", "thread": "t1", "text": "from a file", "format": "markdown"}, wantOut: "sent ob2",
		},
		{
			name: "attachment", args: []string{"--via", "wa", "--to", "r1", "--attach", textFile},
			reply: `{"outbox_id":"ob3","status":"sent","sent":true,"message_ids":[]}`, status: 200,
			wantBody: map[string]any{"room": "r1", "attachments": []any{map[string]any{"name": "msg.txt", "content": "ZnJvbSBhIGZpbGU="}}}, wantOut: "sent ob3",
		},
		{
			name: "held", args: []string{"--via", "wa", "--to", "r1", "--text", "hi"},
			reply:  `{"outbox_id":"ob4","inbox_id":"in1","status":"held","sent":false,"held":true}`,
			status: 202, wantBody: map[string]any{"room": "r1", "text": "hi"}, wantOut: "Held for an admin: in1",
		},
		{
			name: "failed", args: []string{"--via", "wa", "--to", "r1", "--thread", "1", "--text", "hi"},
			reply:  `{"outbox_id":"ob5","status":"failed","sent":false,"error":"invalid: thread must be a Discord id"}`,
			status: 200, wantErr: "not sent ob5: invalid: thread must be a Discord id",
		},
		{name: "no recipient", args: []string{"--via", "wa", "--text", "hi"}, wantErr: "add --to or --person"},
		{name: "both texts", args: []string{"--via", "wa", "--to", "r1", "--text", "a", "--text-file", textFile}, wantErr: "not both"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method+" "+r.URL.Path != "POST /v1/connectors/wa/send" {
					http.NotFound(w, r)
					return
				}
				b, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(b, &got)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.reply))
			}))
			t.Cleanup(srv.Close)
			t.Setenv("TREBI_WORKSPACE", tc.env)
			client := &APIClient{base: srv.URL, httpClient: srv.Client()}
			out, err := runCLI(t, client, append([]string{"channel", "send"}, tc.args...)...)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out, tc.wantOut) {
				t.Fatalf("out = %q, want %q", out, tc.wantOut)
			}
			gb, _ := json.Marshal(got)
			wb, _ := json.Marshal(tc.wantBody)
			if string(gb) != string(wb) {
				t.Fatalf("body = %s, want %s", gb, wb)
			}
		})
	}
}

func TestChannelReadCommands(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"rooms":[],"threads":[],"events":[{"ts":"t","sender":{"name":"Bo"},"text":"Hi all"}],"next_cursor":"c2"}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	for _, args := range [][]string{
		{"channel", "rooms", "--via", "wa", "--query", "fam"},
		{"channel", "threads", "--via", "wa", "--room", "r1"},
		{"channel", "history", "--via", "wa", "--room", "r1", "--thread", "t1", "--before", "B1", "--limit", "5"},
	} {
		out, err := runCLI(t, client, args...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if args[1] == "history" && !strings.Contains(out, "Hi all") {
			t.Fatalf("history out = %q", out)
		}
	}
	want := []string{
		"/v1/connectors/wa/rooms?q=fam",
		"/v1/connectors/wa/rooms/r1/threads",
		"/v1/connectors/wa/rooms/r1/messages?before=B1&limit=5&thread=t1",
	}
	if strings.Join(paths, " ") != strings.Join(want, " ") {
		t.Fatalf("paths = %v, want %v", paths, want)
	}
}

func TestChannelRoomCommands(t *testing.T) {
	cases := []struct {
		name, reply, wantPath, wantOut string
		args                           []string
		wantBody                       map[string]any
	}{
		{
			name: "react", args: []string{"react", "--via", "dc", "--room", "r1", "--message", "m1", "-w", "ws1", "👀"},
			reply: `{"ok":true}`, wantPath: "/v1/connectors/dc/rooms/r1/messages/m1/reactions",
			wantBody: map[string]any{"workspace": "ws1", "emoji": "👀"}, wantOut: "reacted",
		},
		{
			name: "new thread", args: []string{"new-thread", "--via", "dc", "--room", "r1", "--title", "Daily", "--message", "m1"},
			reply: `{"thread":{"id":"t9","title":"Daily"}}`, wantPath: "/v1/connectors/dc/rooms/r1/threads",
			wantBody: map[string]any{"title": "Daily", "from_message": "m1"}, wantOut: "t9",
		},
		{
			name: "archive", args: []string{"archive", "--via", "dc", "--room", "r1", "--thread", "t9"},
			reply: `{"ok":true}`, wantPath: "/v1/connectors/dc/rooms/r1/threads/t9/archive",
			wantBody: map[string]any{}, wantOut: "archived",
		},
		{
			name: "download", args: []string{"download", "--via", "wa", "--room", "r1", "--message", "m1", "--attachment", "a1", "--path", "in/a.pdf"},
			reply: `{"path":"in/a.pdf","abs_path":"/ws/in/a.pdf"}`, wantPath: "/v1/connectors/wa/rooms/r1/messages/m1/attachments/a1/download",
			wantBody: map[string]any{"path": "in/a.pdf"}, wantOut: "/ws/in/a.pdf",
		},
		{
			name: "download first file", args: []string{"download", "--via", "wa", "--room", "r1", "--message", "m1"},
			reply: `{"path":"downloads/wa/m1/a.pdf","abs_path":"/ws/downloads/wa/m1/a.pdf"}`, wantPath: "/v1/connectors/wa/rooms/r1/messages/m1/download",
			wantBody: map[string]any{}, wantOut: "/ws/downloads/wa/m1/a.pdf",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got map[string]any
			var path string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path = r.Method + " " + r.URL.Path
				b, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(b, &got)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.reply))
			}))
			t.Cleanup(srv.Close)
			t.Setenv("TREBI_WORKSPACE", "")
			client := &APIClient{base: srv.URL, httpClient: srv.Client()}
			out, err := runCLI(t, client, append([]string{"channel"}, tc.args...)...)
			if err != nil {
				t.Fatal(err)
			}
			if path != "POST "+tc.wantPath || strings.TrimSpace(out) != tc.wantOut {
				t.Fatalf("path = %q out = %q", path, out)
			}
			gb, _ := json.Marshal(got)
			wb, _ := json.Marshal(tc.wantBody)
			if string(gb) != string(wb) {
				t.Fatalf("body = %s, want %s", gb, wb)
			}
		})
	}
}

func TestChannelShareCommand(t *testing.T) {
	type call struct {
		method, uri string
		body        map[string]any
	}
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		calls = append(calls, call{r.Method, r.URL.RequestURI(), body})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"rooms":[{"connection":"wa","room":"22@lid","name":"Emma","kind":"direct","members":[{"id":"con:22@lid","person":"Emma"}],"shared":true}]}`))
	}))
	t.Cleanup(srv.Close)
	client := &APIClient{base: srv.URL, httpClient: srv.Client()}
	out, err := runCLI(t, client, "channel", "members", "-w", "ws1")
	if err != nil || !strings.Contains(out, "Emma") || !strings.Contains(out, "yes") {
		t.Fatalf("members: %q (err %v)", out, err)
	}
	if _, err := runCLI(t, client, "channel", "share", "--via", "wa", "--room", "22@lid", "--yes", "-w", "ws1"); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, client, "channel", "share", "--via", "ui", "--room", "01CONV", "--off", "-w", "ws1"); err != nil {
		t.Fatal(err)
	}
	want := []call{
		{"GET", "/v1/workspaces/ws1/rooms", nil},
		{"PATCH", "/v1/workspaces/ws1/rooms/wa/22@lid?confirm=1", map[string]any{"shared": true}},
		{"PATCH", "/v1/workspaces/ws1/rooms/ui/01CONV", map[string]any{"shared": false}},
	}
	if len(calls) != len(want) {
		t.Fatalf("calls %+v", calls)
	}
	for i, w := range want {
		got := calls[i]
		if got.method != w.method || got.uri != w.uri || (w.body != nil && got.body["shared"] != w.body["shared"]) {
			t.Errorf("call %d: %+v, want %+v", i, got, w)
		}
	}
}
