package artifacts

import (
	"errors"
	"testing"

	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi/internal/schedule"
)

func TestFileMIME(t *testing.T) {
	t.Parallel()
	cases := []struct {
		path, head, want string
	}{
		{"app.js", "", "text/javascript"},
		{"app.mjs", "", "text/javascript"},
		{"App.JS", "", "text/javascript"},
		{"s.css", "", "text/css"},
		{"m.wasm", "", "application/wasm"},
		{"f.woff2", "", "font/woff2"},
		{"d.json", "", "application/json"},
		{"logo.svg", "", "image/svg+xml"},
		{"index.html", "", "text/html; charset=utf-8"},
		{"c.tsx", "", "text/plain; charset=utf-8"},
		{"part.step", "ISO-10303-21;", stepMIME},
		{"PART.STP", "ISO-10303-21;", stepMIME},
		{"blob", "\x00\x01\x02", "application/octet-stream"},
		{"pic", "\x89PNG\r\n\x1a\n", "image/png"},
	}
	for _, c := range cases {
		if got := fileMIME(c.path, []byte(c.head)); got != c.want {
			t.Errorf("%s: %q, want %q", c.path, got, c.want)
		}
	}
}

func TestManifestElementsMajor(t *testing.T) {
	t.Parallel()
	put := func(s *Service, elements string) error {
		m := `{"type":"app","entry":"index.html","elements":"` + elements + `"}`
		_, err := putFiles(t, s, PutOpts{Files: []FileInput{{Path: "index.html", Data: []byte("<p>1</p>")}, {Path: "trebi.json", Data: []byte(m)}}})
		return err
	}
	s := newTestService(t, nil, nil).WithElements(testLibrary(t, nil))
	if err := put(s, "1"); err != nil {
		t.Fatalf("major 1: %v", err)
	}
	var ie *InvalidError
	err := put(s, "9")
	if !errors.As(err, &ie) || len(ie.Fields) != 1 || ie.Fields[0].Field != "manifest.elements" ||
		ie.Fields[0].Message != "Trebi has no elements version 9" {
		t.Fatalf("major 9: %v", err)
	}
	// With no library wired, the check is off.
	if err := put(newTestService(t, nil, nil), "9"); err != nil {
		t.Fatalf("no library: %v", err)
	}
}

// TestRefreshSpecParity checks that core.ParseRefresh and schedule.ParseSpec
// agree on each refresh schedule.
func TestRefreshSpecParity(t *testing.T) {
	t.Parallel()
	for _, spec := range []string{"", "@every 1h", "@every 30s", "@every nope", "0 9 * * 1-5", "0 0 31 2 *", "bad spec", "* * * *"} {
		if err := core.ParseRefresh(spec); (err == nil) != (schedule.ParseSpec(spec) == nil) {
			t.Errorf("%q: core %v, schedule %v", spec, err, schedule.ParseSpec(spec))
		}
	}
}
