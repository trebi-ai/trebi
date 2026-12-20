package runs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/trebi-ai/trebi/internal/audience"
	"github.com/trebi-ai/trebi/internal/files"
	"github.com/trebi-ai/trebi/internal/journal"
	"github.com/trebi-ai/trebi/internal/memory"
	"github.com/trebi-ai/trebi/internal/questions"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/state"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/waittest"
)

func TestMemoryLaunchSeedsSkeleton(t *testing.T) {
	t.Parallel()
	svc, _, root := memoryFixture(t)
	run, prompt := launchMemoryRun(t, svc, memoryLaunch(root))

	data, err := os.ReadFile(filepath.Join(root, "demo", "MEMORY.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(memory.Skeleton()) {
		t.Fatalf("seeded file = %q", data)
	}
	if run.MemoryHash != memory.Hash(data) {
		t.Fatalf("memory_hash = %s, want %s", run.MemoryHash, memory.Hash(data))
	}
	for _, want := range []string{
		"## Context", "## Lessons",
		"MEMORY.md is next to your job file",
		"Keep records in `trebi state`",
		"`trebi note \"<text>\" --kind done|decided|booked|asked|note`",
		"write at least one note before you print the completion line.",
		"run the digest",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt missing %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "## State") || strings.Contains(prompt, "deprecated") || strings.Contains(prompt, "## Log") {
		t.Errorf("skeleton prompt has a State notice or a Log:\n%s", prompt)
	}
	// Memory block, then protocol, then the task itself.
	i := strings.Index(prompt, "## Lessons")
	j := strings.Index(prompt, "MEMORY.md is next to your job file")
	k := strings.Index(prompt, "run the digest")
	if i < 0 || j < i || k < j {
		t.Fatalf("prompt order broken: %d %d %d\n%s", i, j, k, prompt)
	}
}

func TestMemoryOffTouchesNoFile(t *testing.T) {
	t.Parallel()
	svc, _, root := memoryFixture(t)
	run, prompt := launchMemoryRun(t, svc, nil)

	if _, err := os.Stat(filepath.Join(root, "demo", "MEMORY.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("memory file exists: %v", err)
	}
	if run.MemoryHash != "" {
		t.Fatalf("memory_hash = %q, want empty", run.MemoryHash)
	}
	if strings.Contains(prompt, "## Context") {
		t.Fatalf("prompt carries memory block:\n%s", prompt)
	}
}

func TestMemoryGatePassesValidUpdate(t *testing.T) {
	t.Parallel()
	svc, st, root := memoryFixture(t)
	script := fakeWriteMemory(gateValidMemory) + `echo "$TREBI_RUN_COMPLETE"`
	run := launchMemoryScript(t, svc, memoryLaunch(root), script)

	assertRunComplete(t, run, runs.EndSentinel)
	kinds := runEventKinds(t, svc, run.ID)
	if kinds["memory.fix_requested"] != 0 || kinds["memory.invalid"] != 0 {
		t.Fatalf("memory events = %v", kinds)
	}
	if n := busCount(t, st, "memory.valid", run.ID); n != 1 {
		t.Fatalf("bus memory.valid rows = %d, want 1", n)
	}
}

func TestMemoryGateFixCycleRecovers(t *testing.T) {
	t.Parallel()
	svc, _, root := memoryFixture(t)
	script := fakeWaitFix() + fakeWriteMemory(brokenMemory) + `echo "$TREBI_RUN_COMPLETE"
waitfix
` + fakeWriteMemory(gateValidMemory) + `echo "$TREBI_RUN_COMPLETE"`
	run := launchMemoryScript(t, svc, memoryLaunch(root), script)

	assertRunComplete(t, run, runs.EndSentinel)
	kinds := runEventKinds(t, svc, run.ID)
	if kinds["memory.fix_requested"] != 1 || kinds["memory.invalid"] != 0 {
		t.Fatalf("memory events = %v", kinds)
	}
}

// TestMemoryPromptRecordedInTranscript pins the opening transcript turn: the
// exact prompt the harness received, memory render included.
func TestMemoryPromptRecordedInTranscript(t *testing.T) {
	t.Parallel()
	svc, _, root := memoryFixture(t)
	run, prompt := launchMemoryRun(t, svc, memoryLaunch(root))

	turns, err := svc.CLITurns(context.Background(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) == 0 || turns[0].Role != "user" {
		t.Fatalf("first turn: %+v", turns)
	}
	if turns[0].Text != prompt {
		t.Fatalf("recorded prompt differs from the submitted one:\n got %q\nwant %q", turns[0].Text, prompt)
	}
	if !strings.Contains(turns[0].Text, "## Lessons") || !strings.Contains(turns[0].Text, "run the digest") {
		t.Fatalf("prompt missing memory render or body: %q", turns[0].Text)
	}
}

// TestMemoryGateLogsOpsRecords pins the Log-tab side of the gate: each retry
// and the final failure write an ops record naming the run.
func TestMemoryGateLogsOpsRecords(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	svc, _, root := memoryFixture(t)
	script := fakeWaitFix() + fakeWriteMemory(brokenMemory) + fakeExhaustFixes()
	run := launchMemoryScript(t, svc, memoryLaunch(root), script)
	assertRunComplete(t, run, runs.EndSentinel)

	logs := buf.String()
	if got := strings.Count(logs, "memory.fix_requested"); got != fixBudget {
		t.Fatalf("fix_requested records: %d\n%s", got, logs)
	}
	if got := strings.Count(logs, "memory.invalid"); got != 1 {
		t.Fatalf("memory.invalid records: %d\n%s", got, logs)
	}
	if !strings.Contains(logs, "id="+run.ID) {
		t.Fatalf("records must name the run:\n%s", logs)
	}
}

func TestMemoryGateBudgetExhaustion(t *testing.T) {
	t.Parallel()
	svc, _, root := memoryFixture(t)
	script := fakeWaitFix() + fakeWriteMemory(brokenMemory) + fakeExhaustFixes()
	run := launchMemoryScript(t, svc, memoryLaunch(root), script)

	assertRunComplete(t, run, runs.EndSentinel)
	kinds := runEventKinds(t, svc, run.ID)
	if kinds["memory.fix_requested"] != fixBudget {
		t.Fatalf("fix_requested = %d, want %d", kinds["memory.fix_requested"], fixBudget)
	}
	if issues := runEventIssues(t, svc, run.ID, "memory.invalid"); !strings.Contains(issues, `missing section "## Lessons"`) {
		t.Fatalf("invalid issues = %q", issues)
	}
}

// TestMemoryGateBrokenAlerts pins the alert path: a file that is still
// damaged after the fix budget writes the run event and the bus event.
func TestMemoryGateBrokenAlerts(t *testing.T) {
	t.Parallel()
	svc, st, root := memoryFixture(t)
	script := fakeWaitFix() + fakeWriteMemory(brokenMemory) + fakeExhaustFixes()
	run := launchMemoryScript(t, svc, memoryLaunch(root), script)

	assertRunComplete(t, run, runs.EndSentinel)
	if kinds := runEventKinds(t, svc, run.ID); kinds["memory.invalid"] != 1 {
		t.Fatalf("memory events = %v", kinds)
	}
	if n := busCount(t, st, "memory.invalid", run.ID); n != 1 {
		t.Fatalf("bus memory.invalid rows = %d, want 1", n)
	}
	if n := busCount(t, st, "memory.valid", run.ID); n != 0 {
		t.Fatalf("bus memory.valid rows = %d, want 0", n)
	}
	var raw string
	if err := st.DB().QueryRow(`SELECT attrs_json FROM event_log WHERE topic='memory.invalid' AND entity_id=?`, run.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var attrs map[string]string
	if err := json.Unmarshal([]byte(raw), &attrs); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(attrs["detail"], "missing section '## Lessons'") || strings.Contains(attrs["detail"], "MEMORY.md") ||
		strings.Contains(attrs["detail"], "unchanged") {
		t.Fatalf("detail = %q", attrs["detail"])
	}
}

func TestMemoryGateUnreachableFake(t *testing.T) {
	t.Parallel()
	svc, _, root := memoryFixture(t)
	run := launchMemoryScript(t, svc, memoryLaunch(root), fakeWriteMemory(brokenMemory)+`echo "$TREBI_RUN_COMPLETE"`)

	assertRunComplete(t, run, runs.EndSentinel)
	kinds := runEventKinds(t, svc, run.ID)
	if kinds["memory.fix_requested"] != 1 || kinds["memory.invalid"] != 1 {
		t.Fatalf("memory events = %v", kinds)
	}
}

// TestMemoryGateAsksForNote pins require_note: a job run that sent a
// message and wrote no note gets a note fix; a note closes it. The file stays
// sound, so the user gets no alert. A run that did not act, or with
// require_note off, needs no note.
func TestMemoryGateAsksForNote(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		act            journal.Kind // the row of the run; "" for none
		kind           string
		requireNote    bool
		writeNote      bool
		fixes, invalid int
	}{
		{"note after the fix", journal.KindMessage, runs.KindJob, true, true, 1, 0},
		{"no note", journal.KindMessage, runs.KindJob, true, false, fixBudget, 1},
		{"state write", journal.KindState, runs.KindJob, true, false, fixBudget, 1},
		{"did not act", "", runs.KindJob, true, false, 0, 0},
		{"agent turn", journal.KindMessage, runs.KindAgent, true, false, 0, 0},
		{"require_note off", journal.KindMessage, runs.KindJob, false, false, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc, st, root := memoryFixture(t)
			j := journal.New(st)
			svc.WithJournal(j)
			addJobRow(t, st, "demo")
			ctx := context.Background()
			id := ulid.Make().String()
			if tc.act != "" {
				e := journal.Entry{WorkspaceID: "ws", OwnerID: "demo", Kind: tc.act, RunID: id, Text: "Sent the digest."}
				if tc.act == journal.KindMessage {
					e.Dir = journal.DirOut
				}
				if _, err := j.Append(ctx, e); err != nil {
					t.Fatal(err)
				}
			}
			mem := memoryLaunch(root)
			mem.Opt.RequireNote = tc.requireNote
			gate := filepath.Join(t.TempDir(), "go")
			script := fakeWriteMemory(gateValidMemory) + fakeExhaustFixes()
			if tc.writeNote {
				script = fakeWriteMemory(gateValidMemory) + `echo "$TREBI_RUN_COMPLETE"
while IFS= read -r l; do case "$l" in *"Write a note for it"*) break;; esac; done
while [ ! -f "` + gate + `" ]; do sleep 0.05; done
echo "$TREBI_RUN_COMPLETE"
`
				go func() {
					waittest.Until(t, "the note fix", func() bool {
						var n int
						_ = st.DB().QueryRow(`SELECT COUNT(*) FROM run_events WHERE run_id = ? AND kind = 'memory.fix_requested'`, id).Scan(&n)
						return n > 0
					})
					if _, err := j.Note(ctx, journal.NoteInput{WorkspaceID: "ws", OwnerID: "demo", RunID: id, Kind: journal.KindDone, Text: "Sent the digest to Larco."}); err != nil {
						t.Error(err)
					}
					_ = os.WriteFile(gate, nil, 0o644)
				}()
			} else {
				script = strings.ReplaceAll(script, "waitfix", `while IFS= read -r l; do case "$l" in *"Write a note for it"*) break;; esac; done`)
			}
			run, _, err := svc.CreateAndLaunch(ctx, runs.LaunchOpts{
				CreateOpts: runs.CreateOpts{
					ID: id, WorkspaceID: "ws", JobID: "demo", JobName: "demo", Kind: tc.kind, Harness: "fake",
					Reason: runs.ReasonManual, WorkingDir: t.TempDir(),
				},
				Prompt: "run the digest", Memory: mem, FakeCommand: []string{"sh", "-c", script},
			})
			if err != nil {
				t.Fatal(err)
			}
			assertRunComplete(t, run, runs.EndSentinel)
			kinds := runEventKinds(t, svc, run.ID)
			if kinds["memory.fix_requested"] != tc.fixes || kinds["memory.invalid"] != tc.invalid {
				t.Fatalf("memory events = %v", kinds)
			}
			if tc.fixes > 0 {
				if issues := runEventIssues(t, svc, run.ID, "memory.fix_requested"); !strings.Contains(issues, "wrote no note") {
					t.Fatalf("fix issues = %q", issues)
				}
			}
			// A sound file with no note is not news for the user.
			if n := busCount(t, st, "memory.invalid", run.ID); n != 0 {
				t.Fatalf("bus memory.invalid rows = %d, want 0", n)
			}
		})
	}
}

// TestJobPromptRecentNotes pins the Recent notes block: the newest 10 notes
// of the family, the legacy notes of the job itself, and no note of another
// owner.
func TestJobPromptRecentNotes(t *testing.T) {
	t.Parallel()
	svc, st, root := memoryFixture(t)
	j := journal.New(st)
	svc.WithJournal(j)
	addJobRow(t, st, "demo")
	addJobRow(t, st, "other")
	ctx := context.Background()
	note := func(owner, text string) {
		t.Helper()
		if _, err := j.Note(ctx, journal.NoteInput{WorkspaceID: "ws", OwnerID: owner, Kind: journal.KindDone, Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 12 {
		note("demo", fmt.Sprintf("own note %02d", i))
	}
	note("other", "note of another job")
	if _, err := j.ImportLegacy(ctx, "demo", "ws", "legacy", []journal.LegacyEntry{{ID: "e1", At: "2026-09-14 09:00", Text: "Next: check the feed"}}); err != nil {
		t.Fatal(err)
	}
	_, prompt := launchMemoryRun(t, svc, memoryLaunch(root))

	i := strings.Index(prompt, "## Recent notes")
	if i < 0 || i > strings.Index(prompt, "MEMORY.md is next to your job file") {
		t.Fatalf("no Recent notes block before the protocol:\n%s", prompt)
	}
	for _, want := range []string{"- [2026-09-14 09:00] note: Next: check the feed", "done: own note 11", "done: own note 03"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt missing %q:\n%s", want, prompt)
		}
	}
	for _, not := range []string{"own note 02", "note of another job"} {
		if strings.Contains(prompt, not) {
			t.Errorf("prompt has %q:\n%s", not, prompt)
		}
	}
}

// TestJobPromptYourQuestions pins the Your questions block: the open question
// and the answer of yesterday, after Recent notes and before the protocol,
// and no answer of 8 days ago.
func TestJobPromptYourQuestions(t *testing.T) {
	t.Parallel()
	svc, st, root := memoryFixture(t)
	j := journal.New(st)
	now := time.Now()
	at := now
	qs := questions.New(st, j, nil).WithClock(func() time.Time { return at })
	svc.WithJournal(j).WithQuestions(qs)
	addJobRow(t, st, "demo")
	ctx := context.Background()
	ask := func(text string, asked time.Time) string {
		t.Helper()
		at = asked
		q, err := qs.Ask(ctx, questions.AskInput{WorkspaceID: "ws", OwnerID: "demo", Place: audience.Place{Instance: "con_wa", Room: "lf"}, Text: text, To: "Emma"})
		if err != nil {
			t.Fatal(err)
		}
		return q.ID
	}
	answer := func(id, text string, when time.Time) {
		t.Helper()
		at = when
		if _, err := qs.Answer(ctx, id, journal.ReadScope{}, questions.CloseInput{Text: text, By: "Emma"}); err != nil {
			t.Fatal(err)
		}
	}
	open := ask("What was the $276 for?", now.Add(-2*time.Hour))
	answer(ask("Which card paid the train?", now.Add(-30*time.Hour)), "The blue card", now.Add(-24*time.Hour))
	answer(ask("Old question", now.Add(-10*24*time.Hour)), "Old answer", now.Add(-8*24*time.Hour))
	at = now

	_, prompt := launchMemoryRun(t, svc, memoryLaunch(root))
	notes, yours, proto := strings.Index(prompt, "## Recent notes"), strings.Index(prompt, "## Your questions"), strings.Index(prompt, "MEMORY.md is next to your job file")
	if notes < 0 || yours < notes || proto < yours {
		t.Fatalf("order notes=%d questions=%d protocol=%d:\n%s", notes, yours, proto, prompt)
	}
	block := prompt[yours:proto]
	for _, want := range []string{open + " open, asked", "waits for Emma: \"What was the $276 for?\"", "answered by Emma", "→ The blue card"} {
		if !strings.Contains(block, want) {
			t.Errorf("block missing %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(block, "Old answer") {
		t.Errorf("prompt has the answer of 8 days ago:\n%s", prompt)
	}
}

// addJobRow indexes one job with no owner agent in workspace ws.

func TestMemoryGateMissingFile(t *testing.T) {
	t.Parallel()
	svc, _, root := memoryFixture(t)
	script := fakeWaitFix() + `rm -f "$TREBI_MEMORY_PATH"
echo "$TREBI_RUN_COMPLETE"
waitfix
` + fakeWriteMemory(gateValidMemory) + `echo "$TREBI_RUN_COMPLETE"`
	run := launchMemoryScript(t, svc, memoryLaunch(root), script)

	assertRunComplete(t, run, runs.EndSentinel)
	kinds := runEventKinds(t, svc, run.ID)
	if kinds["memory.fix_requested"] != 1 || kinds["memory.invalid"] != 0 {
		t.Fatalf("memory events = %v", kinds)
	}
	if issues := runEventIssues(t, svc, run.ID, "memory.fix_requested"); !strings.Contains(issues, "file is missing") {
		t.Fatalf("fix issues = %q", issues)
	}
}

func TestMemoryGateInvalidShape(t *testing.T) {
	t.Parallel()
	svc, _, root := memoryFixture(t)
	script := fakeWaitFix() + fakeWriteMemory(brokenMemory) + `echo "$TREBI_RUN_COMPLETE"
waitfix
` + fakeWriteMemory(gateValidMemory) + `echo "$TREBI_RUN_COMPLETE"`
	run := launchMemoryScript(t, svc, memoryLaunch(root), script)

	assertRunComplete(t, run, runs.EndSentinel)
	if issues := runEventIssues(t, svc, run.ID, "memory.fix_requested"); !strings.Contains(issues, `missing section "## Lessons"`) {
		t.Fatalf("fix issues = %q", issues)
	}
}

// TestMemoryLaunchOverCapNotice pins Part D: memory over max_bytes gets the
// trim notice at launch and fails the gate with the section sizes.
func TestMemoryLaunchOverCapNotice(t *testing.T) {
	t.Parallel()
	svc, _, root := memoryFixture(t)
	big := &memory.Doc{Context: strings.Repeat("c", 3000)}
	p := filepath.Join(root, "demo", "MEMORY.md")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, big.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	mem := memoryLaunch(root)
	mem.Opt.MaxBytes = 1024
	script := `printf %s "$TREBI_FAKE_PROMPT" > "$TREBI_MEMORY_PATH.prompt"
` + fakeWaitFix() + `echo "$TREBI_RUN_COMPLETE"
waitfix
` + fakeWriteMemory(gateValidMemory) + `echo "$TREBI_RUN_COMPLETE"`
	run := launchMemoryScript(t, svc, mem, script)

	assertRunComplete(t, run, runs.EndSentinel)
	prompt, err := os.ReadFile(p + ".prompt")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(prompt), "Memory is 3 KB in the prompt; the cap is 1 KB. Trim it this run.") {
		t.Fatalf("prompt lacks the trim notice:\n%s", prompt)
	}
	issues := runEventIssues(t, svc, run.ID, "memory.fix_requested")
	if !strings.Contains(issues, "(Context 3 KB, Lessons 0 KB); the cap is 1 KB. Trim it to 1 KB or less, so that the next runs have room. Trim it in this order") {
		t.Fatalf("fix issues = %q", issues)
	}
}

// TestMemoryResumeSkipsPrefix pins the resume prompt: the session already
// holds memory and hints, so a resume sends only its own text. An edit to
// MEMORY.md while the run is parked adds one note.
func TestMemoryResumeSkipsPrefix(t *testing.T) {
	t.Parallel()
	svc, _, root := memoryFixture(t)
	svc.SetParker(runs.NewParker(svc, nil, &gateStub{open: true, hint: "gate hint"}))
	mem := memoryLaunch(root)
	dir := t.TempDir()
	fake := []string{"sh", "-c", `printf %s "$TREBI_FAKE_PROMPT" > prompt.txt; echo "$TREBI_RUN_COMPLETE"`}
	ctx := context.Background()
	prev, _, err := svc.CreateAndLaunch(ctx, runs.LaunchOpts{
		CreateOpts: runs.CreateOpts{
			WorkspaceID: "ws", JobID: "demo", JobName: "demo", Kind: runs.KindJob, Harness: "fake",
			Reason: runs.ReasonManual, WorkingDir: dir,
		},
		Prompt: "run the digest", Memory: mem, FakeCommand: fake,
	})
	if err != nil {
		t.Fatal(err)
	}
	if prev.Status != runs.StatusParked {
		t.Fatalf("first run: %s", prev.Status)
	}
	readPrompt := func() string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, "prompt.txt"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if p := readPrompt(); !strings.Contains(p, "## Lessons") || !strings.Contains(p, "gate hint") {
		t.Fatalf("fresh prompt lacks memory or hint:\n%s", p)
	}

	base := runs.LaunchOpts{Memory: mem, FakeCommand: fake}
	next, err := svc.Resume(ctx, prev.ID, base, runs.ResumeOpts{Reason: runs.ReasonRequest, Prompt: "answer"})
	if err != nil {
		t.Fatal(err)
	}
	if p := readPrompt(); p != "answer" {
		t.Fatalf("resume prompt = %q, want %q", p, "answer")
	}
	if next.MemoryHash == "" {
		t.Fatal("resume dropped memory_hash")
	}

	p := filepath.Join(root, "demo", "MEMORY.md")
	later := next.EndedAt.Add(time.Minute)
	if err := os.Chtimes(p, later, later); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Resume(ctx, next.ID, base, runs.ResumeOpts{Reason: runs.ReasonRequest, Prompt: "answer 2"}); err != nil {
		t.Fatal(err)
	}
	want := "[trebi] MEMORY.md changed since your last turn. Read it again before you continue.\n\nanswer 2"
	if got := readPrompt(); got != want {
		t.Fatalf("edited resume prompt = %q, want %q", got, want)
	}
}

// memoryFixture builds a service with a files jail over a temp workspace root.
// It returns the service, its store, and the root.
func memoryFixture(t *testing.T) (*runs.Service, *store.Store, string) {
	t.Helper()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	root := t.TempDir()
	return runs.New(st, nil, files.New(files.DefaultMaxBytes)), st, root
}

func memoryLaunch(root string) *runs.MemoryLaunch {
	return &runs.MemoryLaunch{
		Root: root, Rel: filepath.Join("demo", "MEMORY.md"),
		Opt: memory.Options{RequireNote: true},
	}
}

// gateValidMemory is a valid MEMORY.md the gate fakes write back.
const gateValidMemory = `<!-- trebi memory v3. Keep these two sections in this order. Do not add other "## " headings. -->
# Memory

## Context

Client sends CSV.

## Lessons

- [2026-09-14 09:00] The CSV comes zipped.
`

// brokenMemory misses the Lessons section.
const brokenMemory = `<!-- trebi memory v3. Keep these two sections in this order. Do not add other "## " headings. -->
# Memory

## Context

Client sends CSV.
`

// fakeWaitFix defines the shell helper the gate fakes call between sentinels:
// it drains stdin until the injected fix message arrives, whatever its length.
func fakeWaitFix() string {
	return `waitfix() { while IFS= read -r l; do case "$l" in *"Fix MEMORY.md"*) return 0;; esac; done; }
`
}

// fakeWriteMemory builds the shell snippet that replaces MEMORY.md.
func fakeWriteMemory(body string) string {
	return "cat > \"$TREBI_MEMORY_PATH\" <<'MEOF'\n" + body + "MEOF\n"
}

// launchMemoryScript launches one fake job run that runs script.
func launchMemoryScript(t *testing.T, svc *runs.Service, mem *runs.MemoryLaunch, script string) *runs.Run {
	t.Helper()
	run, _, err := svc.CreateAndLaunch(context.Background(), runs.LaunchOpts{
		CreateOpts: runs.CreateOpts{
			WorkspaceID: "ws", JobID: "demo", JobName: "demo", Kind: runs.KindJob, Harness: "fake",
			Reason: runs.ReasonManual, WorkingDir: t.TempDir(),
		},
		Prompt:      "run the digest",
		Memory:      mem,
		FakeCommand: []string{"sh", "-c", script},
	})
	if err != nil {
		t.Fatal(err)
	}
	return run
}

// assertRunComplete asserts the run ended complete with the given reason.
func assertRunComplete(t *testing.T, run *runs.Run, end runs.EndReason) {
	t.Helper()
	if run.Status != runs.StatusComplete || run.EndReason != end {
		t.Fatalf("status=%s end=%s, want complete/%s", run.Status, run.EndReason, end)
	}
}

// runEventKinds counts run events by kind.
func runEventKinds(t *testing.T, svc *runs.Service, runID string) map[string]int {
	t.Helper()
	tl, err := svc.Timeline(context.Background(), runID)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for _, ev := range tl.Events {
		kinds[ev.Kind]++
	}
	return kinds
}

// runEventIssues returns the joined issues field of the first event of kind.
func runEventIssues(t *testing.T, svc *runs.Service, runID, kind string) string {
	t.Helper()
	tl, err := svc.Timeline(context.Background(), runID)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range tl.Events {
		if ev.Kind != kind {
			continue
		}
		var detail struct {
			Issues string `json:"issues"`
		}
		if err := json.Unmarshal(ev.Detail, &detail); err != nil {
			t.Fatal(err)
		}
		return detail.Issues
	}
	return ""
}

// launchMemoryRun launches one fake job run and returns it with the prompt the
// fake harness received.
func launchMemoryRun(t *testing.T, svc *runs.Service, mem *runs.MemoryLaunch) (*runs.Run, string) {
	t.Helper()
	dir := t.TempDir()
	run, _, err := svc.CreateAndLaunch(context.Background(), runs.LaunchOpts{
		CreateOpts: runs.CreateOpts{
			WorkspaceID: "ws", JobID: "demo", JobName: "demo", Kind: runs.KindJob, Harness: "fake",
			Reason: runs.ReasonManual, WorkingDir: dir,
		},
		Prompt:      "run the digest",
		Memory:      mem,
		FakeCommand: []string{"sh", "-c", `printf %s "$TREBI_FAKE_PROMPT" > prompt.txt; echo "$TREBI_RUN_COMPLETE"`},
	})
	if err != nil {
		t.Fatal(err)
	}
	prompt, err := os.ReadFile(filepath.Join(dir, "prompt.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return run, string(prompt)
}

// fakeBriefer records the owner and returns a fixed brief.
type fakeBriefer struct{ owner state.Owner }

func (f *fakeBriefer) Brief(_ context.Context, o state.Owner) (string, error) {
	f.owner = o
	return "## State\n\n- seen: 3 rows", nil
}

func TestStateBriefWithoutMemory(t *testing.T) {
	t.Parallel()
	svc, _, _ := memoryFixture(t)
	b := &fakeBriefer{}
	svc.SetStateBriefer(b)
	dir := t.TempDir()
	_, _, err := svc.CreateAndLaunch(context.Background(), runs.LaunchOpts{
		CreateOpts: runs.CreateOpts{
			WorkspaceID: "ws", JobID: "jb_demo", JobName: "demo", Kind: runs.KindJob, Harness: "fake",
			Reason: runs.ReasonManual, WorkingDir: dir,
		},
		Prompt:      "run the digest",
		StateDecl:   map[string]state.Collection{"seen": {Description: "Sent items."}},
		FakeCommand: []string{"sh", "-c", `printf %s "$TREBI_FAKE_PROMPT" > prompt.txt; echo "$TREBI_RUN_COMPLETE"`},
	})
	if err != nil {
		t.Fatal(err)
	}
	prompt, err := os.ReadFile(filepath.Join(dir, "prompt.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "## State\n\n- seen: 3 rows\n\nrun the digest"; !strings.Contains(string(prompt), want) {
		t.Fatalf("prompt:\n%s", prompt)
	}
	if b.owner.ID != "jb_demo" || b.owner.WorkspaceID != "ws" || b.owner.Collections["seen"].Description != "Sent items." {
		t.Fatalf("owner %+v", b.owner)
	}
}

// TestStateBriefOwnerAgent checks that the owner agent of a job reaches the
// state brief, and that a workspace job has none.
func TestStateBriefOwnerAgent(t *testing.T) {
	t.Parallel()
	svc, _, _ := memoryFixture(t)
	for name, want := range map[string]string{"cmo/duty": "cmo", "digest": ""} {
		b := &fakeBriefer{}
		svc.SetStateBriefer(b)
		_, _, err := svc.CreateAndLaunch(context.Background(), runs.LaunchOpts{
			CreateOpts: runs.CreateOpts{
				WorkspaceID: "ws", JobID: "jb_" + strings.ReplaceAll(name, "/", "_"), JobName: name, Kind: runs.KindJob, Harness: "fake",
				Reason: runs.ReasonManual, WorkingDir: t.TempDir(),
			},
			Prompt:      "run",
			FakeCommand: []string{"sh", "-c", `echo "$TREBI_RUN_COMPLETE"`},
		})
		if err != nil {
			t.Fatal(err)
		}
		if b.owner.Agent != want {
			t.Fatalf("%s: owner agent %q, want %q", name, b.owner.Agent, want)
		}
	}
}

func busCount(t *testing.T, st *store.Store, topic, runID string) int {
	t.Helper()
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM event_log WHERE topic=? AND entity_id=?`, topic, runID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// fixBudget is the count of fix prompts that the gate sends in one run.
const fixBudget = 5

// fakeExhaustFixes prints the completion line once, then again after each
// fix prompt, and never fixes the file.
func fakeExhaustFixes() string {
	return `echo "$TREBI_RUN_COMPLETE"` + strings.Repeat("\nwaitfix\necho \"$TREBI_RUN_COMPLETE\"", fixBudget) + "\n"
}

func addJobRow(t *testing.T, st *store.Store, id string) {
	t.Helper()
	if _, err := st.DB().Exec(`INSERT INTO job_index (id, workspace_id, name, path, updated_at) VALUES (?, 'ws', ?, 'p', ?)`,
		id, id, time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
}
