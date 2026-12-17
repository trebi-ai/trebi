package followups

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ParseWhen parses the --in or --at form of a follow-up time in loc. Exactly
// one of in and at is set. The result is UTC.
func ParseWhen(in, at string, now time.Time, loc *time.Location) (time.Time, error) {
	in, at = strings.TrimSpace(in), strings.TrimSpace(at)
	switch {
	case in != "" && at != "":
		return time.Time{}, fmt.Errorf("%w: Give --in or --at, not both.", ErrInvalid) //nolint:staticcheck // user-facing sentence
	case in == "" && at == "":
		return time.Time{}, fmt.Errorf("%w: Give --in or --at, not both.", ErrInvalid) //nolint:staticcheck // user-facing sentence
	}
	if loc == nil {
		loc = time.UTC
	}
	now = now.UTC()
	var out time.Time
	if in != "" {
		d, err := parseIn(in)
		if err != nil {
			return time.Time{}, err
		}
		out = now.Add(d)
	} else {
		t, err := parseAt(at, now.In(loc), loc)
		if err != nil {
			return time.Time{}, err
		}
		out = t.UTC()
		if out.Before(now) {
			return time.Time{}, fmt.Errorf("%w: That time is in the past.", ErrInvalid) //nolint:staticcheck // user-facing sentence
		}
	}
	return out.UTC(), nil
}

// ParseEvery parses an "every" value of a job trigger: a duration such as
// 6h gives an interval; "day 09:00", "weekday 09:00", and "mon 09:00" give a
// cron expression in loc.
func ParseEvery(every string, loc *time.Location) (cron string, interval time.Duration, err error) {
	every = strings.TrimSpace(every)
	if every == "" {
		return "", 0, fmt.Errorf("%w: every is empty", ErrInvalid)
	}
	if d, ok := unitDuration(every); ok {
		return "", d, nil
	}
	if d, derr := time.ParseDuration(every); derr == nil {
		if d <= 0 {
			return "", 0, fmt.Errorf("%w: every must be positive", ErrInvalid)
		}
		return "", d, nil
	}
	fields := strings.Fields(every)
	if len(fields) != 2 {
		return "", 0, fmt.Errorf("%w: bad every %q", ErrInvalid, every)
	}
	hour, minute, cerr := parseClock(fields[1])
	if cerr != nil {
		return "", 0, fmt.Errorf("%w: bad every %q", ErrInvalid, every)
	}
	head := strings.ToLower(fields[0])
	dow := ""
	switch head {
	case "day":
		dow = "*"
	case "weekday":
		dow = "1-5"
	default:
		wd, ok := weekdays[head]
		if !ok {
			return "", 0, fmt.Errorf("%w: bad every %q", ErrInvalid, every)
		}
		dow = strconv.Itoa(int(wd))
	}
	spec := fmt.Sprintf("%d %d * * %s", minute, hour, dow)
	if loc != nil {
		name := loc.String()
		if name != "" && name != "UTC" && name != "Local" {
			spec = "CRON_TZ=" + name + " " + spec
		}
	}
	return spec, 0, nil
}

func parseIn(in string) (time.Duration, error) {
	if d, ok := unitDuration(in); ok {
		if d <= 0 {
			return 0, fmt.Errorf("%w: the time must be in the future", ErrInvalid)
		}
		return d, nil
	}
	d, err := time.ParseDuration(in)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%w: bad duration %q", ErrInvalid, in)
	}
	return d, nil
}

// unitDuration parses <n>m|h|d|w. The d and w units are not Go durations.
func unitDuration(s string) (time.Duration, bool) {
	if len(s) < 2 {
		return 0, false
	}
	unit := s[len(s)-1]
	n, err := strconv.Atoi(s[:len(s)-1])
	if err != nil || n <= 0 {
		return 0, false
	}
	switch unit {
	case 'm':
		return time.Duration(n) * time.Minute, true
	case 'h':
		return time.Duration(n) * time.Hour, true
	case 'd':
		return time.Duration(n) * 24 * time.Hour, true
	case 'w':
		return time.Duration(n) * 7 * 24 * time.Hour, true
	}
	return 0, false
}

var weekdays = map[string]time.Weekday{ //nolint:gochecknoglobals // read-only table
	"sun": time.Sunday, "sunday": time.Sunday,
	"mon": time.Monday, "monday": time.Monday,
	"tue": time.Tuesday, "tuesday": time.Tuesday,
	"wed": time.Wednesday, "wednesday": time.Wednesday,
	"thu": time.Thursday, "thursday": time.Thursday,
	"fri": time.Friday, "friday": time.Friday,
	"sat": time.Saturday, "saturday": time.Saturday,
}

func parseAt(at string, now time.Time, loc *time.Location) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, at); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.RFC3339, at); err == nil {
		return t, nil
	}
	fields := strings.Fields(at)
	if len(fields) == 1 {
		if d, err := time.ParseInLocation("2006-01-02", fields[0], loc); err == nil {
			return time.Date(d.Year(), d.Month(), d.Day(), 9, 0, 0, 0, loc), nil
		}
		return time.Time{}, fmt.Errorf("%w: bad time %q", ErrInvalid, at)
	}
	if len(fields) != 2 {
		return time.Time{}, fmt.Errorf("%w: bad time %q", ErrInvalid, at)
	}
	head, clock := strings.ToLower(fields[0]), fields[1]
	hour, minute, err := parseClock(clock)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: bad time %q", ErrInvalid, at)
	}
	y, m, d := now.Date()
	switch head {
	case "today":
		return time.Date(y, m, d, hour, minute, 0, 0, loc), nil
	case "tomorrow":
		next := time.Date(y, m, d, 0, 0, 0, 0, loc).AddDate(0, 0, 1)
		return time.Date(next.Year(), next.Month(), next.Day(), hour, minute, 0, 0, loc), nil
	}
	if wd, ok := weekdays[head]; ok {
		days := (int(wd) - int(now.Weekday()) + 7) % 7
		cand := time.Date(y, m, d+days, hour, minute, 0, 0, loc)
		if days == 0 && !cand.After(now) {
			cand = time.Date(y, m, d+7, hour, minute, 0, 0, loc)
		}
		return cand, nil
	}
	if d, err := time.ParseInLocation("2006-01-02", head, loc); err == nil {
		return time.Date(d.Year(), d.Month(), d.Day(), hour, minute, 0, 0, loc), nil
	}
	return time.Time{}, fmt.Errorf("%w: bad time %q", ErrInvalid, at)
}

func parseClock(s string) (int, int, error) {
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("bad clock")
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, 0, fmt.Errorf("bad clock")
	}
	return h, m, nil
}
