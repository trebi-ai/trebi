package records

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseSpec(t *testing.T) {
	t.Parallel()
	s := spec(t, `{"car":{"fields":{"name":{"type":"text"}}},"service":{"label":"Services","sort":"-done_on","fields":{
		"car":{"type":"link","to":"car"},"note":{"type":"long_text"},"km":{"type":"number","unit":"km","min":0,"decimals":0},
		"cost":{"type":"money","currency":"BRL","default":"0"},"done_on":{"type":"date","index":true},"at":{"type":"datetime"},"took":{"type":"duration"},
		"kind":{"type":"choice","options":["Oil"]},"paid":{"type":"yes_no"},"photo":{"type":"image"},"receipt":{"type":"file"},
		"tags":{"type":"tags"},"again":{"type":"repeat"}}}}`)
	got, _ := s.Type("service")
	car, _ := s.Type("car")
	link, _ := got.Field("car")
	if car.Label != "Car" || car.Title != "name" || car.Sort != "-created_at" || got.Title != "" || link.OnRemove != "block" || got.Fields[1].MaxRunes != 100000 {
		t.Fatalf("the defaults: %+v %+v", car, got)
	}
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if again := spec(t, string(raw)); again.Hash() != s.Hash() || again.Types()[1].Fields[12].Name != "again" {
		t.Fatalf("the block does not read again in order: %s", raw)
	}
	tuned := spec(t, `{"car":{"snapshot":{"off":true},"fields":{"name":{"type":"text"}}}}`)
	if raw, _ := json.Marshal(tuned); spec(t, string(raw)).Types()[0].Snapshot == nil || tuned.Hash() != spec(t, `{"car":{"fields":{"name":{"type":"text"}}}}`).Hash() {
		t.Fatalf("snapshot reads again, and changes no table: %s", raw)
	}
	if info := s.Info(map[string]int64{"car": 2}); info.Types[0].Count != 2 || *info.Types[0].Fields[0].Max != 1000 {
		t.Fatalf("info %+v", info)
	}
	photo := spec(t, `{"car":{"fields":{"photo":{"type":"image"}}}}`).Info(nil).Types[0].Fields[0]
	if photo.MaxMB != 15 || len(photo.Accept) != 1 {
		t.Fatalf("file limits %+v", photo)
	}

	many := func(n int, one string) string {
		out := make([]string, n)
		for i := range out {
			out[i] = `"a` + strings.Repeat("a", i/26) + string(rune('a'+i%26)) + `":` + one
		}
		return "{" + strings.Join(out, ",") + "}"
	}
	for name, c := range map[string]struct{ block, field string }{
		"snapshot every":   {`{"car":{"snapshot":{"every":"2s"},"fields":{"a":{"type":"text"}}}}`, "manifest.records.car.snapshot.every"},
		"snapshot sort":    {`{"car":{"snapshot":{"sort":"a"},"fields":{"a":{"type":"text"}}}}`, "manifest.records.car.snapshot.sort"},
		"snapshot key":     {`{"car":{"snapshot":{"on":true},"fields":{"a":{"type":"text"}}}}`, "manifest.records.car.snapshot"},
		"emit":             {`{"service":{"emit":["maybe"],"fields":{"a":{"type":"text"}}}}`, "manifest.records.service.emit"},
		"not an object":    {`[]`, "manifest.records"},
		"bad type name":    {`{"Car":{"fields":{"a":{"type":"text"}}}}`, "manifest.records.Car"},
		"sqlite name":      {`{"sqlite_x":{"fields":{"a":{"type":"text"}}}}`, "manifest.records.sqlite_x"},
		"reserved field":   {`{"car":{"fields":{"owner":{"type":"text"}}}}`, "manifest.records.car.fields.owner"},
		"unknown type":     {`{"car":{"fields":{"a":{"type":"blob"}}}}`, "manifest.records.car.fields.a.type"},
		"wrong option":     {`{"car":{"fields":{"a":{"type":"date","max":3}}}}`, "manifest.records.car.fields.a.max"},
		"missing link":     {`{"car":{"fields":{"a":{"type":"link","to":"x"}}}}`, "manifest.records.car.fields.a.to"},
		"no options":       {`{"car":{"fields":{"a":{"type":"choice"}}}}`, "manifest.records.car.fields.a.options"},
		"no currency":      {`{"car":{"fields":{"a":{"type":"money"}}}}`, "manifest.records.car.fields.a.currency"},
		"bad default":      {`{"car":{"fields":{"a":{"type":"date","default":"x"}}}}`, "manifest.records.car.fields.a.default"},
		"no fields":        {`{"car":{}}`, "manifest.records.car.fields"},
		"101 fields":       {`{"car":{"fields":` + many(101, `{"type":"text"}`) + `}}`, "manifest.records.car.fields"},
		"33 types":         {many(33, `{"fields":{"a":{"type":"text"}}}`), "manifest.records"},
		"bad sort":         {`{"car":{"sort":"x","fields":{"a":{"type":"text"}}}}`, "manifest.records.car.sort"},
		"was still there":  {`{"car":{"fields":{"a":{"type":"text"},"b":{"type":"text","was":"a"}}}}`, "manifest.records.car.fields.b.was"},
		"drop still there": {`{"car":{"drop":["a"],"fields":{"a":{"type":"text"}}}}`, "manifest.records.car.drop"},
	} {
		if _, errs := ParseSpec(json.RawMessage(c.block)); len(errs) != 1 || errs[0].Field != c.field {
			t.Errorf("%s: %v, want one fault on %s", name, errs, c.field)
		}
	}
}

// TestConformanceFixtures runs the value rules that the runtime packages share.
func TestConformanceFixtures(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("testdata/conformance/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var fx struct {
			Field json.RawMessage
			Cases []struct {
				Name   string
				In     json.RawMessage
				Stored any
				Error  string
			}
		}
		if err := json.Unmarshal(raw, &fx); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		block := `{"car":{"fields":{"name":{"type":"text"}}},"x":{"fields":{"f":` + string(fx.Field) + `}}}`
		x, _ := spec(t, block).Type("x")
		f, _ := x.Field("f")
		for _, c := range fx.Cases {
			v, err := f.Store(c.In)
			var ve *FieldValueError
			if c.Error != "" {
				if !errors.As(err, &ve) || ve.Message != c.Error || ve.Field != "f" {
					t.Errorf("%s %s: error %v, want %q", file, c.Name, err, c.Error)
				}
				continue
			}
			got, _ := json.Marshal(v)
			want, _ := json.Marshal(c.Stored)
			if err != nil || string(got) != string(want) {
				t.Errorf("%s %s: %s %v, want %s", file, c.Name, got, err, want)
				continue
			}
			// The value of the wire gives the same stored value.
			if again, err := f.Store(f.Wire(v)); err != nil || again != v {
				t.Errorf("%s %s: wire %s gives %v %v", file, c.Name, f.Wire(v), again, err)
			}
		}
	}
}

func TestParseRepeat(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"FREQ=DAILY": "FREQ=DAILY",
		"BYDAY=MO,FR;FREQ=WEEKLY;COUNT=3;INTERVAL=2":  "FREQ=WEEKLY;INTERVAL=2;BYDAY=MO,FR;COUNT=3",
		"FREQ=MONTHLY;BYMONTHDAY=1,-1;UNTIL=20271231": "FREQ=MONTHLY;BYMONTHDAY=1,-1;UNTIL=20271231",
		"FREQ=HOURLY":                       "",
		"FREQ=MONTHLY;BYSETPOS=1":           "",
		"FREQ=WEEKLY;BYDAY=1MO":             "",
		"FREQ=DAILY;COUNT=1;UNTIL=20271231": "",
		"INTERVAL=2":                        "",
	} {
		r, err := ParseRepeat(in)
		if (err != nil) != (want == "") || (err == nil && r.String() != want) {
			t.Errorf("%s: %q %v, want %q", in, r.String(), err, want)
		}
	}
	// after is a Thursday.
	after := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	for rule, want := range map[string]string{
		"FREQ=DAILY;INTERVAL=3":               "2027-01-03",
		"FREQ=WEEKLY":                         "2027-01-07",
		"FREQ=WEEKLY;INTERVAL=2;BYDAY=MO":     "2027-01-11",
		"FREQ=WEEKLY;BYDAY=TH,SA":             "2027-01-02",
		"FREQ=MONTHLY":                        "2027-01-31",
		"FREQ=MONTHLY;INTERVAL=6":             "2027-12-31", // June has no day 31
		"FREQ=MONTHLY;BYMONTHDAY=-1":          "2027-01-31",
		"FREQ=MONTHLY;BYDAY=-1FR":             "2027-01-29",
		"FREQ=YEARLY":                         "2027-12-31",
		"FREQ=YEARLY;BYDAY=1MO":               "2027-01-04",
		"FREQ=DAILY;COUNT=2":                  "2027-01-01",
		"FREQ=DAILY;COUNT=1":                  "",
		"FREQ=DAILY;UNTIL=20261231":           "",
		"FREQ=MONTHLY;BYMONTHDAY=31;BYDAY=SA": "2027-07-31",
	} {
		r, err := ParseRepeat(rule)
		if err != nil {
			t.Fatal(err)
		}
		next, ok := r.Next(after)
		if got := next.Format(dateLayout); (want == "") == ok || (ok && got != want) {
			t.Errorf("%s: %s %v, want %q", rule, got, ok, want)
		}
	}
}

// spec parses a records block that must be valid.
func spec(t *testing.T, raw string) Spec {
	t.Helper()
	s, errs := ParseSpec(json.RawMessage(raw))
	if len(errs) > 0 {
		t.Fatalf("the block %s: %v", raw, errs)
	}
	return s
}
