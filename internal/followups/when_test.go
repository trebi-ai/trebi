package followups_test

import (
	"errors"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/followups"
)

func TestParseWhen(t *testing.T) {
	t.Parallel()
	utc := time.UTC
	fri := time.Date(2026, 12, 18, 12, 0, 0, 0, utc) // Friday noon
	if fri.Weekday() != time.Friday {
		t.Fatalf("test date is %s", fri.Weekday())
	}
	friLate := time.Date(2026, 12, 18, 18, 0, 0, 0, utc)
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	sao, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		t.Fatal(err)
	}
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		in   string
		at   string
		now  time.Time
		loc  *time.Location
		want time.Time
	}{
		{"2h", "2h", "", fri, utc, fri.Add(2 * time.Hour)},
		{"3d", "3d", "", fri, utc, fri.Add(72 * time.Hour)},
		{"1w", "1w", "", fri, utc, fri.Add(7 * 24 * time.Hour)},
		{"tomorrow 09:00", "", "tomorrow 09:00", fri, utc, time.Date(2026, 12, 19, 9, 0, 0, 0, utc)},
		{"fri 17:00 before", "", "fri 17:00", fri, utc, time.Date(2026, 12, 18, 17, 0, 0, 0, utc)},
		{"fri 17:00 after", "", "fri 17:00", friLate, utc, time.Date(2026, 12, 25, 17, 0, 0, 0, utc)},
		{"date time", "", "2026-12-24 09:00", fri, utc, time.Date(2026, 12, 24, 9, 0, 0, 0, utc)},
		{"date", "", "2026-12-24", fri, utc, time.Date(2026, 12, 24, 9, 0, 0, 0, utc)},
		{"rfc3339", "", "2026-12-24T09:00:00Z", fri, utc, time.Date(2026, 12, 24, 9, 0, 0, 0, utc)},
		{"today in zone", "", "today 09:00", time.Date(2026, 12, 18, 0, 30, 0, 0, utc), shanghai, time.Date(2026, 12, 18, 9, 0, 0, 0, shanghai)},
		{"berlin before dst end", "", "2026-10-24 09:00", time.Date(2026, 10, 1, 12, 0, 0, 0, utc), berlin, time.Date(2026, 10, 24, 7, 0, 0, 0, utc)},
		{"berlin dst end day", "", "2026-10-25 09:00", time.Date(2026, 10, 1, 12, 0, 0, 0, utc), berlin, time.Date(2026, 10, 25, 8, 0, 0, 0, utc)},
		{"sao paulo", "", "2026-12-24 09:00", fri, sao, time.Date(2026, 12, 24, 12, 0, 0, 0, utc)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := followups.ParseWhen(tc.in, tc.at, tc.now, tc.loc)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Equal(tc.want) || got.Location() != time.UTC {
				t.Fatalf("got %s want %s", got, tc.want.UTC())
			}
		})
	}
}

func TestParseWhenErrors(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ name, in, at string }{
		{"both", "2h", "tomorrow 09:00"},
		{"none", "", ""},
		{"past", "", "2026-12-17 09:00"},
		{"bad at", "", "someday"},
		{"bad in", "soon", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := followups.ParseWhen(tc.in, tc.at, now, time.UTC); !errors.Is(err, followups.ErrInvalid) {
				t.Fatalf("err=%v want invalid", err)
			}
		})
	}
}

func TestParseEvery(t *testing.T) {
	t.Parallel()
	sao, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		in           string
		loc          *time.Location
		wantCron     string
		wantInterval time.Duration
		wantErr      bool
	}{
		{in: "6h", loc: time.UTC, wantInterval: 6 * time.Hour},
		{in: "2d", loc: time.UTC, wantInterval: 48 * time.Hour},
		{in: "day 09:00", loc: time.UTC, wantCron: "0 9 * * *"},
		{in: "day 09:00", loc: sao, wantCron: "CRON_TZ=America/Sao_Paulo 0 9 * * *"},
		{in: "weekday 09:00", loc: time.UTC, wantCron: "0 9 * * 1-5"},
		{in: "mon 09:00", loc: time.UTC, wantCron: "0 9 * * 1"},
		{in: "sun 17:30", loc: time.UTC, wantCron: "30 17 * * 0"},
		{in: "sometimes 09:00", loc: time.UTC, wantErr: true},
		{in: "day", loc: time.UTC, wantErr: true},
		{in: "", loc: time.UTC, wantErr: true},
	} {
		t.Run(tc.in, func(t *testing.T) {
			cron, iv, err := followups.ParseEvery(tc.in, tc.loc)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("want error, got cron=%q interval=%s", cron, iv)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if cron != tc.wantCron || iv != tc.wantInterval {
				t.Fatalf("got cron=%q interval=%s want %q/%s", cron, iv, tc.wantCron, tc.wantInterval)
			}
		})
	}
}
