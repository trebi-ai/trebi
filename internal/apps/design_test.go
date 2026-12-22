package apps

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func TestDesignKitParses(t *testing.T) {
	k := DefaultDesignKit()
	if n := len(k.Accents()); n != 13 {
		t.Fatalf("%d colors, want 13", n)
	}
	if n := len(k.Glyphs()); n < 150 {
		t.Fatalf("%d glyphs, want 150 or more", n)
	}
	for _, name := range []string{"car", "leaf", "wallet", "layout-grid"} {
		if _, ok := k.Glyph(name); !ok {
			t.Errorf("no glyph %s", name)
		}
	}
	for _, g := range k.Glyphs() {
		wellFormed(t, []byte(g.SVG))
	}
}

func TestAccentPaletteContrast(t *testing.T) {
	k := DefaultDesignKit()
	for _, a := range k.Accents() {
		for theme, c := range map[string]struct {
			colors Colors
			on     surface
		}{"light": {a.Light, k.surfaces.Light}, "dark": {a.Dark, k.surfaces.Dark}} {
			p := parseColor(c.colors.Primary)
			if r := p.contrast(parseColor(c.colors.PrimaryForeground)); r < 4.5 {
				t.Errorf("%s %s: foreground contrast %.2f", a.Name, theme, r)
			}
			for _, bg := range []string{c.on.Background, c.on.Panel} {
				if r := p.contrast(parseColor(bg)); r < 3 {
					t.Errorf("%s %s: contrast on %s is %.2f", a.Name, theme, bg, r)
				}
			}
		}
	}
}

func TestDesignColorCustom(t *testing.T) {
	for _, tc := range []struct{ color, want string }{
		{color: "#2563EB"},
		// The hue of yellow is nearer to lime than to amber.
		{color: "#ffff00", want: "#ffff00 is too light or too dark for buttons in the light theme; the nearest color is lime"},
		{color: "blue1", want: "unknown color blue1; use a color name such as blue, or #rrggbb"},
	} {
		light, dark, err := DefaultDesignKit().Color(tc.color)
		if tc.want != "" {
			if !errors.Is(err, ErrDesignColor) || err.Error() != tc.want {
				t.Errorf("%s: err = %v, want %q", tc.color, err, tc.want)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", tc.color, err)
		}
		if l, _, _ := parseColor(dark.Primary).oklch(); light.Primary != "#2563eb" || l < 0.67 {
			t.Errorf("%s: light %s, dark %s with lightness %.3f", tc.color, light.Primary, dark.Primary, l)
		}
	}
}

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

func TestDesignResolve(t *testing.T) {
	custom, err := ParseGlyph([]byte(`<svg viewBox="0 0 24 24"><path d="M2 2h20"/></svg>`))
	if err != nil {
		t.Fatal(err)
	}
	k := DefaultDesignKit()
	app := DesignSpec{Color: "teal", Icon: "wallet", ShortName: "Money", Theme: ThemeDark}
	all := func(s string) DesignSource { return DesignSource{s, s, s, s} }
	for _, tc := range []struct {
		name   string
		spec   DesignSpec
		custom Glyph
		set    DesignSetting
		want   DesignSpec
		source DesignSource
	}{
		{name: "defaults", want: DesignSpec{"indigo", "layout-grid", "Car care", ThemeAuto}, source: all("default")},
		{name: "app", spec: app, want: app, source: all("app")},
		{name: "person color", spec: app, set: DesignSetting{Color: new("red")},
			want: DesignSpec{"red", "wallet", "Money", ThemeDark}, source: DesignSource{"person", "app", "app", "app"}},
		{name: "person glyph that the kit lacks", spec: app, set: DesignSetting{Icon: new("gone")}, want: app, source: all("app")},
		{name: "file icon", spec: DesignSpec{Icon: "file:web/i.svg"}, custom: custom,
			want: DesignSpec{"indigo", "file:web/i.svg", "Car care", ThemeAuto}, source: DesignSource{"default", "app", "default", "default"}},
		{name: "file icon that does not read", spec: DesignSpec{Icon: "file:web/i.svg"},
			want: DesignSpec{"indigo", "layout-grid", "Car care", ThemeAuto}, source: all("default")},
	} {
		d := k.Resolve("Car care", tc.spec, tc.custom, tc.set)
		if got := (DesignSpec{d.Color, d.Icon, d.ShortName, d.Theme}); got != tc.want || d.Source != tc.source {
			t.Errorf("%s: %+v %+v", tc.name, got, d.Source)
		}
		if len(d.IconSVG) == 0 || len(d.IconSVG) > 4<<10 {
			t.Errorf("%s: icon SVG of %d bytes", tc.name, len(d.IconSVG))
		}
	}
}

func TestDesignShortNameDefault(t *testing.T) {
	for title, want := range map[string]string{
		"Car care":                  "Car care",
		"Appointment tracker":       "Appointment",
		"Gestão financeira da casa": "Gestão",
		"Supercalifragilistic":      "Supercalifra",
	} {
		if got := DefaultDesignKit().Resolve(title, DesignSpec{}, Glyph{}, DesignSetting{}).ShortName; got != want {
			t.Errorf("%q: %q, want %q", title, got, want)
		}
	}
}

func TestDesignHashStable(t *testing.T) {
	hash := func(s DesignSpec) string {
		return DefaultDesignKit().Resolve("Car care", s, Glyph{}, DesignSetting{}).Hash
	}
	base := DesignSpec{"blue", "car", "Car", ThemeAuto}
	if first, again := hash(base), hash(base); first != again || len(first) != 64 {
		t.Fatalf("hash is not stable: %s", hash(base))
	}
	seen := []string{hash(base)}
	for _, s := range []DesignSpec{
		{"red", "car", "Car", ThemeAuto}, {"blue", "leaf", "Car", ThemeAuto},
		{"blue", "car", "Auto", ThemeAuto}, {"blue", "car", "Car", ThemeDark},
	} {
		if h := hash(s); slices.Contains(seen, h) {
			t.Errorf("%+v: same hash", s)
		} else {
			seen = append(seen, h)
		}
	}
}

func TestTileSVGShapes(t *testing.T) {
	k := DefaultDesignKit()
	d := k.Resolve("Car", DesignSpec{Color: "blue"}, Glyph{}, DesignSetting{})
	g, _ := k.Glyph("car")
	for shape, want := range map[TileShape][]string{
		TileRounded: {`rx="112"`, `x="102.4"`, `width="307.2"`},
		TileSquare:  {`rx="0"`, `width="307.2"`},
		// The corners of a 289 square are 204.4 from the center: inside 0.4 × 512.
		TileMaskable: {`rx="0"`, `x="111.5"`, `width="289.0"`},
	} {
		out := string(k.TileSVG(d, g, shape))
		wellFormed(t, []byte(out))
		for _, part := range append(want, `viewBox="0 0 512 512"`, `fill="`+d.Light.Primary+`"`, `stroke="`+d.Light.PrimaryForeground+`"`) {
			if !strings.Contains(out, part) {
				t.Errorf("shape %d: no %s in %s", shape, part, out)
			}
		}
		if strings.Contains(out, "script") || strings.Contains(out, "href") {
			t.Errorf("shape %d: %s", shape, out)
		}
	}
}

func TestWebManifest(t *testing.T) {
	k := DefaultDesignKit()
	d := k.Resolve("Car care", DesignSpec{}, Glyph{}, DesignSetting{})
	var m struct {
		ID       string `json:"id"`
		StartURL string `json:"start_url"`
		Scope    string `json:"scope"`
		Display  string `json:"display"`
		Icons    []struct {
			Src     string `json:"src"`
			Purpose string `json:"purpose"`
		} `json:"icons"`
	}
	if err := json.Unmarshal(k.WebManifest(d, "Car care", "/apps/car/"), &m); err != nil {
		t.Fatal(err)
	}
	at, _ := url.Parse("http://x/apps/car/_trebi/manifest.webmanifest")
	for _, ref := range []string{m.StartURL, m.Scope} {
		rel, err := url.Parse(ref)
		if err != nil || ref != "../" || at.ResolveReference(rel).Path != "/apps/car/" {
			t.Errorf("start_url and scope: %q", ref)
		}
	}
	if m.ID != "/apps/car/" || m.Display != "standalone" || len(m.Icons) != 4 || m.Icons[3].Purpose != "maskable" {
		t.Fatalf("%+v", m)
	}
}

func TestDesignCSS(t *testing.T) {
	k := DefaultDesignKit()
	d := k.Resolve("Car", DesignSpec{Color: "green"}, Glyph{}, DesignSetting{})
	css := string(k.CSS(d))
	for _, c := range []Colors{d.Light, d.Dark} {
		for _, part := range []string{"--t-primary:" + c.Primary, "--t-primary-foreground:" + c.PrimaryForeground, "--t-accent-soft:" + c.Soft, "--t-chart-1:" + c.Chart1} {
			if !strings.Contains(css, part) {
				t.Errorf("no %s in %s", part, css)
			}
		}
	}
	for _, sel := range []string{`:root:root,`, `:root:root[data-theme="light"]`, `@media (prefers-color-scheme:light){:root:root:not([data-theme="dark"])`} {
		if !strings.Contains(css, sel) {
			t.Errorf("no %s in %s", sel, css)
		}
	}
}

func wellFormed(t *testing.T, raw []byte) {
	t.Helper()
	dec := xml.NewDecoder(strings.NewReader(string(raw)))
	for {
		if _, err := dec.Token(); errors.Is(err, io.EOF) {
			return
		} else if err != nil {
			t.Fatalf("not XML: %v: %s", err, raw)
		}
	}
}
