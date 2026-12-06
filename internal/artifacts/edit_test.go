package artifacts

import (
	"context"
	"errors"
	"io"
	"testing"
)

func TestEdit(t *testing.T) {
	t.Parallel()
	const js = "const a = 1;\nconst b = 2;\nconst b2 = 2;\n"
	cases := []struct {
		name    string
		opts    EditOpts
		field   string // field of the InvalidError
		wantErr error
		stale   *StaleError
		want    string // the new content of the file
	}{
		{name: "one edit saves", opts: EditOpts{Path: "app.js", Edits: []TextEdit{{Old: "a = 1", New: "a = 9"}}},
			want: "const a = 9;\nconst b = 2;\nconst b2 = 2;\n"},
		{name: "the entry is the default path", opts: EditOpts{Edits: []TextEdit{{Old: "<p>1</p>", New: "<p>2</p>"}}}},
		{name: "edits apply in order", opts: EditOpts{Path: "app.js", Edits: []TextEdit{{Old: "a = 1", New: "a = 5"}, {Old: "a = 5", New: "a = 6"}}},
			want: "const a = 6;\nconst b = 2;\nconst b2 = 2;\n"},
		{name: "a missing old text", opts: EditOpts{Path: "app.js", Edits: []TextEdit{{Old: "zzz", New: "y"}}}, field: "edits[0].old"},
		{name: "an old text that occurs twice", opts: EditOpts{Path: "app.js", Edits: []TextEdit{{Old: "= 2", New: "= 3"}}}, field: "edits[0].old"},
		{name: "an empty old text", opts: EditOpts{Path: "app.js", Edits: []TextEdit{{Old: "", New: "x"}}}, field: "edits[0].old"},
		{name: "a bad edit stops the save", opts: EditOpts{Path: "app.js",
			Edits: []TextEdit{{Old: "a = 1", New: "a = 9"}, {Old: "b = 2", New: "b = 8"}, {Old: "nope", New: "x"}}}, field: "edits[2].old"},
		{name: "a binary file", opts: EditOpts{Path: "logo.bin", Edits: []TextEdit{{Old: "a", New: "b"}}}, field: "path"},
		{name: "an unknown path", opts: EditOpts{Path: "nope.js", Edits: []TextEdit{{Old: "a", New: "b"}}}, wantErr: ErrNotFound},
		{name: "no edits", opts: EditOpts{Path: "app.js"}, field: "edits"},
		{name: "an old base", opts: EditOpts{Base: 2, Path: "app.js", Edits: []TextEdit{{Old: "a = 1", New: "a = 9"}}}, stale: &StaleError{Latest: 1}},
		{name: "an old revision", opts: EditOpts{Path: "app.js", Edits: []TextEdit{{Old: "a = 1", New: "a = 9"}}, BaseRev: new(int)},
			stale: &StaleError{Latest: 1, Rev: 1}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newTestService(t, nil, nil)
			first, err := putFiles(t, s, PutOpts{Files: []FileInput{{Path: "index.html", Data: []byte("<p>1</p>")},
				{Path: "app.js", Data: []byte(js)}, {Path: "logo.bin", Data: []byte("\x00\x01\x02")}}})
			if err != nil {
				t.Fatal(err)
			}
			o := c.opts
			o.Workspace, o.ArtifactID = "ws1", first.ArtifactID
			if o.Base == 0 {
				o.Base = 1
			}
			o.Origin = Origin{Kind: OriginUser, OwnerKind: OwnerAssistant}
			v, err := s.Edit(context.Background(), o)
			switch {
			case c.field != "":
				var ie *InvalidError
				if !errors.As(err, &ie) || ie.Fields[0].Field != c.field {
					t.Fatalf("want invalid %s, got %v", c.field, err)
				}
				assertUnchanged(t, s, first, js)
			case c.wantErr != nil:
				if !errors.Is(err, c.wantErr) {
					t.Fatalf("want %v, got %v", c.wantErr, err)
				}
			case c.stale != nil:
				var se *StaleError
				if !errors.As(err, &se) || *se != *c.stale {
					t.Fatalf("want stale %+v, got %v", c.stale, err)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
				if v.N != 1 || v.Rev != 2 {
					t.Fatalf("version %d rev %d", v.N, v.Rev)
				}
				if c.want != "" {
					if got := readFile(t, s, first.ArtifactID, v.N, "app.js"); got != c.want {
						t.Fatalf("app.js = %q", got)
					}
				}
				if got := readFile(t, s, first.ArtifactID, v.N, "logo.bin"); got != "\x00\x01\x02" {
					t.Fatalf("an untouched file changed: %q", got)
				}
			}
		})
	}
}

func TestEditWrongWorkspace(t *testing.T) {
	t.Parallel()
	s := newTestService(t, nil, nil)
	first, err := putFiles(t, s, PutOpts{Files: fset("index.html", "<p>1</p>")})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Edit(context.Background(), EditOpts{Workspace: "other", ArtifactID: first.ArtifactID, Base: 1,
		Edits: []TextEdit{{Old: "1", New: "2"}}})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}

// assertUnchanged checks that a failed edit left the version as it was.
func assertUnchanged(t *testing.T, s *Service, first Version, js string) {
	t.Helper()
	v, err := s.Version(context.Background(), first.ArtifactID, 1)
	if err != nil || v.Rev != first.Rev {
		t.Fatalf("rev %d after a failed edit: %v", v.Rev, err)
	}
	if got := readFile(t, s, first.ArtifactID, 1, "app.js"); got != js {
		t.Fatalf("app.js = %q", got)
	}
}

func readFile(t *testing.T, s *Service, id string, n int, p string) string {
	t.Helper()
	rc, _, err := s.OpenFile(context.Background(), id, n, p)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
