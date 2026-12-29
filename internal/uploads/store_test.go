package uploads

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/storetest"
)

// PNG is the smallest valid PNG header the type check accepts.
var PNG = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00") //nolint:gochecknoglobals // test fixture

func TestPutGetOpen(t *testing.T) {
	t.Parallel()
	s := newStore(t, 0)
	ctx := context.Background()
	u, err := s.Put(ctx, "ws1", "", bytes.NewReader(PNG))
	if err != nil {
		t.Fatal(err)
	}
	if u.MIME != "image/png" || u.Size != int64(len(PNG)) || u.SHA256 == "" {
		t.Fatalf("upload = %+v", u)
	}
	got, err := s.Get(ctx, "ws1", u.ID)
	if err != nil || got.MIME != "image/png" || got.Size != u.Size {
		t.Fatalf("get = %+v, %v", got, err)
	}
	f, _, err := s.Open(ctx, "ws1", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(f)
	_ = f.Close()
	if !bytes.Equal(b, PNG) {
		t.Fatalf("bytes = %q", b)
	}
	if _, err := s.Get(ctx, "ws2", u.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other workspace err = %v", err)
	}
}

func TestPutNames(t *testing.T) {
	t.Parallel()
	s := newStore(t, 0)
	ctx := context.Background()
	for _, c := range []struct{ name, want, ext string }{
		{"report.PDF", "report.PDF", ".pdf"},
		{"../../etc/pass wd", "pass wd", ""},
		{`C:\docs\a.docx`, "a.docx", ".docx"},
		{"a]\n[Image: x].txt", "aImage: x.txt", ".txt"},
		{"x.t/../t", "t", ""},
		{"x.sh;rm", "x.sh;rm", ""},
		{strings.Repeat("é", 150) + ".csv", strings.Repeat("é", 98) + ".csv", ".csv"},
		{"", "file", ""},
		{"..", "file", ""},
	} {
		u, err := s.Put(ctx, "ws1", c.name, strings.NewReader("hello"))
		if err != nil || u.Name != c.want || u.Kind != KindFile || u.MIME != "text/plain" {
			t.Errorf("%q = %+v, %v; want name %q", c.name, u, err, c.want)
		}
		atts, err := s.Attach(ctx, "ws1", []string{u.ID})
		if err != nil || atts[0].Path != filepath.Join(s.dir, "ws1", u.ID+c.ext) || atts[0].Name != c.want || atts[0].Size != 5 {
			t.Errorf("%q attached = %+v, %v", c.name, atts, err)
		}
		if b, err := os.ReadFile(atts[0].Path); err != nil || string(b) != "hello" {
			t.Errorf("%q bytes = %q, %v", c.name, b, err)
		}
	}
}

func TestPutRejects(t *testing.T) {
	t.Parallel()
	s := newStore(t, 64)
	ctx := context.Background()
	big := append(append([]byte{}, PNG...), make([]byte, 100)...)
	if _, err := s.Put(ctx, "ws1", "", bytes.NewReader(big)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("large err = %v", err)
	}
	entries, _ := os.ReadDir(filepath.Join(s.dir, "ws1"))
	if len(entries) != 0 {
		t.Fatalf("a rejected upload left %d files", len(entries))
	}
}

func TestPruneKeepsAttached(t *testing.T) {
	t.Parallel()
	s := newStore(t, 0)
	ctx := context.Background()
	used, err := s.Put(ctx, "ws1", "", bytes.NewReader(PNG))
	if err != nil {
		t.Fatal(err)
	}
	unused, err := s.Put(ctx, "ws1", "", bytes.NewReader(PNG))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Attach(ctx, "ws1", []string{used.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Attach(ctx, "ws2", []string{unused.ID}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("attach across workspaces err = %v", err)
	}
	if n, err := s.Prune(ctx, time.Now()); err != nil || n != 0 {
		t.Fatalf("fresh prune = %d, %v", n, err)
	}
	n, err := s.Prune(ctx, time.Now().Add(Keep+time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("prune = %d, %v", n, err)
	}
	if _, err := os.Stat(s.Path(unused)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unused file stays: %v", err)
	}
	if _, err := s.Get(ctx, "ws1", used.ID); err != nil {
		t.Fatalf("attached upload went: %v", err)
	}
}

func TestPutMedia(t *testing.T) {
	t.Parallel()
	s := newStore(t, 0)
	ctx := context.Background()
	dir := t.TempDir()
	file := func(name string, size int64) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, PNG, 0o600); err != nil {
			t.Fatal(err)
		}
		if size > 0 {
			if err := os.Truncate(p, size); err != nil {
				t.Fatal(err)
			}
		}
		return p
	}
	cases := []struct {
		in          MediaFile
		kind, state string
	}{
		{MediaFile{Name: "v.ogg", Mime: "audio/ogg; codecs=opus", Path: file("v.ogg", 0), DurationMS: 6000}, KindAudio, ""},
		{MediaFile{Name: "p.png", Mime: "image/png", Path: file("p.png", 0)}, KindImage, ""},
		{MediaFile{Name: "p.heic", Mime: "image/heic", Path: file("p.heic", 0)}, KindFile, ""},
		{MediaFile{Name: "big.mp4", Mime: "video/mp4", Path: file("big.mp4", MediaMaxFile+1)}, KindVideo, StateTooLarge},
		{MediaFile{Name: "gone.pdf", Mime: "application/pdf", State: StateMissing}, KindFile, StateMissing},
	}
	files := make([]MediaFile, len(cases))
	for i, c := range cases {
		files[i] = c.in
	}
	got, err := s.PutMedia(ctx, "ws1", "evt1", files)
	if err != nil || len(got) != len(cases) {
		t.Fatalf("put = %+v, %v", got, err)
	}
	for i, c := range cases {
		m := got[i]
		if m.Kind != c.kind || m.State != c.state || m.Name != c.in.Name || m.DurationMS != c.in.DurationMS {
			t.Errorf("%s = %+v, want kind %s state %q", c.in.Name, m, c.kind, c.state)
		}
		f, _, err := s.OpenMedia(ctx, "evt1", m.ID)
		if c.state != "" {
			if !errors.Is(err, ErrNotFound) {
				t.Errorf("%s open err = %v", c.in.Name, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s open: %v", c.in.Name, err)
		}
		_ = f.Close()
	}
	again, err := s.PutMedia(ctx, "ws1", "evt1", files)
	if err != nil || len(again) != len(got) || again[0].ID != got[0].ID || again[4].ID != got[4].ID {
		t.Fatalf("second put = %+v, %v", again, err)
	}
	stored, err := s.MediaOf(ctx, "evt1", "evt2")
	if err != nil || len(stored) != 1 || len(stored["evt1"]) != len(cases) || stored["evt1"][0] != got[0] {
		t.Fatalf("media of = %+v, %v", stored, err)
	}
	if _, _, err := s.OpenMedia(ctx, "evt2", got[0].ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other event err = %v", err)
	}
	if _, err := s.Get(ctx, "ws1", got[1].ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get of an item err = %v", err)
	}
	if _, err := s.Attach(ctx, "ws1", []string{got[1].ID}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("attach of an item err = %v", err)
	}

	ended, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.PutMedia(ended, "ws1", "evt3", files[:1]); err == nil {
		t.Fatal("put with an ended context wrote rows")
	}
}

func TestPruneMedia(t *testing.T) {
	t.Parallel()
	s := newStore(t, 0)
	ctx := context.Background()
	src := filepath.Join(t.TempDir(), "a.ogg")
	if err := os.WriteFile(src, PNG, 0o600); err != nil {
		t.Fatal(err)
	}
	put := func(event string) Media {
		m, err := s.PutMedia(ctx, "ws1", event, []MediaFile{{Name: "a.ogg", Mime: "audio/ogg", Path: src}})
		if err != nil {
			t.Fatal(err)
		}
		return m[0]
	}
	message := func(event string) {
		if _, err := s.st.DB().Exec(`INSERT INTO conversation_messages (id, conversation_id, role, text, idempotency_key, created_at)
			VALUES (?,?,?,?,?,?)`, "msg-"+event, "c1", "user", "", event, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	old, kept := put("old"), put("kept")
	message("kept")
	person, err := s.Put(ctx, "ws1", "", bytes.NewReader(PNG))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Attach(ctx, "ws1", []string{person.ID}); err != nil {
		t.Fatal(err)
	}

	if n, err := s.Prune(ctx, time.Now()); err != nil || n != 0 {
		t.Fatalf("fresh prune = %d, %v", n, err)
	}
	if n, err := s.Prune(ctx, time.Now().Add(Keep+time.Hour)); err != nil || n != 1 {
		t.Fatalf("prune = %d, %v", n, err)
	}
	left, err := s.MediaOf(ctx, "old", "kept")
	if err != nil || len(left["old"]) != 0 || len(left["kept"]) != 1 {
		t.Fatalf("after prune = %+v, %v", left, err)
	}
	if _, err := os.Stat(filepath.Join(s.dir, "ws1", old.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("file of a removed item stays: %v", err)
	}

	// A stop in the middle of a copy leaves a file with no row.
	lost, recent := filepath.Join(s.dir, "ws1", IDPrefix+"lost"), filepath.Join(s.dir, "ws1", IDPrefix+"new")
	for _, p := range []string{lost, recent} {
		if err := os.WriteFile(p, PNG, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-2 * time.Hour)
	for _, p := range []string{lost, s.Path(person), filepath.Join(s.dir, "ws1", kept.ID)} {
		if err := os.Chtimes(p, past, past); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]bool{lost: false, recent: true, s.Path(person): true, filepath.Join(s.dir, "ws1", kept.ID): true} {
		if _, err := os.Stat(p); (err == nil) != want {
			t.Errorf("sweep: %s there = %v, want %v", filepath.Base(p), err == nil, want)
		}
	}

	// Above the total limit, the oldest item goes.
	next := put("next")
	message("next")
	if _, err := s.st.DB().Exec(`UPDATE uploads SET size = ? WHERE event_id != ''`, MediaMaxTotal*3/4); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Prune(ctx, time.Now()); err != nil || n != 1 {
		t.Fatalf("prune over the limit = %d, %v", n, err)
	}
	left, err = s.MediaOf(ctx, "kept", "next")
	if err != nil || left["kept"][0].State != StateRemoved || left["next"][0].State != "" {
		t.Fatalf("over the limit = %+v, %v", left, err)
	}
	if _, _, err := s.OpenMedia(ctx, "kept", kept.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("removed item opens: %v", err)
	}
	f, _, err := s.OpenMedia(ctx, "next", next.ID)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if _, _, err := s.Open(ctx, "ws1", person.ID); err != nil {
		t.Fatalf("image of a person went: %v", err)
	}
}

func TestInline(t *testing.T) {
	t.Parallel()
	a := Attachments{{ID: "upl_1", MIME: "image/png", Path: "/h/uploads/ws/upl_1.png"}}
	mixed := Attachments{a[0], {ID: "upl_2", Name: "q3.pdf", MIME: "application/pdf", Path: "/h/upl_2.pdf"}, {ID: "upl_3", MIME: "image/png", Path: "/h/upl_3.png", Size: 11 << 20}}
	if w := mixed.Wire(); len(w) != 1 || w[0].Path != a[0].Path {
		t.Fatalf("wire = %+v", w)
	}
	if got := mixed.Files().Inline("look"); got != "look\n[File: q3.pdf, /h/upl_2.pdf]\n[Image: /h/upl_3.png]" {
		t.Fatalf("inline of the files = %q", got)
	}
	if got := a.Inline("look\n"); got != "look\n[Image: /h/uploads/ws/upl_1.png]" {
		t.Fatalf("inline = %q", got)
	}
	if got := a.Inline(""); got != "[Image: /h/uploads/ws/upl_1.png]" {
		t.Fatalf("inline without text = %q", got)
	}
	if got := Attachments(nil).Inline("x"); got != "x" {
		t.Fatalf("no images = %q", got)
	}
}

func newStore(t *testing.T, maxBytes int64) *Store {
	t.Helper()
	dir := t.TempDir()
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return NewStore(st, filepath.Join(dir, "uploads"), maxBytes)
}
