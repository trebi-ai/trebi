package stepactions_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/channels"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/conversations"
	"github.com/trebi-ai/trebi/internal/email"
	"github.com/trebi-ai/trebi/internal/entitle"
	"github.com/trebi-ai/trebi/internal/files"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/mcptest"
	"github.com/trebi-ai/trebi/internal/outbox"
	"github.com/trebi-ai/trebi/internal/requests"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/secretsvc"
	"github.com/trebi-ai/trebi/internal/state"
	"github.com/trebi-ai/trebi/internal/stepactions"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/waittest"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// toolScript is the program of the connection tool. It counts each run.
const toolScript = `#!/bin/sh
echo "$1" >> "$(dirname "$0")/ran"
case "$1" in
object) echo '{"number": 7}' ;;
list) echo '[1, 2, 3]' ;;
rows) printf 'name,n\na,1\nb,2\n' ;;
text) printf 'one\n\ntwo\n' ;;
big) head -c 1100000 /dev/zero | tr '\0' x ;;
exit) echo 'no such repo' >&2; exit 3 ;;
login) echo 'Log in to shop.example.com in your browser, then run again.' >&2; exit 77 ;;
quietlogin) exit 77 ;;
unknown | unknownread) echo 'the page closed' >&2; exit 76 ;;
slow | slowread) exec sleep 60 ;;
tidy)
	trap 'kill $!; echo closed >> "$(dirname "$0")/tidy"; exit 1' TERM
	sleep 60 >/dev/null 2>&1 &
	echo open >> "$(dirname "$0")/tidy"
	wait ;;
echo) cat ;;
esac
`

// sender fails each message with the next error, then sends.
type sender struct {
	mu   sync.Mutex
	errs []error
	sent int
}

func (s *sender) Deliver(context.Context, outbox.Row) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.errs) > 0 {
		err := s.errs[0]
		s.errs = s.errs[1:]
		return err
	}
	s.sent++
	return nil
}

type grant bool

func (g grant) Entitlement() entitle.State {
	if !g {
		return entitle.State{}
	}
	return entitle.State{Linked: true, Features: []entitle.Feature{entitle.Requests}}
}

type stack struct {
	st   *store.Store
	svc  *stepactions.Service
	ob   *outbox.Service
	al   *alerts.Service
	req  *requests.Service
	rec  *state.Store
	sent []store.BusEvent
	snd  *sender
	ws   *workspaces.Workspace
	bin  string
	runs int
	ops  *connectors.Operations
	mcp  *mcptest.Server // of the connection online
}

// onlineToken is the secret of the connection online.
const onlineToken = "token-of-online"

// action is one call of a step in a new run of the job jobName.
func (s *stack) action(t *testing.T, jobName, connection, action, timeout string, in map[string]any) runs.ActionCall {
	t.Helper()
	s.runs++
	id := "run_" + string(rune('a'+s.runs))
	if _, err := s.st.DB().Exec(`INSERT INTO runs (id, workspace_id, job_id, runtime, status, trace_id, connectors_json, started_at, updated_at)
		SELECT ?, workspace_id, id, 'steps', 'running', 't', '["tool","chat","email","online"]', '2026-12-25T10:00:00Z', '2026-12-25T10:00:00Z'
		FROM job_index WHERE workspace_id = ? AND name = ?`, id, s.ws.ID, jobName); err != nil {
		t.Fatal(err)
	}
	return runs.ActionCall{
		Run: &runs.Run{ID: id, Workspace: s.ws.ID, JobName: jobName}, Try: 1, Input: in,
		Step: job.Step{ID: "act", Connection: connection, Action: action, Timeout: timeout},
	}
}

// records is one call of a records step of the job ops/nightly.
func (s *stack) records(t *testing.T, action string, in map[string]any) runs.ActionCall {
	t.Helper()
	c := s.action(t, "ops/nightly", job.RecordsConnector, action, "", in)
	c.Run.JobID = s.jobID(t, "ops/nightly")
	return c
}

func (s *stack) jobID(t *testing.T, name string) string {
	t.Helper()
	var id string
	if err := s.st.DB().QueryRow(`SELECT id FROM job_index WHERE workspace_id = ? AND name = ?`, s.ws.ID, name).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// ran gives the number of runs of the program.
func (s *stack) ran(t *testing.T) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(filepath.Dir(s.bin), "ran"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return strings.Count(string(b), "\n")
}

// message gives the one row of the outbox.
func (s *stack) message(t *testing.T) outbox.Row {
	t.Helper()
	list, _, err := s.ob.List(t.Context(), outbox.Filter{})
	if err != nil || len(list) != 1 {
		t.Fatalf("%d messages, err %v, want 1", len(list), err)
	}
	return list[0]
}

func (s *stack) items(t *testing.T, kind alerts.Kind) int {
	t.Helper()
	var n int
	if err := s.st.DB().QueryRow(`SELECT count(*) FROM inbox_items WHERE alert_kind = ?`, string(kind)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRunAction(t *testing.T) {
	s := newStack(t, true)
	for _, tc := range []struct {
		connection, action, out, text string
		timeout                       string
		exit                          int
		final, timedOut               bool
	}{
		{action: "object", out: `{"number": 7}`},
		{action: "list", out: `{"count":3,"items":[1,2,3],"text":"[1, 2, 3]"}`},
		{action: "rows", out: `{"count":2,"text":"name,n\na,1\nb,2\n"}`},
		{action: "text", out: `{"count":2,"text":"one\n\ntwo\n"}`},
		{action: "nothing", out: `{}`},
		{action: "big", text: "too large", final: true},
		{action: "exit", text: "no such repo", exit: 3},
		{action: "slow", timeout: "100ms", text: "the action can be done", final: true, timedOut: true},
		{action: "slowread", timeout: "100ms", text: "time limit", timedOut: true},
		{action: "unknown", text: "the page closed. Look at TOOL before you retry: the action can be done.", exit: 76, final: true},
		{action: "unknownread", text: "the page closed.", exit: 76},
		{action: "off", text: "off", final: true},
		{action: "fly", text: "no action fly", final: true},
		{connection: "online", action: "echo", out: `{}`},
		{connection: "online", action: "list", out: `{"count":3,"items":[1,2,3],"text":"[1, 2, 3]"}`},
		{connection: "online", action: "text", out: `{"count":2,"text":"one\ntwo"}`},
		{connection: "online", action: "fail", text: "no such org for Bearer ‹secret:ONLINE_TOKEN›", exit: 1},
		{connection: "online", action: "database", text: "input.action: required", final: true},
		{connection: "online", action: "drop", text: "the action can be done", final: true},
		{connection: "online", action: "dropread", text: "The connection ended"},
		{connection: "online", action: "fly", text: "no action fly", final: true},
	} {
		t.Run(tc.connection+tc.action, func(t *testing.T) {
			res, err := s.svc.RunAction(t.Context(), s.action(t, "ops/nightly", cmp.Or(tc.connection, "tool"), tc.action, tc.timeout, nil))
			if tc.text == "" {
				if err != nil || string(res.Output) != tc.out {
					t.Fatalf("output %s, err %v, want %s", res.Output, err, tc.out)
				}
				return
			}
			ae := actionError(t, err)
			exit := 0
			if ae.ExitCode != nil {
				exit = *ae.ExitCode
			}
			if !strings.Contains(ae.Text, tc.text) || ae.Final != tc.final || ae.TimedOut != tc.timedOut || exit != tc.exit {
				t.Fatalf("error %+v, exit %d", ae, exit)
			}
		})
	}
	t.Run("not in the kit", func(t *testing.T) {
		c := s.action(t, "ops/nightly", "tool", "object", "", nil)
		if _, err := s.st.DB().Exec(`UPDATE runs SET connectors_json = '[]' WHERE id = ?`, c.Run.ID); err != nil {
			t.Fatal(err)
		}
		_, err := s.svc.RunAction(t.Context(), c)
		if ae := actionError(t, err); !ae.Final || ae.Refused == nil || ae.Refused.Slug != "tool" {
			t.Fatalf("error %+v", ae)
		}
	})
	t.Run("held", func(t *testing.T) {
		n := s.ran(t)
		res, err := s.svc.RunAction(t.Context(), s.action(t, "ops/nightly", "tool", "mail", "", map[string]any{"to": "stranger@x.com", "text": "Hi"}))
		if out := object(t, res.Output); err != nil || res.HeldID == "" || out["held"] != true || out["inbox_id"] != res.HeldID || s.ran(t) != n {
			t.Fatalf("result %s held %q err %v", res.Output, res.HeldID, err)
		}
	})
}

// TestCanRepeatTool: a service that starts asks the server which tools only
// read.
func TestCanRepeatTool(t *testing.T) {
	s := newStack(t, true)
	reads, writes := s.action(t, "ops/nightly", "online", "dropread", "", nil), s.action(t, "ops/nightly", "online", "drop", "", nil)
	if !s.svc.CanRepeat(t.Context(), reads) || s.svc.CanRepeat(t.Context(), writes) || s.mcp.Calls.Load() != 0 {
		t.Fatalf("only a tool that reads can repeat; %d calls", s.mcp.Calls.Load())
	}
	s = newStack(t, true)
	s.mcp.Close()
	reads = s.action(t, "ops/nightly", "online", "dropread", "", nil)
	if s.svc.CanRepeat(t.Context(), reads) {
		t.Fatal("a server that is off does not tell")
	}
	for range 2 {
		_, err := s.svc.RunAction(t.Context(), reads)
		if ae := actionError(t, err); ae.Final || !strings.Contains(ae.Text, "did not go out") {
			t.Fatalf("a call that did not go out: %+v", ae)
		}
	}
}

// TestRunActionLogin: exit 77 of a program is a missing login, with the text
// of the program.
func TestRunActionLogin(t *testing.T) {
	s := newStack(t, true)
	for action, text := range map[string]string{
		"login":      "Log in to shop.example.com in your browser, then run again.",
		"quietlogin": "Log in, then run again.",
	} {
		_, err := s.svc.RunAction(t.Context(), s.action(t, "ops/nightly", "tool", action, "", nil))
		if ae := actionError(t, err); !ae.Login || !ae.Final || ae.Text != text {
			t.Fatalf("%s: error %+v", action, ae)
		}
	}
	_, err := s.svc.RunAction(t.Context(), s.action(t, "ops/nightly", "tool", "exit", "", nil))
	if ae := actionError(t, err); ae.Login || ae.Final {
		t.Fatalf("exit 3: error %+v", ae)
	}
}

// TestRunActionStop: a program that stops early gets the time to clean up.
func TestRunActionStop(t *testing.T) {
	s := newStack(t, true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	file := func() string {
		b, _ := os.ReadFile(filepath.Join(filepath.Dir(s.bin), "tidy")) // the program makes it
		return string(b)
	}
	end := make(chan error, 1)
	c := s.action(t, "ops/nightly", "tool", "tidy", "", nil)
	go func() {
		_, err := s.svc.RunAction(ctx, c)
		end <- err
	}()
	waittest.Until(t, "the program to start", func() bool { return file() == "open\n" })
	cancel()
	if err := <-end; err == nil || file() != "open\nclosed\n" {
		t.Fatalf("err %v, file %q", err, file())
	}
}

func TestRecordsStep(t *testing.T) {
	const table = "seen"
	ago := func(d time.Duration) string { return time.Now().Add(-d).Format(time.RFC3339) }
	list := []any{
		map[string]any{"Id": "a", "n": 1.0}, map[string]any{"Id": "b", "n": 2.0}, map[string]any{"Id": "b", "n": 3.0}, map[string]any{"Id": 7.0, "n": 4.0},
	}
	for _, tc := range []struct {
		name, action string
		in           map[string]any
		have         string // the owner of the rows that exist
		out, note    string
		text         string // of the error
	}{
		{name: "new, known and double items", action: "keep_new", in: map[string]any{"items": list, "key": "Id"}, have: "ops/nightly",
			out: `{"count":2,"items":[{"Id":"b","n":2},{"Id":7,"n":4}],"total":4}`, note: "2 new of 4"},
		{name: "a row is new again after its time", action: "keep_new", in: map[string]any{"items": list[:1], "key": "Id", "again_after": "2h"}, have: "ops/nightly",
			out: `{"count":1,"items":[{"Id":"a","n":1}],"total":1}`, note: "1 new of 1"},
		{name: "a row is known before its time", action: "keep_new", in: map[string]any{"items": list[:1], "key": "Id", "again_after": "4h"}, have: "ops/nightly",
			out: `{"count":0,"items":[],"total":1}`, note: "0 new of 1"},
		{name: "plain items", action: "keep_new", in: map[string]any{"items": `["a", "x"]`}, have: "ops/nightly", out: `{"count":1,"items":["x"],"total":2}`, note: "1 new of 2"},
		{name: "no list", action: "keep_new", in: map[string]any{"items": "a, b"}, text: "items: "},
		{name: "no key column", action: "keep_new", in: map[string]any{"items": list}, text: "Set key"},
		{name: "an item with no key", action: "keep_new", in: map[string]any{"items": []any{list[0], map[string]any{"n": 1.0}}, "key": "Id"}, text: "the column Id has no value in item 2"},
		{name: "rows", action: "find", have: "ops/nightly", out: `{"count":2,"items":[{"Id":"c","n":3},{"Id":"a","n":1}]}`, note: "2 rows"},
		{name: "rows with a value", action: "find", in: map[string]any{"where": map[string]any{"Id": "a", "n": "1"}}, have: "ops/nightly", out: `{"count":1,"items":[{"Id":"a","n":1}]}`, note: "1 row"},
		{name: "rows since a time", action: "find", in: map[string]any{"since": "2h", "limit": 5.0}, have: "ops/nightly", out: `{"count":1,"items":[{"Id":"c","n":3}]}`, note: "1 row"},
		{name: "rows of the agent", action: "find", in: map[string]any{"owner": "ops", "limit": 1.0}, have: "ops", out: `{"count":1,"items":[{"Id":"c","n":3}]}`, note: "1 row"},
		{name: "rows of another agent", action: "find", in: map[string]any{"owner": "strict"}, have: "strict", text: "cannot read the records of strict"},
		{name: "an owner that is not there", action: "find", in: map[string]any{"owner": "nobody"}, text: "no job or agent nobody"},
		{name: "a row over the limit", action: "save", in: map[string]any{"key": "Id", "values": map[string]any{"Id": "a", "text": strings.Repeat("x", 40<<10)}}, text: "limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStack(t, false)
			in := map[string]any{"table": table}
			maps.Copy(in, tc.in)
			c := s.records(t, tc.action, in)
			if tc.have != "" {
				rows := []state.Row{{Key: "a", At: ago(3 * time.Hour), Value: json.RawMessage(`{"Id":"a","n":1}`)}, {Key: "c", At: ago(time.Hour), Value: json.RawMessage(`{"Id":"c","n":3}`)}}
				if _, err := s.rec.Put(t.Context(), state.Owner{ID: s.jobID(t, tc.have), WorkspaceID: s.ws.ID}, table, rows, state.ModeInsert); err != nil {
					t.Fatal(err)
				}
			}
			res, err := s.svc.RunAction(t.Context(), c)
			if tc.text != "" {
				if ae := actionError(t, err); !ae.Final || !strings.Contains(ae.Text, tc.text) {
					t.Fatalf("error %+v, want %q", ae, tc.text)
				}
				return
			}
			if err != nil || string(res.Output) != tc.out || res.Note != tc.note || len(s.sent) != 0 {
				t.Fatalf("output %s, note %q, err %v, %d events", res.Output, res.Note, err, len(s.sent))
			}
		})
	}
	t.Run("save a row, then replace it", func(t *testing.T) {
		s := newStack(t, false)
		own := state.Owner{ID: s.jobID(t, "ops/nightly"), WorkspaceID: s.ws.ID}
		for i, n := range []float64{1, 2} {
			values := map[string]any{"service": "api", "code": 500.0, "Count": n}
			c := s.records(t, "save", map[string]any{"table": table, "key": []any{"service", "code"}, "values": values})
			if res, err := s.svc.RunAction(t.Context(), c); err != nil || res.Output != nil || res.Note != "Saved" {
				t.Fatalf("result %+v, err %v", res, err)
			}
			rows, err := s.rec.Get(t.Context(), own, table, []string{"500 | api"})
			if err != nil || len(rows) != 1 || object(t, rows[0].Value)["Count"] != n || rows[0].At == "" {
				t.Fatalf("rows %+v, err %v", rows, err)
			}
			if len(s.sent) != i+1 || s.sent[i].Topic != "state.changed" {
				t.Fatalf("events %+v", s.sent)
			}
			if attrs, _ := s.sent[i].Attrs.(map[string]any); attrs["owner_id"] != own.ID || attrs["run_id"] != c.Run.ID {
				t.Fatalf("events %+v", s.sent)
			}
		}
	})
}

func TestRunActionNotify(t *testing.T) {
	s := newStack(t, false)
	for _, tc := range []struct {
		name  string
		in    map[string]any
		error string
	}{
		{name: "in the daily email", in: map[string]any{"title": 3, "text": "All *good*"}},
		{name: "now", in: map[string]any{"title": "Disk full", "urgent": "true"}},
		{name: "a long title", in: map[string]any{"title": strings.Repeat("x", 121)}, error: "more than 120 characters"},
		{name: "no title", in: map[string]any{"text": "Hi"}, error: "input.title: required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := s.items(t, alerts.KindJobNotice)
			c := s.action(t, "ops/nightly", job.NotifyConnector, "send", "", tc.in)
			c.Run.JobID = s.jobID(t, "ops/nightly")
			var first string
			for range 2 { // the second call is a restart
				res, err := s.svc.RunAction(t.Context(), c)
				if tc.error != "" {
					if ae := actionError(t, err); !ae.Final || !strings.Contains(ae.Text, tc.error) || s.items(t, alerts.KindJobNotice) != before {
						t.Fatalf("error %+v", ae)
					}
					continue
				}
				out := object(t, res.Output)
				ids, _ := out["ids"].([]any)
				if err != nil || out["sent"] != true || len(ids) != 1 || s.items(t, alerts.KindJobNotice) != before+1 {
					t.Fatalf("output %s, err %v, %d items", res.Output, err, s.items(t, alerts.KindJobNotice))
				}
				if first == "" {
					first = string(res.Output)
				}
				if string(res.Output) != first {
					t.Fatalf("the second call gave %s, want %s", res.Output, first)
				}
				var urgent bool
				if err := s.st.DB().QueryRow(`SELECT signals LIKE '%agent_urgent%' FROM inbox_items WHERE id = ?`, ids[0]).Scan(&urgent); err != nil {
					t.Fatal(err)
				}
				if urgent != (tc.name == "now") {
					t.Fatalf("urgent = %v", urgent)
				}
			}
			if !s.svc.CanRepeat(t.Context(), c) {
				t.Fatal("a notification can repeat")
			}
		})
	}
}

// TestRunActionApproval: only the call with an id opens the request, and the
// program runs one time, after the approval.
func TestRunActionApproval(t *testing.T) {
	ctx := t.Context()
	s := newStack(t, true)
	if err := s.ops.SetState(ctx, "online", "echo", manifest.OpAsk); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		connection, action string
		in                 map[string]any
		ran                func() int
		text               string // of the request
	}{
		{"tool", "ask", map[string]any{"text": "Hi"}, func() int { return s.ran(t) }, "Hi"},
		{"online", "echo", map[string]any{"text": strings.Repeat("Hi", 200), "auth": onlineToken}, func() int { return int(s.mcp.Calls.Load()) },
			"auth: ‹secret:ONLINE_TOKEN›\ntext: " + strings.Repeat("Hi", 200)},
	} {
		t.Run(tc.connection, func(t *testing.T) {
			testApproval(t, s, s.action(t, "ops/nightly", tc.connection, tc.action, "", tc.in), tc.ran, tc.text)
		})
	}
	t.Run("too long to read", func(t *testing.T) {
		_, err := s.svc.RunAction(ctx, s.action(t, "ops/nightly", "online", "echo", "", map[string]any{"text": strings.Repeat("x", 300<<10)}))
		if ae := actionError(t, err); !ae.Final || ae.Text != "The inputs are too long for an approval." {
			t.Fatalf("error %+v", ae)
		}
	})
	t.Run("no plan", func(t *testing.T) {
		s := newStack(t, false)
		c := s.action(t, "ops/nightly", "tool", "ask", "", map[string]any{"text": "Hi"})
		c.RequestID = "req_1"
		_, err := s.svc.RunAction(ctx, c)
		if ae := actionError(t, err); !ae.Final || !strings.Contains(ae.Text, "Trebi Pro") {
			t.Fatalf("error %+v", ae)
		}
	})
}

func TestRunActionSend(t *testing.T) {
	boom := errors.New("boom")
	for _, via := range []struct {
		connection, friend, stranger string
		more                         map[string]any
	}{
		{"chat", "friend", "stranger", map[string]any{"text": "Hi"}},
		{"email", "friend@x.com", "stranger@x.com", map[string]any{"text": "Hi", "subject": "Hello"}},
	} {
		call := func(t *testing.T, s *stack, jobName, to, timeout string, extra map[string]any) runs.ActionCall {
			in := map[string]any{"to": to}
			for _, m := range []map[string]any{via.more, extra} {
				for k, v := range m {
					in[k] = v
				}
			}
			return s.action(t, jobName, via.connection, "send", timeout, in)
		}
		t.Run(via.connection+" sent one time", func(t *testing.T) {
			s := newStack(t, true)
			c := call(t, s, "ops/nightly", via.friend, "", map[string]any{"attachments": []any{"report.txt"}})
			for range 2 { // the second call is a restart
				res, err := s.svc.RunAction(t.Context(), c)
				if err != nil {
					t.Fatal(err)
				}
				row := s.message(t)
				if out := object(t, res.Output); out["sent"] != true || out["held"] != false || out["outbox_id"] != row.ID || res.HeldID != "" {
					t.Fatalf("output %v", out)
				}
				if s.snd.sent != 1 || row.RunID != c.Run.ID {
					t.Fatalf("%d messages went out, row %+v", s.snd.sent, row)
				}
			}
			if !s.svc.CanRepeat(t.Context(), c) {
				t.Fatal("a send can repeat")
			}
		})
		t.Run(via.connection+" goes out on a later attempt", func(t *testing.T) {
			s := newStack(t, true)
			s.snd.errs = []error{boom}
			go func() { // the outbox worker
				for t.Context().Err() == nil {
					_ = s.ob.SendDue(t.Context(), time.Now().Add(2*time.Hour))
					time.Sleep(20 * time.Millisecond)
				}
			}()
			if _, err := s.svc.RunAction(t.Context(), call(t, s, "ops/nightly", via.friend, "", nil)); err != nil || s.message(t).Attempts == 0 {
				t.Fatalf("err %v, row %+v", err, s.message(t))
			}
		})
		t.Run(via.connection+" failed, then the next try", func(t *testing.T) {
			s := newStack(t, true)
			s.snd.errs = []error{outbox.Permanent{Err: boom}}
			c := call(t, s, "ops/nightly", via.friend, "", nil)
			_, err := s.svc.RunAction(t.Context(), c)
			if ae := actionError(t, err); ae.Final || ae.TimedOut || !strings.Contains(ae.Text, "boom") {
				t.Fatalf("error %+v", ae)
			}
			if _, err := s.svc.RunAction(t.Context(), c); err != nil || s.snd.sent != 1 || s.message(t).Status != outbox.StatusSent {
				t.Fatalf("next try: %v, %d sent", err, s.snd.sent)
			}
		})
		t.Run(via.connection+" held", func(t *testing.T) {
			s := newStack(t, true)
			c := call(t, s, "ops/nightly", via.stranger, "", nil)
			for range 2 {
				res, err := s.svc.RunAction(t.Context(), c)
				if err != nil {
					t.Fatal(err)
				}
				if out := object(t, res.Output); out["held"] != true || out["sent"] != false || out["inbox_id"] != res.HeldID || res.HeldID == out["outbox_id"] {
					t.Fatalf("output %v, held %q", out, res.HeldID)
				}
			}
			s.svc.StopAction(t.Context(), c)
			if row := s.message(t); row.Status != outbox.StatusPending || s.snd.sent != 0 || s.items(t, alerts.KindSendHeld) != 1 {
				t.Fatalf("row %+v", row)
			}
			if _, err := s.ob.Cancel(t.Context(), s.message(t).ID); err != nil {
				t.Fatal(err)
			}
			_, err := s.svc.RunAction(t.Context(), c)
			if ae := actionError(t, err); !ae.Final || s.snd.sent != 0 {
				t.Fatalf("a message that a person refused: %+v", ae)
			}
		})
		t.Run(via.connection+" refused", func(t *testing.T) {
			s := newStack(t, true)
			_, err := s.svc.RunAction(t.Context(), call(t, s, "strict/nightly", via.stranger, "", nil))
			if ae := actionError(t, err); !ae.Final || s.items(t, alerts.KindRecipientRefused) != 1 {
				t.Fatalf("error %+v", ae)
			}
		})
		t.Run(via.connection+" final errors", func(t *testing.T) {
			s := newStack(t, true)
			outside := call(t, s, "ops/nightly", via.friend, "", map[string]any{"attachments": []any{"../x"}})
			alone := call(t, s, "alone", via.friend, "", nil)
			granted := call(t, s, "ops/nightly", via.friend, "", nil)
			if _, err := s.st.DB().Exec(`UPDATE runs SET connectors_json = '[]', trigger_connector = ? WHERE id = ?`, via.connection, granted.Run.ID); err != nil {
				t.Fatal(err)
			}
			for text, c := range map[string]runs.ActionCall{"escapes": outside, "has no agent": alone, "no access": granted} {
				_, err := s.svc.RunAction(t.Context(), c)
				if ae := actionError(t, err); !ae.Final || !strings.Contains(ae.Text, text) {
					t.Fatalf("%s: error %+v", text, ae)
				}
			}
			if list, _, _ := s.ob.List(t.Context(), outbox.Filter{}); len(list) != 0 {
				t.Fatalf("messages %+v", list)
			}
		})
		t.Run(via.connection+" time limit, then the next try", func(t *testing.T) {
			s := newStack(t, true)
			s.snd.errs = []error{boom}
			c := call(t, s, "ops/nightly", via.friend, "200ms", nil)
			_, err := s.svc.RunAction(t.Context(), c)
			if ae := actionError(t, err); !ae.TimedOut || ae.Final || s.message(t).Status != outbox.StatusCanceled {
				t.Fatalf("error %+v, row %+v", ae, s.message(t))
			}
			c.AfterTimeout, c.Step.Timeout = true, ""
			if _, err := s.svc.RunAction(t.Context(), c); err != nil || s.message(t).Status != outbox.StatusSent {
				t.Fatalf("next try: %v", err)
			}
		})
		t.Run(via.connection+" canceled by a person", func(t *testing.T) {
			s := newStack(t, true)
			s.snd.errs = []error{boom}
			c := call(t, s, "ops/nightly", via.friend, "", nil)
			got := make(chan error, 1)
			go func() { _, err := s.svc.RunAction(t.Context(), c); got <- err }()
			waittest.Until(t, "the first attempt", func() bool {
				list, _, _ := s.ob.List(t.Context(), outbox.Filter{})
				return len(list) == 1 && list[0].Attempts == 1
			})
			if _, err := s.ob.Cancel(t.Context(), s.message(t).ID); err != nil {
				t.Fatal(err)
			}
			if ae := actionError(t, <-got); !ae.Final {
				t.Fatalf("error %+v", ae)
			}
			if _, err := s.svc.RunAction(t.Context(), c); !actionError(t, err).Final || s.snd.sent != 0 {
				t.Fatal("a canceled message went out")
			}
		})
		t.Run(via.connection+" needs a login", func(t *testing.T) {
			s := newStack(t, true)
			s.snd.errs = []error{outbox.Hold{Reason: outbox.HoldAuthRequired, Err: boom}}
			_, err := s.svc.RunAction(t.Context(), call(t, s, "ops/nightly", via.friend, "", nil))
			if ae := actionError(t, err); !ae.Final || !strings.Contains(ae.Text, "needs a login") || s.message(t).Status != outbox.StatusCanceled {
				t.Fatalf("error %+v, row %+v", ae, s.message(t))
			}
		})
		t.Run(via.connection+" stopped", func(t *testing.T) {
			s := newStack(t, true)
			s.snd.errs = []error{boom}
			c := call(t, s, "ops/nightly", via.friend, "", nil)
			ctx, stop := context.WithCancel(t.Context())
			got := make(chan error, 1)
			go func() { _, err := s.svc.RunAction(ctx, c); got <- err }()
			waittest.Until(t, "the first attempt", func() bool {
				list, _, _ := s.ob.List(t.Context(), outbox.Filter{})
				return len(list) == 1 && list[0].Attempts == 1
			})
			stop()
			if err := <-got; err == nil {
				t.Fatal("a stopped call gave no error")
			}
			s.svc.StopAction(t.Context(), c)
			if row := s.message(t); row.Status != outbox.StatusCanceled {
				t.Fatalf("row %+v", row)
			}
		})
	}
}

// testApproval does the call c before and after its approval. text is what the
// person reads.
func testApproval(t *testing.T, s *stack, c runs.ActionCall, ran func() int, text string) {
	t.Helper()
	ctx, id := t.Context(), "req_"+c.Run.ID
	open := func() int {
		list, _, err := s.req.List(ctx, requests.ListOpts{})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, r := range list {
			if r.RunID == c.Run.ID {
				n++
			}
		}
		return n
	}
	if res, err := s.svc.RunAction(ctx, c); err != nil || !res.NeedsApproval || open() != 0 {
		t.Fatalf("first call %+v, err %v, %d requests", res, err, open())
	}
	c.RequestID = id
	for range 2 {
		if res, err := s.svc.RunAction(ctx, c); err != nil || !res.NeedsApproval || open() != 1 {
			t.Fatalf("call with an id %+v, err %v, %d requests", res, err, open())
		}
	}
	r, err := s.req.Get(ctx, id)
	if err != nil || len(r.Forms) != 1 || r.Forms[0].Summary != text || r.Forms[0].Payload.Operation.Text != text {
		t.Fatalf("request %+v, err %v", r, err)
	}
	in := requests.AnswerIn{By: requests.ByUser, Via: requests.ViaUI, Forms: []requests.FormAnswerIn{{FormAnswer: requests.FormAnswer{Decision: requests.DecisionApprove}}}}
	if _, err := s.req.Answer(ctx, id, in, 0); err != nil {
		t.Fatal(err)
	}
	if n := ran(); n != 0 {
		t.Fatalf("the program ran %d times before the call", n)
	}
	c.RequestID = ""
	if res, err := s.svc.RunAction(ctx, c); err != nil || string(res.Output) == "" || res.NeedsApproval {
		t.Fatalf("call after the approval %+v, err %v", res, err)
	}
	if res, err := s.svc.RunAction(ctx, c); err != nil || !res.NeedsApproval || ran() != 1 {
		t.Fatalf("one approval gave %d runs, %+v, err %v", ran(), res, err)
	}
}

func newStack(t *testing.T, pro bool) *stack {
	t.Helper()
	ctx, dir := t.Context(), t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	s := &stack{st: st, snd: &sender{}, bin: filepath.Join(t.TempDir(), "tool"), mcp: mcptest.Start(t)}
	if err := secrets.Set("ONLINE_TOKEN", onlineToken); err != nil {
		t.Fatal(err)
	}
	write := func(path, text string, mode os.FileMode) {
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(text), mode)); err != nil { //nolint:gosec // test files
			t.Fatal(err)
		}
	}
	write(s.bin, toolScript, 0o755)
	root := t.TempDir()
	const agent = "---\nharness: fake\ncontacts: [\"chat:friend\", friend@x.com]\nkit:\n  connectors: [tool, chat, email, online]\n"
	write(filepath.Join(root, "TREBI.md"), "---\nharness: fake\n---\n\nHi.\n", 0o644)
	write(filepath.Join(root, "agents", "ops", "AGENT.md"), agent+"---\n\nRun.\n", 0o644)
	write(filepath.Join(root, "agents", "strict", "AGENT.md"), agent+"contacts_other: block\n---\n\nRun.\n", 0o644)
	write(filepath.Join(root, "agents", "ops", "nightly", "JOB.md"), "---\nharness: fake\n---\n\nGo.\n", 0o644)
	write(filepath.Join(root, "agents", "strict", "nightly", "JOB.md"), "---\nharness: fake\n---\n\nGo.\n", 0o644)
	write(filepath.Join(root, "jobs", "alone", "JOB.md"), "---\nharness: fake\n---\n\nGo.\n", 0o644)
	write(filepath.Join(root, "report.txt"), "report", 0o644)
	wss := workspaces.New(st)
	if s.ws, err = wss.Add(ctx, root, "acts"); err != nil {
		t.Fatal(err)
	}
	if err := wss.RebuildIndex(ctx, s.ws); err != nil {
		t.Fatal(err)
	}
	conn := connectors.New(st, wss, nil)
	conn.SetSecrets(secretsvc.New(st, secrets.HomeDir(), nil, nil))
	in := &manifest.InputSchema{Type: "object", Properties: map[string]manifest.InputField{
		"text": {Type: "string"}, "to": {Type: "array", Items: &manifest.InputField{Type: "string"}},
	}}
	op := func(name, output string, state manifest.OpState) manifest.Operation {
		return manifest.Operation{Name: name, Label: name, Default: state, Command: []string{s.bin, name}, Output: output, Input: in}
	}
	slow, read, mail := op("slow", "", manifest.OpOn), op("slowread", "", manifest.OpOn), op("mail", manifest.OutputJSON, manifest.OpOn)
	unknownRead := op("unknownread", "", manifest.OpOn)
	unknownRead.ReadOnly = true
	read.ReadOnly, mail.Command[1] = true, "echo"
	mail.Recipient = &manifest.Recipient{Fields: []string{"to"}, Kind: manifest.RecipientAddress}
	ask := op("ask", manifest.OutputJSON, manifest.OpAsk)
	ask.Command[1] = "echo"
	for name, edit := range map[string]func(*manifest.Manifest){
		"tool": func(m *manifest.Manifest) {
			m.Actions = &manifest.Actions{Operations: []manifest.Operation{
				op("object", manifest.OutputJSON, manifest.OpOn), op("list", manifest.OutputJSON, manifest.OpOn), op("rows", manifest.OutputCSV, manifest.OpOn),
				op("text", manifest.OutputText, manifest.OpOn), op("nothing", "", manifest.OpOn), op("big", "", manifest.OpOn), op("exit", "", manifest.OpOn),
				op("login", "", manifest.OpOn), op("quietlogin", "", manifest.OpOn), op("tidy", "", manifest.OpOn), op("unknown", "", manifest.OpOn), unknownRead,
				op("off", "", manifest.OpOff), op("echo", manifest.OutputJSON, manifest.OpOn), slow, read, mail, ask,
			}}
		},
		"chat": func(m *manifest.Manifest) {
			m.Events = &manifest.Events{Protocol: manifest.ProtocolConnector, Command: "sleep 30", Types: []manifest.EventType{{Type: manifest.EventMessage}}}
			m.Channel = &manifest.Channel{Features: []string{manifest.FeatureAttachmentsOut}}
		},
		"online": func(m *manifest.Manifest) {
			m.Setup = &manifest.Setup{Inputs: []manifest.Input{{Name: "TOKEN", Label: "Token", Secret: true, Default: "secret:ONLINE_TOKEN"}}}
			m.Actions = &manifest.Actions{MCP: &manifest.MCPAction{URL: s.mcp.URL, Headers: map[string]string{"Authorization": "Bearer ${TOKEN}"}}}
		},
	} {
		m := manifest.Manifest{Schema: manifest.SchemaID, Name: name, Title: strings.ToUpper(name), Description: "Test connector.", Version: "1.0.0"}
		edit(&m)
		if _, err := conn.Create(ctx, connectors.Connection{Type: name, Slug: name, From: connectors.FromInline, Manifest: &m}); err != nil {
			t.Fatal(err)
		}
	}
	fs := files.New(0)
	rs := runs.New(st, nil, fs)
	s.req = requests.NewService(st, rs, grant(pro), requests.NewReportStore(t.TempDir()), requests.Options{})
	s.rec = state.NewStore(st.DB(), state.Limits{}, nil, nil)
	s.al = alerts.New(st, alerts.Options{})
	s.ob = outbox.New(st)
	once := outbox.Policy{Base: time.Hour, Max: time.Hour, Attempts: 3}
	s.ob.Register(outbox.KindChannel, s.snd, once)
	s.ob.Register(outbox.KindEmail, s.snd, once)
	em := email.New(st).WithOutbox(s.ob)
	em.Configure(&email.Settings{Domain: "mail.example.com", FromName: "Trebi"}, nil)
	gate := alerts.NewSendGate(func() *workspaces.Service { return wss }, func() *alerts.Service { return s.al })
	ops := connectors.NewOperations(conn, rs, stepactions.NewAsker(func() *requests.Service { return s.req }), gate, s.ob)
	ops.Register(s.ob)
	s.ops = ops
	s.svc = stepactions.New(stepactions.Options{
		Runs: rs, Connectors: conn, Operations: ops, Channels: channels.New(st, s.ob, conn, conversations.New(st), gate),
		Email: em, Outbox: s.ob, Alerts: s.al, Files: fs, Workspaces: wss, State: s.rec,
		Emit: func(_ context.Context, ev store.BusEvent) { s.sent = append(s.sent, ev) },
	})
	return s
}

func actionError(t *testing.T, err error) *runs.ActionError {
	t.Helper()
	var ae *runs.ActionError
	if !errors.As(err, &ae) {
		t.Fatalf("error %v, want an ActionError", err)
	}
	return ae
}

func object(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("output %s: %v", b, err)
	}
	return out
}
