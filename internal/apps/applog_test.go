package apps

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/redact"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/streamlog"
)

const logSecret = "s3cret-value-9999"

// logStore is the secrets, the app, and the detail time of the app log tests.
type logStore struct{ until time.Time }

func (*logStore) Redactor(context.Context, string) *redact.Set {
	return redact.New(map[string]secrets.Secret{"KEY": logSecret})
}
func (s *logStore) LogDetailUntil(context.Context, string) (time.Time, error) { return s.until, nil }
func (*logStore) Get(_ context.Context, id string) (App, error)               { return App{ArtifactID: id}, nil }
func (s *logStore) SetLogDetailUntil(_ context.Context, _ string, t time.Time) error {
	s.until = t
	return nil
}

func TestAppLogWriteRedacts(t *testing.T) {
	t.Setenv("TREBI_HOME", t.TempDir()) // a second pass of -count must not see the first
	l := NewAppLog(&logStore{}, &logStore{})
	const id = "art_redact"
	err := l.Write(t.Context(), id, LogLine{Level: LogError, Msg: "key " + logSecret, Stack: strings.Repeat("x", 3*stackCap),
		Fields: map[string]any{"v": logSecret}})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(home.AppTrebiLogPath(id))
	if err != nil || strings.Contains(string(raw), logSecret) {
		t.Fatalf("the file holds the value: %v", err)
	}
	got, _, err := l.Read(t.Context(), id, LogQuery{})
	if err != nil || len(got) != 1 {
		t.Fatalf("read: %d %v", len(got), err)
	}
	x := got[0]
	if x.Source != SourceTrebi || x.Msg != "key "+redact.Marker("KEY") || x.Fields["v"] != redact.Marker("KEY") || len(x.Stack) != stackCap {
		t.Fatalf("line: %s %q %v stack %d", x.Source, x.Msg, x.Fields, len(x.Stack))
	}
}

func TestAppLogReadMerge(t *testing.T) {
	t.Setenv("TREBI_HOME", t.TempDir()) // a second pass of -count must not see the first
	l := NewAppLog(&logStore{}, &logStore{})
	const id = "art_merge"
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	at := func(n int) time.Time { return base.Add(time.Duration(n) * time.Second) }
	service := func(path string, n int, stream, line string) {
		t.Helper()
		if err := streamlog.New(path).Append(at(n), stream, line); err != nil {
			t.Fatal(err)
		}
	}
	write := func(n int, x LogLine) {
		t.Helper()
		l.now = func() time.Time { return at(n) }
		if err := l.Write(t.Context(), id, x); err != nil {
			t.Fatal(err)
		}
	}
	old := home.AppLogPath(id) + ".1"
	service(old, 0, "stdout", "m0")
	service(old, 1, "stderr", "m1")
	service(home.AppLogPath(id), 4, "stdout", `{"msg":"m4","level":"error","trace":"tr_a"}`)
	write(2, LogLine{Msg: "m2", Trace: "tr_a"})
	write(3, LogLine{Source: SourcePage, Msg: "m3", Level: LogError, Fields: map[string]any{"route": "/Cart"}})
	write(4, LogLine{Msg: "m4b"}) // the same time as m4

	msgs := func(lines []LogLine) string {
		var out []string
		for _, x := range lines {
			out = append(out, x.Msg)
		}
		return strings.Join(out, " ")
	}
	for name, tc := range map[string]struct {
		q    LogQuery
		want string
	}{
		"all":    {LogQuery{}, "m0 m1 m2 m3 m4b m4"},
		"source": {LogQuery{Sources: []string{SourcePage, SourceTrebi}}, "m2 m3 m4b"},
		"level":  {LogQuery{Level: LogWarn}, "m1 m3 m4"},
		"trace":  {LogQuery{Trace: "tr_a"}, "m2 m4"},
		"q":      {LogQuery{Q: "cart"}, "m3"},
		"times":  {LogQuery{Since: at(2), Until: at(3)}, "m2 m3"},
	} {
		got, next, err := l.Read(t.Context(), id, tc.q)
		if err != nil || msgs(got) != tc.want || next != "" {
			t.Errorf("%s: %q %q %v, want %q", name, msgs(got), next, err, tc.want)
		}
	}
	// Pages of one line cross a shared time and the old file.
	var pages []string
	for q := (LogQuery{Limit: 1}); ; {
		got, next, err := l.Read(t.Context(), id, q)
		if err != nil {
			t.Fatal(err)
		}
		pages = append(pages, msgs(got))
		if next == "" || len(pages) > 10 {
			break
		}
		q.Cursor = next
	}
	if want := []string{"m4", "m4b", "m3", "m2", "m1", "m0"}; !slices.Equal(pages, want) {
		t.Fatalf("pages %v, want %v", pages, want)
	}
	if _, _, err := l.Read(t.Context(), id, LogQuery{Cursor: "x"}); !errors.Is(err, artifacts.ErrBadCursor) {
		t.Fatalf("a bad cursor: %v", err)
	}
}

func TestParseServiceLine(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		stream, raw string
		want        LogLine
	}{
		{"stdout", "hello", LogLine{Level: LogInfo, Event: "output", Msg: "hello"}},
		{"stderr", "boom", LogLine{Level: LogWarn, Event: "output", Msg: "boom"}},
		{"stdout", `{"level":"WARNING","event":"request","status":500,"ms":12,"op":"a","fields":{"a":"1"},"route":"/x"}`,
			LogLine{Level: LogWarn, Event: "request", Status: "500", MS: 12, Op: "a", Fields: map[string]any{"a": "1", "route": "/x"}}},
		{"stdout", `{"activity":"did"}`, LogLine{Level: LogInfo, Event: "output", Msg: `{"activity":"did"}`, Fields: map[string]any{"activity": "did"}}},
	} {
		tc.want.Source = SourceService
		got, _ := json.Marshal(ParseServiceLine(tc.stream, tc.raw))
		want, _ := json.Marshal(tc.want)
		if string(got) != string(want) {
			t.Errorf("%s: %s, want %s", tc.raw, got, want)
		}
	}
}

func TestAppLogDetail(t *testing.T) {
	t.Parallel()
	s := &logStore{}
	l := NewAppLog(s, s)
	now := time.Now()
	l.now = func() time.Time { return now }
	until, err := l.Detail(t.Context(), "a", 30*time.Minute)
	if err != nil || until.IsZero() || !l.Detailed(t.Context(), "a") {
		t.Fatalf("on: %v %v", until, err)
	}
	now = now.Add(31 * time.Minute)
	if l.Detailed(t.Context(), "a") {
		t.Fatal("still on after the end time")
	}
	var inv *artifacts.InvalidError
	if _, err := l.Detail(t.Context(), "a", 121*time.Minute); !errors.As(err, &inv) {
		t.Fatalf("121 minutes: %v", err)
	}
}

// errorCounts keeps the count of each notice.
type errorCounts []int

func (c *errorCounts) AppErrors(_ context.Context, _ App, count int) error {
	*c = append(*c, count)
	return nil
}

func TestAppLogErrorBurst(t *testing.T) {
	l := NewAppLog(&logStore{}, &logStore{})
	var got errorCounts
	l.NotifyErrors(&got)
	now := time.Now()
	l.now = func() time.Time { return now }
	const id = "art_burst"
	page := func(n int) {
		t.Helper()
		for range n {
			if err := l.Write(t.Context(), id, LogLine{Source: SourcePage, Level: LogError, Msg: "boom"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	service := &output{count: l.countService(id)}
	lines := func(stream, line string, n int) {
		service.lines(t.Context(), strings.NewReader(strings.Repeat(line+"\n", n)), stream)
		service.wg.Wait()
	}
	lines("stderr", "plain text is a warning", 20)
	page(5)
	lines("stdout", `{"level":"error","msg":"boom"}`, 4)
	if len(got) != 0 {
		t.Fatalf("9 errors: %v", got)
	}
	page(1)
	page(20)
	if !slices.Equal(got, errorCounts{10}) {
		t.Fatalf("in one hour: %v", got)
	}
	now = now.Add(errorQuiet)
	page(9)
	if len(got) != 1 {
		t.Fatalf("old errors count: %v", got)
	}
	page(1)
	if !slices.Equal(got, errorCounts{10, 10}) {
		t.Fatalf("after one hour: %v", got)
	}
}

// TestServiceLogs proves that the log of a service hides its secrets, and that
// an app with no service has a log.
func TestServiceLogs(t *testing.T) {
	r := newSupRig(t, testSupOptions(), true)
	ctx := context.Background()
	notes, err := saveApp(r.appServices, "ws1", "run-1", "notes", pageFiles())
	if err != nil {
		t.Fatal(err)
	}
	if lines, _, err := r.apps.Logs(ctx, notes.ArtifactID, LogQuery{}); err != nil || lines == nil || len(lines) != 0 {
		t.Fatalf("the log of a page: %v %v", lines, err)
	}
	if _, _, err = r.apps.Logs(ctx, "art_none", LogQuery{}); !errors.Is(err, artifacts.ErrNotFound) {
		t.Fatalf("the log of an app that is not there: %v", err)
	}
	// The detail time is a column of the row of the app.
	until, err := r.apps.AppLog().Detail(ctx, notes.ArtifactID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := r.apps.AppLog().DetailUntil(ctx, notes.ArtifactID); err != nil || !got.Equal(until) {
		t.Fatalf("detail until: %v %v, want %v", got, err, until)
	}
	o := &output{hide: redact.New(map[string]secrets.Secret{"KEY": logSecret}), log: streamlog.New(home.AppLogPath(notes.ArtifactID))}
	o.lines(ctx, strings.NewReader("key "+logSecret+"\n"), "stdout")
	o.wg.Wait()
	lines, _, err := r.apps.Logs(ctx, notes.ArtifactID, LogQuery{})
	if err != nil || len(lines) != 1 || lines[0].Msg != "key "+redact.Marker("KEY") {
		t.Fatalf("the line of the service: %v %v", lines, err)
	}
}
