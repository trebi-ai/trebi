package alerts

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/email"
	"github.com/trebi-ai/trebi/internal/notify"
	"github.com/trebi-ai/trebi/internal/outbox"
)

const (
	// digestLines is the most lines of one part of a digest.
	digestLines = 5
	// digestCounts is the most labels that the rest of a part names.
	digestCounts = 3
	// digestSoon is how far ahead an end time shows in place of the label.
	digestSoon = 24 * time.Hour
)

// Digest is the next digest of one person: the items of every workspace
// where the person has the same address.
type Digest struct {
	Person string    `json:"person"`
	To     string    `json:"to"`
	Next   time.Time `json:"next"`
	// Empty says that the person has nothing new, so no email goes out.
	Empty bool `json:"empty"`
	email.Digest
}

// digestRow is one open item of one person. next is set on a row that waits
// for a digest.
type digestRow struct {
	railRow
	next time.Time
}

// mailbox is one address with the open items of its person.
type mailbox struct {
	to   string // "" is a person with no address
	rows []digestRow
}

// digestItem is one line of a digest before the cut.
type digestItem struct {
	id, title, label string
	at               time.Time
	ends             *time.Time
}

// sweepDigests sends the digest of each address with an item whose time
// came. The rows of those items then move past the digest. A person with no
// address gets no mail, and the rows move too.
func (s *Service) sweepDigests(ctx context.Context, now time.Time) error {
	if s.skipNotify() || !s.emailOn() {
		return nil
	}
	var due int
	if err := s.st.DB().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM inbox_people p JOIN inbox_items i ON i.id = p.inbox_id
		WHERE p.state = ? AND p.next_at <= ? AND i.done_at IS NULL)`, RailDaily, now.UTC().Format(railTime)).Scan(&due); err != nil || due == 0 {
		return err
	}
	b := s.railBook()
	boxes, err := s.mailboxes(ctx, b)
	if err != nil {
		return err
	}
	for _, m := range boxes {
		if at := m.lastDue(now); !at.IsZero() {
			err = errors.Join(err, s.sendDigest(ctx, b, m, at, now))
		}
	}
	return err
}

// Digest gives the next digest of a person, with each item that waits for
// it now. An empty name is the one person who has items. Errors: ErrInvalid,
// ErrNotFound.
func (s *Service) Digest(ctx context.Context, person string) (Digest, error) {
	d, _, _, err := s.digestOf(ctx, person)
	return d, err
}

// SendDigestNow sends the next digest of a person now. A digest with
// nothing new is not sent. Errors: ErrInvalid, ErrNotFound.
func (s *Service) SendDigestNow(ctx context.Context, person string) (Digest, error) {
	d, b, m, err := s.digestOf(ctx, person)
	if err != nil || d.Empty {
		return d, err
	}
	if m.to == "" || !s.emailOn() {
		return d, fmt.Errorf("%w: %s cannot get an email", ErrInvalid, d.Person)
	}
	now := s.opts.Now()
	for i := range m.rows {
		if !m.rows[i].next.IsZero() {
			m.rows[i].next = now
		}
	}
	return d, s.sendDigest(ctx, b, m, now, now)
}

func (s *Service) digestOf(ctx context.Context, person string) (Digest, *railBook, mailbox, error) {
	b := s.railBook()
	boxes, err := s.mailboxes(ctx, b)
	if err != nil {
		return Digest{}, b, mailbox{}, err
	}
	var names []string
	var found []mailbox
	for _, m := range boxes {
		if name := m.rows[0].person; person == "" || strings.EqualFold(name, person) {
			found, names = append(found, m), append(names, name)
		}
	}
	switch {
	case len(found) == 0 && person == "":
		return Digest{Empty: true}, b, mailbox{}, nil
	case len(found) == 0:
		p, ok := b.person(ctx, "", person)
		if !ok {
			return Digest{}, b, mailbox{}, fmt.Errorf("person %q: %w", person, ErrNotFound)
		}
		return Digest{Person: p.Name, To: p.Address(), Empty: true}, b, mailbox{}, nil
	case len(found) > 1 && person == "":
		return Digest{}, b, mailbox{}, fmt.Errorf("%w: name the person: %s", ErrInvalid, strings.Join(names, ", "))
	}
	m, now := found[0], s.opts.Now()
	waits := func(r digestRow) bool { return !r.next.IsZero() }
	text, err := s.digestText(ctx, b, m, now, waits)
	d := Digest{Person: m.rows[0].person, To: m.to, Empty: !slices.ContainsFunc(m.rows, waits), Digest: text}
	d.Next = b.rail(ctx, m.rows[0].ws, d.Person).NextDigest(now)
	return d, b, m, err
}

// sendDigest sends the digest of m for the digest time at, and moves the
// rows that it holds.
func (s *Service) sendDigest(ctx context.Context, b *railBook, m mailbox, at, now time.Time) error {
	due := func(r digestRow) bool { return !r.next.IsZero() && !r.next.After(now) }
	var mailID string
	if m.to != "" {
		d, err := s.digestText(ctx, b, m, now, due)
		if err != nil {
			return err
		}
		if len(d.Parts) > 0 {
			row, err := s.opts.Email.SendDigest(ctx, m.to, at.UTC().Format(time.RFC3339), d)
			if err != nil {
				return err
			}
			mailID = row.ID
			s.firstAttempt(ctx, row.ID)
		}
	}
	for _, r := range m.rows {
		if !due(r) {
			continue
		}
		it, err := s.railItem(ctx, r.inboxID)
		if err != nil {
			return err
		}
		if it == nil {
			continue
		}
		rail := b.rail(ctx, r.ws, r.person).For(it.AlertKind, it.Signals.AgentUrgent, it.Signals.direct(r.person))
		if err := s.advanceRail(ctx, r.railRow, rail, it, false, now, RailDaily); err != nil {
			return err
		}
		if mailID != "" {
			s.appendDelivered(ctx, raiseOptsFromItem(*it), it.ID, notify.ViaEmail, r.step, "queued", mailID, "", map[string]string{"person": r.person})
		}
		if _, err := s.st.DB().ExecContext(ctx, `INSERT OR REPLACE INTO daily_sent (workspace_id, person, day, sent_at) VALUES (?,?,?,?)`,
			r.ws, r.person, at.In(rail.Quiet.Location()).Format("2006-01-02 15:04"), now.UTC().Format(railTime)); err != nil {
			return fmt.Errorf("daily_sent: %w", err)
		}
	}
	return nil
}

// mailboxes groups the rows of the open items by the address of their
// person.
func (s *Service) mailboxes(ctx context.Context, b *railBook) ([]mailbox, error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT p.inbox_id, p.workspace_id, p.person, p.step, CASE WHEN p.state = ? THEN COALESCE(p.next_at,'') ELSE '' END
		FROM inbox_people p JOIN inbox_items i ON i.id = p.inbox_id
		WHERE i.done_at IS NULL ORDER BY p.person, p.inbox_id DESC`, RailDaily)
	if err != nil {
		return nil, fmt.Errorf("digest rows: %w", err)
	}
	defer rows.Close()
	var all []digestRow
	for rows.Next() {
		var r digestRow
		var next string
		if err := rows.Scan(&r.inboxID, &r.ws, &r.person, &r.step, &next); err != nil {
			return nil, err
		}
		if next != "" {
			r.next = parseTime(next)
		}
		all = append(all, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []mailbox
	for _, r := range all {
		p, _ := b.person(ctx, r.ws, r.person)
		addr := strings.ToLower(strings.TrimSpace(p.Address()))
		i := slices.IndexFunc(out, func(m mailbox) bool {
			return m.to == addr && (addr != "" || strings.EqualFold(m.rows[0].person, r.person))
		})
		if i < 0 {
			out, i = append(out, mailbox{to: addr}), len(out)
		}
		out[i].rows = append(out[i].rows, r)
	}
	return out, nil
}

// lastDue is the latest digest time up to now of the rows, or zero.
func (m mailbox) lastDue(now time.Time) time.Time {
	var at time.Time
	for _, r := range m.rows {
		if !r.next.After(now) && r.next.After(at) {
			at = r.next
		}
	}
	return at
}

// digestText writes the text of one digest: every open item that needs the
// person, and the news for which isNew is true.
func (s *Service) digestText(ctx context.Context, b *railBook, m mailbox, now time.Time, isNew func(digestRow) bool) (email.Digest, error) { //nolint:cyclop,gocyclo // one pass over the items, then one part each
	var waiting, stopped, news []digestItem
	words, seen, merged := s.wordBook(), map[string]bool{}, map[string]bool{}
	for _, r := range m.rows {
		it, err := s.railItem(ctx, r.inboxID)
		if err != nil {
			return email.Digest{}, err
		}
		if it == nil || seen[it.ID] || (!it.NeedsAction && !isNew(r)) ||
			len(b.rail(ctx, r.ws, r.person).For(it.AlertKind, false, it.Signals.direct(r.person)).Order) == 0 {
			continue
		}
		seen[it.ID] = true
		words.fill(ctx, it)
		line := digestItem{id: it.ID, title: it.Headline, label: it.Label, at: it.CreatedAt}
		if it.NeedsAction {
			if it.EndsAt != nil && it.EndsAt.After(now) && it.EndsAt.Sub(now) < digestSoon {
				line.ends = it.EndsAt
			}
			waiting = append(waiting, line)
			continue
		}
		list := &news
		if group, _ := notify.GroupOf(it.AlertKind); group == notify.GroupFailures {
			list, line.title = &stopped, cmp.Or(it.From, it.Headline)
		}
		// The same news shows one time.
		if key := line.label + "\n" + line.title; !merged[key] {
			merged[key] = true
			*list = append(*list, line)
		}
	}
	person := m.rows[0]
	d := email.Digest{}
	if base := strings.TrimRight(s.publicURL(), "/"); base != "" {
		d.Inbox = base + "/inbox"
		d.Settings = base + "/settings/workspaces/" + url.PathEscape(person.ws) + "/people/" + url.PathEscape(person.person)
	}
	soon := 0
	for _, it := range waiting {
		if it.ends != nil {
			soon++
		}
	}
	local := now.In(b.rail(ctx, person.ws, person.person).Quiet.Location())
	var subject []string
	for _, part := range []struct {
		n         int
		one, many string
		items     []digestItem // nil is a count for the subject only
	}{
		{len(waiting), "1 waits for you", "%d wait for you", waiting},
		{soon, "1 ends soon", "%d end soon", nil},
		{len(stopped), "1 job stopped working", "%d jobs stopped working", stopped},
		{len(news), "1 new to read", "%d new to read", news},
	} {
		title := part.one
		switch {
		case part.n == 0:
			continue
		case part.n > 1:
			title = fmt.Sprintf(part.many, part.n)
		}
		subject = append(subject, title)
		if part.items != nil {
			d.Parts = append(d.Parts, digestPart(title, part.items, d.Inbox, local))
		}
	}
	d.Subject = "Trebi: " + strings.Join(subject[:min(2, len(subject))], ", ")
	var err error
	d.Direct, err = s.directMail(ctx, m)
	return d, err
}

// digestPart cuts the items to the lines of one part: what ends soon first,
// then the newest.
func digestPart(title string, items []digestItem, inbox string, now time.Time) email.DigestPart {
	slices.SortStableFunc(items, func(a, b digestItem) int {
		switch {
		case a.ends != nil && b.ends != nil:
			return a.ends.Compare(*b.ends)
		case a.ends != nil:
			return -1
		case b.ends != nil:
			return 1
		}
		return b.at.Compare(a.at)
	})
	p := email.DigestPart{Title: title}
	n := min(digestLines, len(items))
	for _, it := range items[:n] {
		l := email.DigestLine{Title: it.title, Label: it.label}
		if it.ends != nil {
			end := it.ends.In(now.Location())
			day := "today"
			if end.Day() != now.Day() {
				day = "tomorrow"
			}
			l.Ends = "Ends " + day + ", " + end.Format("15:04")
		}
		if inbox != "" {
			l.Link = inbox + "/" + it.id
		}
		p.Lines = append(p.Lines, l)
	}
	p.More = digestMore(items[n:])
	return p
}

// digestMore counts the rest by label: "24 more: Monitoring 11, Family 2,
// CMO 2, and 9 others".
func digestMore(rest []digestItem) string {
	if len(rest) == 0 {
		return ""
	}
	type count struct {
		label string
		n     int
	}
	var counts []count
	for _, it := range rest {
		i := slices.IndexFunc(counts, func(c count) bool { return c.label == it.label })
		if i < 0 {
			counts, i = append(counts, count{label: it.label}), len(counts)
		}
		counts[i].n++
	}
	slices.SortStableFunc(counts, func(a, b count) int { return b.n - a.n })
	named, others := []string{}, len(rest)
	for _, c := range counts[:min(digestCounts, len(counts))] {
		named = append(named, fmt.Sprintf("%s %d", c.label, c.n))
		others -= c.n
	}
	text := fmt.Sprintf("%d more: %s", len(rest), strings.Join(named, ", "))
	switch others {
	case 0:
		return text
	case 1:
		return text + ", and 1 other"
	}
	return fmt.Sprintf("%s, and %d others", text, others)
}

// directMail tells who sent the address an email of its own since the last
// digest. It is empty for the first digest.
func (s *Service) directMail(ctx context.Context, m mailbox) (string, error) {
	var last string
	for _, r := range m.rows {
		var at sql.NullString
		if err := s.st.DB().QueryRowContext(ctx, `SELECT MAX(sent_at) FROM daily_sent WHERE workspace_id=? AND LOWER(person)=LOWER(?)`,
			r.ws, r.person).Scan(&at); err != nil {
			return "", fmt.Errorf("daily_sent: %w", err)
		}
		last = max(last, at.String)
	}
	if last == "" {
		return "", nil
	}
	rows, err := s.st.DB().QueryContext(ctx, `SELECT o.workspace_id, COALESCE(j.name, o.agent) FROM outbox o
		LEFT JOIN runs r ON r.id = o.run_id LEFT JOIN job_index j ON j.id = r.job_id
		WHERE o.kind = ? AND o.purpose IN (?,?,?) AND o.created_at > ? AND ',' || LOWER(REPLACE(o.recipients, ' ', '')) || ',' LIKE ?
		ORDER BY o.created_at DESC`,
		string(outbox.KindEmail), string(outbox.PurposeAlert), string(outbox.PurposeReport), string(outbox.PurposeSend), last, "%,"+m.to+",%")
	if err != nil {
		return "", fmt.Errorf("direct mail: %w", err)
	}
	var senders [][2]string
	for rows.Next() {
		var x [2]string
		if err := rows.Scan(&x[0], &x[1]); err != nil {
			return "", errors.Join(err, rows.Close())
		}
		senders = append(senders, x)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil || len(senders) == 0 {
		return "", err
	}
	var names []string
	for _, x := range senders {
		name := "Trebi"
		if x[1] != "" {
			name = s.OwnerTitle(ctx, x[0], x[1])
		}
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	if extra := len(names) - digestCounts; extra > 0 {
		names = append(names[:digestCounts], fmt.Sprintf("and %d more", extra))
	}
	what := "1 direct email"
	if len(senders) > 1 {
		what = fmt.Sprintf("%d direct emails", len(senders))
	}
	return what + " since the last digest: " + strings.Join(names, ", ") + ".", nil
}
