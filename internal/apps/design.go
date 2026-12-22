package apps

// The look of an app: the kit (palette and icon set), the check, the merge
// with the setting of a person, and the drawing. The kit comes from the
// contract of trebi-artifacts ("App descriptions", "App look files").

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"math"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"

	core "github.com/trebi-ai/trebi-artifacts"
	"github.com/trebi-ai/trebi-artifacts/contract"
)

var (
	ErrDesignColor = errors.New("apps: bad design color")
	ErrDesignIcon  = errors.New("apps: bad design icon")
)

// DesignSpec is the design block of an app description. An empty field takes
// the default.
type DesignSpec struct {
	Color     string `json:"color,omitempty"`
	Icon      string `json:"icon,omitempty"`
	ShortName string `json:"short_name,omitempty"`
	Theme     Theme  `json:"theme,omitempty"`
}

// Theme is the theme that an app prefers.
type Theme string

const (
	ThemeAuto  Theme = "auto"
	ThemeLight Theme = "light"
	ThemeDark  Theme = "dark"
)

// DesignSetting is the look that a person sets. A nil field is not set.
type DesignSetting struct {
	Color     *string `json:"color,omitempty"`
	Icon      *string `json:"icon,omitempty"`
	ShortName *string `json:"short_name,omitempty"`
	Theme     *Theme  `json:"theme,omitempty"`
	UpdatedBy string  `json:"updated_by,omitempty"`
	// Revision is 0 when there is no setting.
	Revision  int64     `json:"revision"`
	UpdatedAt time.Time `json:"updated_at,omitzero"`
}

// DesignPatch changes a DesignSetting. A nil field stays, and an empty string
// clears the field. A Revision other than 0 must be the current one.
type DesignPatch struct {
	Color     *string `json:"color,omitempty"`
	Icon      *string `json:"icon,omitempty"`
	ShortName *string `json:"short_name,omitempty"`
	Theme     *Theme  `json:"theme,omitempty"`
	Revision  int64   `json:"revision,omitempty"`
}

// DesignOptions is what a person can pick from.
type DesignOptions struct {
	Colors  []AccentInfo `json:"colors"`
	Icons   []GlyphInfo  `json:"icons"`
	Version string       `json:"version"`
}

// Design is the look of an app that shows.
type Design struct {
	Color     string       `json:"color"`
	Icon      string       `json:"icon"`
	ShortName string       `json:"short_name"`
	Theme     Theme        `json:"theme"`
	Source    DesignSource `json:"source"`
	Light     Colors       `json:"light"`
	Dark      Colors       `json:"dark"`
	IconSVG   string       `json:"icon_svg"`
	// Hash changes when a file that Trebi draws from the look changes.
	Hash string `json:"hash"`
	// Revision is that of the setting of a person, for a DesignPatch. It is 0 with no setting.
	Revision int64 `json:"revision"`
}

// DesignSource says where each field of a Design comes from: default, app, or person.
type DesignSource struct {
	Color     string `json:"color"`
	Icon      string `json:"icon"`
	ShortName string `json:"short_name"`
	Theme     string `json:"theme"`
}

// Colors are the colors of one theme, in hex.
type Colors struct {
	Primary           string `json:"primary"`
	PrimaryForeground string `json:"primary_foreground"`
	Soft              string `json:"soft"`
	Chart1            string `json:"chart_1"`
}

// AccentInfo is one color of the palette.
type AccentInfo struct {
	Name  string `json:"name"`
	Label string `json:"label"`
	Light Colors `json:"light"`
	Dark  Colors `json:"dark"`
}

// GlyphInfo is one icon of the icon set.
type GlyphInfo struct {
	Name  string   `json:"name"`
	Label string   `json:"label"`
	Tags  []string `json:"tags"`
	SVG   string   `json:"svg"`
}

// Glyph is the shapes of an icon on a 24×24 grid.
type Glyph struct{ nodes []glyphNode }

// glyphNode is a shape, the start of a group ("g"), or its end ("/g").
type glyphNode struct {
	kind  string
	attrs [][2]string
}

// TileShape is the outline of an icon tile.
type TileShape int

const (
	TileRounded  TileShape = iota // for icon.svg and the tab
	TileSquare                    // for apple-touch-icon
	TileMaskable                  // for the Android adaptive icon
)

// DesignKit is the palette and the icon set.
type DesignKit struct {
	glyphs   map[string]Glyph
	names    []GlyphInfo
	accents  []AccentInfo
	accent   string // the default color
	surfaces surfaces
	version  string
}

type surfaces struct {
	Light surface `json:"light"`
	Dark  surface `json:"dark"`
}

type surface struct {
	Background string `json:"background"`
	Panel      string `json:"panel"`
}

// designError has a message for the author of the app, and unwraps to
// ErrDesignColor or ErrDesignIcon.
type designError struct {
	kind error
	msg  string
}

const (
	defaultGlyph  = "layout-grid"
	maxShortRunes = 12
	maxGlyphBytes = 8 << 10
	glyphFile     = "file:"
	svgSpace      = "http://www.w3.org/2000/svg"
	// The lowest OKLCH lightness of a dark primary. It is a little above
	// 0.67, so that the rounding to 8 bits does not go below.
	darkLightness = 0.672
	tileSize      = 512
)

const (
	sourceDefault = "default"
	sourceApp     = "app"
	sourcePerson  = "person"
)

var hexColorRE = regexp.MustCompile(`^#[0-9a-f]{6}$`)

// DefaultDesignKit is the kit of the embedded contract. The files are part of
// the binary and a test reads them, so a parse error panics.
var DefaultDesignKit = sync.OnceValue(func() *DesignKit { //nolint:gochecknoglobals // the parsed embedded kit, never mutated
	k, err := NewDesignKit(contract.FS())
	if err != nil {
		panic(err)
	}
	return k
})

// NewDesignKit reads app-design/icons.json and app-design/accents.json of fsys.
func NewDesignKit(fsys fs.FS) (*DesignKit, error) {
	var icons struct {
		Version string `json:"version"`
		Glyphs  []struct {
			Name  string               `json:"name"`
			Label string               `json:"label"`
			Tags  []string             `json:"tags"`
			Nodes [][2]json.RawMessage `json:"nodes"`
		} `json:"glyphs"`
	}
	var accents struct {
		Default  string       `json:"default"`
		Surfaces surfaces     `json:"surfaces"`
		Names    []AccentInfo `json:"names"`
	}
	for name, v := range map[string]any{"app-design/icons.json": &icons, "app-design/accents.json": &accents} {
		raw, err := fs.ReadFile(fsys, name)
		if err == nil {
			err = json.Unmarshal(raw, v)
		}
		if err != nil {
			return nil, fmt.Errorf("apps: %s: %w", name, err)
		}
	}
	k := &DesignKit{glyphs: map[string]Glyph{}, accents: accents.Names, accent: accents.Default, surfaces: accents.Surfaces, version: icons.Version}
	seen := map[string]bool{}
	for _, a := range accents.Names {
		if seen[a.Name] {
			return nil, fmt.Errorf("apps: color %q shows two times", a.Name)
		}
		seen[a.Name] = true
	}
	for _, in := range icons.Glyphs {
		if _, ok := k.glyphs[in.Name]; ok {
			return nil, fmt.Errorf("apps: icon %q shows two times", in.Name)
		}
		var g Glyph
		for _, node := range in.Nodes {
			var kind string
			var attrs map[string]string
			if err := errors.Join(json.Unmarshal(node[0], &kind), json.Unmarshal(node[1], &attrs)); err != nil {
				return nil, fmt.Errorf("apps: icon %q: %w", in.Name, err)
			}
			if !isShape(kind) {
				return nil, fmt.Errorf("apps: icon %q: unknown node %q", in.Name, kind)
			}
			n := glyphNode{kind: kind}
			for _, key := range slices.Sorted(maps.Keys(attrs)) {
				// A dot of the set is filled. Its color is the color of the lines.
				if isGeometry(key) || (key == "fill" && attrs[key] == "currentColor") {
					n.attrs = append(n.attrs, [2]string{key, attrs[key]})
				}
			}
			g.nodes = append(g.nodes, n)
		}
		k.glyphs[in.Name] = g
		k.names = append(k.names, GlyphInfo{Name: in.Name, Label: in.Label, Tags: in.Tags,
			SVG: `<svg xmlns="` + svgSpace + `" viewBox="0 0 24 24"` + strokeAttrs("currentColor") + `>` + g.markup("currentColor") + `</svg>`})
	}
	return k, nil
}

// ParseGlyph reads the SVG file of a custom icon. It keeps only the shapes
// and their geometry.
func ParseGlyph(raw []byte) (Glyph, error) {
	bad := func(msg string) (Glyph, error) { return Glyph{}, designError{ErrDesignIcon, msg} }
	const notXML = "the SVG is not valid XML"
	if len(raw) > maxGlyphBytes {
		return bad("the SVG is larger than 8 KiB")
	}
	dec := xml.NewDecoder(bytes.NewReader(raw))
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return bad("the SVG must use viewBox 0 0 24 24")
		}
		if err != nil {
			return bad(notXML)
		}
		root, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		if !inSVG(root.Name) || root.Name.Local != "svg" || !grid24(root.Attr) {
			return bad("the SVG must use viewBox 0 0 24 24")
		}
		var g Glyph
		if err := g.read(dec); err != nil {
			return bad(notXML)
		}
		if !slices.ContainsFunc(g.nodes, func(n glyphNode) bool { return isShape(n.kind) }) {
			return bad("the SVG has no shape that Trebi can draw")
		}
		return g, nil
	}
}

// read adds the children of the open element, up to its end.
func (g *Glyph) read(dec *xml.Decoder) error {
	for {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.EndElement:
			return nil
		case xml.StartElement:
			group := t.Name.Local == "g"
			if !inSVG(t.Name) || (!group && !isShape(t.Name.Local)) {
				if err := dec.Skip(); err != nil {
					return err
				}
				continue
			}
			n := glyphNode{kind: t.Name.Local}
			for _, a := range t.Attr {
				if a.Name.Space == "" && isGeometry(a.Name.Local) {
					n.attrs = append(n.attrs, [2]string{a.Name.Local, a.Value})
				}
			}
			g.nodes = append(g.nodes, n)
			if !group {
				// A shape holds no other shape.
				if err := dec.Skip(); err != nil {
					return err
				}
				continue
			}
			if err := g.read(dec); err != nil {
				return err
			}
			g.nodes = append(g.nodes, glyphNode{kind: "/g"})
		}
	}
}

// Glyphs lists the icons of the set.
func (k *DesignKit) Glyphs() []GlyphInfo { return slices.Clone(k.names) }

// Glyph gives an icon of the set.
func (k *DesignKit) Glyph(name string) (Glyph, bool) {
	g, ok := k.glyphs[name]
	return g, ok
}

// Accents lists the colors of the palette.
func (k *DesignKit) Accents() []AccentInfo { return slices.Clone(k.accents) }

// Options lists the colors and the icons of the kit.
func (k *DesignKit) Options() DesignOptions {
	return DesignOptions{Colors: k.Accents(), Icons: k.Glyphs(), Version: k.version}
}

// Color gives the light and dark colors of a palette name or of a custom
// #rrggbb. A custom color must show well as a button in both themes.
func (k *DesignKit) Color(v string) (Colors, Colors, error) {
	for _, a := range k.accents {
		if a.Name == v {
			return a.Light, a.Dark, nil
		}
	}
	hexv := strings.ToLower(v)
	if !hexColorRE.MatchString(hexv) {
		return Colors{}, Colors{}, designError{ErrDesignColor, "unknown color " + v + "; use a color name such as blue, or #rrggbb"}
	}
	base := parseColor(hexv)
	dark := base
	if l, c, h := base.oklch(); l < darkLightness {
		dark = fromOKLCH(darkLightness, c, h)
	}
	form := func(theme string, primary rgb, s surface, alpha string) (Colors, error) {
		fg := rgb{1, 1, 1}
		if bg := parseColor(s.Background); primary.contrast(bg) > primary.contrast(fg) {
			fg = bg
		}
		if primary.contrast(fg) < 4.5 || primary.contrast(parseColor(s.Background)) < 3 || primary.contrast(parseColor(s.Panel)) < 3 {
			return Colors{}, designError{ErrDesignColor, fmt.Sprintf(
				"%s is too light or too dark for buttons in the %s theme; the nearest color is %s", hexv, theme, k.nearest(base))}
		}
		p := primary.hex()
		return Colors{Primary: p, PrimaryForeground: fg.hex(), Soft: p + alpha, Chart1: p}, nil
	}
	light, err := form("light", base, k.surfaces.Light, "22")
	if err != nil {
		return Colors{}, Colors{}, err
	}
	night, err := form("dark", dark, k.surfaces.Dark, "33")
	if err != nil {
		return Colors{}, Colors{}, err
	}
	return light, night, nil
}

// Resolve merges the look field by field: the setting of a person, then the
// app description, then the defaults. custom is the icon of the app when the
// icon is a file, else the zero value. A value that does not pass falls back.
func (k *DesignKit) Resolve(title string, spec DesignSpec, custom Glyph, set DesignSetting) Design {
	d := Design{Revision: set.Revision}
	d.Color, d.Source.Color = pick("color", set.Color, spec.Color, k.accent, func(v string) bool {
		_, _, err := k.Color(v)
		return err == nil
	})
	if strings.HasPrefix(d.Color, "#") {
		d.Color = strings.ToLower(d.Color)
	}
	d.Light, d.Dark, _ = k.Color(d.Color) // pick checked it
	d.Icon, d.Source.Icon = pick("icon", set.Icon, spec.Icon, defaultGlyph, func(v string) bool {
		_, ok := k.glyphFor(v, custom)
		return ok
	})
	d.ShortName, d.Source.ShortName = pick("short_name", set.ShortName, spec.ShortName, shortTitle(title), validShortName)
	theme, source := pick("theme", (*string)(set.Theme), string(spec.Theme), string(ThemeAuto), func(v string) bool { return Theme(v).valid() })
	d.Theme, d.Source.Theme = Theme(theme), source

	g, _ := k.glyphFor(d.Icon, custom) // pick checked it
	d.IconSVG = string(k.TileSVG(d, g, TileRounded))
	raw, _ := json.Marshal([]any{d.Color, d.Light, d.Dark, g.markup("#"), d.ShortName, d.Theme, k.version}) // strings only
	sum := sha256.Sum256(raw)
	d.Hash = hex.EncodeToString(sum[:])
	return d
}

// TileSVG draws the icon: the glyph in the color of the app.
func (k *DesignKit) TileSVG(d Design, g Glyph, shape TileShape) []byte {
	radius, side := 0, 0.6*tileSize
	switch shape {
	case TileRounded:
		radius = 112
	case TileMaskable:
		// The largest square inside the safe circle of radius 40 %.
		side = math.Floor(0.4 * tileSize * math.Sqrt2)
	}
	at := (tileSize - side) / 2
	return fmt.Appendf(nil, `<svg xmlns="%s" width="%d" height="%[2]d" viewBox="0 0 %[2]d %[2]d"><rect width="%[2]d" height="%[2]d" rx="%d" fill="%s"/>`+
		`<svg x="%.1f" y="%.1[5]f" width="%.1f" height="%.1[6]f" viewBox="0 0 24 24"%s>%s</svg></svg>`,
		svgSpace, tileSize, radius, d.Light.Primary, at, side, strokeAttrs(d.Light.PrimaryForeground), g.markup(d.Light.PrimaryForeground))
}

// WebManifest is the web app description of the Home Screen. base is the path
// of the app, /apps/<name>/. The other paths are relative to the file.
func (k *DesignKit) WebManifest(d Design, title, base string) []byte {
	type icon struct {
		Src     string `json:"src"`
		Sizes   string `json:"sizes"`
		Type    string `json:"type"`
		Purpose string `json:"purpose"`
	}
	png := func(f IconFile, size, purpose string) icon {
		return icon{string(f), size, "image/png", purpose}
	}
	raw, _ := json.Marshal(struct { // strings only
		ID              string `json:"id"`
		Name            string `json:"name"`
		ShortName       string `json:"short_name"`
		StartURL        string `json:"start_url"`
		Scope           string `json:"scope"`
		Display         string `json:"display"`
		ThemeColor      string `json:"theme_color"`
		BackgroundColor string `json:"background_color"`
		Icons           []icon `json:"icons"`
	}{base, title, d.ShortName, "../", "../", "standalone", d.Light.Primary, k.surfaces.Light.Background, []icon{
		png(IconApple, "180x180", "any"),
		png(Icon192, "192x192", "any"),
		png(Icon512, "512x512", "any"),
		png(IconMaskable, "512x512", "maskable"),
	}})
	return raw
}

// CSS sets the color tokens of the app. The doubled :root wins over the
// selectors of defaults.css in any load order.
func (k *DesignKit) CSS(d Design) []byte {
	tokens := func(c Colors) string {
		return fmt.Sprintf("{--t-primary:%s;--t-primary-foreground:%s;--t-accent-soft:%s;--t-chart-1:%s}",
			c.Primary, c.PrimaryForeground, c.Soft, c.Chart1)
	}
	light, dark := tokens(d.Light), tokens(d.Dark)
	return fmt.Appendf(nil, `:root:root,:root:root[data-theme="dark"]%s
:root:root[data-theme="light"]%s
@media (prefers-color-scheme:light){:root:root:not([data-theme="dark"])%s}
`, dark, light, light)
}

// check reports each bad field of a patch. A person picks an icon of the set only.
func (p DesignPatch) check(k *DesignKit) []core.FieldError {
	var spec DesignSpec
	var errs []core.FieldError
	if p.Color != nil {
		spec.Color = *p.Color
	}
	if p.ShortName != nil {
		spec.ShortName = *p.ShortName
	}
	if p.Theme != nil {
		spec.Theme = *p.Theme
	}
	if p.Icon != nil && *p.Icon != "" {
		if _, ok := k.glyphs[*p.Icon]; !ok {
			errs = append(errs, core.FieldError{Field: "icon", Message: fmt.Sprintf("unknown icon %q; pick an icon of the app icon set", *p.Icon)})
		}
	}
	return append(errs, spec.check(k)...)
}

// apply puts the fields of a checked patch on the setting.
func (s *DesignSetting) apply(p DesignPatch) {
	merge(&s.Color, p.Color)
	merge(&s.Icon, p.Icon)
	merge(&s.ShortName, p.ShortName)
	merge(&s.Theme, p.Theme)
}

func (e designError) Error() string { return e.msg }

func (e designError) Unwrap() error { return e.kind }

// check reports each bad field of the design block.
func (s DesignSpec) check(k *DesignKit) []core.FieldError {
	var errs []core.FieldError
	add := func(field, msg string) { errs = append(errs, core.FieldError{Field: field, Message: msg}) }
	if s.Color != "" {
		if _, _, err := k.Color(s.Color); err != nil {
			add("color", err.Error())
		}
	}
	if file, ok := strings.CutPrefix(s.Icon, glyphFile); ok {
		if !cleanPath(file) || !strings.HasSuffix(file, ".svg") {
			add("icon", fmt.Sprintf("%q must be file: and a clean relative path that ends in .svg", s.Icon))
		}
	} else if _, ok := k.glyphs[s.Icon]; !ok && s.Icon != "" {
		add("icon", fmt.Sprintf("unknown icon %q; use an icon name of the app icon set, or file:<path> of an SVG file", s.Icon))
	}
	if s.ShortName != "" && !validShortName(s.ShortName) {
		add("short_name", fmt.Sprintf("must be 1 to %d characters", maxShortRunes))
	}
	if s.Theme != "" && !s.Theme.valid() {
		add("theme", fmt.Sprintf("%q must be %s, %s, or %s", s.Theme, ThemeAuto, ThemeLight, ThemeDark))
	}
	return errs
}

// checkGlyphFile checks the icon file of the design block in the bundle.
func (m Manifest) checkGlyphFile(fsys fs.FS) []core.FieldError {
	file, ok := strings.CutPrefix(m.Design.Icon, glyphFile)
	if !ok {
		return nil
	}
	bad := func(msg string) []core.FieldError {
		return []core.FieldError{{Field: "manifest.design.icon", Message: msg}}
	}
	f, err := fsys.Open(file)
	if err != nil {
		return bad(fmt.Sprintf("file %s is not in the bundle", file))
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxGlyphBytes+1))
	if err != nil {
		return bad(fmt.Sprintf("file %s does not read: %v", file, err))
	}
	if _, err := ParseGlyph(raw); err != nil {
		return bad(err.Error())
	}
	return nil
}

func (t Theme) valid() bool { return t == ThemeAuto || t == ThemeLight || t == ThemeDark }

// glyphFor is the glyph of an icon value: of the set, or the custom one.
func (k *DesignKit) glyphFor(icon string, custom Glyph) (Glyph, bool) {
	if strings.HasPrefix(icon, glyphFile) {
		return custom, len(custom.nodes) > 0
	}
	return k.Glyph(icon)
}

// nearest is the palette name with the smallest OKLCH hue distance to c.
func (k *DesignKit) nearest(c rgb) string {
	_, _, hue := c.oklch()
	distance := func(a AccentInfo) float64 {
		_, _, h := parseColor(a.Light.Primary).oklch()
		d := math.Abs(h - hue)
		return min(d, 2*math.Pi-d)
	}
	return slices.MinFunc(k.accents, func(a, b AccentInfo) int { return cmp.Compare(distance(a), distance(b)) }).Name
}

// markup writes the nodes as SVG elements. color replaces currentColor.
func (g Glyph) markup(color string) string {
	var b strings.Builder
	for _, n := range g.nodes {
		if n.kind == "/g" {
			b.WriteString("</g>")
			continue
		}
		b.WriteString("<" + n.kind)
		for _, a := range n.attrs {
			v := a[1]
			if a[0] == "fill" {
				v = color
			}
			b.WriteString(" " + a[0] + `="`)
			_ = xml.EscapeText(&b, []byte(v)) // a Builder does not fail
			b.WriteString(`"`)
		}
		if n.kind == "g" {
			b.WriteString(">")
		} else {
			b.WriteString("/>")
		}
	}
	return b.String()
}

// strokeAttrs are the line rules of the icon set.
func strokeAttrs(color string) string {
	return ` fill="none" stroke="` + color + `" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"`
}

// isShape reports whether an SVG element is a shape that Trebi draws.
func isShape(name string) bool {
	switch name {
	case "path", "circle", "ellipse", "rect", "line", "polyline", "polygon":
		return true
	}
	return false
}

// isGeometry reports whether an SVG attribute sets the form of an element.
func isGeometry(name string) bool {
	switch name {
	case "d", "cx", "cy", "r", "rx", "ry", "x", "y", "x1", "y1", "x2", "y2", "width", "height", "points", "transform":
		return true
	}
	return false
}

func inSVG(name xml.Name) bool { return name.Space == "" || name.Space == svgSpace }

// grid24 reports whether the attributes set viewBox 0 0 24 24.
func grid24(attrs []xml.Attr) bool {
	for _, a := range attrs {
		if a.Name.Space == "" && a.Name.Local == "viewBox" {
			return slices.Equal(strings.Fields(strings.ReplaceAll(a.Value, ",", " ")), []string{"0", "0", "24", "24"})
		}
	}
	return false
}

// merge takes v when it is set. An empty v clears the field.
func merge[T ~string](to **T, v *T) {
	switch {
	case v == nil:
	case *v == "":
		*to = nil
	default:
		*to = v
	}
}

// pick takes the value of the person, else of the app, else the default.
func pick(field string, person *string, app, def string, ok func(string) bool) (string, string) {
	if person != nil {
		if ok(*person) {
			return *person, sourcePerson
		}
		slog.Warn("app design value does not pass", "field", field, "source", sourcePerson, "value", *person)
	}
	if app != "" {
		if ok(app) {
			return app, sourceApp
		}
		slog.Warn("app design value does not pass", "field", field, "source", sourceApp, "value", app)
	}
	return def, sourceDefault
}

func validShortName(s string) bool {
	return strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) <= maxShortRunes && !strings.ContainsFunc(s, unicode.IsControl)
}

// shortTitle is the title, or its first word when the title is too long.
func shortTitle(title string) string {
	title = strings.TrimSpace(title)
	if utf8.RuneCountInString(title) <= maxShortRunes {
		return title
	}
	r := []rune(strings.Fields(title)[0])
	return string(r[:min(len(r), maxShortRunes)])
}

// rgb is an sRGB color with channels from 0 to 1.
type rgb [3]float64

// parseColor reads #rrggbb. The caller checked the form.
func parseColor(s string) rgb {
	b, _ := hex.DecodeString(strings.TrimPrefix(s, "#"))
	var c rgb
	for i := range min(len(b), 3) {
		c[i] = float64(b[i]) / 255
	}
	return c
}

func (c rgb) hex() string {
	channel := func(v float64) int { return int(math.Round(255 * min(max(v, 0), 1))) }
	return fmt.Sprintf("#%02x%02x%02x", channel(c[0]), channel(c[1]), channel(c[2]))
}

func (c rgb) linear() rgb {
	for i, v := range c {
		if v <= 0.04045 {
			c[i] = v / 12.92
		} else {
			c[i] = math.Pow((v+0.055)/1.055, 2.4)
		}
	}
	return c
}

// contrast is the WCAG contrast ratio.
func (c rgb) contrast(o rgb) float64 {
	lum := func(c rgb) float64 {
		l := c.linear()
		return 0.2126*l[0] + 0.7152*l[1] + 0.0722*l[2]
	}
	a, b := lum(c), lum(o)
	return (max(a, b) + 0.05) / (min(a, b) + 0.05)
}

// oklch gives the lightness, the chroma, and the hue in radians.
func (c rgb) oklch() (float64, float64, float64) {
	v := c.linear()
	l := math.Cbrt(0.4122214708*v[0] + 0.5363325363*v[1] + 0.0514459929*v[2])
	m := math.Cbrt(0.2119034982*v[0] + 0.6806995451*v[1] + 0.1073969566*v[2])
	s := math.Cbrt(0.0883024619*v[0] + 0.2817188376*v[1] + 0.6299787005*v[2])
	a := 1.9779984951*l - 2.4285922050*m + 0.4505937099*s
	b := 0.0259040371*l + 0.7827717662*m - 0.8086757660*s
	return 0.2104542553*l + 0.7936177850*m - 0.0040720468*s, math.Hypot(a, b), math.Atan2(b, a)
}

// fromOKLCH keeps the lightness and the hue. It lowers the chroma until the
// color is in the sRGB gamut.
func fromOKLCH(light, chroma, hue float64) rgb {
	for ; ; chroma -= 0.002 {
		a, b := chroma*math.Cos(hue), chroma*math.Sin(hue)
		cube := func(x float64) float64 { return x * x * x }
		l := cube(light + 0.3963377774*a + 0.2158037573*b)
		m := cube(light - 0.1055613458*a - 0.0638541728*b)
		s := cube(light - 0.0894841775*a - 1.2914855480*b)
		out := rgb{
			4.0767416621*l - 3.3077115913*m + 0.2309699292*s,
			-1.2684380046*l + 2.6097574011*m - 0.3413193965*s,
			-0.0041960863*l - 0.7034186147*m + 1.7076147010*s,
		}
		if chroma > 0 && (slices.Min(out[:]) < -0.0005 || slices.Max(out[:]) > 1.0005) {
			continue
		}
		for i, v := range out {
			v = min(max(v, 0), 1)
			if v <= 0.0031308 {
				out[i] = 12.92 * v
			} else {
				out[i] = 1.055*math.Pow(v, 1/2.4) - 0.055
			}
		}
		return out
	}
}

// colorLines refuses a fixed color in the styles of the pages: each .css file, <style> block, and style attribute under the web root. So each page follows the dark and the light theme.
func colorLines(fsys fs.FS, _ string, m Manifest) []string {
	root := path.Clean("./" + m.WebRoot())
	var lines []string
	err := fs.WalkDir(fsys, root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(p, m.WebRoot())
		if d.IsDir() {
			if d.Name() == "__build" || slices.Contains(m.Data.Serve, rel+"/") {
				return fs.SkipDir
			}
			return nil
		}
		ext := path.Ext(p)
		if ext != ".css" && ext != ".html" {
			return nil
		}
		raw, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		add := func(line int, css string) {
			for _, c := range fixedColors(css) {
				lines = append(lines, fmt.Sprintf("%s:%d: a fixed color %q; use a var(--t-…) token", p, line+c.line, c.text))
			}
		}
		if ext == ".css" {
			add(1, string(raw))
			return nil
		}
		pageStyles(raw, add)
		return nil
	})
	// A bundle with no web folder has no page. The entry check reports a missing entry.
	if err != nil && (root == "." || !errors.Is(err, fs.ErrNotExist)) {
		lines = append(lines, root+": cannot be read: "+err.Error())
	}
	return lines
}

// pageStyles gives each <style> block and style attribute of an HTML page to add, with its line.
func pageStyles(raw []byte, add func(line int, css string)) {
	z := html.NewTokenizer(bytes.NewReader(raw))
	line, inStyle := 1, false
	for tt := z.Next(); tt != html.ErrorToken; tt = z.Next() {
		newlines := bytes.Count(z.Raw(), []byte("\n"))
		switch tt {
		case html.TextToken:
			if inStyle {
				add(line, string(z.Text()))
			}
		case html.StartTagToken, html.SelfClosingTagToken, html.EndTagToken:
			tag, more := z.TagName()
			inStyle = tt == html.StartTagToken && string(tag) == "style"
			for more {
				var key, value []byte
				key, value, more = z.TagAttr()
				if string(key) == "style" {
					add(line, string(value))
				}
			}
		}
		line += newlines
	}
}

// fixedColor is a fixed color in a style sheet; line counts from 0.
type fixedColor struct {
	line int
	text string
}

// fixedColors finds the fixed colors in the values of the declarations of css. A selector such as #add is no value.
func fixedColors(css string) []fixedColor {
	// A comment, a string, or an address holds no color. The blank keeps each position and line.
	css = cssOpaqueRE.ReplaceAllStringFunc(css, func(s string) string {
		return cssNotNewlineRE.ReplaceAllString(s, " ")
	})
	var found []fixedColor
	start := 0
	for i := 0; i <= len(css); i++ {
		if i < len(css) && css[i] != ';' && css[i] != '{' && css[i] != '}' {
			continue
		}
		prop, value, ok := strings.Cut(css[start:i], ":")
		// A part that ends with { is a selector or an at-rule.
		if ok && (i == len(css) || css[i] != '{') {
			at := start + len(prop) + 1
			named := cssColorPropertyRE.MatchString(strings.ToLower(strings.TrimSpace(prop)))
			for _, c := range colorsOfValue(value, named) {
				found = append(found, fixedColor{line: strings.Count(css[:at+c[0]], "\n"), text: value[c[0]:c[1]]})
			}
		}
		start = i + 1
	}
	return found
}

// colorsOfValue gives the place of each fixed color in a value. A color name counts only with named. The fallback in var(--t-…, …) is allowed.
func colorsOfValue(value string, named bool) [][2]int {
	var found [][2]int
	skip := 0
	for _, at := range cssWordRE.FindAllStringIndex(value, -1) {
		if at[0] < skip {
			continue
		}
		word := strings.ToLower(value[at[0]:at[1]])
		switch {
		case word == "var(" && strings.HasPrefix(strings.TrimSpace(value[at[1]:]), "--t-"):
			skip = closeParen(value, at[1])
		case strings.HasSuffix(word, "("):
			if cssColorFunctionRE.MatchString(word) {
				skip = closeParen(value, at[1])
				found = append(found, [2]int{at[0], skip})
			}
		case strings.HasPrefix(word, "#"):
			if cssHexRE.MatchString(word) {
				found = append(found, [2]int{at[0], at[1]})
			}
		case named && strings.Contains(cssColorNames, " "+word+" "):
			found = append(found, [2]int{at[0], at[1]})
		}
	}
	return found
}

// closeParen gives the position after the ) of the call whose arguments start at from.
func closeParen(s string, from int) int {
	depth := 1
	for i := from; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return i + 1
			}
		}
	}
	return len(s)
}

var (
	cssOpaqueRE     = regexp.MustCompile(`(?s)/\*.*?(\*/|$)|"(\\.|[^"\\\n])*"|'(\\.|[^'\\\n])*'|(?i:url)\([^)"']*\)`)
	cssNotNewlineRE = regexp.MustCompile(`[^\n]`)
	cssWordRE       = regexp.MustCompile(`#?[A-Za-z0-9_-]+\(?`)
	cssHexRE        = regexp.MustCompile(`^#([0-9a-f]{3,4}|[0-9a-f]{6}|[0-9a-f]{8})$`)
	// cssColorFunctionRE is a function that writes a fixed color.
	cssColorFunctionRE = regexp.MustCompile(`^(rgba?|hsla?|oklch|oklab|color)\($`)
	// cssColorPropertyRE is a property whose value can name a color. A custom property can hold one.
	cssColorPropertyRE = regexp.MustCompile(`^(--.*|(.*-)?color|(background|border|outline|text-decoration|column-rule)(-.*)?|(box|text)-shadow|fill|stroke|filter)$`)
)

// cssColorNames are the named colors of CSS, each between spaces.
const cssColorNames = " aliceblue antiquewhite aqua aquamarine azure beige bisque black blanchedalmond blue blueviolet brown burlywood cadetblue chartreuse chocolate coral cornflowerblue cornsilk crimson cyan " +
	"darkblue darkcyan darkgoldenrod darkgray darkgreen darkgrey darkkhaki darkmagenta darkolivegreen darkorange darkorchid darkred darksalmon darkseagreen darkslateblue darkslategray darkslategrey darkturquoise darkviolet " +
	"deeppink deepskyblue dimgray dimgrey dodgerblue firebrick floralwhite forestgreen fuchsia gainsboro ghostwhite gold goldenrod gray green greenyellow grey honeydew hotpink indianred indigo ivory khaki " +
	"lavender lavenderblush lawngreen lemonchiffon lightblue lightcoral lightcyan lightgoldenrodyellow lightgray lightgreen lightgrey lightpink lightsalmon lightseagreen lightskyblue lightslategray lightslategrey lightsteelblue lightyellow lime limegreen linen " +
	"magenta maroon mediumaquamarine mediumblue mediumorchid mediumpurple mediumseagreen mediumslateblue mediumspringgreen mediumturquoise mediumvioletred midnightblue mintcream mistyrose moccasin navajowhite navy " +
	"oldlace olive olivedrab orange orangered orchid palegoldenrod palegreen paleturquoise palevioletred papayawhip peachpuff peru pink plum powderblue purple rebeccapurple red rosybrown royalblue " +
	"saddlebrown salmon sandybrown seagreen seashell sienna silver skyblue slateblue slategray slategrey snow springgreen steelblue tan teal thistle tomato turquoise violet wheat white whitesmoke yellow yellowgreen "
