package apps

import (
	"errors"
	"strings"
	"testing"
)

func TestParseGlyph(t *testing.T) {
	wrap := func(body string) string {
		return `<svg xmlns="` + svgSpace + `" viewBox="0 0 24 24">` + body + `</svg>`
	}
	for _, tc := range []struct{ name, in, want, err string }{
		{name: "lucide", in: wrap(`<path d="M1 2h3"/><circle cx="12" cy="12" r="3"></circle>`), want: `<path d="M1 2h3"/><circle cx="12" cy="12" r="3"/>`},
		{name: "drops the rest", in: wrap(`<script>alert(1)</script><g transform="scale(1)" onload="x()"><rect width="2" height="2" style="fill:red" onclick="x()"><animate/></rect></g>` +
			`<image href="http://x/y.png"/><text>hi</text><use href="#a"/><a href="x"><path d="M0 0"/></a>words`),
			want: `<g transform="scale(1)"><rect width="2" height="2"/></g>`},
		{name: "escapes values", in: wrap(`<path d="&quot;&gt;&lt;script"/>`), want: `<path d="&#34;&gt;&lt;script"/>`},
		{name: "viewBox", in: `<svg viewBox="0 0 100 100"><path d="M0 0"/></svg>`, err: "the SVG must use viewBox 0 0 24 24"},
		{name: "size", in: wrap(`<path d="` + strings.Repeat("h1", 4608) + `"/>`), err: "the SVG is larger than 8 KiB"},
		{name: "text only", in: wrap(`<g><text>hi</text></g>`), err: "the SVG has no shape that Trebi can draw"},
		{name: "not XML", in: `<svg viewBox="0 0 24 24"><path>`, err: "the SVG is not valid XML"},
	} {
		g, err := ParseGlyph([]byte(tc.in))
		if tc.err != "" {
			if !errors.Is(err, ErrDesignIcon) || err.Error() != tc.err {
				t.Errorf("%s: err = %v, want %q", tc.name, err, tc.err)
			}
			continue
		}
		if err != nil || g.markup("#000000") != tc.want {
			t.Errorf("%s: %v %s", tc.name, err, g.markup("#000000"))
		}
	}
}
