package outbox

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Pace is the pace of one batch. A row after the first waits for a random
// gap, from GapMin to GapMax, after the send before it. Window is nil when
// the rows can go out at any time.
type Pace struct {
	GapMin, GapMax time.Duration
	Window         *Window
}

// Window is when a row can go out. From and To are the time since midnight
// in Location. From is below To: a window does not go over midnight.
type Window struct {
	Days     []time.Weekday
	From, To time.Duration
	Location *time.Location
}

// Next gives t when t is inside the window, else the next start after t.
// The start follows the wall clock of Location, so a DST change moves it.
func (w Window) Next(t time.Time) time.Time {
	local := t.In(w.Location)
	h, m, s := local.Clock()
	clock := time.Duration(h)*time.Hour + time.Duration(m)*time.Minute + time.Duration(s)*time.Second + time.Duration(local.Nanosecond())
	if slices.Contains(w.Days, local.Weekday()) && clock >= w.From && clock < w.To {
		return t
	}
	y, mo, d := local.Date()
	for i := range 8 {
		start := time.Date(y, mo, d+i, int(w.From/time.Hour), int(w.From%time.Hour/time.Minute), 0, 0, w.Location)
		if start.After(t) && slices.Contains(w.Days, start.Weekday()) {
			return start
		}
	}
	return t // no day opens the window
}

// Gap gives the wait before one row: a random value from GapMin to GapMax,
// in whole milliseconds. rnd is rand.Int64N.
func (p Pace) Gap(rnd func(n int64) int64) time.Duration {
	span := p.GapMax - p.GapMin
	if span < time.Millisecond {
		return max(p.GapMin, 0)
	}
	return p.GapMin + time.Duration(rnd(int64(span/time.Millisecond)+1))*time.Millisecond
}

// PaceSpec is the wire form of a Pace. gap_min and gap_max are durations
// such as 30s or 2m, and gap_max defaults to gap_min.
type PaceSpec struct {
	GapMin string      `json:"gap_min,omitempty"`
	GapMax string      `json:"gap_max,omitempty"`
	Window *WindowSpec `json:"window,omitempty"`
}

// WindowSpec is the wire form of a Window. Days are mon to sun, from and to
// are HH:MM. An empty time_zone is the time zone of the user.
type WindowSpec struct {
	Days     []string `json:"days"`
	From     string   `json:"from"`
	To       string   `json:"to"`
	TimeZone string   `json:"time_zone,omitempty"`
}

// PaceError is a bad field of a PaceSpec. Field is empty when the whole
// spec is bad.
type PaceError struct{ Field, Reason string }

func (e *PaceError) Error() string {
	if e.Field == "" {
		return e.Reason
	}
	return e.Field + ": " + e.Reason
}

// maxGap is the largest gap of a pace.
const maxGap = 24 * time.Hour

var weekdays = map[string]time.Weekday{ //nolint:gochecknoglobals // read-only table
	"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday,
	"thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday,
}

// Parse turns the wire form into a Pace. defaultTZ is the zone for an empty
// time_zone; an empty defaultTZ is the zone of this machine.
func (p PaceSpec) Parse(defaultTZ string) (Pace, error) {
	gapMin, gapMax := strings.TrimSpace(p.GapMin), strings.TrimSpace(p.GapMax)
	if gapMin == "" && gapMax == "" && p.Window == nil {
		return Pace{}, &PaceError{Reason: "the pace is empty: give gap_min or window"}
	}
	if gapMin == "" && gapMax != "" {
		return Pace{}, &PaceError{Field: "gap_min", Reason: "is required with gap_max"}
	}
	out := Pace{}
	var err error
	if out.GapMin, err = parseGap("gap_min", gapMin); err != nil {
		return Pace{}, err
	}
	out.GapMax = out.GapMin // gap_max defaults to gap_min
	if gapMax != "" {
		if out.GapMax, err = parseGap("gap_max", gapMax); err != nil {
			return Pace{}, err
		}
	}
	if out.GapMin > out.GapMax {
		return Pace{}, &PaceError{Field: "gap_max", Reason: "is below gap_min"}
	}
	if p.Window != nil {
		w, werr := p.Window.parse(defaultTZ)
		if werr != nil {
			return Pace{}, werr
		}
		out.Window = &w
	}
	return out, nil
}

// parseGap reads one gap of at most 24 h. An empty value is no gap.
func parseGap(field, s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, &PaceError{Field: field, Reason: fmt.Sprintf("%q is not a duration", s)}
	}
	if d > maxGap {
		return 0, &PaceError{Field: field, Reason: "is more than 24h"}
	}
	return d, nil
}

func (s WindowSpec) parse(defaultTZ string) (Window, error) {
	w := Window{Days: make([]time.Weekday, 0, len(s.Days))}
	for _, d := range s.Days {
		wd, ok := weekdays[strings.ToLower(strings.TrimSpace(d))]
		if !ok {
			return Window{}, &PaceError{Field: "days", Reason: fmt.Sprintf("%q is not a day from mon to sun", d)}
		}
		w.Days = append(w.Days, wd)
	}
	if len(w.Days) == 0 {
		return Window{}, &PaceError{Field: "days", Reason: "is empty"}
	}
	var err error
	if w.From, err = parseClock("from", s.From); err != nil {
		return Window{}, err
	}
	if w.To, err = parseClock("to", s.To); err != nil {
		return Window{}, err
	}
	if w.From >= w.To {
		return Window{}, &PaceError{Field: "to", Reason: "is not after from"}
	}
	zone := strings.TrimSpace(s.TimeZone)
	if zone == "" {
		zone = strings.TrimSpace(defaultTZ)
	}
	if zone == "" {
		w.Location = time.Local
	} else if w.Location, err = time.LoadLocation(zone); err != nil {
		return Window{}, &PaceError{Field: "time_zone", Reason: fmt.Sprintf("%q is not a time zone", zone)}
	}
	return w, nil
}

// spec is the stored form of the window: the wire form with the name of
// its zone.
func (w Window) spec() WindowSpec {
	s := WindowSpec{
		Days: make([]string, 0, len(w.Days)), From: clock(w.From), To: clock(w.To),
		TimeZone: w.Location.String(),
	}
	for _, d := range w.Days {
		s.Days = append(s.Days, strings.ToLower(d.String()[:3]))
	}
	return s
}

func parseClock(field, s string) (time.Duration, error) {
	h, m, ok := strings.Cut(strings.TrimSpace(s), ":")
	hh, err1 := strconv.Atoi(h)
	mm, err2 := strconv.Atoi(m)
	if !ok || err1 != nil || err2 != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return 0, &PaceError{Field: field, Reason: fmt.Sprintf("%q is not a time as HH:MM", s)}
	}
	return time.Duration(hh)*time.Hour + time.Duration(mm)*time.Minute, nil
}

func clock(d time.Duration) string {
	return fmt.Sprintf("%02d:%02d", d/time.Hour, d%time.Hour/time.Minute)
}

// storedWindow reads the window of a batch. A bad value gives no window.
func storedWindow(s string) (Window, bool) {
	var spec WindowSpec
	if s == "" || json.Unmarshal([]byte(s), &spec) != nil {
		return Window{}, false
	}
	w, err := spec.parse("")
	return w, err == nil
}
