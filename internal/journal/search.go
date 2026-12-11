package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/trebi-ai/trebi/internal/audience"
)

const (
	searchDefault    = 8
	searchMax        = 20
	journalCandidate = 200
	recordCandidate  = 50
	// prefixRunes is the shortest term that also matches as a prefix.
	prefixRunes = 4
	// markOpen and markClose wrap the matched words of highlight().
	markOpen, markClose = "\x01", "\x02"
)

// stopwords are the English and Portuguese words that Terms drops, in the
// folded form (lowercase, no diacritics), each between two spaces.
const stopwords = " about all also an and any are as at be been but by can did do does for from had has have he her him his how if in into is it its just me my no not of on or our out she so than that the their them then there these they this to too up us very was we were what when where which who will with you your " +
	"ao aos as ate com como da das de dela dele do dos ela elas ele eles em entre era essa esse esta este eu foi ha isso isto ja lhe mais mas meu minha muito na nao nas no nos num numa os ou para pela pelo por pra qual quando que quem se sem ser sao seu sim sobre sua tem ter um uma umas uns voce " //nolint:misspell // Portuguese words

// Terms returns the search words of text: lowercase, with no diacritics,
// with no English or Portuguese stopword, with no word of one rune, and with
// no duplicate. The order of the text stays.
func Terms(text string) []string {
	var out []string
	seen := map[string]bool{}
	for _, w := range strings.FieldsFunc(fold(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if utf8.RuneCountInString(w) < 2 || strings.Contains(stopwords, " "+w+" ") || seen[w] {
			continue
		}
		seen[w] = true
		out = append(out, w)
	}
	return out
}

// fold lowercases s and removes its diacritics, as the unicode61 tokenizer
// with remove_diacritics 2 does.
func fold(s string) string {
	var b strings.Builder
	for _, r := range norm.NFD.String(strings.ToLower(s)) {
		if !unicode.Is(unicode.Mn, r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// matchExpr is the FTS5 query of the terms: each term quoted, a term of 4
// runes or more as a prefix, all joined with OR.
func matchExpr(terms []string) string {
	parts := make([]string, len(terms))
	for i, t := range terms {
		parts[i] = `"` + strings.ReplaceAll(t, `"`, `""`) + `"`
		if utf8.RuneCountInString(t) >= prefixRunes {
			parts[i] += "*"
		}
	}
	return strings.Join(parts, " OR ")
}

// Caller is the place, the person, and the owner of the session that
// searches. A hit that shares one of them ranks higher.
type Caller struct {
	Place   audience.Place
	Person  string
	OwnerID string
}

// Query is one recall.
type Query struct {
	WorkspaceID string
	Scope       ReadScope
	Text        string
	Since       time.Time
	Kinds       []Kind
	// Room is <connection id>/<room id> or a room id.
	Room                string
	ExcludeRun          string
	ExcludeConversation string
	// ExcludeOwner leaves out the rows of this owner.
	ExcludeOwner string
	Caller       Caller
	// Records adds the live state rows of the family owners.
	Records bool
	// Group makes the message hits of one conversation one hit.
	Group bool
	// Limit defaults to 8 and is at most 20.
	Limit int
}

// Hit is one recall result. Text is empty for a message: a message shows only
// its snippet. A live state record has the kind state, an sr_ id, the ref
// <collection>/<key>, and At = its updated_at.
type Hit struct {
	ID             string         `json:"id"`
	Kind           Kind           `json:"kind"`
	At             time.Time      `json:"at"`
	OwnerID        string         `json:"owner_id"`
	Owner          string         `json:"owner"`
	RunID          string         `json:"run_id,omitempty"`
	ConversationID string         `json:"conversation_id,omitempty"`
	Place          audience.Place `json:"place"`
	Person         string         `json:"person,omitempty"`
	AudienceID     string         `json:"-"`
	Ref            string         `json:"ref,omitempty"`
	Text           string         `json:"text,omitempty"`
	Snippet        string         `json:"snippet"`
	Matched        []string       `json:"matched"`
	BM25           float64        `json:"bm25"`
	Score          float64        `json:"score"`
	// More is the count of other hits of the same conversation.
	More int `json:"more,omitempty"`
}

// RecordHit is one live state row that matches. RowID is a short-lived
// pointer: a VACUUM can change it.
type RecordHit struct {
	RowID      int64     `json:"row_id"`
	OwnerID    string    `json:"owner_id"`
	Collection string    `json:"collection"`
	Key        string    `json:"key"`
	Body       string    `json:"body"`
	UpdatedAt  time.Time `json:"updated_at"`
	BM25       float64   `json:"bm25,omitempty"`
}

// recordSource searches and reads the live state rows. *state.Store
// satisfies it.
type recordSource interface {
	SearchRecords(ctx context.Context, owners []string, match string, limit int) ([]RecordHit, error)
	RecordByRowID(ctx context.Context, rowid int64) (RecordHit, error)
}

// WithRecords sets the source of the live state rows of recall.
func (s *Service) WithRecords(r recordSource) *Service {
	s.records = r
	return s
}

// recordPrefix starts the id of a live state record hit.
const recordPrefix = "sr_"

// Search returns the hits of q, best first. Each source (journal rows, live
// records) is normalized by its own best BM25, then weighted by kind, by age,
// and by the place, person, and owner of the caller.
func (s *Service) Search(ctx context.Context, q Query) ([]Hit, error) {
	terms := Terms(q.Text)
	if len(terms) == 0 {
		return nil, fmt.Errorf("%w: the search text has no words to search", ErrInvalid)
	}
	match := matchExpr(terms)
	now := s.now()
	hits, err := s.journalHits(ctx, q, match)
	if err != nil {
		return nil, err
	}
	q.rank(hits, now, false)
	recs, err := s.recordHits(ctx, q, match, terms)
	if err != nil {
		return nil, err
	}
	q.rank(recs, now, true)
	hits = append(hits, recs...)
	sort.SliceStable(hits, func(i, k int) bool { return hits[i].Score > hits[k].Score })
	if q.Group {
		hits = group(hits)
	}
	if hits == nil {
		hits = []Hit{}
	}
	limit := q.Limit
	if limit <= 0 {
		limit = searchDefault
	}
	if limit = min(limit, searchMax); len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

// where is the SQL condition of the read rule and the filters of q over the
// journal columns with the prefix j.
func (q Query) where() (string, []any) {
	where, args := q.Scope.Where("j.")
	conds := []string{where}
	add := func(cond string, a ...any) {
		conds = append(conds, cond)
		args = append(args, a...)
	}
	if q.WorkspaceID != "" {
		add(`j.workspace_id = ?`, q.WorkspaceID)
	}
	if !q.Since.IsZero() {
		add(`j.at >= ?`, q.Since.UTC().Format(timeFormat))
	}
	if len(q.Kinds) > 0 {
		marks := strings.TrimSuffix(strings.Repeat("?,", len(q.Kinds)), ",")
		conds = append(conds, `j.kind IN (`+marks+`)`)
		for _, k := range q.Kinds {
			args = append(args, string(k))
		}
	}
	if q.Room != "" {
		if inst, room, ok := strings.Cut(q.Room, "/"); ok {
			add(`j.instance = ? AND j.room = ?`, inst, room)
		} else {
			add(`j.room = ?`, q.Room)
		}
	}
	if q.ExcludeRun != "" {
		add(`j.run_id <> ?`, q.ExcludeRun)
	}
	if q.ExcludeConversation != "" {
		add(`j.conversation_id <> ?`, q.ExcludeConversation)
	}
	if q.ExcludeOwner != "" {
		add(`j.owner_id <> ?`, q.ExcludeOwner)
	}
	return strings.Join(conds, " AND "), args
}

// journalHits reads the top candidates of journal_fts that the query reads.
func (s *Service) journalHits(ctx context.Context, q Query, match string) ([]Hit, error) {
	where, args := q.where()
	all := append([]any{markOpen, markClose, match}, args...)
	all = append(all, journalCandidate)
	rows, err := s.st.DB().QueryContext(ctx, `SELECT j.id, j.kind, j.at, j.owner_id, COALESCE(ji.name, ''), j.run_id, j.conversation_id,
			j.instance, j.room, j.person, j.audience_id, j.ref, j.text, snippet(journal_fts, 0, '[', ']', '…', 16), highlight(journal_fts, 0, ?, ?), bm25(journal_fts)
		FROM journal_fts JOIN journal j ON j.seq = journal_fts.rowid LEFT JOIN job_index ji ON ji.id = j.owner_id
		WHERE journal_fts MATCH ? AND `+where+`
		ORDER BY bm25(journal_fts) LIMIT ?`, all...)
	if err != nil {
		return nil, fmt.Errorf("journal search: %w", err)
	}
	var out []Hit
	for rows.Next() {
		var h Hit
		var kind, at, marked string
		if err := rows.Scan(&h.ID, &kind, &at, &h.OwnerID, &h.Owner, &h.RunID, &h.ConversationID, &h.Place.Instance, &h.Place.Room,
			&h.Person, &h.AudienceID, &h.Ref, &h.Text, &h.Snippet, &marked, &h.BM25); err != nil {
			_ = rows.Close() // the scan error wins
			return nil, fmt.Errorf("journal search: %w", err)
		}
		h.Kind = Kind(kind)
		if h.At, err = time.Parse(time.RFC3339Nano, at); err != nil {
			_ = rows.Close() // the parse error wins
			return nil, fmt.Errorf("journal hit %s at %q: %w", h.ID, at, err)
		}
		if strings.HasPrefix(h.OwnerID, "ws_") {
			h.Owner = "assistant"
		}
		if h.Kind == KindMessage {
			h.Text = ""
		}
		h.Matched = marks(marked)
		out = append(out, h)
	}
	if err := closeRows(rows); err != nil {
		return nil, fmt.Errorf("journal search: %w", err)
	}
	return out, nil
}

// recordHits reads the top live state rows of the owners that the query
// reads. A query for a room, or for kinds with no state kind, has none.
func (s *Service) recordHits(ctx context.Context, q Query, match string, terms []string) ([]Hit, error) {
	if !q.Records || s.records == nil || q.Room != "" || (len(q.Kinds) > 0 && !slices.Contains(q.Kinds, KindState)) {
		return nil, nil
	}
	owners, err := s.owners(ctx, q.WorkspaceID, q.Scope)
	if err != nil {
		return nil, err
	}
	owners = slices.DeleteFunc(owners, func(o string) bool { return o == q.ExcludeOwner })
	if len(owners) == 0 {
		return nil, nil
	}
	recs, err := s.records.SearchRecords(ctx, owners, match, recordCandidate)
	if err != nil {
		return nil, fmt.Errorf("journal search records: %w", err)
	}
	names, err := s.ownerNames(ctx, recs)
	if err != nil {
		return nil, err
	}
	var out []Hit
	for _, r := range recs {
		if !q.Since.IsZero() && r.UpdatedAt.Before(q.Since) {
			continue
		}
		out = append(out, Hit{
			ID: recordPrefix + strconv.FormatInt(r.RowID, 10), Kind: KindState, At: r.UpdatedAt, OwnerID: r.OwnerID, Owner: names[r.OwnerID],
			Ref: r.Collection + "/" + r.Key, Text: r.Body, Snippet: r.Body, Matched: recordMatched(terms, r), BM25: r.BM25,
		})
	}
	return out, nil
}

// owners returns the owner ids that a reader reads: the family of the scope,
// else each owner of the workspace, else each owner.
func (s *Service) owners(ctx context.Context, workspaceID string, scope ReadScope) ([]string, error) {
	if len(scope.Family) > 0 {
		return slices.Clone(scope.Family), nil
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT id FROM workspaces WHERE (? = '' OR id = ?)
		UNION SELECT id FROM job_index WHERE retired_at IS NULL AND (? = '' OR workspace_id = ?)`,
		workspaceID, workspaceID, workspaceID, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("journal owners: %w", err)
	}
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close() // the scan error wins
			return nil, err
		}
		out = append(out, id)
	}
	return out, closeRows(rows)
}

// ownerNames maps the owner ids of the records to their index names.
func (s *Service) ownerNames(ctx context.Context, recs []RecordHit) (map[string]string, error) {
	names := map[string]string{}
	for _, r := range recs {
		if _, ok := names[r.OwnerID]; ok {
			continue
		}
		if strings.HasPrefix(r.OwnerID, "ws_") {
			names[r.OwnerID] = "assistant"
			continue
		}
		var name string
		err := s.st.DB().QueryRowContext(ctx, `SELECT name FROM job_index WHERE id = ?`, r.OwnerID).Scan(&name)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("journal owner name: %w", err)
		}
		names[r.OwnerID] = name
	}
	return names, nil
}

// rank sets the score of each hit of one source.
func (q Query) rank(hits []Hit, now time.Time, live bool) {
	best := 0.0
	for _, h := range hits {
		best = min(best, h.BM25)
	}
	for i := range hits {
		h := &hits[i]
		norm := 1.0
		if best != 0 {
			norm = h.BM25 / best
		}
		weight, halfLife := kindWeight(h.Kind, live)
		age := max(now.Sub(h.At).Hours()/24, 0)
		boost := 1.0
		if c := q.Caller.Place; c.Room != "" && h.Place == c {
			boost += 0.5
		}
		if q.Caller.Person != "" && h.Person == q.Caller.Person {
			boost += 0.3
		}
		if q.Caller.OwnerID != "" && h.OwnerID == q.Caller.OwnerID {
			boost += 0.3
		}
		h.Score = norm * weight * math.Pow(0.5, age/halfLife) * boost
	}
}

// kindWeight returns the weight and the half life in days of a kind.
func kindWeight(k Kind, live bool) (weight, halfLife float64) {
	switch {
	case live:
		return 1.8, 30
	case k.IsNote():
		return 2.0, 30
	case k == KindArtifact:
		return 1.5, 30
	case k == KindRun:
		return 1.2, 7
	case k == KindState:
		return 1.0, 14
	}
	return 1.0, 7
}

// group keeps the best message hit of each conversation and counts the
// others in More. hits are best first.
func group(hits []Hit) []Hit {
	first := map[string]int{}
	out := hits[:0:0]
	for _, h := range hits {
		if h.Kind != KindMessage || h.ConversationID == "" {
			out = append(out, h)
			continue
		}
		if i, ok := first[h.ConversationID]; ok {
			out[i].More++
			continue
		}
		first[h.ConversationID] = len(out)
		out = append(out, h)
	}
	return out
}

// marks returns the folded words between the highlight marks, once each.
func marks(s string) []string {
	out := []string{}
	for {
		_, rest, ok := strings.Cut(s, markOpen)
		if !ok {
			return out
		}
		word, after, _ := strings.Cut(rest, markClose)
		if w := fold(word); w != "" && !slices.Contains(out, w) {
			out = append(out, w)
		}
		s = after
	}
}

// recordMatched returns the terms that a record matches. The FTS index of a
// record has no content, so the words come from the key and the body.
func recordMatched(terms []string, r RecordHit) []string {
	words := Terms(r.Key + " " + r.Body)
	out := []string{}
	for _, t := range terms {
		long := utf8.RuneCountInString(t) >= prefixRunes
		if slices.ContainsFunc(words, func(w string) bool { return w == t || (long && strings.HasPrefix(w, t)) }) {
			out = append(out, t)
		}
	}
	return out
}

// Detail is one journal row in full, or one live state record. Context
// holds the rows around a message in its conversation that the reader reads.
// Removed marks an artifact row whose version is no longer kept.
type Detail struct {
	Entry   *Entry     `json:"entry,omitempty"`
	Record  *RecordHit `json:"record,omitempty"`
	Context []Entry    `json:"context,omitempty"`
	Removed bool       `json:"removed,omitempty"`
}

// contextRows is the count of rows before and after a message in Show.
const contextRows = 3

// Show returns one row that the scope reads. A jr_ id gives the journal row,
// and for a message up to 3 rows before and after it in its conversation.
// An sr_ id gives the live state row when its owner is one that the scope
// reads. An empty workspaceID matches any workspace.
func (s *Service) Show(ctx context.Context, workspaceID, id string, scope ReadScope) (Detail, error) {
	if rest, ok := strings.CutPrefix(id, recordPrefix); ok {
		return s.showRecord(ctx, workspaceID, rest, scope)
	}
	where, args := scope.Where("")
	args = append([]any{id, workspaceID, workspaceID}, args...)
	var seq int64
	row := s.st.DB().QueryRowContext(ctx, `SELECT seq, `+entryCols+` FROM journal WHERE id = ? AND (? = '' OR workspace_id = ?) AND `+where, args...)
	e, err := scanEntry(seqScanner{row: row, seq: &seq})
	if errors.Is(err, sql.ErrNoRows) {
		return Detail{}, fmt.Errorf("%w: entry %s", ErrNotFound, id)
	}
	if err != nil {
		return Detail{}, fmt.Errorf("journal show %s: %w", id, err)
	}
	d := Detail{Entry: &e}
	switch {
	case e.Kind == KindMessage && e.ConversationID != "":
		if d.Context, err = s.around(ctx, e.ConversationID, seq, scope); err != nil {
			return Detail{}, err
		}
	case e.Kind == KindArtifact:
		if d.Removed, err = s.versionGone(ctx, e.Ref); err != nil {
			return Detail{}, err
		}
	}
	return d, nil
}

// seqScanner reads the seq column before the entryCols of one row.
type seqScanner struct {
	row interface{ Scan(...any) error }
	seq *int64
}

func (r seqScanner) Scan(dest ...any) error { return r.row.Scan(append([]any{r.seq}, dest...)...) }

// around returns up to 3 rows before and 3 rows after seq in a conversation
// that the scope reads, in time order.
func (s *Service) around(ctx context.Context, conversationID string, seq int64, scope ReadScope) ([]Entry, error) {
	where, args := scope.Where("")
	var out []Entry
	for _, side := range []struct{ cmp, order string }{{"<", "DESC"}, {">", "ASC"}} {
		a := append([]any{conversationID, seq}, args...)
		a = append(a, contextRows)
		rows, err := s.st.DB().QueryContext(ctx, `SELECT `+entryCols+` FROM journal WHERE conversation_id = ? AND seq `+side.cmp+` ? AND `+where+
			` ORDER BY seq `+side.order+` LIMIT ?`, a...)
		if err != nil {
			return nil, fmt.Errorf("journal context: %w", err)
		}
		var part []Entry
		for rows.Next() {
			e, err := scanEntry(rows)
			if err != nil {
				_ = rows.Close() // the scan error wins
				return nil, err
			}
			part = append(part, e)
		}
		if err := closeRows(rows); err != nil {
			return nil, fmt.Errorf("journal context: %w", err)
		}
		if side.order == "DESC" {
			slices.Reverse(part)
		}
		out = append(out, part...)
	}
	return out, nil
}

// versionGone reports an artifact ref <artifact id>@<n> whose version is no
// longer in artifact_versions.
func (s *Service) versionGone(ctx context.Context, ref string) (bool, error) {
	artID, n, ok := strings.Cut(ref, "@")
	if !ok {
		return false, nil
	}
	var kept bool
	if err := s.st.DB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artifact_versions WHERE artifact_id = ? AND n = ?)`, artID, n).Scan(&kept); err != nil {
		return false, fmt.Errorf("journal artifact version: %w", err)
	}
	return !kept, nil
}

// showRecord returns the live state row of an sr_ id when its owner is one
// that the scope reads.
func (s *Service) showRecord(ctx context.Context, workspaceID, rowid string, scope ReadScope) (Detail, error) {
	n, err := strconv.ParseInt(rowid, 10, 64)
	if err != nil || s.records == nil {
		return Detail{}, fmt.Errorf("%w: record %s%s", ErrNotFound, recordPrefix, rowid)
	}
	r, err := s.records.RecordByRowID(ctx, n)
	if err != nil {
		return Detail{}, err
	}
	if workspaceID != "" || len(scope.Family) > 0 {
		owners, err := s.owners(ctx, workspaceID, scope)
		if err != nil {
			return Detail{}, err
		}
		if !slices.Contains(owners, r.OwnerID) {
			return Detail{}, fmt.Errorf("%w: record %s%s", ErrNotFound, recordPrefix, rowid)
		}
	}
	return Detail{Record: &r}, nil
}

// Speaker returns the person of the newest in message of a conversation, or
// "" when it has none.
func (s *Service) Speaker(ctx context.Context, conversationID string) (string, error) {
	if conversationID == "" {
		return "", nil
	}
	var person string
	err := s.st.DB().QueryRowContext(ctx, `SELECT person FROM journal WHERE conversation_id = ? AND kind = 'message' AND dir = 'in'
		ORDER BY seq DESC LIMIT 1`, conversationID).Scan(&person)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("journal speaker: %w", err)
	}
	return person, nil
}
