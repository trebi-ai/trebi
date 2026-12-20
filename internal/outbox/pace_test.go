package outbox_test

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/outbox"
)

var workDays = []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday} //nolint:gochecknoglobals // test constant

func TestWindowNext(t *testing.T) {
	t.Parallel()
	sao, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		t.Fatal(err)
	}
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	week := outbox.Window{Days: workDays, From: 8 * time.Hour, To: 18 * time.Hour, Location: sao}
	everyDay := outbox.Window{
		Days:     []time.Weekday{time.Sunday, time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday, time.Saturday},
		From:     8 * time.Hour,
		To:       18 * time.Hour,
		Location: ny,
	}
	saoAt := func(d, h, m int) time.Time { return time.Date(2026, 12, d, h, m, 0, 0, sao) }
	cases := []struct {
		name string
		win  outbox.Window
		t    time.Time
		want time.Time
	}{
		{"inside", week, saoAt(15, 11, 30), saoAt(15, 11, 30)},
		{"inside from utc", week, time.Date(2026, 12, 15, 14, 0, 0, 0, time.UTC), time.Date(2026, 12, 15, 14, 0, 0, 0, time.UTC)},
		{"tuesday before the start", week, saoAt(15, 7, 0), saoAt(15, 8, 0)},
		{"at the start", week, saoAt(15, 8, 0), saoAt(15, 8, 0)},
		{"tuesday at the end", week, saoAt(15, 18, 0), saoAt(16, 8, 0)},
		{"friday night", week, saoAt(18, 19, 0), saoAt(21, 8, 0)},
		{"saturday", week, saoAt(19, 12, 0), saoAt(21, 8, 0)},
		{"sunday", week, saoAt(20, 3, 0), saoAt(21, 8, 0)},
		// New York changes its clock on 2026-03-08 and on 2026-11-01. The start stays at 08:00 on the wall clock, so its UTC time changes.
		{"dst start day", everyDay, time.Date(2026, 3, 7, 19, 0, 0, 0, ny), time.Date(2026, 3, 8, 12, 0, 0, 0, time.UTC)},
		{"dst end day", everyDay, time.Date(2026, 10, 31, 19, 0, 0, 0, ny), time.Date(2026, 11, 1, 13, 0, 0, 0, time.UTC)},
		{"day after dst", everyDay, time.Date(2026, 3, 8, 19, 0, 0, 0, ny), time.Date(2026, 3, 9, 12, 0, 0, 0, time.UTC)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tc.win.Next(tc.t)
			if !got.Equal(tc.want) {
				t.Fatalf("Next(%s) = %s, want %s", tc.t, got, tc.want)
			}
			if got.Equal(tc.t) {
				return
			}
			if h, m, _ := got.In(tc.win.Location).Clock(); h != 8 || m != 0 {
				t.Fatalf("the start %s is %02d:%02d on the wall clock, want 08:00", got, h, m)
			}
		})
	}
}

func TestPaceSpecParse(t *testing.T) {
	t.Parallel()
	window := &outbox.WindowSpec{Days: []string{"mon", "fri"}, From: "08:00", To: "18:00"}
	t.Run("good", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			spec outbox.PaceSpec
			tz   string // the default zone
		}{
			{"gap only", outbox.PaceSpec{GapMin: "30s"}, "UTC"},
			{"gap range", outbox.PaceSpec{GapMin: " 30s ", GapMax: "2m"}, "UTC"},
			{"zero gap", outbox.PaceSpec{GapMin: "0s"}, "UTC"},
			{"window only", outbox.PaceSpec{Window: window}, "America/Sao_Paulo"},
			{"window with no default zone", outbox.PaceSpec{Window: window}, ""},
			{"window with its own zone", outbox.PaceSpec{Window: &outbox.WindowSpec{Days: []string{"mon"}, From: "8:00", To: "18:00", TimeZone: "Europe/Berlin"}}, "UTC"},
			{"gap and window", outbox.PaceSpec{GapMin: "1m", Window: window}, "UTC"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				p, err := tc.spec.Parse(tc.tz)
				if err != nil {
					t.Fatalf("Parse = %v, want no error", err)
				}
				if tc.spec.GapMax == "" && p.GapMax != p.GapMin {
					t.Fatalf("gap_max = %v, want the gap_min %v", p.GapMax, p.GapMin)
				}
				if (tc.spec.Window != nil) != (p.Window != nil) || (p.Window != nil && p.Window.Location == nil) {
					t.Fatalf("window = %+v, want a window with a zone for a spec with a window", p.Window)
				}
			})
		}
	})

	t.Run("bad", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			spec  outbox.PaceSpec
			tz    string // the default zone
			field string // the bad field
		}{
			{"empty", outbox.PaceSpec{}, "UTC", ""},
			{"blank gap", outbox.PaceSpec{GapMin: " "}, "UTC", ""},
			{"bad gap_min", outbox.PaceSpec{GapMin: "soon"}, "UTC", "gap_min"},
			{"negative gap_min", outbox.PaceSpec{GapMin: "-5m"}, "UTC", "gap_min"},
			{"gap_min with no unit", outbox.PaceSpec{GapMin: "30"}, "UTC", "gap_min"},
			{"bad gap_max", outbox.PaceSpec{GapMin: "30s", GapMax: "5x"}, "UTC", "gap_max"},
			{"gap_max with no gap_min", outbox.PaceSpec{GapMax: "5m"}, "UTC", "gap_min"},
			{"gap_max below gap_min", outbox.PaceSpec{GapMin: "2m", GapMax: "30s"}, "UTC", "gap_max"},
			{"gap_min over 24h", outbox.PaceSpec{GapMin: "25h"}, "UTC", "gap_min"},
			{"gap_max over 24h", outbox.PaceSpec{GapMin: "1h", GapMax: "1499m"}, "UTC", "gap_max"},
			{"no days", outbox.PaceSpec{Window: &outbox.WindowSpec{From: "08:00", To: "18:00"}}, "UTC", "days"},
			{"empty days", outbox.PaceSpec{Window: &outbox.WindowSpec{Days: []string{}, From: "08:00", To: "18:00"}}, "UTC", "days"},
			{"unknown day", outbox.PaceSpec{Window: &outbox.WindowSpec{Days: []string{"mon", "funday"}, From: "08:00", To: "18:00"}}, "UTC", "days"},
			{"bad from", outbox.PaceSpec{Window: &outbox.WindowSpec{Days: []string{"mon"}, From: "8", To: "18:00"}}, "UTC", "from"},
			{"from hour 24", outbox.PaceSpec{Window: &outbox.WindowSpec{Days: []string{"mon"}, From: "24:00", To: "18:00"}}, "UTC", "from"},
			{"from minute 60", outbox.PaceSpec{Window: &outbox.WindowSpec{Days: []string{"mon"}, From: "08:60", To: "18:00"}}, "UTC", "from"},
			{"bad to", outbox.PaceSpec{Window: &outbox.WindowSpec{Days: []string{"mon"}, From: "08:00", To: "6pm"}}, "UTC", "to"},
			{"from equals to", outbox.PaceSpec{Window: &outbox.WindowSpec{Days: []string{"mon"}, From: "08:00", To: "08:00"}}, "UTC", "to"},
			{"from after to", outbox.PaceSpec{Window: &outbox.WindowSpec{Days: []string{"mon"}, From: "18:00", To: "08:00"}}, "UTC", "to"},
			{"unknown zone", outbox.PaceSpec{Window: &outbox.WindowSpec{Days: []string{"mon"}, From: "08:00", To: "18:00", TimeZone: "Mars/Olympus"}}, "UTC", "time_zone"},
			{"unknown default zone", outbox.PaceSpec{Window: window}, "Mars/Olympus", "time_zone"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				_, err := tc.spec.Parse(tc.tz)
				var pe *outbox.PaceError
				if !errors.As(err, &pe) || pe.Field != tc.field {
					t.Fatalf("Parse = %v, want a PaceError on %q", err, tc.field)
				}
				want := pe.Reason
				if pe.Field != "" {
					want = pe.Field + ": " + pe.Reason
				}
				if err.Error() != want {
					t.Fatalf("Error() = %q, want %q", err, want)
				}
			})
		}
	})

	// zone is the name of the zone of a window.
	zone := func(p outbox.Pace) string {
		if p.Window == nil || p.Window.Location == nil {
			return "none"
		}
		return p.Window.Location.String()
	}
	t.Run("values", func(t *testing.T) {
		t.Parallel()
		spec := outbox.PaceSpec{Window: window}
		p, err := spec.Parse("America/Sao_Paulo") // the default zone fills an empty time_zone
		if err != nil {
			t.Fatal(err)
		}
		if got := p.Window; got == nil || got.From != 8*time.Hour || got.To != 18*time.Hour || got.Location.String() != "America/Sao_Paulo" ||
			!slices.Equal(got.Days, []time.Weekday{time.Monday, time.Friday}) {
			t.Fatalf("window = %+v, want mon and fri from 08:00 to 18:00 in Sao Paulo", got)
		}
		if p, err = spec.Parse(""); err != nil || zone(p) != "Local" {
			t.Fatalf("no default zone: %s, %v; want the zone of this machine", zone(p), err)
		}
		if p, err = spec.Parse("Europe/Berlin"); err != nil || zone(p) != "Europe/Berlin" {
			t.Fatalf("an empty time_zone must take the default zone: %s, %v", zone(p), err)
		}
		if p, err = (outbox.PaceSpec{Window: &outbox.WindowSpec{Days: []string{"mon"}, From: "08:00", To: "18:00", TimeZone: "Local"}}).Parse("UTC"); err != nil || zone(p) != "Local" {
			t.Fatalf("time_zone Local: %s, %v", zone(p), err)
		}
		named := outbox.PaceSpec{GapMin: "30s", GapMax: "2m", Window: &outbox.WindowSpec{Days: []string{"mon", "tue"}, From: "08:00", To: "18:00", TimeZone: "Europe/Berlin"}}
		if p, err = named.Parse("America/Sao_Paulo"); err != nil || p.GapMin != 30*time.Second || p.GapMax != 2*time.Minute || zone(p) != "Europe/Berlin" {
			t.Fatalf("named zone: gap %v to %v, zone %s, %v", p.GapMin, p.GapMax, zone(p), err)
		}
		// A gap needs no zone, so a bad default zone is no error without a window.
		if p, err = (outbox.PaceSpec{GapMin: "1s"}).Parse("Mars/Olympus"); err != nil || p.Window != nil {
			t.Fatalf("a gap with a bad default zone: %+v, %v", p, err)
		}
	})

	t.Run("wire form", func(t *testing.T) {
		t.Parallel()
		var spec outbox.PaceSpec
		if err := json.Unmarshal([]byte(`{"gap_min":"30s","gap_max":"2m","window":{"days":["mon","tue"],"from":"08:00","to":"18:00","time_zone":"UTC"}}`), &spec); err != nil {
			t.Fatal(err)
		}
		p, err := spec.Parse("America/Sao_Paulo")
		if err != nil || p.GapMin != 30*time.Second || p.GapMax != 2*time.Minute || p.Window == nil || p.Window.Location != time.UTC || len(p.Window.Days) != 2 {
			t.Fatalf("wire form: %+v, %v", p, err)
		}
		b, _ := json.Marshal(outbox.PaceSpec{GapMin: "30s"})
		if string(b) != `{"gap_min":"30s"}` {
			t.Fatalf("empty fields stay out of the wire form: %s", b)
		}
	})

	t.Run("gap", func(t *testing.T) {
		t.Parallel()
		p := outbox.Pace{GapMin: 30 * time.Second, GapMax: 90 * time.Second}
		if got := p.Gap(func(n int64) int64 { return n / 2 }); got != 60*time.Second {
			t.Fatalf("Gap with n/2 = %v, want 60s", got)
		}
		if got := p.Gap(func(n int64) int64 { return 0 }); got != 30*time.Second {
			t.Fatalf("Gap with 0 = %v, want the gap_min", got)
		}
		if got := p.Gap(func(n int64) int64 { return n - 1 }); got != 90*time.Second {
			t.Fatalf("Gap with n-1 = %v, want the gap_max", got)
		}
		if got := (outbox.Pace{GapMin: time.Minute, GapMax: time.Minute}).Gap(func(int64) int64 { return 99 }); got != time.Minute {
			t.Fatalf("a fixed gap = %v, want 1m", got)
		}
	})
}
