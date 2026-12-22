package apps

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/apps/records"
	"github.com/trebi-ai/trebi/internal/home"
)

const filesRecords = `"records":{"service":{"fields":{"photo":{"type":"image"},"receipt":{"type":"file","accept":["pdf"]},"sheet":{"type":"file","accept":["csv","text"],"max_mb":1}}}}`

func TestFilesPutImage(t *testing.T) {
	f, a, _ := filesApp(t)
	ref, err := put(f, a, "photo", `C:\dir\car.jpg`, testJPEG(t, 2000, 1500))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ref.Path, "files/service/") || !strings.HasSuffix(ref.Path, ".jpg") || ref.Name != "car.jpg" ||
		ref.Width != 1500 || ref.Height != 2000 || ref.MIME != "image/jpeg" || ref.By != "ana" {
		t.Fatalf("%+v", ref)
	}
	info, err := os.Stat(filepath.Join(home.AppDataDir(a.ArtifactID), ref.Path))
	if err != nil || info.Mode().Perm() != 0o600 || info.Size() != ref.Size {
		t.Fatal(info, err)
	}
	if got := dataFiles(t, a); len(got) != 3 { // the photo and two thumbnails
		t.Fatal(got)
	}
	for thumb, mime := range map[int]string{0: "image/jpeg", 256: "image/jpeg", 1024: "image/jpeg"} {
		file, got, err := f.Open(context.Background(), a, ref.Path, thumb, RecordActor{Caller: Caller{Person: true}})
		if err != nil || got.MIME != mime || (thumb > 0) == (got.Size == ref.Size) {
			t.Fatal(thumb, got, err)
		}
		_ = file.Close()
	}
}

func TestFilesPutRefuses(t *testing.T) {
	f, a, _ := filesApp(t)
	bomb := testPNG(t, 4, 4)
	binary.BigEndian.PutUint32(bomb[16:], 20000)
	binary.BigEndian.PutUint32(bomb[20:], 20000)
	binary.BigEndian.PutUint32(bomb[29:], crc32.ChecksumIEEE(bomb[12:29]))
	big := bytes.Repeat([]byte("a,b\n"), 1<<18+1)
	for _, c := range []struct {
		name, field, file string
		body              []byte
		length            int64
		want              error
		text              string
	}{
		{name: "html as a picture", field: "photo", file: "a.jpg", body: []byte("<!DOCTYPE html><p>x"), want: ErrFileType},
		{name: "heic", field: "photo", file: "a.heic", body: []byte("\x00\x00\x00\x18ftypheic\x00\x00\x00\x00"), want: ErrFileType, text: heicHint},
		{name: "png where only pdf", field: "receipt", file: "a.png", body: testPNG(t, 4, 4), want: ErrFileType},
		{name: "svg as text", field: "sheet", file: "a.txt", body: []byte("<!-- x --><svg/>"), want: ErrFileType},
		{name: "script name", field: "sheet", file: "a.js", body: []byte("alert(1)"), want: ErrFileType},
		{name: "not utf-8", field: "sheet", file: "a.csv", body: []byte("a,\xff\n"), want: ErrFileType},
		{name: "length over the cap", field: "sheet", file: "a.csv", body: []byte("a"), length: 2 << 20, want: ErrFileTooLarge},
		{name: "body over the length", field: "sheet", file: "a.csv", body: big, length: 10, want: ErrFileTooLarge},
		{name: "body over the cap", field: "sheet", file: "a.csv", body: big, length: -1, want: ErrFileTooLarge},
		{name: "bomb", field: "photo", file: "a.png", body: bomb, want: ErrImageTooLarge},
	} {
		length := c.length
		if length == 0 {
			length = int64(len(c.body))
		}
		_, err := f.Put(context.Background(), a, PutFile{Type: "service", Field: c.field, Name: c.file, Body: bytes.NewReader(c.body), Length: length})
		if !errors.Is(err, c.want) || (c.text != "" && err.Error() != c.text) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
		if got := dataFiles(t, a); len(got) != 0 {
			t.Errorf("%s left %v", c.name, got)
		}
	}
	if ref, err := put(f, a, "receipt", "r.pdf", []byte("%PDF-1.7\n")); err != nil || !strings.HasSuffix(ref.Path, ".pdf") {
		t.Fatal(ref, err)
	}
	a.Manifest.Data.FilesMax = 10
	if _, err := put(f, a, "receipt", "r.pdf", []byte("%PDF-1.7\n")); !errors.Is(err, ErrFilesFull) {
		t.Fatal(err)
	}
	if got := dataFiles(t, a); len(got) != 1 {
		t.Fatal(got)
	}
}

// TestRecordsTakeUploadedFiles: a record takes a path only of a file sent for its field, and the sweep keeps each named file.
func TestRecordsTakeUploadedFiles(t *testing.T) {
	f, a, pool := filesApp(t)
	ctx := context.Background()
	path := a.Manifest.recordsPath(a.ArtifactID)
	if _, err := records.NewMigrator(pool).Apply(ctx, path, a.Manifest.Records, 1, "", false); err != nil {
		t.Fatal(err)
	}
	store := records.NewStore(pool)
	target := records.Target{ArtifactID: a.ArtifactID, Path: path, Spec: a.Manifest.Records}
	add := func(field, p string) error {
		_, err := store.Add(ctx, target, "service", core.RecordWrite{Fields: map[string]json.RawMessage{field: json.RawMessage(`"` + p + `"`)}})
		return err
	}
	var invalid *core.InvalidError
	if err := add("photo", "files/car.jpg"); !errors.As(err, &invalid) {
		t.Fatal("a path with no upload", err)
	}
	named, err := put(f, a, "photo", "a.png", testPNG(t, 4, 4))
	if err != nil {
		t.Fatal(err)
	}
	unnamed, err := put(f, a, "photo", "b.png", testPNG(t, 4, 4))
	if err != nil {
		t.Fatal(err)
	}
	if err := add("receipt", named.Path); !errors.As(err, &invalid) {
		t.Fatal("a file of another field", err)
	}
	if err := add("photo", named.Path); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		after time.Duration
		want  int
	}{{23 * time.Hour, 0}, {25 * time.Hour, 1}, {26 * time.Hour, 0}} {
		if n, err := f.Sweep(ctx, a, time.Now().Add(c.after)); err != nil || n != c.want {
			t.Fatal(c.after, n, err)
		}
	}
	if got := dataFiles(t, a); len(got) != 1 || !strings.HasSuffix(got[0], filepath.Base(named.Path)) {
		t.Fatal(got)
	}
	if _, _, err := f.Open(ctx, a, unnamed.Path, 0, RecordActor{Caller: Caller{Person: true}}); err == nil {
		t.Fatal("the swept file opens")
	}
}

// filesApp is an app with records and no saved version: the files need its manifest and its data folder.
func filesApp(t *testing.T) (*Files, App, *records.Pool) {
	t.Helper()
	home.SetBase(t.TempDir())
	t.Cleanup(func() { home.SetBase("") })
	m, errs := ParseManifest([]byte(`{"schema":"trebi-app/1","kind":"app","title":"Car","views":[{"name":"All","type":"list","record":"service"}],` + filesRecords + `}`))
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	pool := records.NewPool()
	t.Cleanup(pool.CloseAll)
	return NewFiles(nil, pool), App{ArtifactID: "art_1", Manifest: m}, pool
}

func put(f *Files, a App, field, name string, body []byte) (FileRef, error) {
	return f.Put(context.Background(), a, PutFile{Type: "service", Field: field, Name: name, By: "ana",
		Body: bytes.NewReader(body), Length: int64(len(body))})
}

func dataFiles(t *testing.T, a App) []string {
	t.Helper()
	out, err := filepath.Glob(filepath.Join(home.AppDataDir(a.ArtifactID), "files", "*", "*"))
	if err != nil {
		t.Fatal(err)
	}
	tmp, _ := filepath.Glob(filepath.Join(home.AppDataDir(a.ArtifactID), "files", ".tmp-*"))
	return append(out, tmp...)
}
