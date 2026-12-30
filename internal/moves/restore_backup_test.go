package moves

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/schedule"
	"github.com/trebi-ai/trebi/internal/state"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/workspaces"
)

// machine is a machine with one workspace, in its own home.
type machine struct {
	t    testing.TB
	st   *store.Store
	ws   *workspaces.Service
	home string
	root string // the folder with the workspace folders
	dir  string // the workspace folder
}

const wsID = "ws_1"

// use makes this machine the one that the process runs as.
func (m *machine) use() { home.SetBase(m.home) }

func (m *machine) exec(qs ...string) {
	m.t.Helper()
	for _, q := range qs {
		if _, err := m.st.DB().Exec(q); err != nil {
			m.t.Fatalf("%s: %v", q, err)
		}
	}
}

func (m *machine) write(dir string, in map[string]string) {
	m.t.Helper()
	for name, body := range in {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o700), os.WriteFile(p, []byte(body), 0o600)); err != nil {
			m.t.Fatal(err)
		}
	}
}

func (m *machine) put(owner, key, value string) {
	m.t.Helper()
	if _, err := state.NewStore(m.st.DB(), state.Limits{}, nil, nil).Put(context.Background(), state.Owner{ID: owner, WorkspaceID: wsID}, "notes", []state.Row{{Key: key, Value: []byte(value)}}, state.ModeUpsert); err != nil {
		m.t.Fatal(err)
	}
}

// records writes the records of an app: one change for each value.
func (m *machine) records(id string, values ...string) {
	m.t.Helper()
	p := filepath.Join(home.AppDataDir(id), "app.db")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		m.t.Fatal(err)
	}
	db, err := sql.Open("sqlite", p)
	if err != nil {
		m.t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS _trebi_changes (seq INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT)`); err != nil {
		m.t.Fatal(err)
	}
	for _, v := range values {
		if _, err := db.Exec(`INSERT INTO _trebi_changes (id) VALUES (?)`, v); err != nil {
			m.t.Fatal(err)
		}
	}
}

// day1 is the state of the workspace on the day of the backup.
func (m *machine) day1() {
	m.t.Helper()
	m.write(m.dir, map[string]string{
		"agents/bob/AGENT.md": "---\nid: ag_bob\nname: bob\n---\nday 1\n", "agents/bob/jobs/sum/JOB.md": "---\nid: jb_0000000001\nname: sum\n---\nday 1\n",
		"agents/eve/AGENT.md": "---\nid: ag_eve\nname: eve\n---\nday 1\n",
		"notes.txt":           "day 1", "gone.txt": "day 1", "node_modules/a.js": "made", "big/data.bin": "left out",
	})
	m.write(m.home, map[string]string{"logs/runs/r1.log": "day 1"})
	m.records("art_1", "a", "b")
	m.exec(`INSERT INTO workspaces (id, name, handle, path, created_at, updated_at) VALUES ('ws_1', 'Sling', 'sling', '`+m.dir+`', 't', 't')`,
		`INSERT INTO workspaces (id, name, handle, path, created_at, updated_at) VALUES ('ws_2', 'Other', 'other', '/other', 't', 't')`,
		`INSERT INTO job_index (id, workspace_id, name, path, kind, updated_at) VALUES ('ag_bob', 'ws_1', 'bob', '`+m.dir+`/agents/bob/AGENT.md', 'agent', 't'),
			('jb_0000000001', 'ws_1', 'sum', '`+m.dir+`/agents/bob/jobs/sum/JOB.md', 'job', 't'), ('ag_eve', 'ws_1', 'eve', '`+m.dir+`/agents/eve/AGENT.md', 'agent', 't')`,
		`INSERT INTO events (id, connector, received_at, trace_id) VALUES ('ev_1', 'c', 't', 'r1')`,
		`INSERT INTO runs (id, workspace_id, job_id, status, trace_id, started_at, updated_at, trigger_event_id) VALUES ('r1', 'ws_1', 'jb_0000000001', 'complete', 'r1', 't', 't', 'ev_1'),
			('r9', 'ws_2', 'jb_9', 'complete', 'r9', 't', 't', 'ev_1')`,
		`INSERT INTO artifacts (id, workspace_id, owner_kind, name, title, kind, latest_version, created_at, updated_at) VALUES ('art_1', 'ws_1', 'assistant', 'notes', 'Notes', 'app', 1, 't', 't')`,
		`INSERT INTO apps (artifact_id, workspace_id, name, version, rev, manifest_json, created_at, updated_at) VALUES ('art_1', 'ws_1', 'notes', 1, 1, '{"data":{"database":"app.db"}}', 't', 't')`,
		`INSERT INTO artifact_shares (artifact_id, follow, data_mode, state, created_at, updated_at) VALUES ('art_1', 'latest', 'none', 'live', 't', 't')`,
		`INSERT INTO cloud_hooks (id, workspace_id, label, url, created_at) VALUES ('wh_1', 'ws_1', 'a', 'u', 't')`,
		`INSERT INTO journal (seq, id, workspace_id, family_id, kind, text, at) VALUES (1, 'jo_1', 'ws_1', 'ag_bob', 'note', 'apricot', 't')`,
		`INSERT INTO journal_fts (rowid, text) VALUES (1, 'apricot')`,
		`INSERT INTO backup_left_out (workspace_id, path) VALUES ('ws_1', 'big')`)
	m.put("ag_bob", "color", `{"v":"blue"}`)
	m.put("ag_eve", "color", `{"v":"blue"}`)
}

// day2 is the state that a restore replaces.
func (m *machine) day2() {
	m.t.Helper()
	if err := os.Remove(filepath.Join(m.dir, "gone.txt")); err != nil {
		m.t.Fatal(err)
	}
	m.write(m.dir, map[string]string{
		"agents/bob/AGENT.md": "---\nid: ag_bob\nname: bob\n---\nday 2\n", "agents/bob/new.txt": "day 2", "agents/eve/AGENT.md": "---\nid: ag_eve\nname: eve\n---\nday 2\n",
		"notes.txt": "day 2", "new.txt": "day 2", "big/more.bin": "left out", "node_modules/b.js": "made", ".git/HEAD": "day 2",
	})
	if err := os.Remove(filepath.Join(m.home, "logs", "runs", "r1.log")); err != nil {
		m.t.Fatal(err)
	}
	m.records("art_1", "c")
	m.exec(`INSERT INTO runs (id, workspace_id, job_id, status, trace_id, started_at, updated_at) VALUES ('r2', 'ws_1', 'jb_0000000001', 'complete', 'r2', 't', 't')`,
		`DELETE FROM runs WHERE id = 'r1'`,
		`INSERT INTO artifacts (id, workspace_id, owner_kind, name, title, kind, latest_version, created_at, updated_at) VALUES ('art_2', 'ws_1', 'assistant', 'later', 'Later', 'page', 1, 't', 't')`,
		`INSERT INTO artifact_shares (artifact_id, follow, data_mode, state, created_at, updated_at) VALUES ('art_2', 'latest', 'none', 'live', 't', 't')`,
		`INSERT INTO cloud_hooks (id, workspace_id, label, url, created_at) VALUES ('wh_2', 'ws_1', 'b', 'u', 't')`,
		`INSERT INTO journal (seq, id, workspace_id, family_id, kind, text, at) VALUES (2, 'jo_2', 'ws_1', 'ag_bob', 'note', 'banana', 't')`,
		`INSERT INTO journal_fts (rowid, text) VALUES (2, 'banana')`)
	m.put("ag_bob", "color", `{"v":"red"}`)
	m.put("ag_bob", "size", `{"v":"big"}`)
	m.put("ag_eve", "color", `{"v":"red"}`)
}

// backup gives the archive of the workspace as it is.
func (m *machine) backup() []byte {
	m.t.Helper()
	var buf bytes.Buffer
	if _, err := PackBackup(context.Background(), m.st, &buf, PackOptions{WorkspaceID: wsID, SnapshotID: "s1", LeftOut: []string{"big"}}); err != nil {
		m.t.Fatal(err)
	}
	return buf.Bytes()
}

func (m *machine) restore(archive []byte, o RestoreOptions) (*ImportResult, error) {
	m.t.Helper()
	ctx := context.Background()
	o.WorkspaceID, o.OpID, o.Snapshot, o.Schedules = wsID, "op_1", "s1", schedule.New(m.st)
	r, err := BeginRestore(ctx, m.st, m.ws, o)
	if err != nil {
		return nil, err
	}
	if err := r.Stage(ctx, bytes.NewReader(archive)); err != nil {
		return nil, err
	}
	return r.Apply(ctx)
}

// all gives the files, the secrets and the rows of the machine.
func (m *machine) all() map[string]string {
	m.t.Helper()
	out := map[string]string{}
	for name, dir := range map[string]string{"root": m.root, "home": m.home} {
		for p, b := range files(m.t, dir) {
			out[name+"/"+p] = b
		}
	}
	for _, sp := range append([]tableSpec{{name: "workspaces"}, {name: "artifact_shares"}, {name: "backup_left_out"}}, tables...) {
		out["table/"+sp.name] = m.rows(`SELECT * FROM ` + sp.name + ` ORDER BY 1, 2`)
	}
	return out
}

func (m *machine) rows(q string, args ...any) string {
	m.t.Helper()
	rows, err := m.st.DB().Query(q, args...)
	if err != nil {
		m.t.Fatalf("%s: %v", q, err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		m.t.Fatal(err)
	}
	var out []string
	for rows.Next() {
		vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			m.t.Fatal(err)
		}
		out = append(out, strings.TrimSuffix(fmt.Sprintln(vals...), "\n"))
	}
	if err := rows.Err(); err != nil {
		m.t.Fatal(err)
	}
	return strings.Join(out, "|")
}

// found gives the keys of the state and the journal that hold a word.
func (m *machine) found(word string) string {
	m.t.Helper()
	return m.rows(`SELECT r.owner_id FROM state_fts JOIN state_rows r ON r.rowid = state_fts.rowid WHERE state_fts MATCH ? ORDER BY 1`, word) + "/" +
		m.rows(`SELECT j.id FROM journal_fts JOIN journal j ON j.seq = journal_fts.rowid WHERE journal_fts MATCH ? ORDER BY 1`, word)
}

// checkDay1 checks a workspace that a restore put back over day2.
func (m *machine) checkDay1(t *testing.T) {
	t.Helper()
	got := files(t, m.root)
	want := map[string]string{
		"sling/agents/bob/AGENT.md": "---\nid: ag_bob\nname: bob\n---\nday 1\n", "sling/agents/bob/jobs/sum/JOB.md": "---\nid: jb_0000000001\nname: sum\n---\nday 1\n",
		"sling/agents/eve/AGENT.md": "---\nid: ag_eve\nname: eve\n---\nday 1\n", "sling/notes.txt": "day 1", "sling/gone.txt": "day 1",
		"sling/node_modules/a.js": "made", "sling/node_modules/b.js": "made", "sling/big/data.bin": "left out", "sling/big/more.bin": "left out",
	}
	same(t, got, want)
	for q, want := range map[string]string{
		`SELECT id FROM runs ORDER BY id`:                                          "r1|r9",
		`SELECT id FROM events`:                                                    "ev_1",
		`SELECT artifact_id FROM artifact_shares`:                                  "art_1",
		`SELECT id FROM cloud_hooks ORDER BY id`:                                   "wh_1|wh_2",
		`SELECT name, path, archived_at IS NULL FROM workspaces WHERE id = 'ws_1'`: "Sling " + m.dir + " 1",
		`SELECT owner_id, key, value FROM state_rows ORDER BY 1, 2`:                `ag_bob color {"v":"blue"}|ag_eve color {"v":"blue"}`,
		`SELECT id FROM journal`:                                                   "jo_1",
		`SELECT COUNT(*) FROM backup_restores WHERE ended_at = ''`:                 "0",
	} {
		if got := m.rows(q); got != want {
			t.Errorf("%s: %s, want %s", q, got, want)
		}
	}
	if blue, red, fruit := m.found("blue"), m.found("red"), m.found("apricot OR banana"); blue != "ag_bob|ag_eve/" || red != "/" || fruit != "/jo_1" {
		t.Errorf("the search finds %s, %s, %s", blue, red, fruit)
	}
	if b := files(t, m.home)["logs/runs/r1.log"]; b != "day 1" {
		t.Errorf("the log of the run: %q", b)
	}
	db, err := sql.Open("sqlite", filepath.Join(home.AppDataDir("art_1"), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM _trebi_changes`).Scan(&n); err != nil || n != 2 {
		t.Errorf("the app has %d changes (err %v), want 2", n, err)
	}
	m.noLeftovers(t)
}

// noLeftovers checks that no folder of a restore stays.
func (m *machine) noLeftovers(t *testing.T) {
	t.Helper()
	for _, dir := range []string{m.root, m.home} {
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err == nil && (strings.Contains(d.Name(), ".trebi-") || strings.HasPrefix(d.Name(), "restore-")) {
				t.Errorf("%s stays", p)
			}
			return err
		})
	}
}

func TestRestoreReplaces(t *testing.T) {
	m := newMachine(t)
	m.day1()
	archive := m.backup()
	m.day2()
	if _, err := m.restore(archive, RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	m.checkDay1(t)
	// The same day again.
	m.write(m.dir, map[string]string{"notes.txt": "day 3"})
	if _, err := m.restore(archive, RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	m.checkDay1(t)
}

// TestRestoreFaultLeavesWorkspace: a fault or a stop of Trebi at each step of
// the change leaves the machine as it was. After the commit, the new state stays.
func TestRestoreFaultLeavesWorkspace(t *testing.T) {
	m := newMachine(t)
	m.day1()
	archive := m.backup()
	m.day2()
	before := m.all()
	var steps []string
	probe := func(at int, fail func() error) func(string) error {
		n := 0
		return func(step string) error {
			if n++; n-1 != at {
				return nil
			}
			steps = append(steps, step)
			return fail()
		}
	}
	for at := 0; ; at++ {
		count := len(steps)
		if _, err := m.restore(archive, RestoreOptions{Fail: probe(at, func() error {
			if steps[len(steps)-1] == "done" {
				return nil
			}
			return errors.New("fault")
		})}); err == nil {
			if len(steps) == count || steps[count] != "done" {
				t.Fatalf("the fault %d (%v) gives no error", at, steps)
			}
			break
		}
		same(t, m.all(), before)
		m.noLeftovers(t)

		done := make(chan struct{})
		go func() { // ends in the middle of the restore, as the process does
			defer close(done)
			_, _ = m.restore(archive, RestoreOptions{Fail: probe(at, func() error { runtime.Goexit(); return nil })})
		}()
		<-done
		cut, err := RecoverRestores(context.Background(), m.st)
		if err != nil || len(cut) != 1 || cut[0].Done || cut[0].WorkspaceID != wsID || cut[0].OpID != "op_1" {
			t.Fatalf("%s: the recovery gives %+v (err %v)", steps[len(steps)-1], cut, err)
		}
		same(t, m.all(), before)
		m.noLeftovers(t)
		if t.Failed() {
			t.Fatalf("at the step %s", steps[len(steps)-1])
		}
	}
	for _, want := range []string{"stage", "staged", "swap", "renamed", "rows", "commit"} {
		if !slices.Contains(steps, want) {
			t.Errorf("no fault at the step %s: %v", want, steps)
		}
	}
	m.checkDay1(t) // of the last pass, with no fault before the end
}

// TestRestoreCrashAfterCommit: the rows are in, so the next start keeps the new state.
func TestRestoreCrashAfterCommit(t *testing.T) {
	m := newMachine(t)
	m.day1()
	archive := m.backup()
	m.day2()
	done := make(chan struct{})
	go func() { // ends in the middle of the restore, as the process does
		defer close(done)
		_, _ = m.restore(archive, RestoreOptions{Fail: func(step string) error {
			if step == "done" {
				runtime.Goexit()
			}
			return nil
		}})
	}()
	<-done
	if busy, err := Restoring(context.Background(), m.st, wsID); err != nil || !busy {
		t.Fatalf("the restore ended (err %v)", err)
	}
	cut, err := RecoverRestores(context.Background(), m.st)
	if err != nil || len(cut) != 1 || !cut[0].Done {
		t.Fatalf("the recovery gives %+v (err %v)", cut, err)
	}
	m.checkDay1(t)
}

// TestEveryTableHasARestoreRule fails when a moved table has no rule for a
// restore from a backup. Give it SQL that ends the work that waits in its
// rows, or keep with the reason.
func TestEveryTableHasARestoreRule(t *testing.T) {
	for _, sp := range tables {
		if sp.restore == "" || sp.restore == keep {
			t.Errorf("table %s has no restore rule", sp.name)
		}
	}
}

// TestRestoreEndsWaitingWork: no row of a backup starts a run or sends a
// message. A move of the same workspace keeps the work that waits.
func TestRestoreEndsWaitingWork(t *testing.T) {
	m := newMachine(t)
	m.day1()
	const past, future = "2026-01-01T00:00:00Z", "2126-01-01T00:00:00.000000000Z"
	m.exec(`INSERT INTO runs (id, workspace_id, job_id, status, trace_id, started_at, updated_at) VALUES ('r_live', 'ws_1', 'jb_0000000001', 'running', 'x', 't', 't'), ('r_park', 'ws_1', 'jb_0000000001', 'parked', 'x', 't', 't')`,
		`INSERT INTO run_turns (run_id, n, reason, status, started_at) VALUES ('r_live', 1, 'manual', 'running', 't')`,
		`INSERT INTO run_steps (run_id, step_id, try, idx, type, status, started_at, waiting) VALUES ('r_live', 'a', 1, 0, 'ask', 'running', 't', 1), ('r_live', 'b', 1, 0, 'run', 'ok', 't', 0)`,
		`INSERT INTO approvals (id, run_id, status, created_at) VALUES ('ap_1', 'r_live', 'pending', 't')`,
		`INSERT INTO schedules (workspace_id, job_id, idx, spec, next_due_at, updated_at) VALUES ('ws_1', 'jb_0000000001', 0, '0 8 * * *', '`+past+`', 't'), ('ws_1', 'jb_0000000001', 1, '0 8 * * *', '', 't'), ('ws_1', 'jb_0000000001', 2, '0 8 * * *', NULL, 't')`,
		`INSERT INTO event_queue (id, connector, workspace_id, job_id, status, next_attempt_at, created_at, updated_at) VALUES ('q1', 'c', 'ws_1', 'j', 'pending', 't', 't', 't'), ('q2', 'c', 'ws_1', 'j', 'claimed', 't', 't', 't'), ('q3', 'c', 'ws_1', 'j', 'blocked', 't', 't', 't'), ('q4', 'c', 'ws_1', 'j', 'dead', 't', 't', 't')`,
		`INSERT INTO outbox (id, kind, purpose, workspace_id, status, hold_reason, created_at) VALUES ('o1', 'channel', 'send', 'ws_1', 'pending', '', 't'), ('o2', 'channel', 'send', 'ws_1', 'sending', '', 't'), ('o3', 'channel', 'send', 'ws_1', 'pending', 'held', 't'), ('o4', 'channel', 'send', 'ws_1', 'failed', '', 't')`,
		`INSERT INTO route_choices (workspace_id, connection, conversation_key, status, method, first_event_id, created_at, updated_at) VALUES ('ws_1', 'c', '1', 'deciding', 'ai', 'e', 't', 't'), ('ws_1', 'c', '2', 'waiting', 'ai', 'e', 't', 't'), ('ws_1', 'c', '3', 'chosen', 'ai', 'e', 't', 't')`,
		`INSERT INTO requests (id, run_id, workspace_id, job_id, kind, title, status, delivery_state, actions_state, created_at, updated_at) VALUES ('rq1', 'r_park', 'ws_1', 'j', 'form', 'T', 'pending', 'none', '', 't', 't'), ('rq2', 'r_park', 'ws_1', 'j', 'form', 'T', 'answered', 'claimed', 'running', 't', 't')`,
		`INSERT INTO chains (trace_id, workspace_id, root_kind, status, max_hops, max_turns, created_at, updated_at) VALUES ('c1', 'ws_1', 'agent', 'open', 1, 1, 't', 't'), ('c2', 'ws_1', 'agent', 'held', 1, 1, 't', 't')`,
		`INSERT INTO chain_hops (id, trace_id, workspace_id, kind, status, depth, path_json, from_kind, delivery_state, text, created_at, updated_at) VALUES ('h1', 'c1', 'ws_1', 'ask', 'held', 1, '[]', 'agent', 'none', 'x', 't', 't'), ('h2', 'c1', 'ws_1', 'ask', 'running', 1, '[]', 'agent', 'none', 'x', 't', 't'), ('h3', 'c1', 'ws_1', 'reply', 'done', 1, '[]', 'agent', 'claimed', 'x', 't', 't')`,
		`INSERT INTO tool_asks (id, run_id, workspace_id, tool, ask_case, status, delivery_state, created_at) VALUES ('ta1', 'r_park', 'ws_1', 'jq', 'x', 'open', 'none', 't'), ('ta2', 'r_park', 'ws_1', 'jq', 'x', 'added', 'none', 't'), ('ta3', 'r_park', 'ws_1', 'jq', 'x', 'added', 'delivered', 't')`,
		`INSERT INTO follow_ups (id, workspace_id, agent_id, text, due_at, timezone, source_kind, created_at, updated_at) VALUES ('f1', 'ws_1', 'ag_bob', 'x', '`+past+`', 'UTC', 'cli', 't', 't'), ('f2', 'ws_1', 'ag_bob', 'x', '`+future+`', 'UTC', 'cli', 't', 't')`,
		`INSERT INTO app_reminders (artifact_id, reminder, record_type, record_id, target_at, due_at, state, updated_at) VALUES ('art_1', 'a', 'x', '1', 't', '`+past+`', 'pending', 't'), ('art_1', 'a', 'x', '2', 't', '`+future+`', 'pending', 't'), ('art_1', 'a', 'x', '3', 't', '`+past+`', 'sent', 't')`,
		`INSERT INTO app_feed_cursors (artifact_id, consumer, change_seq, updated_at) VALUES ('art_1', 'emit', 0, 't'), ('art_1', 'reminders:ab', 1, 't'), ('art_1', 'on:ab', 1, 't')`,
		`INSERT INTO inbox_items (id, kind, title, workspace_id, run_id, escalates_at, created_at, updated_at) VALUES ('i1', 'waiting', 'A', 'ws_1', 'r_live', 't', 't', 't'), ('i2', 'send_held', 'A', 'ws_1', NULL, NULL, 't', 't'), ('i3', 'agent_escalation', 'A', 'ws_1', NULL, 't', 't', 't')`,
		`INSERT INTO inbox_people (inbox_id, workspace_id, person, role, state, next_at, created_at) VALUES ('i1', 'ws_1', 'A', 'admin', 'open', 't', 't'), ('i2', 'ws_1', 'A', 'admin', 'daily', 't', 't'), ('i3', 'ws_1', 'A', 'admin', 'seen', NULL, 't')`,
		`INSERT INTO questions (id, workspace_id, family_id, owner_id, text, status, asked_at, expires_at, updated_at) VALUES ('qu1', 'ws_1', 'ag_bob', 'ag_bob', 'x', 'open', 't', 't', 't')`,
		`INSERT INTO agent_proposals (id, workspace_id, agent_id, rel_path, base_hash, base_content, proposed, created_at) VALUES ('p1', 'ws_1', 'ag_bob', 'x', '', '', '', 't')`,
		`INSERT INTO event_log (seq, event_id, topic, ts) VALUES (77, 'e', 'x', 't')`,
	)
	archive := m.backup()
	seq := m.rows(`SELECT MAX(seq) FROM event_log`)
	if _, err := m.restore(archive, RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	queries := []struct{ q, restored, moved string }{
		{`SELECT status, COALESCE(end_reason, '') FROM runs WHERE id IN ('r_live', 'r_park') ORDER BY id`, "failed restored|failed restored", "running |parked "},
		{`SELECT status FROM run_turns`, "failed", "running"},
		{`SELECT status, waiting FROM run_steps ORDER BY step_id`, "failed 0|ok 0", "running 1|ok 0"},
		{`SELECT status FROM approvals`, "expired", "pending"},
		{`SELECT next_due_at IS NULL, next_due_at > strftime('%Y-%m-%dT%H:%M:%SZ', 'now') FROM schedules ORDER BY idx`, "0 1|0 1|1 <nil>", "0 0|0 0|1 <nil>"},
		{`SELECT status FROM event_queue ORDER BY id`, "done|done|done|dead", "pending|claimed|blocked|dead"},
		{`SELECT status FROM outbox ORDER BY id`, "canceled|canceled|canceled|failed", "pending|sending|pending|failed"},
		{`SELECT status FROM route_choices ORDER BY conversation_key`, "closed|closed|chosen", "deciding|waiting|chosen"},
		{`SELECT status, delivery_state, actions_state FROM requests ORDER BY id`, "expired delivered |answered delivered done", "pending none |answered claimed running"},
		{`SELECT status FROM chains ORDER BY trace_id`, "stopped|stopped", "open|held"},
		{`SELECT status, delivery_state FROM chain_hops ORDER BY id`, "stopped none|stopped none|done dropped", "held none|running none|done claimed"},
		{`SELECT status, delivery_state FROM tool_asks ORDER BY id`, "dismissed delivered|added delivered|added delivered", "open none|added none|added none"},
		{`SELECT state, COALESCE(close_reason, '') FROM follow_ups ORDER BY id`, "skipped restored|waiting ", "waiting |waiting "},
		{`SELECT state FROM app_reminders ORDER BY record_id`, "missed|pending|sent", "pending|pending|sent"},
		{`SELECT consumer, change_seq FROM app_feed_cursors ORDER BY consumer`, "emit 2|on:ab " + seq + "|reminders:ab 2", "emit 0|on:ab 1|reminders:ab 1"},
		{`SELECT done_at IS NULL, escalates_at IS NULL FROM inbox_items ORDER BY id`, "0 1|0 1|1 1", "1 0|1 1|1 0"},
		{`SELECT state, next_at IS NULL FROM inbox_people ORDER BY inbox_id`, "done 1|done 1|seen 1", "open 0|daily 0|seen 1"},
		{`SELECT status FROM questions`, "expired", "open"},
		{`SELECT status FROM agent_proposals`, "stale", "pending"},
	}
	for _, c := range queries {
		if got := m.rows(c.q); got != c.restored {
			t.Errorf("a restore: %s: %s, want %s", c.q, got, c.restored)
		}
	}
	g := newTarget(t)
	if _, err := g.svc.Import(context.Background(), bytes.NewReader(archive)); err != nil {
		t.Fatal(err)
	}
	moved := &machine{t: t, st: g.st}
	for _, c := range queries {
		if got := moved.rows(c.q); got != c.moved {
			t.Errorf("a move: %s: %s, want %s", c.q, got, c.moved)
		}
	}
}

// TestRestoreKeepsWhatNoBackupHolds: a restored file at the path of a folder
// that the user leaves out does not cost the folder.
func TestRestoreKeepsWhatNoBackupHolds(t *testing.T) {
	m := newMachine(t)
	m.day1()
	m.write(m.dir, map[string]string{"data": "a file on that day"})
	archive := m.backup()
	if err := os.Remove(filepath.Join(m.dir, "data")); err != nil {
		t.Fatal(err)
	}
	m.write(m.dir, map[string]string{"data/video/a.mov": "left out", "big/sub/x": "left out"})
	m.exec(`INSERT INTO backup_left_out (workspace_id, path) VALUES ('ws_1', 'data/video')`)
	if _, err := m.restore(archive, RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	got := files(t, m.dir)
	if got["data"] != "a file on that day" || got["big/sub/x"] != "left out" {
		t.Errorf("the workspace: %v", got)
	}
	kept, _ := filepath.Glob(filepath.Join(m.dir, "data-video.before-*", "a.mov"))
	if len(kept) != 1 {
		t.Errorf("the folder that the user leaves out: %v", kept)
	}
}

// TestRestorePlaces: the folder of the workspace can be gone, a link, or new.
func TestRestorePlaces(t *testing.T) {
	for name, change := range map[string]func(m *machine) (dir string){
		"the folder is gone": func(m *machine) string {
			if err := os.Rename(m.dir, filepath.Join(m.t.TempDir(), "x")); err != nil {
				m.t.Fatal(err)
			}
			return m.dir
		},
		"the folder is a link": func(m *machine) string {
			real := filepath.Join(m.t.TempDir(), "real")
			if err := errors.Join(os.Rename(m.dir, real), os.Symlink(real, m.dir)); err != nil {
				m.t.Fatal(err)
			}
			return real
		},
		"the workspace is not here": func(m *machine) string {
			m.exec(`DELETE FROM workspaces WHERE id = 'ws_1'`)
			return m.dir + "-2" // the old folder stays as it is
		},
		"the copy is archived": func(m *machine) string {
			m.exec(`UPDATE workspaces SET archived_at = 't', moved_to = 'mch_2' WHERE id = 'ws_1'`)
			return m.dir
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMachine(t)
			m.day1()
			archive := m.backup()
			dir := change(m)
			res, err := m.restore(archive, RestoreOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if b := files(t, dir)["notes.txt"]; b != "day 1" {
				t.Errorf("%s holds %v", dir, files(t, dir))
			}
			if got := m.rows(`SELECT path, archived_at IS NULL, moved_to IS NULL FROM workspaces WHERE id = 'ws_1'`); got != res.Path+" 1 1" {
				t.Errorf("the workspace: %s", got)
			}
			if got := m.rows(`SELECT path FROM backup_left_out`); got != "big" {
				t.Errorf("the left out folders: %s", got)
			}
			m.noLeftovers(t)
		})
	}
}

// TestRestoreRefusesPlace: a workspace folder that holds the home of Trebi does not change over.
func TestRestoreRefusesPlace(t *testing.T) {
	m := newMachine(t)
	m.day1()
	archive := m.backup()
	m.home = filepath.Join(m.dir, "trebi")
	if err := os.MkdirAll(m.home, 0o700); err != nil {
		t.Fatal(err)
	}
	m.use()
	before := m.all()
	if _, err := m.restore(archive, RestoreOptions{}); !errors.Is(err, ErrPlace) {
		t.Fatalf("%v, want ErrPlace", err)
	}
	same(t, m.all(), before)
	m.noLeftovers(t)
}

// BenchmarkReplaceRows gives the time that a replace of 400 MB of rows holds
// the writer lock. It must stay below 20 seconds: other writers wait 30.
func BenchmarkReplaceRows(b *testing.B) {
	m := newMachine(b)
	m.day1()
	m.exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 400000)
		INSERT INTO run_events (run_id, at, kind, detail_json) SELECT 'r1', 't', 'k', printf('%01000d', i) FROM n`)
	archive := m.backup()
	for b.Loop() {
		var start time.Time
		if _, err := m.restore(archive, RestoreOptions{Fail: func(step string) error {
			switch step {
			case "rows":
				start = time.Now()
			case "done":
				b.ReportMetric(time.Since(start).Seconds(), "lock-s")
			}
			return nil
		}}); err != nil {
			b.Fatal(err)
		}
	}
}

func newMachine(t testing.TB) *machine {
	t.Helper()
	m := &machine{t: t, st: openMoveStore(t), home: t.TempDir(), root: t.TempDir()}
	m.use()
	t.Cleanup(func() { home.SetBase(os.Getenv("TREBI_HOME")) })
	m.ws = workspaces.New(m.st).WithRoot(m.root)
	m.dir = filepath.Join(m.root, "sling")
	return m
}

func same(t *testing.T, got, want map[string]string) {
	t.Helper()
	for _, k := range slices.Sorted(maps.Keys(want)) {
		if got[k] != want[k] {
			t.Errorf("%s is %.300q, want %.300q", k, got[k], want[k])
		}
	}
	for _, k := range slices.Sorted(maps.Keys(got)) {
		if _, ok := want[k]; !ok {
			t.Errorf("%s is new: %.200q", k, got[k])
		}
	}
}
