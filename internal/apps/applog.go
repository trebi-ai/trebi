package apps

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi/internal/artifacts"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/redact"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/streamlog"
)

// The sources of the log of an app.
const (
	SourceService = "service"
	SourcePage    = "page"
	SourceTrebi   = "trebi"
)

// The levels of a line, lowest first.
const (
	LogDebug = "debug"
	LogInfo  = "info"
	LogWarn  = "warn"
	LogError = "error"
)

// Limits of the app log.
const (
	// MaxLogDetail is the longest time of detailed logs.
	MaxLogDetail    = 120 * time.Minute
	defaultLogLines = 200
	maxLogLines     = 5000
	trebiLogCap     = 5 << 20
	pageLogCap      = 2 << 20
	msgCap          = 2 << 10
	stackCap        = 8 << 10
	followEvery     = 250 * time.Millisecond

	errorBurst    = 10 // error lines in errorWindow that tell the owner
	errorWindow   = 10 * time.Minute
	errorQuiet    = time.Hour // the least time between two notices of one app
	maxErrorCount = 1000      // the most error lines that one app keeps in memory
)

// LogLine is one line of the log of an app.
type LogLine struct {
	TS     time.Time      `json:"ts"`
	Level  string         `json:"level,omitempty"`
	Source string         `json:"source,omitempty"`
	Event  string         `json:"event,omitempty"`
	Msg    string         `json:"msg,omitempty"`
	Trace  string         `json:"trace,omitempty"`
	Thread string         `json:"thread,omitempty"`
	Viewer string         `json:"viewer,omitempty"`
	Caller string         `json:"caller,omitempty"`
	Op     string         `json:"op,omitempty"`
	Status string         `json:"status,omitempty"`
	MS     int64          `json:"ms,omitempty"`
	Err    string         `json:"err,omitempty"`
	Stack  string         `json:"stack,omitempty"`
	Fields map[string]any `json:"fields,omitempty"`
}

// LogQuery filters the log of an app. A zero field does not filter.
type LogQuery struct {
	Sources []string
	Level   string // this level and higher
	Trace   string
	Thread  string
	Q       string // a text of the line, any case
	Since   time.Time
	Until   time.Time
	Limit   int // 200 by default, 5000 at most
	Cursor  string
}

// redactSource gives the secret values of an app to hide.
type redactSource interface {
	Redactor(ctx context.Context, artifactID string) *redact.Set
}

// logApps reads an app, and keeps the end time of its detailed logs.
type logApps interface {
	Get(ctx context.Context, artifactID string) (App, error)
	LogDetailUntil(ctx context.Context, artifactID string) (time.Time, error)
	SetLogDetailUntil(ctx context.Context, artifactID string, until time.Time) error
}

// errorNotifier tells the owner of an app that it has many errors. *Notifier implements it.
type errorNotifier interface {
	AppErrors(ctx context.Context, a App, count int) error
}

// appErrors are the recent error lines of one app.
type appErrors struct {
	at   []time.Time
	told time.Time
}

// AppLog is the log of each app: three files, one line form, and one reader.
type AppLog struct {
	redact redactSource
	apps   logApps
	now    func() time.Time
	// One writer of a file at a time. A page does not hold up a line of Trebi.
	trebiMu, pageMu sync.Mutex

	errMu    sync.Mutex
	errors   map[string]*appErrors
	notifier errorNotifier // nil: nobody hears of errors
}

// NewAppLog makes the app log.
func NewAppLog(r redactSource, a logApps) *AppLog {
	return &AppLog{redact: r, apps: a, now: time.Now, errors: map[string]*appErrors{}}
}

// NotifyErrors sets who hears of many errors. Call it before the apps run.
func (l *AppLog) NotifyErrors(n errorNotifier) { l.notifier = n }

// Write adds a line of Trebi.
func (l *AppLog) Write(ctx context.Context, artifactID string, x LogLine) error {
	x.Source = SourceTrebi
	return l.add(ctx, artifactID, &l.trebiMu, streamlog.NewCapped(home.AppTrebiLogPath(artifactID), trebiLogCap), []LogLine{x})
}

// writeTrebi writes a line of Trebi, also after ctx ended. A failed write goes to the daemon log.
func (s *Service) writeTrebi(ctx context.Context, artifactID string, x LogLine) {
	if err := s.applog.Write(context.WithoutCancel(ctx), artifactID, x); err != nil {
		s.log.WarnContext(ctx, "app log", "artifact_id", artifactID, "err", err)
	}
}

// Read gives the newest lines that match q, oldest first. The second result
// is the cursor of the older lines, or "". Errors: artifacts.ErrBadCursor.
func (l *AppLog) Read(ctx context.Context, artifactID string, q LogQuery) ([]LogLine, string, error) {
	before, skip, err := parseLogCursor(q.Cursor)
	if err != nil {
		return nil, "", err
	}
	limit := q.limit()
	out := []LogLine{}
	for _, f := range q.files(artifactID) {
		if err := ctx.Err(); err != nil {
			return nil, "", err
		}
		lines, err := f.newest(q, before, limit+skip+1)
		if err != nil {
			return nil, "", err
		}
		out = append(out, lines...)
	}
	// Newest first. Lines of one time keep the order of their sources.
	slices.SortStableFunc(out, func(a, b LogLine) int { return b.TS.Compare(a.TS) })
	drop := 0
	for drop < skip && drop < len(out) && out[drop].TS.Equal(before) {
		drop++
	}
	out = out[drop:]
	next := ""
	if len(out) > limit {
		out = out[:limit]
		oldest, n := out[limit-1].TS, 0
		for i := limit - 1; i >= 0 && out[i].TS.Equal(oldest); i-- {
			n++
		}
		if oldest.Equal(before) {
			n += skip
		}
		next = strconv.FormatInt(oldest.UnixNano(), 10) + "." + strconv.Itoa(n)
	}
	slices.Reverse(out)
	return out, next, nil
}

// Follow gives the newest lines that match q, then each new one, until ctx
// ends or fn fails. It does not use q.Cursor.
func (l *AppLog) Follow(ctx context.Context, artifactID string, q LogQuery, fn func(LogLine)) error {
	files := q.files(artifactID)
	readers := make([]*streamlog.Reader, len(files))
	for i, f := range files {
		readers[i] = streamlog.New(f.path).Open()
		defer readers[i].Close()
	}
	read := func(next func(*streamlog.Reader) ([]string, error)) ([]LogLine, error) {
		var out []LogLine
		for i, f := range files {
			rows, err := next(readers[i])
			if err != nil {
				return nil, err
			}
			for _, row := range rows {
				if x, ok := f.parse([]byte(row)); ok && q.match(x) {
					out = append(out, x)
				}
			}
		}
		slices.SortStableFunc(out, func(a, b LogLine) int { return a.TS.Compare(b.TS) })
		return out, nil
	}
	lines, err := read(func(r *streamlog.Reader) ([]string, error) { return r.Tail(maxLogLines) })
	if err != nil {
		return err
	}
	lines = lines[max(0, len(lines)-q.limit()):]
	tick := time.NewTicker(followEvery)
	defer tick.Stop()
	for {
		for _, x := range lines {
			fn(x)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
		if lines, err = read((*streamlog.Reader).Next); err != nil {
			return err
		}
	}
}

// Detail turns detailed logs on for d, or off with 0, and gives the end time.
// Errors: *artifacts.InvalidError on the field minutes, artifacts.ErrNotFound.
func (l *AppLog) Detail(ctx context.Context, artifactID string, d time.Duration) (time.Time, error) {
	if d < 0 || d > MaxLogDetail {
		return time.Time{}, &artifacts.InvalidError{Fields: []artifacts.FieldError{{Field: "minutes",
			Message: fmt.Sprintf("must be from 0 to %d", int(MaxLogDetail.Minutes()))}}}
	}
	var until time.Time
	if d > 0 {
		until = l.now().Add(d).UTC().Truncate(time.Second)
	}
	return until, l.apps.SetLogDetailUntil(ctx, artifactID, until)
}

// DetailUntil is the end of the detailed logs, or zero when they are off.
func (l *AppLog) DetailUntil(ctx context.Context, artifactID string) (time.Time, error) {
	until, err := l.apps.LogDetailUntil(ctx, artifactID)
	if err != nil || !until.After(l.now()) {
		return time.Time{}, err
	}
	return until, nil
}

// Detailed reports whether detailed logs are on. A failed read is off.
func (l *AppLog) Detailed(ctx context.Context, artifactID string) bool {
	until, err := l.DetailUntil(ctx, artifactID)
	return err == nil && !until.IsZero()
}

// writePages adds lines of pages of the app, and hides the secrets in them. Only the writer of Insights calls it.
func (l *AppLog) writePages(ctx context.Context, artifactID string, lines []LogLine) error {
	if len(lines) == 0 {
		return nil
	}
	return l.add(ctx, artifactID, &l.pageMu, streamlog.NewCapped(home.AppPageLogPath(artifactID), pageLogCap), lines)
}

// add writes the lines, which are all of one source, to f.
func (l *AppLog) add(ctx context.Context, artifactID string, mu *sync.Mutex, f streamlog.File, lines []LogLine) error {
	hide := l.redact.Redactor(ctx, artifactID)
	// Runs after the unlock: the notice reads the log.
	defer func() {
		for _, x := range lines {
			l.count(ctx, artifactID, x.Level)
		}
	}()
	mu.Lock()
	defer mu.Unlock()
	now := l.now().UTC()
	rows := make([]string, len(lines))
	for i := range lines {
		x := &lines[i]
		// Redact before the cut: a cut value does not match.
		x.Msg = cutText(hide.String(x.Msg), msgCap)
		x.Stack = cutText(hide.String(x.Stack), stackCap)
		x.Err = cutText(hide.String(x.Err), stackCap)
		x.TS = now
		raw, err := json.Marshal(x)
		if err != nil {
			return err
		}
		if raw = hide.Bytes(raw); len(raw) > streamlog.LineCap {
			x.Fields = map[string]any{"cut": true}
			if raw, err = json.Marshal(x); err != nil {
				return err
			}
			raw = hide.Bytes(raw)
		}
		rows[i] = string(raw)
	}
	return f.AppendAll(now, lines[0].Source, rows)
}

// count counts an error line of an app, and tells the notifier of a burst.
func (l *AppLog) count(ctx context.Context, artifactID, level string) {
	if level != LogError || l.notifier == nil {
		return
	}
	l.errMu.Lock()
	e := l.errors[artifactID]
	if e == nil {
		e = &appErrors{}
		l.errors[artifactID] = e
	}
	now := l.now()
	e.at = slices.DeleteFunc(append(e.at, now), func(t time.Time) bool { return now.Sub(t) >= errorWindow })
	e.at = e.at[max(0, len(e.at)-maxErrorCount):]
	n := len(e.at)
	tell := n >= errorBurst && now.Sub(e.told) >= errorQuiet
	if tell {
		e.told = now
	}
	l.errMu.Unlock()
	if !tell {
		return
	}
	ctx = context.WithoutCancel(ctx)
	a, err := l.apps.Get(ctx, artifactID)
	if err == nil {
		err = l.notifier.AppErrors(ctx, a, n)
	}
	if err != nil {
		slog.WarnContext(ctx, "app errors notice", "source", "apps", "artifact_id", artifactID, "err", err)
	}
}

// countService gives the count of the lines that the service of an app writes.
func (l *AppLog) countService(artifactID string) func(context.Context, string, string) {
	return func(ctx context.Context, stream, line string) {
		l.count(ctx, artifactID, ParseServiceLine(stream, line).Level)
	}
}

// ParseServiceLine gives the line form of a line that a service wrote. A JSON
// object keeps its keys; other text is the msg of an output line.
func ParseServiceLine(stream, raw string) LogLine {
	x := LogLine{Source: SourceService, Level: LogInfo}
	if stream != "stdout" {
		x.Level = LogWarn
	}
	var m map[string]any
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if !strings.HasPrefix(strings.TrimSpace(raw), "{") || !json.Valid([]byte(raw)) || dec.Decode(&m) != nil {
		x.Event, x.Msg = "output", raw
		return x
	}
	take := func(key string) string {
		v, ok := m[key].(string)
		if ok {
			delete(m, key)
		}
		return v
	}
	x.Level = serviceLevel(take("level"), x.Level)
	if ts, err := time.Parse(time.RFC3339Nano, take("ts")); err == nil {
		x.TS = ts
	}
	x.Event, x.Msg, x.Trace, x.Thread = take("event"), take("msg"), take("trace"), take("thread")
	x.Viewer, x.Caller, x.Op = take("viewer"), take("caller"), take("op")
	x.Err, x.Stack = take("err"), take("stack")
	x.Status = take("status")
	if n, ok := m["status"].(json.Number); ok {
		x.Status = n.String()
		delete(m, "status")
	}
	if n, ok := m["ms"].(json.Number); ok {
		f, _ := n.Float64() // a number too large for a float is no time
		x.MS = int64(f)
		delete(m, "ms")
	}
	delete(m, "source") // the file names the source
	fields, ok := m["fields"].(map[string]any)
	if ok {
		delete(m, "fields")
	} else {
		fields = map[string]any{}
	}
	for k, v := range m {
		fields[k] = v
	}
	if len(fields) > 0 {
		x.Fields = fields
	}
	if x.Event == "" {
		x.Event = "output"
		x.Msg = cmp.Or(x.Msg, x.Err, raw)
	}
	return x
}

// pageLine is a line of a page of the app. The trace is the one of the line, else the one of the call.
func pageLine(viewer, trace string, in core.PageLogLine) LogLine {
	var fields map[string]any
	_ = json.Unmarshal(in.Fields, &fields) // fields that are not an object are lost
	if in.URL != "" {
		if fields == nil {
			fields = map[string]any{}
		}
		fields["url"] = in.URL
	}
	return LogLine{Source: SourcePage, Level: serviceLevel(in.Level, LogInfo), Event: in.Event,
		Msg: in.Msg, Trace: cmp.Or(in.Trace, trace), Viewer: viewer, Err: in.Err, Stack: in.Stack, Fields: fields}
}

// serviceLevel maps the level name of a service line, else def.
func serviceLevel(name, def string) string {
	switch name = strings.ToLower(name); name {
	case LogDebug, LogInfo, LogWarn, LogError:
		return name
	case "warning":
		return LogWarn
	case "critical", "fatal":
		return LogError
	}
	return def
}

// logFile is one file of the log of an app.
type logFile struct{ source, path string }

// files lists the files of the sources of q.
func (q LogQuery) files(artifactID string) []logFile {
	all := []logFile{
		{SourceService, home.AppLogPath(artifactID)},
		{SourcePage, home.AppPageLogPath(artifactID)},
		{SourceTrebi, home.AppTrebiLogPath(artifactID)},
	}
	if len(q.Sources) == 0 {
		return all
	}
	return slices.DeleteFunc(all, func(f logFile) bool { return !slices.Contains(q.Sources, f.source) })
}

func (q LogQuery) limit() int { return min(cmp.Or(max(q.Limit, 0), defaultLogLines), maxLogLines) }

func (q LogQuery) match(x LogLine) bool {
	if logRank(x.Level) < logRank(q.Level) || q.Trace != "" && x.Trace != q.Trace || q.Thread != "" && x.Thread != q.Thread ||
		!q.Since.IsZero() && x.TS.Before(q.Since) || !q.Until.IsZero() && x.TS.After(q.Until) {
		return false
	}
	if q.Q == "" {
		return true
	}
	texts := []string{x.Event, x.Msg, x.Err, x.Stack, x.Op, x.Status}
	if x.Fields != nil {
		b, _ := json.Marshal(x.Fields) // the fields came from JSON
		texts = append(texts, string(b))
	}
	return strings.Contains(strings.ToLower(strings.Join(texts, "\n")), strings.ToLower(q.Q))
}

// parse reads one row of the file. ok is false for a broken row.
func (f logFile) parse(raw []byte) (LogLine, bool) {
	var row streamlog.Row
	if json.Unmarshal(raw, &row) != nil {
		return LogLine{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, row.T)
	if err != nil {
		return LogLine{}, false
	}
	var x LogLine
	if f.source == SourceService {
		x = ParseServiceLine(row.Stream, row.Line)
	} else if json.Unmarshal([]byte(row.Line), &x) != nil {
		return LogLine{}, false
	}
	x.TS = at // the time of the write orders the files
	return x, true
}

// newest reads the file from its end, then its old file, and gives at most n
// matching lines, newest first. A before that is set drops the newer lines.
func (f logFile) newest(q LogQuery, before time.Time, n int) ([]LogLine, error) {
	var out []LogLine
	for _, path := range []string{f.path, f.path + ".1"} {
		data, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for len(data) > 0 && len(out) < n {
			data = bytes.TrimSuffix(data, []byte("\n"))
			i := bytes.LastIndexByte(data, '\n')
			x, ok := f.parse(data[i+1:])
			data = data[:i+1]
			if !ok {
				continue
			}
			if !q.Since.IsZero() && x.TS.Before(q.Since) {
				return out, nil
			}
			if (before.IsZero() || !x.TS.After(before)) && q.match(x) {
				out = append(out, x)
			}
		}
		if len(out) >= n {
			break
		}
	}
	return out, nil
}

// logRank orders the levels. No level ranks below debug.
func logRank(level string) int {
	return slices.Index([]string{LogDebug, LogInfo, LogWarn, LogError}, level) + 1
}

// parseLogCursor reads "<unix nanoseconds>.<lines of that time already given>".
func parseLogCursor(c string) (time.Time, int, error) {
	if c == "" {
		return time.Time{}, 0, nil
	}
	a, b, _ := strings.Cut(c, ".")
	ns, err := strconv.ParseInt(a, 10, 64)
	skip, err2 := strconv.Atoi(b)
	if err != nil || err2 != nil || skip < 0 || skip > 1<<20 {
		return time.Time{}, 0, fmt.Errorf("%w: %q", artifacts.ErrBadCursor, c)
	}
	return time.Unix(0, ns), skip, nil
}

// cutText cuts s to n bytes at a rune.
func cutText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}

// AppLog is the log of the apps.
func (s *Service) AppLog() *AppLog { return s.applog }

// Redactor gives the secret values that the app gets. It is nil when the app
// has none, or when no source gives them now.
func (s *Service) Redactor(ctx context.Context, artifactID string) *redact.Set {
	s.hiddenMu.Lock()
	set := s.hidden[artifactID]
	s.hiddenMu.Unlock()
	if set != nil || s.sup == nil {
		return set
	}
	a, err := s.Get(ctx, artifactID)
	if err != nil || len(a.Manifest.Secrets) == 0 {
		return nil
	}
	used, err := s.sup.expandSecrets(ctx, a, secrets.Use{WorkspaceID: a.Workspace, Actor: actorPrefix + a.Name, NoActivity: true})
	if err != nil {
		s.log.WarnContext(ctx, "app log secrets", "artifact_id", artifactID, "err", err)
		return nil
	}
	return s.hide(artifactID, used)
}

// hide adds the values that a start of the app used to its Redactor.
func (s *Service) hide(artifactID string, used map[string]secrets.Secret) *redact.Set {
	s.hiddenMu.Lock()
	defer s.hiddenMu.Unlock()
	set := s.hidden[artifactID]
	if set == nil {
		set = redact.New(used)
		if s.hidden == nil {
			s.hidden = map[string]*redact.Set{}
		}
		s.hidden[artifactID] = set
		return set
	}
	set.Add(used)
	return set
}

// LogDetailUntil is the stored end of the detailed logs; zero when never set.
func (s *Service) LogDetailUntil(ctx context.Context, artifactID string) (time.Time, error) {
	var v string
	err := s.st.DB().QueryRowContext(ctx, `SELECT log_detail_until FROM apps WHERE artifact_id=?`, artifactID).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, artifacts.ErrNotFound
	}
	if err != nil || v == "" {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339, v)
}

// SetLogDetailUntil stores the end of the detailed logs; zero clears it.
func (s *Service) SetLogDetailUntil(ctx context.Context, artifactID string, until time.Time) error {
	v := ""
	if !until.IsZero() {
		v = until.UTC().Format(time.RFC3339)
	}
	res, err := s.st.DB().ExecContext(ctx, `UPDATE apps SET log_detail_until=? WHERE artifact_id=?`, v, artifactID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return artifacts.ErrNotFound
	}
	return err
}
