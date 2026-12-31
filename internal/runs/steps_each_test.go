package runs_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/trebi-ai/trebi/internal/requests"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/waittest"
)

// threeOrgs is a list of three items, and markStep is a step that writes the
// name of its item to the file ran.
const threeOrgs = `[{"org":"Acme","n":1},{"org":"Blue","n":2},{"org":"Core","n":3}]`

// TestEachStep: a loop runs its steps for each item in the order of the list,
// and gives the count and the state of each one.
func TestEachStep(t *testing.T) {
	const big = `head -c 700000 /dev/zero | tr '\0' x`
	for _, tc := range []struct {
		name  string
		list  string // threeOrgs when empty
		keys  string
		steps func(ran string) []string
		// ran is what the steps of the items wrote.
		ran          string
		done, failed float64
		items        []string
		status       runs.StepStatus
		end          runs.StepEnd
		text         string
		run          runs.Status
		log          string
		total        int
		before       string       // a step before the loop
		itemEnd      runs.StepEnd // of the last item
	}{
		{name: "all done", keys: `label: "{{ item.org }}"`,
			steps: func(ran string) []string {
				return []string{"id: work\n  run: echo {{ item.org }} >> " + ran + "; echo \"{\\\"n\\\":{{ item.n }}}\"\n  outputs: {n: {type: integer}}",
					"id: next\n  run: echo {{ steps.work.n }}{{ steps.new.items.count }} >> " + ran}
			},
			ran: "Acme 13 Blue 23 Core 33", done: 3,
			items:  []string{`Acme done {"next":{},"work":{"n":1}}`, `Blue done {"next":{},"work":{"n":2}}`, `Core done {"next":{},"work":{"n":3}}`},
			status: runs.StepOK, end: runs.StepEndExit, run: runs.StatusComplete, total: 3},
		{name: "one item failed and the loop goes on", keys: `label: "{{ item.org }}"`,
			steps: func(ran string) []string {
				return []string{markStep(ran, "test {{ item.n }} != 2"), "id: next\n  run: echo next >> " + ran}
			},
			ran: "Acme next Blue Core next", done: 2, failed: 1,
			items:  []string{`Acme done {"next":{},"work":{}}`, `Blue failed {"next":{},"work":{}}`, `Core done {"next":{},"work":{}}`},
			status: runs.StepFailed, end: runs.StepEndItems, text: "1 of 3 items failed", run: runs.StatusFailed, total: 3},
		{name: "one item failed and the loop stops", keys: "on_item_fail: stop",
			steps: func(ran string) []string { return []string{markStep(ran, "test {{ item.n }} != 2")} },
			ran:   "Acme Blue", done: 1, failed: 1, items: []string{`Item 1 done {"work":{}}`, `Item 2 failed {"work":{}}`},
			status: runs.StepFailed, end: runs.StepEndItems, text: "1 of 3 items failed", run: runs.StatusFailed, total: 3},
		{name: "a failed item and the run goes on", keys: "on_fail: continue",
			steps: func(ran string) []string { return []string{markStep(ran, "test {{ item.n }} != 2")} },
			ran:   "Acme Blue Core", done: 2, failed: 1, items: []string{`Item 1 done {"work":{}}`, `Item 2 failed {"work":{}}`, `Item 3 done {"work":{}}`},
			status: runs.StepFailed, end: runs.StepEndItems, text: "1 of 3 items failed", run: runs.StatusComplete, total: 3},
		{name: "a check leaves out an item",
			steps: func(ran string) []string {
				return []string{"id: look\n  match: item.n !== 2", markStep(ran, "true")}
			},
			ran: "Acme Core", done: 2, items: []string{`Item 1 done {"look":{},"work":{}}`, `Item 2 skipped {"look":{},"work":{}}`, `Item 3 done {"look":{},"work":{}}`},
			status: runs.StepOK, end: runs.StepEndExit, run: runs.StatusComplete, total: 3},
		{name: "always and failed read their item only",
			steps: func(ran string) []string {
				return []string{markStep(ran, "test {{ item.n }} != 1"), "id: help\n  if: failed()\n  run: echo help >> " + ran, "id: last\n  if: always()\n  run: echo last >> " + ran}
			},
			ran: "Acme help last Blue last Core last", done: 2, failed: 1,
			items:  []string{`Item 1 failed {"help":{},"last":{},"work":{}}`, `Item 2 done {"help":{},"last":{},"work":{}}`, `Item 3 done {"help":{},"last":{},"work":{}}`},
			status: runs.StepFailed, end: runs.StepEndItems, text: "1 of 3 items failed", run: runs.StatusFailed, total: 3},
		{name: "a step that fails and goes on, with a retry", list: `[{"org":"Acme"}]`,
			steps: func(ran string) []string {
				return []string{markStep(ran, "exit 1") + "\n  retry: {attempts: 2, delay: 10ms}\n  on_fail: continue", "id: next\n  if: steps.work.status == \"failed\"\n  run: echo next >> " + ran}
			},
			ran: "Acme Acme next", done: 1, items: []string{`Item 1 done {"next":{},"work":{}}`},
			status: runs.StepOK, end: runs.StepEndExit, run: runs.StatusComplete, total: 1},
		{name: "a step before the loop that failed", list: `[{"org":"Acme"}]`, before: "id: old\n    run: exit 3\n    on_fail: continue",
			steps: func(ran string) []string { return []string{markStep(ran, "sleep 9") + "\n  timeout: 200ms"} },
			ran:   "Acme", failed: 1, items: []string{`Item 1 failed {"work":{}}`},
			status: runs.StepFailed, end: runs.StepEndItems, text: "1 of 1 items failed", run: runs.StatusFailed, itemEnd: runs.StepEndTimeout, total: 1},
		{name: "an empty list", list: `[]`,
			steps:  func(ran string) []string { return []string{markStep(ran, "true")} },
			status: runs.StepOK, end: runs.StepEndExit, run: runs.StatusComplete},
		{name: "more items than max", keys: "max: 2",
			steps: func(ran string) []string { return []string{markStep(ran, "true")} },
			ran:   "Acme Blue", done: 2, items: []string{`Item 1 done {"work":{}}`, `Item 2 done {"work":{}}`},
			status: runs.StepOK, end: runs.StepEndExit, run: runs.StatusComplete, log: "The list has 3 items. This run took the first 2.", total: 3},
		{name: "plain values", list: `["Acme", 7]`,
			steps: func(ran string) []string { return []string{"id: work\n  run: echo {{ item }} >> " + ran} },
			ran:   "Acme 7", done: 2, items: []string{`Acme done {"work":{}}`, `7 done {"work":{}}`},
			status: runs.StepOK, end: runs.StepEndExit, run: runs.StatusComplete, total: 2},
		{name: "results over 1 MiB", list: `["a", "b"]`,
			steps: func(ran string) []string {
				return []string{"id: work\n  run: echo {{ item }} >> " + ran + "; printf '{\"text\":\"%s\"}' \"$(" + big + ")\"\n  outputs: {text: {type: string}}"}
			},
			ran: "a b", done: 2, items: []string{"a done null", "b done null"},
			status: runs.StepOK, end: runs.StepEndExit, run: runs.StatusComplete, log: "The results are over 1 MiB, so they have no outputs.", total: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ran := filepath.Join(t.TempDir(), "ran")
			if tc.list == "" {
				tc.list = threeOrgs
			}
			text := eachJob(tc.list, tc.keys, tc.steps(ran)...)
			if tc.before != "" {
				text = strings.Replace(text, "steps:\n", "steps:\n  - "+tc.before+"\n", 1)
			}
			svc, _, _ := stepsFixture(t, stepJobs{"demo": text})
			run := waitTerminal(t, svc, launchSteps(t, svc, "demo").ID)
			row := stepOne(t, svc, run.ID, "each")
			done, failed, items := eachResults(t, row)
			if run.Status != tc.run || row.Status != tc.status || row.EndReason != tc.end || row.Error != tc.text {
				t.Fatalf("run %s/%s, loop %s/%s %q", run.Status, run.EndReason, row.Status, row.EndReason, row.Error)
			}
			if done != tc.done || failed != tc.failed || !slices.Equal(items, tc.items) || row.ItemData.Total != tc.total {
				t.Fatalf("done %v, failed %v, total %d, items %q", done, failed, row.ItemData.Total, items)
			}
			if tc.itemEnd != "" && stepOne(t, svc, run.ID, fmt.Sprintf("each@%d", tc.total)).EndReason != tc.itemEnd {
				t.Fatalf("rows: %+v", stepRows(t, svc, run.ID))
			}
			b, _ := os.ReadFile(ran) // a missing file is no work
			if got := strings.Join(strings.Fields(string(b)), " "); got != tc.ran {
				t.Fatalf("the items did %q, want %q", got, tc.ran)
			}
			if tc.log != "" && stepFile(t, svc, run.ID, "each", true) != tc.log {
				t.Fatalf("log: %q", stepFile(t, svc, run.ID, "each", true))
			}
			if tc.run == runs.StatusComplete && stepFile(t, svc, run.ID, "after", false) != fmt.Sprintf("done %v", tc.done) {
				t.Fatalf("the step after the loop printed %q", stepFile(t, svc, run.ID, "after", false))
			}
		})
	}
}

// TestEachStepRestart: a restart goes on in the item where the run was. No
// step runs two times.
func TestEachStepRestart(t *testing.T) {
	const gate = `while [ ! -f gate ]; do sleep 0.02; done`
	for _, tc := range []struct {
		name  string
		steps func(ran string) []string
		// at is the step id whose row is the last one at the restart.
		at    string
		child bool // the child run ends before the next daemon
		ran   string
	}{
		{"while a command runs", func(ran string) []string {
			return []string{markStep(ran, "if test {{ item.n }} = 2; then cd "+filepath.Dir(ran)+"; "+gate+"; fi"), "id: next\n  run: echo next >> " + ran}
		}, "work@2", false, "Acme next Blue next Core next"},
		{"while a prompt runs", func(ran string) []string {
			return []string{markStep(ran, "true"), "id: next\n  if: item.n === 2\n  harness: claude\n  prompt: \"Look at {{ item.org }}.\"", "id: last\n  run: echo last >> " + ran}
		}, "next@2", true, "Acme last Blue last Core last"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			ran, open := filepath.Join(dir, "ran"), filepath.Join(dir, "gate")
			p := promptFixture(t, eachJob(threeOrgs, "", tc.steps(ran)...), fakeDone, agentwire.FakeDriver{Script: cliScript(open)})
			ctx := context.Background()
			run := launchPrompt(t, p)
			waittest.Until(t, "the step "+tc.at+" to run", func() bool {
				return slices.ContainsFunc(stepRows(t, p.svc, run.ID), func(r runs.RunStep) bool {
					return r.StepID == tc.at && (r.ChildRunID != "" || stepSession(t, p.st, run.ID, tc.at) != "")
				})
			})
			p.svc.DetachStepRuns(ctx)
			svc := p.restart(t)
			if tc.child {
				openGate(t, open)
				child := waitChildOf(t, svc, run.ID, tc.at)
				waittest.Until(t, "the child to end", func() bool {
					got, _ := svc.Get(ctx, child)
					return got != nil && got.Status.IsTerminal()
				})
			}
			svc.RecoverSteps(ctx)
			openGate(t, open)
			if done := waitTerminal(t, svc, run.ID); done.Status != runs.StatusComplete {
				t.Fatalf("run %s/%s: %+v", done.Status, done.EndReason, stepRows(t, svc, run.ID))
			}
			checkEachRun(t, svc, run.ID, ran, tc.ran)
		})
	}
}

// TestEachStepRestartBetween: a restart between two steps, and between two
// items, starts the next step and no other one.
func TestEachStepRestartBetween(t *testing.T) {
	for _, tc := range []struct{ name, drop string }{
		{"between two steps", `step_id IN ('next@2')`},
		{"before an item ends", `0`},
		{"between two items", `step_id IN ('next@3', 'work@3', 'each@3')`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ran := filepath.Join(t.TempDir(), "ran")
			jobs := stepJobs{"demo": eachJob(threeOrgs, "", markStep(ran, "true"), "id: next\n  run: echo next{{ item.n }} >> "+ran)}
			svc, st, host := stepsFixture(t, jobs)
			run := waitTerminal(t, svc, launchSteps(t, svc, "demo").ID)
			// Put the run back to the point of the restart: its rows are all that Trebi keeps.
			for _, q := range []string{
				`DELETE FROM run_steps WHERE run_id = ? AND (step_id = 'after' OR ` + tc.drop + `)`,
				`UPDATE run_steps SET status = 'running', end_reason = '', ended_at = NULL, outputs_json = NULL WHERE run_id = ? AND step_id = 'each'`,
				`UPDATE runs SET status = 'running', end_reason = NULL, ended_at = NULL WHERE id = ?`,
				`UPDATE run_turns SET status = 'running', end_reason = NULL, ended_at = NULL WHERE run_id = ?`,
			} {
				if _, err := st.DB().Exec(q, run.ID); err != nil {
					t.Fatal(err)
				}
			}
			want := map[string]string{"between two steps": "next2", "between two items": "Core next3"}[tc.name]
			item := map[string]string{"between two steps": "each@2", "before an item ends": "each@3"}[tc.name]
			if _, err := st.DB().Exec(`UPDATE run_steps SET status = 'running', end_reason = '', ended_at = NULL WHERE run_id = ? AND step_id = ?`, run.ID, item); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(ran); err != nil {
				t.Fatal(err)
			}
			svc2 := restartSteps(t, jobs, st, host)
			svc2.RecoverSteps(context.Background())
			waittest.Until(t, "the run to end", func() bool {
				got, err := svc2.Get(context.Background(), run.ID)
				return err == nil && got.Status == runs.StatusComplete
			})
			checkEachRun(t, svc2, run.ID, ran, want)
		})
	}
}

// TestEachStepKill: a stop ends the row of the step, of its item and of the
// loop, and stops the child run. No other item starts.
func TestEachStepKill(t *testing.T) {
	p := promptFixture(t, eachJob(threeOrgs, "", "id: look\n  harness: claude\n  prompt: Look."), fakeDone, agentwire.FakeDriver{Script: cliScript(filepath.Join(t.TempDir(), "go"))})
	run := launchPrompt(t, p)
	child := waitChildOf(t, p.svc, run.ID, "look@1")
	if err := p.svc.Kill(context.Background(), run.ID); err != nil {
		t.Fatal(err)
	}
	waitTerminal(t, p.svc, run.ID)
	if got := waitTerminal(t, p.svc, child); got.EndReason != runs.EndKill {
		t.Fatalf("child: %s/%s", got.Status, got.EndReason)
	}
	for _, id := range []string{"look@1", "each@1", "each"} {
		if row := stepOne(t, p.svc, run.ID, id); row.Status != runs.StepFailed || row.EndReason != runs.StepEndKill || row.EndedAt == nil {
			t.Fatalf("row %s: %+v", id, row)
		}
	}
	if rows := stepRows(t, p.svc, run.ID); len(rows) != 4 {
		t.Fatalf("rows: %+v", rows)
	}
}

// TestEachStepEvents: a loop over run.events gets the events of a batch, the
// one event of a run, or no event.
func TestEachStepEvents(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	text := strings.Replace(eachJob("[]", "", "id: work\n  run: echo {{ item.event_id }} {{ item.text }} >> "+ran), "steps.new.items", "run.events", 1)
	svc, st, _ := stepsFixture(t, stepJobs{"demo": text})
	for i, id := range []string{"ev_1", "ev_2"} {
		if _, err := st.DB().Exec(`INSERT INTO events (id, connector, received_at, trace_id, text) VALUES (?, 'mail', '2026-01-01T00:00:00Z', 't', ?)`, id, "text-"+id); err != nil {
			t.Fatal(err)
		}
		if _, err := st.DB().Exec(`INSERT INTO event_queue_batch (queue_id, event_id, vars_json, added_at) VALUES ('q1', ?, '{}', ?)`, id, i); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		trig *runs.TriggerCapture
		want string
		text string
	}{
		{"a batch", &runs.TriggerCapture{Connector: "mail", Batch: &runs.BatchCapture{Count: 2, EventIDs: []string{"ev_1", "ev_2"}, QueueID: "q1"}}, "ev_1 text-ev_1 ev_2 text-ev_2", ""},
		{"one event", &runs.TriggerCapture{Connector: "mail", EventID: "ev_2"}, "ev_2 text-ev_2", ""},
		{"no event", nil, "", ""},
		{"a batch that is gone", &runs.TriggerCapture{Connector: "mail", Batch: &runs.BatchCapture{Count: 1, QueueID: "q2"}}, "", "Trebi cannot read the list: the events that started the run are gone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Remove(ran) // the first run has no file
			run := launchSteps(t, svc, "demo", func(o *runs.LaunchOpts) { o.Trigger, o.BypassOverlap = tc.trig, true })
			waitTerminal(t, svc, run.ID)
			if row := stepOne(t, svc, run.ID, "each"); row.Error != tc.text || (row.Status == runs.StepOK) != (tc.text == "") {
				t.Fatalf("loop: %+v", row)
			}
			b, _ := os.ReadFile(ran) // a missing file is no item
			if got := strings.Join(strings.Fields(string(b)), " "); got != tc.want {
				t.Fatalf("items %q, want %q", got, tc.want)
			}
		})
	}
}

// TestEachStepLogin: a missing login stops the loop, because each next item
// needs the same one. The loop has the reason and the text of the login.
func TestEachStepLogin(t *testing.T) {
	for _, tc := range []struct{ name, more string }{{"the step stops its item", ""}, {"the step goes on when it fails", "\n  on_fail: continue"}} {
		t.Run(tc.name, func(t *testing.T) {
			act := &stepActions{do: func(context.Context, runs.ActionCall, int) (runs.ActionResult, error) {
				return runs.ActionResult{}, &runs.ActionError{Text: "Log in to shop.example.com.", Login: true, Final: true}
			}}
			p := promptFixture(t, eachJob(threeOrgs, "", "id: act\n  connection: chat\n  action: create\n  inputs: {title: item.org}"+tc.more), fakeDone, nil)
			p.wireActions(t, p.svc, act)
			run := waitTerminal(t, p.svc, launchPrompt(t, p, withChat).ID)
			row := stepOne(t, p.svc, run.ID, "each")
			if row.EndReason != runs.StepEndLogin || row.Error != "Log in to shop.example.com." || row.Outputs["failed"] != 1.0 || len(act.done()) != 1 {
				t.Fatalf("loop %+v, %d calls", row, len(act.done()))
			}
		})
	}
}

// TestEachStepApproval: each item asks for its own approval. A Reject fails
// its item only.
func TestEachStepApproval(t *testing.T) {
	act := &stepActions{ask: true, do: gives(`{}`)}
	p := promptFixture(t, eachJob(threeOrgs, "", "id: act\n  if: item.n < 3\n  connection: chat\n  action: create\n  inputs: {title: item.org}"), fakeDone, nil)
	req := p.wireActions(t, p.svc, act)
	run := launchPrompt(t, p, withChat)
	var ids []string
	for _, decision := range []requests.Decision{requests.DecisionReject, requests.DecisionApprove} {
		id := waitAsked(t, req, run.ID).ID
		ids = append(ids, id)
		views, err := p.svc.StepViews(context.Background(), run, 0)
		if err != nil || !views[1].Waiting || views[1].RequestID != id {
			t.Fatalf("the loop does not show the wait: %+v (%v)", views, err)
		}
		answerAs(t, req, id, requests.FormAnswer{Decision: decision})
	}
	waitTerminal(t, p.svc, run.ID)
	_, _, items := eachResults(t, stepOne(t, p.svc, run.ID, "each"))
	want := []string{`Item 1 failed {"act":{}}`, `Item 2 done {"act":{}}`, `Item 3 done {"act":{}}`}
	if !reflect.DeepEqual(items, want) || ids[0] == ids[1] {
		t.Fatalf("items %q, requests %v", items, ids)
	}
	if calls := act.done(); len(calls) != 1 || calls[0].Step.ID != "act@2" || calls[0].Input["title"] != "Blue" || calls[0].Item != "Item 2" {
		t.Fatalf("calls: %+v", calls)
	}
}

// TestRetryFromItems: a retry at a loop runs only the items that did not end
// well. A failed item goes on at its failed step.
func TestRetryFromItems(t *testing.T) {
	const list, other = `[{"org":"Acme","n":1},{"org":"Blue","n":2},{"org":"Core","n":3}]`, `[{"org":"Ajax","n":1},{"org":"Blue","n":2},{"org":"Core","n":3}]`
	for _, tc := range []struct {
		name  string
		work  string // what the second step does after its echo
		from  string
		stop  bool // a person stops the first run in item 2
		edit  func(text string) string
		first string
		want  string
		sum   string // of the new run
	}{
		{name: "the failed item", work: `test {{ item.n }} != 2 || test -f fixed`,
			first: "look1 Acme look2 Blue look3 Core", want: "Blue", sum: "3 done, 0 failed"},
		{name: "the items after a stop", work: `if test {{ item.n }} = 2; then while [ ! -f fixed ]; do sleep 0.02; done; fi`, stop: true,
			first: "look1 Acme look2 Blue", want: "Blue look3 Core", sum: "3 done, 0 failed"},
		{name: "an item with a new value", work: `test {{ item.n }} != 2 || test -f fixed`,
			edit:  func(text string) string { return strings.Replace(text, "steps.new.items", "steps.new.other", 1) },
			first: "look1 Acme look2 Blue look3 Core", want: "look1 Ajax Blue", sum: "3 done, 0 failed"},
		{name: "a loop with no failed item", work: "true", from: "each",
			first: "look1 Acme look2 Blue look3 Core", want: "look1 Acme look2 Blue look3 Core", sum: "3 done, 0 failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, ctx := t.TempDir(), context.Background()
			ran, fixed := filepath.Join(dir, "ran"), filepath.Join(dir, "fixed")
			text := eachJob(list+`,"other":`+other, `label: "{{ item.org }}"`,
				"id: look\n  run: echo look{{ item.n }} | tee -a "+ran, markStep(ran, strings.ReplaceAll(tc.work, "fixed", fixed)))
			jobs := stepJobs{"demo": strings.Replace(text, "{items: {type: list, required: true}}", "{items: {type: list}, other: {type: list}}", 1)}
			svc, _, _ := stepsFixture(t, jobs)
			did := func() string {
				b, err := os.ReadFile(ran)
				if err != nil {
					t.Fatal(err)
				}
				_ = os.Remove(ran) // the next run writes a new file
				return strings.Join(strings.Fields(string(b)), " ")
			}
			run := launchSteps(t, svc, "demo")
			if tc.stop {
				waittest.Until(t, "item 2 to work", func() bool {
					b, _ := os.ReadFile(ran) // no file yet
					return strings.Contains(string(b), "Blue")
				})
				if err := svc.Kill(ctx, run.ID); err != nil {
					t.Fatal(err)
				}
			}
			prev := waitTerminal(t, svc, run.ID)
			if got := did(); got != tc.first {
				t.Fatalf("the first run did %q, want %q", got, tc.first)
			}
			openGate(t, fixed)
			if tc.edit != nil {
				jobs["demo"] = tc.edit(jobs["demo"])
			}
			next, err := svc.RetryFrom(ctx, prev, tc.from, retryBase(t))
			if err != nil {
				t.Fatal(err)
			}
			done := waitTerminal(t, svc, next.ID)
			if got := did(); got != tc.want || done.Status != runs.StatusComplete || done.FromStep != "each" {
				t.Fatalf("the retry did %q, want %q: %s from %q", got, tc.want, done.Status, done.FromStep)
			}
			views, err := svc.StepViews(ctx, done, 0)
			if err != nil || views[1].Summary != tc.sum || len(views[1].Items) != 3 || views[1].Items[2].Name != "Core" || views[1].Items[2].Status != runs.StepOK {
				t.Fatalf("view %+v, %v", views[1], err)
			}
		})
	}
}

// TestRetryOfRetryItems: the second retry keeps the item of the first run,
// with its printed output. A step of a loop is no start.
func TestRetryOfRetryItems(t *testing.T) {
	ctx, fixed := context.Background(), filepath.Join(t.TempDir(), "fixed")
	svc, _, _ := stepsFixture(t, stepJobs{"demo": eachJob(`[{"n":1},{"n":2}]`, "", "id: work\n  run: echo work{{ item.n }}; test {{ item.n }} != 2 || test -f "+fixed)})
	run := waitTerminal(t, svc, launchSteps(t, svc, "demo").ID)
	if s := run.Steps; s.FailedStep != "each" || s.Items != 2 || s.ItemsFailed != 1 || s.Item != 0 {
		t.Fatalf("summary: %+v", s)
	}
	for i := range 2 {
		if i == 1 {
			openGate(t, fixed)
		}
		next, err := svc.RetryFrom(ctx, run, "", retryBase(t))
		if err != nil {
			t.Fatal(err)
		}
		run = waitTerminal(t, svc, next.ID)
	}
	views, err := svc.StepViews(ctx, run, 1)
	if err != nil || run.Status != runs.StatusComplete || len(views) != 1 || views[0].Status != runs.StepCopied || views[0].Tries[0].Stdout != "work1\n" {
		t.Fatalf("run %s, view %+v, %v", run.Status, views, err)
	}
	for _, id := range []string{"work", "work@2"} {
		if _, err := svc.RetryFrom(ctx, run, id, retryBase(t)); !errors.Is(err, runs.ErrStepInLoop) || !strings.Contains(err.Error(), "Start at the loop step each.") {
			t.Fatalf("a retry from %s: %v", id, err)
		}
	}
}

// eachJob is a job with a step that gives list, a loop with the extra keys
// and steps, and a step after it that prints how many items were done.
func eachJob(list, keys string, steps ...string) string {
	return stepText(
		"id: new\n    run: |\n      echo '{\"items\":"+list+"}'\n    outputs: {items: {type: list, required: true}}",
		"id: each\n    for_each: steps.new.items"+strings.ReplaceAll("\n"+keys, "\n", "\n    ")+
			"\n    steps:\n      - "+strings.ReplaceAll(strings.Join(steps, "\n- "), "\n", "\n      "),
		"id: after\n    run: echo done {{ steps.each.done }}")
}

func markStep(ran, more string) string {
	return "id: work\n  run: echo {{ item.org }} >> " + ran + "; " + more
}

// eachResults gives the outputs of the row of the loop, with one line for
// each item: its name, its state and the outputs of its steps.
func eachResults(t *testing.T, row runs.RunStep) (done, failed any, items []string) {
	t.Helper()
	list, _ := row.Outputs["results"].([]any)
	for _, v := range list {
		res := v.(map[string]any)
		b, err := json.Marshal(res["outputs"])
		if err != nil {
			t.Fatal(err)
		}
		items = append(items, fmt.Sprintf("%s %s %s", res["name"], res["state"], b))
	}
	return row.Outputs["done"], row.Outputs["failed"], items
}

// openGate makes the file that the steps wait for.
func openGate(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// checkEachRun checks what the items of a run did, that each row has one try,
// and that the three items are done.
func checkEachRun(t *testing.T, svc *runs.Service, runID, ran, want string) {
	t.Helper()
	b, _ := os.ReadFile(ran) // a missing file is no work
	if got := strings.Join(strings.Fields(string(b)), " "); got != want {
		t.Fatalf("the items did %q, want %q", got, want)
	}
	rows := stepRows(t, svc, runID)
	for _, row := range rows {
		if row.Try != 1 || row.Status == runs.StepRunning || row.Status == runs.StepFailed {
			t.Fatalf("row: %+v", row)
		}
	}
	if done, failed, _ := eachResults(t, stepOne(t, svc, runID, "each")); done != 3.0 || failed != 0.0 {
		t.Fatalf("done %v, failed %v", done, failed)
	}
}

// waitChildOf waits for the child run of the step stepID.
func waitChildOf(t *testing.T, svc *runs.Service, runID, stepID string) string {
	t.Helper()
	var child string
	waittest.Until(t, "the child of "+stepID, func() bool {
		for _, r := range stepRows(t, svc, runID) {
			if r.StepID == stepID {
				child = r.ChildRunID
			}
		}
		return child != ""
	})
	return child
}
