package format_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/backup/format"
)

func TestKeyText(t *testing.T) {
	k := format.Key{0x08, 0x42, 0x10, 0x84, 0x21, 0xff}
	text := k.Reveal() // starts with ones and ends with zeros
	if len(text) != 39 || !strings.HasPrefix(text, "1111-1111-") || !strings.HasSuffix(text, "-0000") {
		t.Fatalf("the text has another shape: %q", text)
	}
	for name, in := range map[string]string{
		"same":        text,
		"small":       strings.ToLower(text),
		"no dashes":   strings.ReplaceAll(text, "-", ""),
		"spaces":      " " + strings.ReplaceAll(text, "-", "  ") + "\n",
		"I and L":     strings.Replace(strings.Replace(text, "1", "I", 1), "1", "l", 1),
		"O for zeros": strings.ReplaceAll(text, "0", "O"),
	} {
		if got, err := format.ParseKey(in); err != nil || got != k {
			t.Errorf("%s: err %v, same key %v", name, err, got == k)
		}
	}
	for _, in := range []string{"", text[1:], text + "0", strings.Replace(text, "1", "U", 1), strings.Replace(text, "1", "é", 1)} {
		if _, err := format.ParseKey(in); !errors.Is(err, format.ErrBadKey) {
			t.Errorf("%q: %v, want ErrBadKey", in, err)
		}
	}
	if n := len(k.Check()); n != 32 {
		t.Errorf("the check value has %d characters", n)
	}
}

func TestKeyNeverPrints(t *testing.T) {
	k, _ := newCodec(t)
	var out bytes.Buffer
	slog.New(slog.NewTextHandler(&out, nil)).Info("x", "key", k, "ptr", &k, "in", struct{ K format.Key }{k})
	slog.New(slog.NewJSONHandler(&out, nil)).Info("x", "key", k, "in", struct{ K format.Key }{k})
	j, err := json.Marshal(map[string]any{"key": k, "ptr": &k})
	if err != nil {
		t.Fatal(err)
	}
	out.Write(j)
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
		fmt.Fprintf(&out, verb+" "+verb+"\n", k, &k)
	}
	for _, bad := range []string{k.Reveal(), strings.ReplaceAll(k.Reveal(), "-", ""), fmt.Sprintf("%x", k[:]), strings.Trim(fmt.Sprint([20]byte(k)), "[]")} {
		if strings.Contains(out.String(), bad) {
			t.Fatal("the output holds the key")
		}
	}
}

func TestPieceOpenRefusesChange(t *testing.T) {
	_, c := newCodec(t)
	_, other := newCodec(t)
	plain := []byte("the text of a piece")
	id := c.ID(plain)
	body, err := c.Seal(id, plain)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := c.Open(id, body); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("%q %v", got, err)
	}
	changed := slices.Clone(body)
	changed[len(changed)/2] ^= 1
	wrong := c.ID([]byte("another text"))
	lying, err := c.Seal(wrong, plain) // the lock is good, but the bytes do not give the id
	if err != nil {
		t.Fatal(err)
	}
	for name, open := range map[string]func() ([]byte, error){
		"one byte":   func() ([]byte, error) { return c.Open(id, changed) },
		"wrong id":   func() ([]byte, error) { return c.Open(wrong, body) },
		"lying id":   func() ([]byte, error) { return c.Open(wrong, lying) },
		"wrong key":  func() ([]byte, error) { return other.Open(id, body) },
		"short body": func() ([]byte, error) { return c.Open(id, body[:10]) },
	} {
		if _, err := open(); !errors.Is(err, format.ErrBadPiece) {
			t.Errorf("%s: %v, want ErrBadPiece", name, err)
		}
	}
}

func TestCutIsStable(t *testing.T) {
	_, c := newCodec(t)
	cut := func(b []byte) (ids []format.PieceID) {
		var joined []byte
		if err := c.Cut(bytes.NewReader(b), func(p []byte) error {
			if len(p) > 4<<20 || (len(p) < 256<<10 && len(joined)+len(p) != len(b)) {
				t.Fatalf("a piece has %d bytes", len(p))
			}
			ids = append(ids, c.ID(p))
			joined = append(joined, p...)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(joined, b) {
			t.Fatal("the pieces do not give the stream again")
		}
		return ids
	}
	data := randomBytes(1, 64<<20)
	before := cut(data)
	after := cut(append([]byte("an insert at the start"), data...))
	if len(before) < 32 || len(before) > 128 {
		t.Errorf("64 MiB gives %d pieces, want about 64", len(before))
	}
	changed := 0
	for _, id := range after {
		if !slices.Contains(before, id) {
			changed++
		}
	}
	if changed == 0 || changed > 3 {
		t.Fatalf("%d of %d pieces changed", changed, len(after))
	}
	if ids := cut(nil); len(ids) != 0 {
		t.Fatalf("an empty stream gives %d pieces", len(ids))
	}
}

func TestPackDirectory(t *testing.T) {
	_, c := newCodec(t)
	p := c.NewPack()
	plains := map[format.PieceID][]byte{}
	for i := range 5 {
		plain := randomBytes(uint64(i), 1000+i)
		id := c.ID(plain)
		body, err := c.Seal(id, plain)
		if err != nil {
			t.Fatal(err)
		}
		plains[id] = plain
		p.Add(id, body, len(plain))
	}
	id, data, err := p.Close()
	if err != nil {
		t.Fatal(err)
	}
	if id != format.PackID(data) || len(id) != 64 {
		t.Fatalf("the id %s is not of the bytes", id)
	}
	refs, err := c.Directory(bytes.NewReader(data), int64(len(data)))
	if err != nil || !slices.Equal(refs, p.Refs()) || len(refs) != 5 {
		t.Fatalf("%v %v", refs, err)
	}
	for _, r := range refs {
		got, err := c.Open(r.ID, data[r.Off:r.Off+r.Len])
		if err != nil || !bytes.Equal(got, plains[r.ID]) || r.Raw != len(got) {
			t.Fatalf("%s: %v", r.ID, err)
		}
	}
	bad := slices.Clone(data)
	bad[len(bad)-20] ^= 1
	for name, b := range map[string][]byte{"changed": bad, "short": data[:len(data)-1], "empty": nil} {
		if _, err := c.Directory(bytes.NewReader(b), int64(len(b))); !errors.Is(err, format.ErrBadPack) {
			t.Errorf("%s: %v, want ErrBadPack", name, err)
		}
	}
}

func TestFile(t *testing.T) {
	k, c := newCodec(t)
	other, _ := newCodec(t)
	var file bytes.Buffer
	w, err := format.NewFileWriter(&file, k)
	if err != nil {
		t.Fatal(err)
	}
	var ids []format.PieceID
	for _, text := range []string{"one", "two", "root"} {
		p := c.NewPack()
		id := c.ID([]byte(text))
		body, err := c.Seal(id, []byte(text))
		if err != nil {
			t.Fatal(err)
		}
		p.Add(id, body, len(text))
		_, data, err := p.Close()
		if err != nil {
			t.Fatal(err)
		}
		if err := w.Pack(data); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := w.Close(ids[2]); err != nil {
		t.Fatal(err)
	}
	r, err := format.OpenFile(bytes.NewReader(file.Bytes()), int64(file.Len()), k)
	if err != nil {
		t.Fatal(err)
	}
	if r.Root() != ids[2] {
		t.Fatal("another root")
	}
	if b, err := r.Piece(ids[1]); err != nil || string(b) != "two" {
		t.Fatalf("%q %v", b, err)
	}
	if _, err := r.Piece(c.ID([]byte("three"))); !errors.Is(err, format.ErrBadPiece) {
		t.Fatalf("a piece that is not there: %v", err)
	}
	open := func(b []byte, k format.Key) error {
		_, err := format.OpenFile(bytes.NewReader(b), int64(len(b)), k)
		return err
	}
	if err := open(file.Bytes(), other); !errors.Is(err, format.ErrOtherKey) {
		t.Errorf("another key: %v", err)
	}
	if err := open(file.Bytes()[:file.Len()-40], k); !errors.Is(err, format.ErrNotBackup) {
		t.Errorf("a cut file: %v", err)
	}
	if err := open([]byte("a text"), k); !errors.Is(err, format.ErrNotBackup) {
		t.Errorf("a text: %v", err)
	}
}

func newCodec(t *testing.T) (format.Key, *format.Codec) {
	t.Helper()
	k, err := format.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	c, err := format.NewCodec(k)
	if err != nil {
		t.Fatal(err)
	}
	return k, c
}

func randomBytes(seed uint64, n int) []byte {
	r := rand.New(rand.NewPCG(seed, 1))
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}
