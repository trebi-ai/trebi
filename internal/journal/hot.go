package journal

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/trebi-ai/trebi/internal/audience"
)

// HotConfig is the threshold of the hot match. config.RelatedValues holds
// the defaults.
type HotConfig struct {
	Window      time.Duration
	MaxLines    int
	NoteRunes   int
	RareRatio   float64
	RareMinDocs int
	CommonRatio float64
	MinNormal   int
	MaxTerms    int
}

// HotQuery is one hot match: the words of a message against the rows of the
// family in the window.
type HotQuery struct {
	WorkspaceID string
	Scope       ReadScope
	Text        string
	// Previous is the message before Text in the same chat. Its words help a
	// short reply.
	Previous            string
	ExcludeRun          string
	ExcludeConversation string
	ExcludeOwner        string
	// Shown holds the ids that the session already got.
	Shown  map[string]bool
	Caller Caller
	People audience.People
	Now    time.Time
	Config HotConfig
	// CountOnly leaves Text empty and skips PlaceLabel lookups.
	CountOnly bool
}

// HotLine is one line of the related block.
type HotLine struct {
	ID      string
	Kind    Kind
	Text    string
	Matched []string
	Owner   string
	At      time.Time
}

// NoteLine renders one note as it appears in ## Recent notes and in the full
// linked folder text: "- [YYYY-MM-DD HH:MM] <kind>: <text>" in UTC.
func NoteLine(e Entry) string {
	return "- [" + e.At.UTC().Format("2006-01-02 15:04") + "] " + string(e.Kind) + ": " + oneLine(e.Text)
}

// HotResult is the result of a hot match. Terms are the searched words, the
// rarest first; Rare is the rare part of them. Dropped holds the ids of at
// most 10 hits under the threshold.
type HotResult struct {
	Terms   []string
	Rare    []string
	Lines   []HotLine
	Dropped []string
}

const (
	hotSearchLimit = 20
	hotDropped     = 10
	hotStateRunes  = 120
)

// hotTerm is one search term with its document frequency and its class.
type hotTerm struct {
	word string
	df   int
	rare bool
}

// Hot returns the rows of the window that match the words of q.Text and
// q.Previous above the threshold, at most Config.MaxLines. No term gives an
// empty result and no error. The match is a word match with no model.
func (s *Service) Hot(ctx context.Context, q HotQuery) (HotResult, error) {
	var res HotResult
	words := q.words()
	if len(words) == 0 {
		return res, nil
	}
	kept, err := s.classify(ctx, words, q.Config)
	if err != nil {
		return HotResult{}, err
	}
	if len(kept) == 0 {
		return res, nil
	}
	for _, t := range kept {
		res.Terms = append(res.Terms, t.word)
		if t.rare {
			res.Rare = append(res.Rare, t.word)
		}
	}
	since := q.Now.Add(-q.Config.Window)
	hits, err := s.Search(ctx, Query{
		WorkspaceID: q.WorkspaceID, Scope: q.Scope, Text: strings.Join(res.Terms, " "), Since: since,
		ExcludeRun: q.ExcludeRun, ExcludeConversation: q.ExcludeConversation, ExcludeOwner: q.ExcludeOwner,
		Caller: q.Caller, Records: true, Group: true, Limit: hotSearchLimit,
	})
	if err != nil {
		return HotResult{}, err
	}
	for _, h := range hits {
		if h.At.Before(since) || q.Shown[h.ID] {
			continue
		}
		if !passes(h.Matched, kept, q.Config.MinNormal) {
			if len(res.Dropped) < hotDropped {
				res.Dropped = append(res.Dropped, h.ID)
			}
			continue
		}
		if len(res.Lines) >= q.Config.MaxLines {
			continue
		}
		line := HotLine{ID: h.ID, Kind: h.Kind, Matched: h.Matched, Owner: cmp.Or(h.Owner, h.OwnerID), At: h.At}
		if !q.CountOnly {
			line.Text = s.hotLine(ctx, h, q)
		}
		res.Lines = append(res.Lines, line)
	}
	return res, nil
}

// words are the terms of the text and of the previous message, once each.
// A number of fewer than 3 digits goes.
func (q HotQuery) words() []string {
	var words []string
	for _, w := range append(Terms(q.Text), Terms(q.Previous)...) {
		if slices.Contains(words, w) || (isDigits(w) && utf8.RuneCountInString(w) < 3) {
			continue
		}
		words = append(words, w)
	}
	return words
}

// classify reads the document frequency of each word and keeps the rare and
// the normal words, at most MaxTerms, the lowest frequency first. A word that
// no row has and a common word go.
func (s *Service) classify(ctx context.Context, words []string, c HotConfig) ([]hotTerm, error) {
	var n int
	if err := s.st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM journal`).Scan(&n); err != nil {
		return nil, fmt.Errorf("journal count: %w", err)
	}
	rareCut := max(float64(c.RareMinDocs), c.RareRatio*float64(n))
	commonCut := c.CommonRatio * float64(n)
	var kept []hotTerm
	for _, w := range words {
		df, err := s.docFreq(ctx, w)
		if err != nil {
			return nil, err
		}
		switch {
		case df == 0:
		case float64(df) <= rareCut:
			kept = append(kept, hotTerm{word: w, df: df, rare: true})
		case float64(df) <= commonCut:
			kept = append(kept, hotTerm{word: w, df: df})
		}
	}
	slices.SortStableFunc(kept, func(a, b hotTerm) int { return cmp.Compare(a.df, b.df) })
	if c.MaxTerms > 0 && len(kept) > c.MaxTerms {
		kept = kept[:c.MaxTerms]
	}
	return kept, nil
}

// docFreq is the count of rows that hold the word. A word of 4 runes or more
// also counts each word that starts with it, as Search does.
func (s *Service) docFreq(ctx context.Context, w string) (int, error) {
	var df int
	var err error
	if utf8.RuneCountInString(w) < prefixRunes {
		err = s.st.DB().QueryRowContext(ctx, `SELECT COALESCE(SUM(doc), 0) FROM journal_vocab WHERE term = ?`, w).Scan(&df)
	} else {
		err = s.st.DB().QueryRowContext(ctx, `SELECT COALESCE(SUM(doc), 0) FROM journal_vocab WHERE term >= ? AND term < ?`,
			w, w+string(unicode.MaxRune)).Scan(&df)
	}
	if err != nil {
		return 0, fmt.Errorf("journal vocab %q: %w", w, err)
	}
	return df, nil
}

// passes reports a hit that matches one rare term, or at least minNormal
// distinct normal terms.
func passes(matched []string, kept []hotTerm, minNormal int) bool {
	normal := 0
	for _, t := range kept {
		long := utf8.RuneCountInString(t.word) >= prefixRunes
		if !slices.ContainsFunc(matched, func(w string) bool { return w == t.word || (long && strings.HasPrefix(w, t.word)) }) {
			continue
		}
		if t.rare {
			return true
		}
		normal++
	}
	return normal >= max(minNormal, 1)
}

func isDigits(w string) bool {
	return strings.IndexFunc(w, func(r rune) bool { return !unicode.IsDigit(r) }) < 0
}

// artifactHead reads "<title> (<name> v<n>, <kind>)" from the first line of
// an artifact row.
var artifactHead = regexp.MustCompile(`^(.*) \(([^()]+ v\d+), [^()]+\)`)

// hotLine renders one line with no model. A message line names the person,
// the chat, and the matched words, never the text.
func (s *Service) hotLine(ctx context.Context, h Hit, q HotQuery) string {
	when := hotWhen(h.At, q.Now)
	owner := cmp.Or(h.Owner, h.OwnerID)
	matched := "Matched: " + strings.Join(h.Matched, ", ") + "."
	var line string
	switch {
	case h.Kind == KindMessage:
		place := "a chat"
		if h.Place.Room != "" {
			place = s.PlaceLabel(ctx, h.Place)
			if h.Place.Instance == audience.InstanceUI {
				place = `the app chat "` + place + `"`
			}
		}
		line = fmt.Sprintf("%s wrote in %s, %s. %s", hotPerson(h, q.People), place, when, matched)
	case h.Kind.IsNote():
		line = fmt.Sprintf("Note (%s) by %s, %s: %s", h.Kind, owner, when, cutRunes(oneLine(h.Text), q.Config.NoteRunes))
	case h.Kind == KindArtifact:
		head, _, _ := strings.Cut(h.Text, "\n")
		if m := artifactHead.FindStringSubmatch(head); m != nil {
			head = `"` + m[1] + `" (` + m[2] + `)`
		} else if i := strings.Index(head, ")"); i >= 0 {
			head = head[:i+1]
		}
		line = fmt.Sprintf("Artifact %s, saved %s by %s. %s", head, when, owner, matched)
	case h.Kind == KindState && strings.HasPrefix(h.ID, recordPrefix):
		line = fmt.Sprintf("Record %s of %s, changed %s. %s", h.Ref, owner, when, matched)
	case h.Kind == KindState:
		line = fmt.Sprintf("State %s by %s, %s. %s", cutRunes(oneLine(h.Text), hotStateRunes), owner, when, matched)
	default:
		// The run text holds the trigger summary, which can be message text.
		line = fmt.Sprintf("Run of %s, %s. %s", owner, when, matched)
	}
	return oneLine(line) + " [" + h.ID + "]"
}

// hotPerson names the sender of a message hit: the person, the admins for a
// UI row, the owner for a reply of the agent, else "someone".
func hotPerson(h Hit, people audience.People) string {
	switch m := audience.Member(h.Person); {
	case h.Person == "":
		return cmp.Or(h.Owner, "someone")
	case m == audience.Admins:
		var names []string
		for _, a := range people.Resolve(audience.Audience{Members: []audience.Member{m}}).Members {
			if n := people.Name(a); n != "" {
				names = append(names, n)
			}
		}
		if len(names) > 0 {
			return strings.Join(names, " or ")
		}
	default:
		if n := people.Name(m); n != "" {
			return n
		}
	}
	return "someone"
}

// hotWhen is "15:04" for a time of today, else "Jan 2 15:04", in the local
// time zone of the daemon.
func hotWhen(at, now time.Time) string {
	at, now = at.Local(), now.Local()
	if y, m, d := at.Date(); y == now.Year() && m == now.Month() && d == now.Day() {
		return at.Format("15:04")
	}
	return at.Format("Jan 2 15:04")
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func cutRunes(s string, n int) string {
	if n <= 0 || utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

// PlaceLabel is the one name of a chat: the conversation title for an app
// chat (at most 40 runes), else the title of a thread of the room, else the
// room name of its newest event, else the room id. The caller adds words
// such as "the app chat".
func (s *Service) PlaceLabel(ctx context.Context, place audience.Place) string {
	db := s.st.DB()
	if place.Instance == audience.InstanceUI {
		var title sql.NullString
		err := db.QueryRowContext(ctx, `SELECT title FROM conversations WHERE id = ?`, place.Room).Scan(&title)
		if t := oneLine(title.String); err == nil && t != "" {
			return cutRunes(t, 40)
		}
		return place.Room
	}
	var name string
	err := db.QueryRowContext(ctx, `SELECT title FROM channel_threads WHERE instance = ? AND room = ? AND title <> ''
		ORDER BY CASE WHEN thread = '' THEN 0 ELSE 1 END, last_activity_at DESC LIMIT 1`, place.Instance, place.Room).Scan(&name)
	if err == nil && strings.TrimSpace(name) != "" {
		return strings.TrimSpace(name)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return place.Room
	}
	rows, err := db.QueryContext(ctx, `SELECT COALESCE(raw_json, '') FROM events WHERE instance = ? AND room = ?
		ORDER BY received_at DESC LIMIT 20`, place.Instance, place.Room)
	if err != nil {
		return place.Room
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		if rows.Scan(&raw) != nil {
			break
		}
		var ev struct {
			Room struct {
				Name string `json:"name"`
			} `json:"room"`
		}
		if json.Unmarshal([]byte(raw), &ev) == nil && strings.TrimSpace(ev.Room.Name) != "" {
			return strings.TrimSpace(ev.Room.Name)
		}
	}
	return place.Room
}
