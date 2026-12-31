package notify

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Rail is the order of one person and the settings that go with it. Trebi
// sends an item on the first step. When the person does not see it, Trebi
// moves the item down the order after each delay. It stops when the person
// sees the item on one channel.
type Rail struct {
	Order []RailStep `yaml:"order,omitempty" json:"order"`
	// Quiet is the quiet hours of the person. Nil is none.
	Quiet *Quiet `yaml:"quiet,omitempty" json:"quiet,omitempty"`
	// DailyAt is the times of the digest, HH:MM with commas between them.
	DailyAt string `yaml:"daily_at,omitempty" json:"daily_at,omitempty"`
	// Groups is the mode of an alert group for the person. A group that is
	// not named is now.
	Groups map[Group]GroupMode `yaml:"groups,omitempty" json:"groups,omitempty"`
	// Urgent says what makes an item urgent. Nil is the default: all on.
	Urgent *UrgentRules `yaml:"urgent,omitempty" json:"urgent,omitempty"`
}

// RailStep is one step of the order. Via is app, email, or a connection
// name. After is the age of the item when the step runs. Daily is the
// digest: the item waits for the next time of daily_at. To replaces the contact of the person
// on that channel.
type RailStep struct {
	Via   string        `yaml:"via" json:"via"`
	To    string        `yaml:"to,omitempty" json:"to,omitempty"`
	After time.Duration `yaml:"after,omitempty" json:"after,omitempty"`
	Daily bool          `yaml:"daily,omitempty" json:"daily,omitempty"`
}

// Quiet is the quiet hours of a person. From and To are HH:MM. Zone is an
// optional IANA zone; the zone of the machine is the default.
type Quiet struct {
	From string `yaml:"from" json:"from"`
	To   string `yaml:"to" json:"to"`
	Zone string `yaml:"zone,omitempty" json:"zone,omitempty"`
}

// UrgentRules says what makes an item urgent for a person. A set value
// names all four switches.
type UrgentRules struct {
	Payment   bool `yaml:"payment" json:"payment"`
	Deadline  bool `yaml:"deadline" json:"deadline"`
	NewPerson bool `yaml:"new_person" json:"new_person"`
	AgentSays bool `yaml:"agent_says" json:"agent_says"`
}

// GroupMode is how the items of an alert group reach a person.
type GroupMode string

// Problem is one fault of a rail. Step is the index of the step, or -1
// when the fault is not on a step.
type Problem struct {
	Step    int    `json:"step"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// RailPatch changes the parts of a rail that a person patch names. A nil
// field stays. Clear names the fields that the patch sets to null.
type RailPatch struct {
	Order   *[]RailStep          `json:"order"`
	Quiet   *Quiet               `json:"quiet"`
	DailyAt *string              `json:"daily_at"`
	Groups  *map[Group]GroupMode `json:"groups"`
	Urgent  *UrgentRules         `json:"urgent"`
	Clear   []string             `json:"-"`
}

// ViaApp is the app channel: the paired phones of the person.
const ViaApp = "app"

// The modes of an alert group for a person.
const (
	ModeNow   GroupMode = "now"
	ModeDaily GroupMode = "daily"
	ModeQuiet GroupMode = "quiet"
	ModeOff   GroupMode = "off"
)

// Problem codes of a rail.
const (
	ProblemBadVia     = "bad_via"
	ProblemNoPhone    = "no_phone"
	ProblemDelay      = "delay_down"
	ProblemTooMany    = "too_many_steps"
	ProblemLocked     = "locked_off"
	ProblemAdminGroup = "admin_group"
	ProblemBadGroup   = "bad_group"
	ProblemTime       = "bad_time"
	ProblemNoPushPlan = "no_push_plan"
)

// maxRailSteps is the most steps of a rail.
const maxRailSteps = 8

// DefaultDailyAt is the times of the digest of a person who set none.
const DefaultDailyAt = "08:00, 18:00"

// defaultStepAfter is the delay of the email step of the default rail.
const defaultStepAfter = 30 * time.Minute

// noStep marks a problem that is not on a step.
const noStep = -1

var clockRe = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

// DefaultRail is the rail of a person who set none. A person with a phone
// that gets a push, or with a Mac that shows notifications, gets the app at
// once, then email after 30 minutes. Another person gets email at once.
func DefaultRail(canShow bool) Rail {
	if !canShow {
		return Rail{Order: []RailStep{{Via: ViaEmail}}}
	}
	return Rail{Order: []RailStep{{Via: ViaApp}, {Via: ViaEmail, After: defaultStepAfter}}}
}

// Effective returns the rail that Trebi uses for a person. A nil rail is
// the default rail. A rail with no order takes the default order, and one
// with no digest time takes the default times.
func Effective(r *Rail, canShow bool) Rail {
	out := DefaultRail(canShow)
	if r != nil {
		order := out.Order
		out = *r
		if len(out.Order) == 0 {
			out.Order = order
		}
	}
	if out.DailyAt == "" {
		out.DailyAt = DefaultDailyAt
	}
	return out
}

// For returns the rail of one item of an alert kind: Order holds only the
// steps that the item takes. A group that is off gives no step, and a group
// in the digest gives the digest only. News of a job goes to the digest. The
// app comes first when the news is urgent, or when the person chose now or
// quiet for the group. direct is news from the chat of another person: it
// keeps the full order, and only off stops it.
func (r Rail) For(kind string, urgent, direct bool) Rail {
	group, _ := GroupOf(kind)
	mode := r.Groups[group]
	digest := RailStep{Via: ViaEmail, Daily: true}
	switch {
	case mode == ModeOff:
		r.Order = nil
	case group == GroupJobs && direct:
	case group == GroupJobs && (urgent || mode == ModeNow || mode == ModeQuiet):
		r.Order = []RailStep{{Via: ViaApp}, digest}
	case group == GroupJobs, mode == ModeDaily:
		r.Order = []RailStep{digest}
	}
	return r
}

// NextDigest is the first digest time after at, in the zone of the person.
func (r Rail) NextDigest(at time.Time) time.Time {
	loc := r.Quiet.Location()
	local := at.In(loc)
	var next time.Time
	for _, text := range strings.Split(r.DailyAt, ",") {
		mins, ok := clockMinutes(strings.TrimSpace(text))
		if !ok {
			continue
		}
		t := time.Date(local.Year(), local.Month(), local.Day(), mins/60, mins%60, 0, 0, loc)
		if !t.After(local) {
			t = time.Date(local.Year(), local.Month(), local.Day()+1, mins/60, mins%60, 0, 0, loc)
		}
		if next.IsZero() || t.Before(next) {
			next = t
		}
	}
	return next
}

// DefaultUrgent is the rule when a person set none: all four on.
func DefaultUrgent() UrgentRules {
	return UrgentRules{Payment: true, Deadline: true, NewPerson: true, AgentSays: true}
}

// Validate checks the rail. admin is false for a member: a member gets no
// item of failures, health, usage, or updates, so a mode for one of those
// groups is a problem. It returns nil when the rail has no problem.
func (r Rail) Validate(admin bool) []Problem {
	out := append(r.orderProblems(), r.groupProblems(admin)...)
	return append(out, r.timeProblems()...)
}

// UrgentOn returns the urgent rules of the rail: those that the person set,
// or the default when the person set none.
func (r Rail) UrgentOn() UrgentRules {
	if r.Urgent == nil {
		return DefaultUrgent()
	}
	return *r.Urgent
}

// StepAfter reports whether the order has a step after n.
func (r Rail) StepAfter(n int) bool { return n+1 < len(r.Order) }

// StepFor returns step n of the order. ok is false when the order has no
// step n.
func (r Rail) StepFor(n int) (RailStep, bool) {
	if n < 0 || n >= len(r.Order) {
		return RailStep{}, false
	}
	return r.Order[n], true
}

// Window says whether now is in the quiet hours, and when those hours end.
// The zone is Zone, or the zone of the machine when Zone is empty. A nil
// Quiet, or a From that equals To, has no quiet hours.
// Location is the zone of the quiet hours and of the digest of the
// person. An unset zone or an unknown name is the zone of the machine.
func (q *Quiet) Location() *time.Location {
	if q != nil && q.Zone != "" {
		if l, err := time.LoadLocation(q.Zone); err == nil {
			return l
		}
	}
	return time.Local
}

func (q *Quiet) Window(now time.Time) (quiet bool, end time.Time) {
	if q == nil {
		return false, time.Time{}
	}
	from, okFrom := clockMinutes(q.From)
	to, okTo := clockMinutes(q.To)
	if !okFrom || !okTo || from == to {
		return false, time.Time{}
	}
	loc := q.Location()
	local := now.In(loc)
	y, m, d := local.Date()
	mins := local.Hour()*60 + local.Minute()
	switch {
	case from < to:
		if mins < from || mins >= to {
			return false, time.Time{}
		}
	case mins < from && mins >= to:
		return false, time.Time{}
	}
	end = time.Date(y, m, d, to/60, to%60, 0, 0, loc)
	if !end.After(local) {
		end = time.Date(y, m, d+1, to/60, to%60, 0, 0, loc)
	}
	return true, end
}

func (r Rail) empty() bool {
	return len(r.Order) == 0 && r.Quiet == nil && r.DailyAt == "" && len(r.Groups) == 0 && r.Urgent == nil
}

func (r Rail) orderProblems() []Problem {
	var out []Problem
	if len(r.Order) > maxRailSteps {
		out = append(out, Problem{noStep, ProblemTooMany, fmt.Sprintf("the order has %d steps; %d is the most", len(r.Order), maxRailSteps)})
	}
	last := time.Duration(0)
	for i, s := range r.Order {
		switch {
		case !viaRe.MatchString(s.Via):
			out = append(out, Problem{i, ProblemBadVia, fmt.Sprintf("via %q: want app, email, or a connection name", s.Via)})
			continue
		case s.Daily && s.Via != ViaEmail:
			out = append(out, Problem{i, ProblemBadVia, fmt.Sprintf("a daily step is an email step, not %q", s.Via)})
			continue
		case s.Daily:
			continue // it waits for daily_at, so its delay does not count
		case s.After < 0:
			out = append(out, Problem{i, ProblemDelay, "the delay must not be before the item"})
			continue
		case s.After < last:
			out = append(out, Problem{i, ProblemDelay, fmt.Sprintf("the delay %s goes down: step %d runs after %s", s.After, i-1, last)})
			continue
		}
		last = s.After
	}
	return out
}

func (r Rail) groupProblems(admin bool) []Problem {
	var out []Problem
	for _, g := range groupCatalog {
		m, ok := r.Groups[g.Group]
		if !ok {
			continue
		}
		switch {
		case m == ModeOff && g.Group == GroupNeedsYou:
			out = append(out, Problem{noStep, ProblemLocked, "questions and approvals need you: use now, daily, or quiet"})
		case !admin && g.Group.AdminOnly():
			out = append(out, Problem{noStep, ProblemAdminGroup, fmt.Sprintf("the group %s is for admins; a member gets no item of it", g.Group)})
		case !validMode(m):
			out = append(out, Problem{noStep, ProblemBadGroup, fmt.Sprintf("unknown mode %q for %s; use now, daily, quiet, or off", m, g.Group)})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(r.Groups)) {
		if _, ok := ParseGroup(string(name)); !ok {
			out = append(out, Problem{noStep, ProblemBadGroup, fmt.Sprintf("unknown group %q; use %s", name, groupNames())})
		}
	}
	return out
}

func (r Rail) timeProblems() []Problem {
	var out []Problem
	for _, t := range strings.Split(r.DailyAt, ",") {
		if r.DailyAt != "" && !clockRe.MatchString(strings.TrimSpace(t)) {
			out = append(out, Problem{noStep, ProblemTime, fmt.Sprintf("daily_at %q: want times from 00:00 to 23:59, such as 08:00, 18:00", r.DailyAt)})
			break
		}
	}
	if q := r.Quiet; q != nil {
		for _, t := range []struct{ key, val string }{{"from", q.From}, {"to", q.To}} {
			if !clockRe.MatchString(t.val) {
				out = append(out, Problem{noStep, ProblemTime, fmt.Sprintf("quiet.%s %q: want HH:MM from 00:00 to 23:59", t.key, t.val)})
			}
		}
		if _, err := time.LoadLocation(q.Zone); q.Zone != "" && err != nil {
			out = append(out, Problem{noStep, ProblemTime, fmt.Sprintf("quiet.zone %q: want a time zone such as America/Sao_Paulo", q.Zone)})
		}
	}
	return out
}

// MarshalJSON writes after as a short duration: 2h, 30m, or 1h30m. A reader
// gives it back as a Go duration string.
func (s RailStep) MarshalJSON() ([]byte, error) {
	after := durationText(s.After)
	return json.Marshal(struct {
		Via   string `json:"via"`
		To    string `json:"to,omitempty"`
		After string `json:"after,omitempty"`
		Daily bool   `json:"daily,omitempty"`
	}{s.Via, s.To, after, s.Daily})
}

// UnmarshalJSON reads a step. An unknown key is an error. after is a Go
// duration string such as 30m or 2h.
func (s *RailStep) UnmarshalJSON(b []byte) error {
	var w struct {
		Via   string `json:"via"`
		To    string `json:"to"`
		After any    `json:"after"`
		Daily bool   `json:"daily"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&w); err != nil {
		return err
	}
	*s = RailStep{Via: w.Via, To: w.To, Daily: w.Daily}
	if w.After == nil {
		return nil
	}
	text, ok := w.After.(string)
	if !ok {
		return errors.New("after must be a duration string such as 30m or 2h")
	}
	d, err := time.ParseDuration(text)
	if err != nil {
		return fmt.Errorf("after %q: want a duration such as 30m or 2h", text)
	}
	s.After = d
	return nil
}

// UnmarshalJSON reads the four switches. A write names each one.
func (u *UrgentRules) UnmarshalJSON(b []byte) error {
	var w struct {
		Payment   *bool `json:"payment"`
		Deadline  *bool `json:"deadline"`
		NewPerson *bool `json:"new_person"`
		AgentSays *bool `json:"agent_says"`
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&w); err != nil {
		return err
	}
	return u.set(w.Payment, w.Deadline, w.NewPerson, w.AgentSays)
}

// UnmarshalYAML reads the four switches, as UnmarshalJSON does.
func (u *UrgentRules) UnmarshalYAML(n *yaml.Node) error {
	var w struct {
		Payment   *bool `yaml:"payment"`
		Deadline  *bool `yaml:"deadline"`
		NewPerson *bool `yaml:"new_person"`
		AgentSays *bool `yaml:"agent_says"`
	}
	if err := n.Decode(&w); err != nil {
		return err
	}
	return u.set(w.Payment, w.Deadline, w.NewPerson, w.AgentSays)
}

func (u *UrgentRules) set(payment, deadline, newPerson, agentSays *bool) error {
	if payment == nil || deadline == nil || newPerson == nil || agentSays == nil {
		return errors.New("urgent must name payment, deadline, new_person, and agent_says")
	}
	*u = UrgentRules{Payment: *payment, Deadline: *deadline, NewPerson: *newPerson, AgentSays: *agentSays}
	return nil
}

// UnmarshalJSON reads the parts that the patch names. An unknown key is an
// error. A key with the value null goes to Clear.
func (p *RailPatch) UnmarshalJSON(b []byte) error {
	var raw map[string]json.RawMessage
	// A list or a word is not a rail: name the shape before the decoder names its own error.
	if trimmed := bytes.TrimSpace(b); len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("notify must be an object with order, quiet, daily_at, groups, and urgent")
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	if raw == nil {
		return errors.New("notify must be an object with order, quiet, daily_at, groups, and urgent")
	}
	*p = RailPatch{}
	for _, key := range slices.Sorted(maps.Keys(raw)) {
		v := raw[key]
		if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			p.Clear = append(p.Clear, key)
			continue
		}
		var err error
		switch key {
		case "order":
			err = json.Unmarshal(v, &p.Order)
		case "quiet":
			err = json.Unmarshal(v, &p.Quiet)
		case "daily_at":
			err = json.Unmarshal(v, &p.DailyAt)
		case "groups":
			err = json.Unmarshal(v, &p.Groups)
		case "urgent":
			err = json.Unmarshal(v, &p.Urgent)
		default:
			err = errors.New("unknown key; use order, quiet, daily_at, groups, or urgent")
		}
		if err != nil {
			return fmt.Errorf("notify.%s: %w", key, err)
		}
	}
	return nil
}

// Apply returns the rail after the patch p changed cur. A part that p does
// not name keeps its value. It returns nil when no part is set.
func (p RailPatch) Apply(cur *Rail) *Rail {
	out := Rail{}
	if cur != nil {
		out = *cur
	}
	if p.Order != nil {
		out.Order = *p.Order
	}
	if p.Quiet != nil {
		out.Quiet = p.Quiet
	}
	if p.DailyAt != nil {
		out.DailyAt = *p.DailyAt
	}
	if p.Groups != nil {
		out.Groups = *p.Groups
	}
	if p.Urgent != nil {
		out.Urgent = p.Urgent
	}
	for _, key := range p.Clear {
		switch key {
		case "order":
			out.Order = nil
		case "quiet":
			out.Quiet = nil
		case "daily_at":
			out.DailyAt = ""
		case "groups":
			out.Groups = nil
		case "urgent":
			out.Urgent = nil
		}
	}
	if len(out.Order) == 0 {
		out.Order = nil // an empty order is no order
	}
	if out.empty() {
		return nil
	}
	return &out
}

// ParseOrder reads the order flag: steps that commas separate. A step is
// app, email, daily (the digest), or the name of a connection, with an
// optional delay after @: "app, whatsapp@2h, daily". The delay is the age
// of the item when the step runs.
func ParseOrder(s string) ([]RailStep, error) {
	var out []RailStep
	for _, item := range strings.Split(s, ",") {
		st, err := parseOrderStep(strings.TrimSpace(item))
		if err != nil {
			return nil, err
		}
		if st != nil {
			out = append(out, *st)
		}
	}
	switch {
	case len(out) == 0:
		return nil, errors.New("order: give at least one step")
	case len(out) > maxRailSteps:
		return nil, fmt.Errorf("order: at most %d steps", maxRailSteps)
	}
	return out, nil
}

// durationText writes a delay as a person reads it: 2h, 30m, 1h30m, 1m30s.
// A delay with a part of a second keeps the Go form.
func durationText(d time.Duration) string {
	switch {
	case d == 0:
		return ""
	case d%time.Hour == 0:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	case d%time.Minute == 0:
		return fmt.Sprintf("%dh%dm", int(d/time.Hour), int(d%time.Hour/time.Minute))
	case d%time.Second == 0:
		return fmt.Sprintf("%dm%ds", int(d/time.Minute), int(d%time.Minute/time.Second))
	}
	return d.String()
}

func validMode(m GroupMode) bool {
	switch m {
	case ModeNow, ModeDaily, ModeQuiet, ModeOff:
		return true
	}
	return false
}

// clockMinutes reads HH:MM as minutes after midnight.
func clockMinutes(text string) (int, bool) {
	if !clockRe.MatchString(text) {
		return 0, false
	}
	h, _ := strconv.Atoi(text[:2])
	m, _ := strconv.Atoi(text[3:])
	return h*60 + m, true
}

func parseOrderStep(item string) (*RailStep, error) {
	if item == "" {
		return nil, nil
	}
	name, delay, hasDelay := strings.Cut(item, "@")
	st := RailStep{Via: strings.TrimSpace(name)}
	switch {
	case st.Via == "daily":
		if hasDelay {
			return nil, fmt.Errorf("order %q: daily takes no delay", item)
		}
		return &RailStep{Via: ViaEmail, Daily: true}, nil
	case !viaRe.MatchString(st.Via):
		return nil, fmt.Errorf("order %q: want app, email, daily, or a connection name", item)
	case !hasDelay:
		return &st, nil
	case delay == "":
		return nil, fmt.Errorf("order %q: the delay after @ must be a duration such as 30m or 2h", item)
	}
	d, err := time.ParseDuration(delay)
	if err != nil || d < 0 {
		return nil, fmt.Errorf("order %q: the delay after @ must be a duration such as 30m or 2h", item)
	}
	st.After = d
	return &st, nil
}
