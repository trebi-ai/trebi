package apps

import (
	"bytes"
	"context"
	"encoding/json"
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
