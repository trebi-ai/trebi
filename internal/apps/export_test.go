package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"

	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/apps/records"
)

const exportManifest = `{"schema":"trebi-app/1","kind":"app","title":"Shop","entry":"index.html","records":{` +
	`"car":{"fields":{"name":{"type":"text"}}},` +
	`"job":{"fields":{"car":{"type":"link","to":"car","label":"The car"},"cost":{"type":"money","currency":"BRL"},` +
	`"day":{"type":"date"},"at":{"type":"datetime"},"tags":{"type":"tags"},"photo":{"type":"image"},"note":{"type":"text"}}}}}`

func TestExportCSVTypes(t *testing.T) {
	rec, id, add := exportRig(t)
	// The record takes only an image that Trebi keeps.
	a, err := rec.apps.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	db, err := rec.pool.Open(context.Background(), a.Manifest.recordsPath(id))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{records.FilesSchema, `INSERT INTO _trebi_files (path,type,field,mime,size,sha256,"by",created_at) VALUES ('files/car.jpg','job','photo','image/jpeg',1,'','owner','')`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	add("job", "one", `{"car":"civic","cost":"-320.50","day":"2026-12-20","at":"2026-12-20T13:05:00Z","tags":["oil","a,b"],"photo":"files/car.jpg","note":"@sum \"x\""}`)
	add("job", "two", `{}`)
	want := "id,car,car_title,cost,day,at,tags,photo,note\r\n" +
		"one,civic,'=Civic,-320.5,2026-12-20,2026-12-20T13:05:00.000Z,\"oil; a,b\",files/car.jpg,\"'@sum \"\"x\"\"\"\r\n" +
		"two,,,,,,,,\r\n"
	if n, out := export(t, rec, id, ExportOpts{Type: "job", Format: ExportCSV}); n != 2 || out.String() != want {
		t.Fatalf("%d %q", n, out.String())
	}
}

func TestExportLabels(t *testing.T) {
	rec, id, _ := exportRig(t)
	_, out := export(t, rec, id, ExportOpts{Type: "job", Format: ExportCSV, Labels: true})
	if want := "ID,The car,The car title,Cost,Day,At,Tags,Photo,Note\r\n"; out.String() != want {
		t.Fatalf("%q", out.String())
	}
}

func TestExportJSONMatchesRecordsAPI(t *testing.T) {
	rec, id, add := exportRig(t)
	for _, format := range []ExportFormat{ExportJSON, ExportNDJSON} {
		if _, out := export(t, rec, id, ExportOpts{Type: "job", Format: format}); strings.TrimSpace(out.String()) != map[ExportFormat]string{ExportJSON: "[\n]"}[format] {
			t.Fatalf("empty %s: %q", format, out.String())
		}
	}
	add("job", "one", `{"car":"civic","cost":10}`)
	add("job", "two", `{"note":"n"}`)
	_, out := export(t, rec, id, ExportOpts{Type: "job", Format: ExportJSON})
	var got []core.RecordItem
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	page, err := rec.List(context.Background(), id, "job", records.Query{Sort: []records.SortKey{{Field: "created_at"}}}, exportWho)
	if err != nil || !reflect.DeepEqual(got, page.Items) {
		t.Fatalf("%v\n%+v\n%+v", err, got, page.Items)
	}
	if _, err := rec.Export(context.Background(), id, ExportOpts{Type: "plane", Format: ExportJSON, Who: exportWho}, out); !errors.Is(err, records.ErrNoType) {
		t.Fatal(err)
	}
}

func TestExportNDJSONStreams(t *testing.T) {
	rec, id, add := exportRig(t)
	for i := range 2500 {
		add("job", "j"+strconv.Itoa(i), `{}`)
	}
	n, out := export(t, rec, id, ExportOpts{Type: "job", Format: ExportNDJSON})
	seen := map[string]bool{}
	for line := range strings.Lines(out.String()) {
		var item core.RecordItem
		if err := json.Unmarshal([]byte(line), &item); err != nil {
			t.Fatal(err)
		}
		seen[item.ID] = true
	}
	if n != 2500 || len(seen) != 2500 || out.n != 3 {
		t.Fatalf("rows %d, ids %d, writes %d", n, len(seen), out.n)
	}
}

var exportWho = RecordActor{Caller: Caller{Person: true}}

// writes counts the writes of an export.
type writes struct {
	bytes.Buffer
	n int
}

func (w *writes) Write(p []byte) (int, error) {
	w.n++
	return w.Buffer.Write(p)
}

func TestExportEachPersonViewer(t *testing.T) {
	_, rec, id := eachRig(t)
	addNote(t, rec, id, "note", "a1", person("Ana"))
	addNote(t, rec, id, "note", "b1", person("Ben"))
	for _, c := range []struct {
		who  RecordActor
		want int64
	}{{person("Ana"), 1}, {admin(), 2}} {
		var out writes
		if n, err := rec.Export(context.Background(), id, ExportOpts{Type: "note", Format: ExportCSV, Who: c.who}, &out); err != nil || n != c.want {
			t.Errorf("%+v: %d %v %s", c.who, n, err, out.String())
		}
	}
}

// exportRig saves the shop and adds one car. add gives a job with the fields.
func exportRig(t *testing.T) (rec *Records, id string, add func(typ, rid, fields string)) {
	t.Helper()
	s := newAppServices(t, false, Options{})
	rec = s.withRecords(t)
	v, err := saveAs(s, "ws1", "shop", map[string]string{"trebi.json": exportManifest, "index.html": "<!doctype html><title>Shop</title>"}, userOrigin)
	if err != nil {
		t.Fatal(err)
	}
	add = func(typ, rid, fields string) {
		t.Helper()
		var w core.RecordWrite
		if err := json.Unmarshal([]byte(`{"id":"`+rid+`","fields":`+fields+`}`), &w); err != nil {
			t.Fatal(err)
		}
		if _, err := rec.Add(context.Background(), v.ArtifactID, typ, w, exportWho); err != nil {
			t.Fatal(err)
		}
	}
	add("car", "civic", `{"name":"=Civic"}`)
	return rec, v.ArtifactID, add
}

func export(t *testing.T, rec *Records, id string, o ExportOpts) (int64, *writes) {
	t.Helper()
	o.Who = exportWho
	out := &writes{}
	n, err := rec.Export(context.Background(), id, o, out)
	if err != nil {
		t.Fatal(err)
	}
	return n, out
}
