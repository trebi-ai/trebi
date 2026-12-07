package email

import (
	"encoding/json"
	"fmt"
	"html/template"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// barsBlock is the body of a t-bars block. t-bars.schema.json of the
// elements build is the contract; the page element follows the same rules.
type barsBlock struct {
	Title  string          `json:"title"`
	Min    *float64        `json:"min"`
	Max    *float64        `json:"max"`
	Unit   string          `json:"unit"`
	Format string          `json:"format"`
	Band   *barsBand       `json:"band"`
	Ref    *barsRef        `json:"ref"`
	Color  json.RawMessage `json:"color"`
	Tones  []float64       `json:"tones"`
	Invert bool            `json:"invert"`
	Series []barsSeries    `json:"series"`
	Legend *bool           `json:"legend"`
	Rows   []barsRow       `json:"rows"`
}

type barsBand struct {
	From  float64 `json:"from"`
	To    float64 `json:"to"`
	Label string  `json:"label"`
}

type barsRef struct {
	Value float64 `json:"value"`
	Label string  `json:"label"`
}

type barsSeries struct {
	Name  string          `json:"name"`
	Color json.RawMessage `json:"color"`
}

type barsRow struct {
	Label  string     `json:"label"`
	Value  *float64   `json:"value"`
	Values []*float64 `json:"values"`
	Text   string     `json:"text"`
	Tone   string     `json:"tone"`
	Note   string     `json:"note"`
}

// toneFills are the bar colors of the row tones: mid-tones that keep their
// contrast when a client inverts the mail for dark mode.
var toneFills = map[string]string{ //nolint:gochecknoglobals // static palette, never mutated
	"good": "#1d9a6c", "warn": "#b9801a", "bad": "#d0343a", "info": "#2668b8",
}

var hexColorRE = regexp.MustCompile(`^#(?:[0-9a-fA-F]{3}){1,2}$`)

const barsNoData = "no data"

// bars renders a t-bars block. ok is false for a body that is not valid or
// has no rows.
func (s styler) bars(body []byte) (string, bool) {
	var b barsBlock
	if json.Unmarshal(body, &b) != nil || len(b.Rows) == 0 {
		return "", false
	}
	return b.html(s), true
}

// value is the number of a row: its value, or the sum of a stacked row.
func (r barsRow) value() *float64 {
	if r.Values == nil {
		return r.Value
	}
	var sum float64
	n := 0
	for _, v := range r.Values {
		if v != nil {
			sum += *v
			n++
		}
	}
	if n == 0 {
		return nil
	}
	return &sum
}

// text is the end text of a row: its text, else the value with the decimals
// of format and the unit.
func (b barsBlock) text(r barsRow) string {
	if r.Text != "" {
		return r.Text
	}
	v := r.value()
	if v == nil {
		return barsNoData
	}
	dec := -1
	if b.Format != "" {
		dec = 0
		if i := strings.LastIndexByte(b.Format, '.'); i >= 0 {
			dec = len(b.Format) - i - 1
		}
	}
	return strconv.FormatFloat(*v, 'f', dec, 64) + b.Unit
}

// tone is the tone of a row: its own tone (an unknown one is neutral), else
// the place of its value against tones [a, b]. "" is no tone.
func (b barsBlock) tone(r barsRow) string {
	if t := strings.ToLower(strings.TrimSpace(r.Tone)); t != "" {
		if _, ok := toneFills[t]; ok {
			return t
		}
		return "neutral"
	}
	v := r.value()
	if v == nil || len(b.Tones) != 2 {
		return ""
	}
	under, over := "warn", "good"
	if b.Invert {
		under, over = over, under
	}
	switch {
	case *v < b.Tones[0]:
		return under
	case *v >= b.Tones[1]:
		return over
	}
	return ""
}

// color is the color of a palette index (1 to 8) or a hex color. No value
// gives palette index fallback; any other value gives palette 1.
func (s styler) color(raw json.RawMessage, fallback int) string {
	pick := func(i int) string {
		if i >= 1 && i <= len(s.t.Palette) {
			return s.t.Palette[i-1]
		}
		if len(s.t.Palette) > 0 {
			return s.t.Palette[0]
		}
		return s.t.Accent
	}
	if len(raw) == 0 || string(raw) == "null" {
		return pick(fallback)
	}
	var str string
	if json.Unmarshal(raw, &str) == nil {
		str = strings.TrimSpace(str)
		if hexColorRE.MatchString(str) {
			return str
		}
		raw = json.RawMessage(str)
	}
	n, err := strconv.ParseFloat(string(raw), 64)
	if err != nil || n != math.Trunc(n) || n < 1 || n > 8 {
		return pick(1)
	}
	return pick(int(n))
}

// fill is the bar color of a row with tone.
func (s styler) fill(tone, base string) string {
	if c, ok := toneFills[tone]; ok {
		return c
	}
	if tone == "neutral" {
		return s.t.Muted
	}
	return base
}

// barsCell is one part of a track: its width in hundredths of a percent.
type barsCell struct {
	width int
	color string
	ref   bool // a dashed line on its left edge
}

// barsScale maps a value to its place on the track.
type barsScale struct{ lo, hi float64 }

// pct is the place of v on the track in hundredths of a percent.
func (sc barsScale) pct(v float64) int {
	if sc.hi <= sc.lo {
		return 0
	}
	return int(math.Round(min(1, max(0, (v-sc.lo)/(sc.hi-sc.lo))) * 10000))
}

// scale runs from min (default 0) to max, else to the top plain value.
func (b barsBlock) scale() barsScale {
	sc := barsScale{}
	if b.Min != nil {
		sc.lo = *b.Min
	}
	sc.hi = sc.lo
	if b.Max != nil {
		sc.hi = *b.Max
		return sc
	}
	for _, r := range b.Rows {
		if r.Values == nil && r.Value != nil {
			sc.hi = max(sc.hi, *r.Value)
		}
	}
	return sc
}

// barsLayout draws one block: the scale, the colors, and the column widths
// in px. note is 0 when no row has a note.
type barsLayout struct {
	b                 barsBlock
	s                 styler
	sc                barsScale
	base, tint        string
	label, note, text int
	radius            int
}

// html is the block as tables that mail clients lay out: a title line with
// the keys of the band and the line, one table row for each bar row (label,
// note, track, text), and the legend of the series. The track is a nested
// table of cells whose widths sum to 100%.
func (b barsBlock) html(s styler) string {
	base := s.color(b.Color, 1)
	l := barsLayout{b: b, s: s, sc: b.scale(), base: base, tint: mix(base, s.t.Surface, 0.27), radius: min(s.t.Radius, 5)}
	notes := false
	for _, r := range b.Rows {
		l.label = max(l.label, utf8.RuneCountInString(r.Label))
		l.note = max(l.note, utf8.RuneCountInString(r.Note))
		l.text = max(l.text, utf8.RuneCountInString(b.text(r)))
		notes = notes || r.Note != ""
	}
	l.label, l.note, l.text = min(max(l.label*7+10, 32), 130), min(max(l.note*7+10, 40), 150), min(max(l.text*7+8, 44), 100)
	if !notes {
		l.note = 0
	}
	var out strings.Builder
	out.WriteString(`<div style="margin:0 0 16px">`)
	l.head(&out)
	out.WriteString(`<table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="border-collapse:collapse;font-size:12px;line-height:16px">`)
	for _, r := range b.Rows {
		l.row(&out, r)
	}
	out.WriteString(`</table>`)
	l.legend(&out)
	out.WriteString(`</div>`)
	return out.String()
}

// head writes the title line with the keys of the band and the line.
func (l barsLayout) head(out *strings.Builder) {
	esc := template.HTMLEscapeString
	var keys []string
	if l.b.Band != nil && l.b.Band.Label != "" {
		keys = append(keys, fmt.Sprintf(`<span style="color:%s">&#9632;</span>&nbsp;%s`, l.tint, esc(l.b.Band.Label)))
	}
	if l.b.Ref != nil && l.b.Ref.Label != "" {
		keys = append(keys, fmt.Sprintf(`<span style="font-weight:700">&#9478;</span>&nbsp;%s`, esc(l.b.Ref.Label)))
	}
	if l.b.Title == "" && len(keys) == 0 {
		return
	}
	fmt.Fprintf(out, `<div style="margin:0 0 8px;font-size:11px;line-height:16px;font-weight:600;letter-spacing:0.06em;text-transform:uppercase;color:%s">%s`, l.s.t.Muted, esc(l.b.Title))
	if len(keys) > 0 {
		sep := ""
		if l.b.Title != "" {
			sep = " &middot; "
		}
		fmt.Fprintf(out, `<span style="font-weight:500;letter-spacing:0;text-transform:none">%s%s</span>`, sep, strings.Join(keys, " &nbsp; "))
	}
	out.WriteString(`</div>`)
}

// row writes one bar row: label, note, track, and text.
func (l barsLayout) row(out *strings.Builder, r barsRow) {
	esc := template.HTMLEscapeString
	s, b := l.s, l.b
	tone := b.tone(r)
	v := r.value()
	var cells []barsCell
	if r.Values != nil {
		if v != nil && *v > 0 {
			cells = b.stacked(s, r, *v)
		}
	} else {
		cells = b.plain(l.sc, v, s.fill(tone, l.base), l.tint, s.t.Border)
	}
	if len(cells) == 0 {
		cells = []barsCell{{width: 10000, color: s.t.Border}}
	}
	textStyle := "font-weight:600;color:" + s.fill(tone, s.t.Text)
	if v == nil && r.Text == "" {
		textStyle = "font-weight:500;font-style:italic;color:" + s.t.Muted
	}
	fmt.Fprintf(out, `<tr><td width="%d" style="width:%dpx;height:24px;padding:0 10px 0 0;color:%s;white-space:nowrap">%s</td>`, l.label, l.label, s.t.Muted, esc(r.Label))
	if l.note > 0 {
		fmt.Fprintf(out, `<td width="%d" style="width:%dpx;padding:0 10px 0 0;white-space:nowrap">%s</td>`, l.note, l.note, esc(r.Note))
	}
	l.track(out, cells)
	fmt.Fprintf(out, `<td width="%d" style="width:%dpx;padding:0 0 0 10px;text-align:right;white-space:nowrap;%s">%s</td></tr>`, l.text, l.text, textStyle, esc(b.text(r)))
}

// track writes the cells of a row as a nested table.
func (l barsLayout) track(out *strings.Builder, cells []barsCell) {
	out.WriteString(`<td style="padding:0"><table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="border-collapse:separate;table-layout:fixed"><tr>`)
	refEnd := l.b.Ref != nil && l.sc.pct(l.b.Ref.Value) == 10000
	for i, c := range cells {
		css := fmt.Sprintf("width:%s%%;height:10px;font-size:0;line-height:0;background:%s;", hundredths(c.width), c.color)
		if c.ref {
			css += "border-left:2px dashed " + l.s.t.Muted + ";"
		}
		if refEnd && i == len(cells)-1 {
			css += "border-right:2px dashed " + l.s.t.Muted + ";"
		}
		switch {
		case len(cells) == 1:
			css += fmt.Sprintf("border-radius:%dpx;", l.radius)
		case i == 0:
			css += fmt.Sprintf("border-radius:%dpx 0 0 %dpx;", l.radius, l.radius)
		case i == len(cells)-1:
			css += fmt.Sprintf("border-radius:0 %dpx %dpx 0;", l.radius, l.radius)
		}
		fmt.Fprintf(out, `<td width="%s%%" style="%s">&nbsp;</td>`, hundredths(c.width), css)
	}
	out.WriteString(`</tr></table></td>`)
}

// legend writes the series names under the tracks.
func (l barsLayout) legend(out *strings.Builder) {
	if len(l.b.Series) == 0 || (l.b.Legend != nil && !*l.b.Legend) {
		return
	}
	pad := l.label + 10
	if l.note > 0 {
		pad += l.note + 10
	}
	fmt.Fprintf(out, `<div style="margin:6px 0 0;padding:0 0 0 %dpx;font-size:12px;line-height:18px;color:%s">`, pad, l.s.t.Muted)
	for i, se := range l.b.Series {
		if i > 0 {
			out.WriteString(" &nbsp; ")
		}
		fmt.Fprintf(out, `<span style="white-space:nowrap"><span style="color:%s">&#9632;</span>&nbsp;%s</span>`, l.s.color(se.Color, i+1), template.HTMLEscapeString(se.Name))
	}
	out.WriteString(`</div>`)
}

// plain splits the track of a plain row at the value, the band edges, and
// the line. Before the value is the fill; after it, the band tint inside
// the band, else the track color.
func (b barsBlock) plain(sc barsScale, v *float64, fill, tint, track string) []barsCell {
	cuts := []int{0, 10000}
	at := -1
	if v != nil {
		at = sc.pct(*v)
		cuts = append(cuts, at)
	}
	from, to := -1, -1
	if b.Band != nil {
		from, to = sc.pct(min(b.Band.From, b.Band.To)), sc.pct(max(b.Band.From, b.Band.To))
		cuts = append(cuts, from, to)
	}
	ref := -1
	if b.Ref != nil {
		ref = sc.pct(b.Ref.Value)
		cuts = append(cuts, ref)
	}
	slices.Sort(cuts)
	cuts = slices.Compact(cuts)
	var cells []barsCell
	for i := 1; i < len(cuts); i++ {
		a, z := cuts[i-1], cuts[i]
		c := barsCell{width: z - a, color: track, ref: a == ref && a > 0}
		switch {
		case a < at:
			c.color = fill
		case a >= from && z <= to && from < to:
			c.color = tint
		}
		cells = append(cells, c)
	}
	return cells
}

// stacked gives one cell for each part of a stacked row, as its share of
// total. The last cell takes the rest, so the widths sum to 100%.
func (b barsBlock) stacked(s styler, r barsRow, total float64) []barsCell {
	var cells []barsCell
	used := 0
	for i, v := range r.Values {
		if v == nil || *v <= 0 {
			continue
		}
		var color json.RawMessage
		if i < len(b.Series) {
			color = b.Series[i].Color
		}
		w := int(math.Round(*v / total * 10000))
		cells = append(cells, barsCell{width: w, color: s.color(color, i+1)})
		used += w
	}
	if n := len(cells); n > 0 {
		cells[n-1].width += 10000 - used
	}
	return cells
}

// hundredths writes n hundredths as a decimal: 1250 gives 12.5.
func hundredths(n int) string {
	return strconv.FormatFloat(float64(n)/100, 'f', -1, 64)
}

// mix blends hex color a into b: t of a and 1-t of b.
func mix(a, b string, t float64) string {
	ca, cb := rgb(a), rgb(b)
	var out [3]int
	for i := range out {
		out[i] = int(math.Round(float64(ca[i])*t + float64(cb[i])*(1-t)))
	}
	return fmt.Sprintf("#%02x%02x%02x", out[0], out[1], out[2])
}

// rgb reads #rgb or #rrggbb. Any other value is black.
func rgb(hex string) [3]int {
	h := strings.TrimPrefix(hex, "#")
	if len(h) == 3 {
		h = string([]byte{h[0], h[0], h[1], h[1], h[2], h[2]})
	}
	n, err := strconv.ParseUint(h, 16, 32)
	if err != nil || len(h) != 6 {
		return [3]int{}
	}
	return [3]int{int(n >> 16 & 0xff), int(n >> 8 & 0xff), int(n & 0xff)}
}
