package artifacts

import (
	"bytes"
	"cmp"
	"context"
	_ "embed" // the house partials
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"golang.org/x/text/currency"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
	"golang.org/x/text/number"

	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/runs"
)

//go:embed reportlib.md.tmpl
var reportLib string

const (
	reportLibName = "reportlib.md.tmpl"
	reportNoData  = "This report has no data yet.\n"
)

// ErrReportLocked is a save of a job run that changes more than the data of
// a report (decision 5).
var ErrReportLocked = errors.New("a job run changes only the data of a report")

// reportBundle is the files of a report in one version.
type reportBundle struct {
	spec                            ReportSpec
	template, schema, data, example []byte
}

// ReportOutput is one fill of a report. NoData is true for the placeholder
// of a report with no data; such a report cannot be sent.
type ReportOutput struct {
	Markdown []byte
	Subject  string
	To       []string
	Theme    job.StyleYAML
	Locale   string // the number and date format of the chart images
	NoData   bool
}

// render checks data against the schema and runs the template on it. Empty
// data gives the placeholder.
func (b reportBundle) render(data []byte) (ReportOutput, error) {
	out := ReportOutput{To: b.spec.To, Locale: b.spec.Locale}
	if b.spec.Theme != nil {
		out.Theme = *b.spec.Theme
	}
	res, err := b.resolveSchema()
	if err != nil {
		return out, err
	}
	t, err := b.parse()
	if err != nil {
		return out, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		out.Markdown, out.NoData = []byte(reportNoData), true
		return out, nil
	}
	out.Markdown, out.Subject, err = b.fill(res, t, data, "data")
	return out, err
}

// check compiles the schema, parses the templates, and fills the example.
func (b reportBundle) check() error {
	res, err := b.resolveSchema()
	if err != nil {
		return err
	}
	t, err := b.parse()
	if err != nil || len(bytes.TrimSpace(b.example)) == 0 {
		return err
	}
	if _, _, err := b.fill(res, t, b.example, "example"); err != nil {
		var inv *InvalidError
		if errors.As(err, &inv) {
			for i, f := range inv.Fields {
				if !strings.HasPrefix(f.Field, "example") {
					inv.Fields[i].Field = "example." + f.Field
				}
			}
		}
		return err
	}
	return nil
}

func (b reportBundle) resolveSchema() (*jsonschema.Resolved, error) {
	var sch jsonschema.Schema
	if err := json.Unmarshal(b.schema, &sch); err != nil {
		return nil, invalid(b.spec.Schema, "is not a JSON Schema: %v", err)
	}
	res, err := sch.Resolve(nil)
	if err != nil {
		return nil, invalid(b.spec.Schema, "%v", err)
	}
	return res, nil
}

// parse reads the house partials and then the job template, so a job
// define with the same name wins.
func (b reportBundle) parse() (*template.Template, error) {
	t := newReportTemplate(b.spec.Template, b.spec.Locale)
	if _, err := t.New(reportLibName).Parse(reportLib); err != nil {
		return nil, fmt.Errorf("report library: %w", err)
	}
	if _, err := t.Parse(string(b.template)); err != nil {
		return nil, templateError(err, b.spec.Template)
	}
	return t, nil
}

// fill checks one data file and runs the template and the subject on it.
// field names the data in errors: data or example.
func (b reportBundle) fill(res *jsonschema.Resolved, t *template.Template, raw []byte, field string) ([]byte, string, error) {
	var root any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, "", invalid(field, "is not valid JSON: %v", err)
	}
	obj, ok := root.(map[string]any)
	if !ok {
		return nil, "", invalid(field, "is not a JSON object")
	}
	if errs := dataErrors(res, obj, field); len(errs) > 0 {
		return nil, "", &InvalidError{Fields: errs}
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, obj); err != nil {
		return nil, "", templateError(err, b.spec.Template)
	}
	subject := ""
	if b.spec.Subject != "" {
		st, err := newReportTemplate("subject", b.spec.Locale).Parse(b.spec.Subject)
		if err != nil {
			return nil, "", invalid(reportField+".subject", "%s", templateMessage(err))
		}
		var sb strings.Builder
		if err := st.Execute(&sb, obj); err != nil {
			return nil, "", invalid(reportField+".subject", "%s", templateMessage(err))
		}
		subject = strings.Join(strings.Fields(sb.String()), " ")
	}
	return nameBlocks(buf.Bytes()), subject, nil
}

func newReportTemplate(name, locale string) *template.Template {
	return template.New(name).Funcs(reportFuncs(locale)).Option("missingkey=error")
}

var templateErrRE = regexp.MustCompile(`(?s)^template: ([^:]+):(\d+)(?::\d+)?: (.*)$`)

// templateError names the file and the line of a template error.
func templateError(err error, file string) error {
	m := templateErrRE.FindStringSubmatch(err.Error())
	if m == nil {
		return invalid(file, "%v", err)
	}
	return invalid(m[1]+":"+m[2], "%s", m[3])
}

// templateMessage is the text of a template error without its location.
func templateMessage(err error) string {
	if m := templateErrRE.FindStringSubmatch(err.Error()); m != nil {
		return "line " + m[2] + ": " + m[3]
	}
	return err.Error()
}

// nameBlocks gives each element fence with no id an id from its element and
// its place in the doc: card-1, kpi-2, and so on.
func nameBlocks(md []byte) []byte {
	blocks, _ := ParseDoc(md)
	used := map[string]bool{}
	for _, b := range blocks {
		used[b.ID] = b.ID != ""
	}
	var out []byte
	last := 0
	for i, b := range blocks {
		if b.ID != "" {
			continue
		}
		base := strings.TrimPrefix(b.Element, "t-") + "-" + strconv.Itoa(i+1)
		id := base
		for k := 2; used[id]; k++ {
			id = base + "-" + strconv.Itoa(k)
		}
		used[id] = true
		eol := len(md)
		if j := bytes.IndexByte(md[b.Start:], '\n'); j >= 0 {
			eol = b.Start + j
		}
		at := b.Start + len(bytes.TrimRight(md[b.Start:eol], " \t\r"))
		out = append(out, md[last:at]...)
		out = append(out, " #"+id...)
		last = at
	}
	if last == 0 {
		return md
	}
	return append(out, md[last:]...)
}

var (
	schemaPathRE = regexp.MustCompile(`validating (root|/[^:]*): `)
	typeErrRE    = regexp.MustCompile(`^type: .* has type "\w+", want "(\w+)"$`)
	requiredRE   = regexp.MustCompile(`^required: missing properties: \["([^"]+)"`)
)

// dataErrors checks v against res. jsonschema-go names the schema path, not
// the item, so a failure under items checks each item alone and names the
// first bad index: data.cars[2].price.
func dataErrors(res *jsonschema.Resolved, root map[string]any, field string) []FieldError {
	err := res.Validate(root)
	if err == nil {
		return nil
	}
	text := err.Error()
	locs := schemaPathRE.FindAllStringSubmatchIndex(text, -1)
	if len(locs) == 0 {
		return []FieldError{schemaMessage(field, text)}
	}
	last := locs[len(locs)-1]
	path, msg := text[last[2]:last[3]], text[last[1]:]
	var segs []string
	if path != "root" {
		segs = strings.Split(strings.TrimPrefix(path, "/"), "/")
	}
	var cur any = root
	set := func(any) {}
	prefix := ""
walk:
	for i := 0; i < len(segs); i++ {
		switch segs[i] {
		case "properties":
			if i+1 >= len(segs) {
				break walk
			}
			i++
			prefix += "/properties/" + segs[i]
			name := strings.NewReplacer("~1", "/", "~0", "~").Replace(segs[i])
			m, ok := cur.(map[string]any)
			if !ok {
				break walk
			}
			field += "." + name
			v, has := m[name]
			if !has {
				break walk
			}
			cur, set = v, func(x any) { m[name] = x }
		case "items":
			prefix += "/items"
			arr, ok := cur.([]any)
			if !ok {
				break walk
			}
			idx := firstBadItem(res, root, arr, set, prefix)
			if idx < 0 {
				break walk
			}
			field += "[" + strconv.Itoa(idx) + "]"
			cur, set = arr[idx], func(x any) { arr[idx] = x }
		default:
			prefix += "/" + segs[i]
		}
	}
	return []FieldError{schemaMessage(field, msg)}
}

// firstBadItem puts each item of arr alone in its place and returns the
// first index that still fails under prefix, or -1.
func firstBadItem(res *jsonschema.Resolved, root map[string]any, arr []any, set func(any), prefix string) int {
	defer set(arr)
	for i, item := range arr {
		set([]any{item})
		if err := res.Validate(root); err != nil && strings.Contains(err.Error(), "validating "+prefix) {
			return i
		}
	}
	return -1
}

// schemaMessage turns a jsonschema-go message into plain words.
func schemaMessage(field, msg string) FieldError {
	if m := typeErrRE.FindStringSubmatch(msg); m != nil {
		article := "a"
		if strings.ContainsRune("aeiou", rune(m[1][0])) {
			article = "an"
		}
		return FieldError{Field: field, Message: "must be " + article + " " + m[1]}
	}
	if m := requiredRE.FindStringSubmatch(msg); m != nil {
		return FieldError{Field: field + "." + m[1], Message: "is required"}
	}
	return FieldError{Field: field, Message: msg}
}

// reportLocale formats numbers, money, and dates for one locale.
type reportLocale struct {
	tag  language.Tag
	lang string // the base language: en, pt, ...
	p    *message.Printer
}

func newReportLocale(locale string) reportLocale {
	tag, err := language.Parse(locale)
	if err != nil {
		tag = language.AmericanEnglish
	}
	base, _ := tag.Base()
	return reportLocale{tag: tag, lang: base.String(), p: message.NewPrinter(tag)}
}

// reportFuncs is the function map of the templates of a report.
func reportFuncs(locale string) template.FuncMap {
	l, br := newReportLocale(locale), newReportLocale("pt-BR")
	return template.FuncMap{
		"dict": reportDict,
		"list": func(v ...any) []any { return v },
		"json": reportJSON,
		"md":   reportMD,
		"num":  l.num,
		"money": func(v any, cur ...string) (string, error) {
			return l.money(v, cur...)
		},
		"brl": func(v any, dec ...int) (string, error) {
			if len(dec) == 0 {
				return br.money(v, "BRL")
			}
			f, err := toFloat(v)
			if err != nil {
				return "", err
			}
			sign := ""
			if f < 0 {
				sign, f = "-", -f
			}
			n, err := br.num(f, dec[0])
			return sign + "R$ " + n, err
		},
		"int": func(v any) (int64, error) {
			f, err := toFloat(v)
			return int64(f), err
		},
		"pct":     l.pct,
		"date":    l.date,
		"default": reportDefault,
		"join":    reportJoin,
		"bytes": func(v any) (string, error) {
			return l.scaled(v, 1024, []string{" B", " KiB", " MiB", " GiB", " TiB", " PiB"})
		},
		"short":     func(v any) (string, error) { return l.scaled(v, 1000, []string{"", "K", "M", "B", "T"}) },
		"lower":     func(v any) string { return strings.ToLower(dataText(v)) },
		"upper":     func(v any) string { return strings.ToUpper(dataText(v)) },
		"replace":   func(v any, old, repl string) string { return strings.ReplaceAll(dataText(v), old, repl) },
		"add":       func(a, b any) (float64, error) { return reportMath(a, b, func(x, y float64) float64 { return x + y }) },
		"sub":       func(a, b any) (float64, error) { return reportMath(a, b, func(x, y float64) float64 { return x - y }) },
		"mul":       func(a, b any) (float64, error) { return reportMath(a, b, func(x, y float64) float64 { return x * y }) },
		"div":       reportDiv,
		"tone":      reportTone,
		"pluck":     reportPluck,
		"barsJSON":  l.bars,
		"chartJSON": reportChart,
	}
}

// num writes v with the grouping of the locale and dec decimals; with no
// dec, as many as v needs.
func (l reportLocale) num(v any, dec ...int) (string, error) {
	f, err := toFloat(v)
	if err != nil {
		return "", err
	}
	if len(dec) > 0 {
		return l.p.Sprint(number.Decimal(f, number.Scale(dec[0]))), nil
	}
	return l.p.Sprint(number.Decimal(f)), nil
}

// scaled writes v divided by the largest power of base that it reaches,
// with one decimal and the unit of that power. Below base it writes a whole
// number with units[0].
func (l reportLocale) scaled(v any, base float64, units []string) (string, error) {
	f, err := toFloat(v)
	if err != nil {
		return "", err
	}
	step, i := 1.0, 0
	for i+1 < len(units) && math.Abs(f) >= step*base {
		step, i = step*base, i+1
	}
	if i == 0 {
		return l.p.Sprint(number.Decimal(f, number.Scale(0))) + units[0], nil
	}
	return l.p.Sprint(number.Decimal(f/step, number.Scale(1))) + units[i], nil
}

// money writes v in a currency: the ISO code cur, else the currency of the
// locale region. English puts the symbol next to the number; the other
// languages put a space between them.
func (l reportLocale) money(v any, cur ...string) (string, error) {
	f, err := toFloat(v)
	if err != nil {
		return "", err
	}
	unit, _ := currency.FromTag(l.tag)
	if len(cur) > 0 {
		if unit, err = currency.ParseISO(cur[0]); err != nil {
			return "", fmt.Errorf("money: %q is not a currency code such as USD or BRL", cur[0])
		}
	}
	if unit == (currency.Unit{}) {
		unit = currency.USD
	}
	scale, _ := currency.Standard.Rounding(unit)
	sym := l.p.Sprint(currency.Symbol(unit))
	sign := ""
	if f < 0 {
		sign, f = "-", -f
	}
	sep := " "
	if l.lang == "en" {
		sep = ""
	}
	return sign + sym + sep + l.p.Sprint(number.Decimal(f, number.Scale(scale))), nil
}

// pct writes the ratio v as a signed percent: 0.125 gives +12.5%.
func (l reportLocale) pct(v any, dec ...int) (string, error) {
	f, err := toFloat(v)
	if err != nil {
		return "", err
	}
	d := 1
	if len(dec) > 0 {
		d = dec[0]
	}
	f *= 100
	sign := ""
	if f > 0 {
		sign = "+"
	}
	return sign + l.p.Sprint(number.Decimal(f, number.Scale(d))) + "%", nil
}

// dateNames are the month and weekday names of each language: long months,
// short months, long weekdays, short weekdays. English uses the Go names.
//
//nolint:gochecknoglobals // static table, never mutated
var dateNames = map[string][4][]string{
	"pt": {
		{"janeiro", "fevereiro", "março", "abril", "maio", "junho", "julho", "agosto", "setembro", "outubro", "novembro", "dezembro"},
		{"jan", "fev", "mar", "abr", "mai", "jun", "jul", "ago", "set", "out", "nov", "dez"},
		{"domingo", "segunda-feira", "terça-feira", "quarta-feira", "quinta-feira", "sexta-feira", "sábado"},
		{"dom", "seg", "ter", "qua", "qui", "sex", "sáb"},
	},
}

// date writes v (RFC 3339 or YYYY-MM-DD) with a Go layout. Month and weekday
// names come from the locale.
func (l reportLocale) date(layout string, v any) (string, error) {
	var t time.Time
	switch x := v.(type) {
	case time.Time:
		t = x
	case string:
		var err error
		if t, err = time.Parse(time.RFC3339, x); err != nil {
			if t, err = time.Parse(time.DateOnly, x); err != nil {
				return "", fmt.Errorf("date: %q is not a date such as 2026-12-06 or 2026-12-06T09:00:00Z", x)
			}
		}
	default:
		return "", fmt.Errorf("date: %v is not a date", v)
	}
	names, ok := dateNames[l.lang]
	if !ok {
		return t.Format(layout), nil
	}
	// Swap each name token for a marker that Format keeps, then put in the names.
	tokens := []string{"January", "Monday", "Jan", "Mon"}
	marks := []string{"\x00a\x00", "\x00b\x00", "\x00c\x00", "\x00e\x00"}
	var lb strings.Builder
	for i := 0; i < len(layout); {
		hit := false
		for k, tok := range tokens {
			if strings.HasPrefix(layout[i:], tok) {
				lb.WriteString(marks[k])
				i += len(tok)
				hit = true
				break
			}
		}
		if !hit {
			lb.WriteByte(layout[i])
			i++
		}
	}
	m, wd := int(t.Month())-1, int(t.Weekday())
	return strings.NewReplacer(marks[0], names[0][m], marks[1], names[2][wd], marks[2], names[1][m], marks[3], names[3][wd]).
		Replace(t.Format(lb.String())), nil
}

// reportDict makes a map of key and value pairs. A nil value leaves its key
// out, so no element gets a null.
func reportDict(kv ...any) (map[string]any, error) {
	if len(kv)%2 != 0 {
		return nil, errors.New("dict: give pairs of a key and a value")
	}
	out := make(map[string]any, len(kv)/2)
	for i := 0; i < len(kv); i += 2 {
		k, ok := kv[i].(string)
		if !ok {
			return nil, fmt.Errorf("dict: key %v is not text", kv[i])
		}
		if kv[i+1] != nil {
			out[k] = kv[i+1]
		}
	}
	return out, nil
}

// reportJSON writes v as JSON on one line, so a value cannot close a fence.
func reportJSON(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

//nolint:gochecknoglobals // static replacer, never mutated
var mdEscaper = strings.NewReplacer(`\`, `\\`, "`", "\\`", "*", `\*`, "_", `\_`, "[", `\[`, "]", `\]`,
	"<", `\<`, ">", `\>`, "|", `\|`, "~", `\~`, "\r\n", " ", "\n", " ")

// reportMD escapes the Markdown inline marks and | of v, and puts it on one line.
func reportMD(v any) string {
	return mdEscaper.Replace(dataText(v))
}

// dataText writes a value of the data as text: a number with no exponent.
func dataText(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

// reportDefault gives v, or def when v is nil, empty text, or an empty list
// or map. Zero and false stay.
func reportDefault(def, v any) any {
	if v == nil {
		return def
	}
	switch rv := reflect.ValueOf(v); rv.Kind() {
	case reflect.String, reflect.Slice, reflect.Map:
		if rv.Len() == 0 {
			return def
		}
	}
	return v
}

func reportJoin(sep string, v any) (string, error) {
	switch x := v.(type) {
	case nil:
		return "", nil
	case []string:
		return strings.Join(x, sep), nil
	case []any:
		parts := make([]string, len(x))
		for i, p := range x {
			parts[i] = dataText(p)
		}
		return strings.Join(parts, sep), nil
	}
	return "", fmt.Errorf("join: %v is not a list", v)
}

func reportMath(a, b any, op func(x, y float64) float64) (float64, error) {
	x, err := toFloat(a)
	if err != nil {
		return 0, err
	}
	y, err := toFloat(b)
	if err != nil {
		return 0, err
	}
	return op(x, y), nil
}

func reportDiv(a, b any) (float64, error) {
	y, err := toFloat(b)
	if err != nil {
		return 0, err
	}
	if y == 0 {
		return 0, errors.New("div: division by zero")
	}
	return reportMath(a, y, func(x, y float64) float64 { return x / y })
}

// Tones of tone and of the house elements.
const (
	toneGood = "good"
	toneWarn = "warn"
	toneBad  = "bad"
)

// reportTone gives good, warn, or bad. When warn <= bad a higher v is worse;
// when warn > bad a lower v is worse.
func reportTone(v, warn, bad any) (string, error) {
	x, err := toFloat(v)
	if err != nil {
		return "", err
	}
	w, err := toFloat(warn)
	if err != nil {
		return "", err
	}
	b, err := toFloat(bad)
	if err != nil {
		return "", err
	}
	if w > b {
		x, w, b = -x, -w, -b
	}
	switch {
	case x >= b:
		return toneBad, nil
	case x >= w:
		return toneWarn, nil
	}
	return toneGood, nil
}

// reportPluck gives the value at key of each item of list. An item that is
// not a map or has no key gives nil.
func reportPluck(list any, key string) ([]any, error) {
	if list == nil {
		return nil, nil
	}
	items, ok := list.([]any)
	if !ok {
		return nil, fmt.Errorf("pluck: %v is not a list", list)
	}
	out := make([]any, len(items))
	for i, it := range items {
		out[i] = dataPath(it, key)
	}
	return out, nil
}

// dataPath reads a dotted path, such as stages.deep, from a map of the data.
func dataPath(v any, path string) any {
	for part := range strings.SplitSeq(path, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[part]
	}
	return v
}

// barsBody is the body of a t-bars block. t-bars.schema.json of the elements
// build is the contract.
type barsBody struct {
	Title  string       `json:"title,omitempty"`
	Min    *float64     `json:"min,omitempty"`
	Max    *float64     `json:"max,omitempty"`
	Unit   string       `json:"unit,omitempty"`
	Format string       `json:"format,omitempty"`
	Band   *barsBand    `json:"band,omitempty"`
	Ref    *barsRef     `json:"ref,omitempty"`
	Color  any          `json:"color,omitempty"`
	Tones  []float64    `json:"tones,omitempty"`
	Invert bool         `json:"invert,omitempty"`
	Series []barsSeries `json:"series,omitempty"`
	Legend *bool        `json:"legend,omitempty"`
	Rows   []barsRow    `json:"rows"`
}

type barsBand struct {
	From  float64 `json:"from"`
	To    float64 `json:"to"`
	Label string  `json:"label,omitempty"`
}

type barsRef struct {
	Value float64 `json:"value"`
	Label string  `json:"label,omitempty"`
}

type barsSeries struct {
	Name  string `json:"name"`
	Color any    `json:"color,omitempty"`
}

type barsRow struct {
	Label  string     `json:"label"`
	Value  *float64   `json:"value,omitempty"`
	Values []*float64 `json:"values,omitempty"`
	Text   string     `json:"text,omitempty"`
	Tone   string     `json:"tone,omitempty"`
	Note   string     `json:"note,omitempty"`
}

var barsFormatRE = regexp.MustCompile(`^0(\.0+)?$`)

// barsNum reads the number at key of m; a missing key gives nil.
func barsNum(m map[string]any, key, name string) (*float64, error) {
	v := dataPath(m, key)
	if v == nil {
		return nil, nil
	}
	f, err := toFloat(v)
	if err != nil {
		return nil, fmt.Errorf("bars: %s: %w", name, err)
	}
	return &f, nil
}

// barsFields name the row fields of the bars partial. keys holds the value
// fields of a stacked row; nil means a plain row with the value field key.
type barsFields struct {
	key, label, date, text, note, tone string
	keys                               []string
}

// bars builds the body of a t-bars block from the keys of the bars partial.
// rows is a list of maps. key names the value field of a plain row, or series
// lists the {name, key, color} parts of a stacked row. label, text, note, and
// tone name row fields; date formats the label. The other keys are the keys
// of the block.
func (l reportLocale) bars(in map[string]any) (string, error) {
	rows, ok := in["rows"].([]any)
	if !ok {
		return "", errors.New("bars: rows is required")
	}
	b := barsBody{Title: dataText(in["title"]), Unit: dataText(in["unit"]), Format: dataText(in["format"]), Color: in["color"], Rows: []barsRow{}}
	if err := b.scale(in); err != nil {
		return "", err
	}
	if err := b.marks(in); err != nil {
		return "", err
	}
	f := barsFields{key: dataText(in["key"]), label: cmp.Or(dataText(in["label"]), "label"), date: dataText(in["date"]), text: dataText(in["text"]), note: dataText(in["note"]), tone: dataText(in["tone"])}
	var err error
	if f.keys, err = b.series(in); err != nil {
		return "", err
	}
	if f.keys == nil && f.key == "" {
		return "", errors.New("bars: give key or series")
	}
	for i, it := range rows {
		m, _ := it.(map[string]any)
		r, err := f.row(l, i, m)
		if err != nil {
			return "", err
		}
		b.Rows = append(b.Rows, r)
	}
	return reportJSON(b)
}

// scale reads format, min, max, invert, legend, and tones.
func (b *barsBody) scale(in map[string]any) error {
	if b.Format != "" && !barsFormatRE.MatchString(b.Format) {
		return fmt.Errorf("bars: format must look like 0 or 0.0, not %q", b.Format)
	}
	var err error
	if b.Min, err = barsNum(in, "min", "min"); err != nil {
		return err
	}
	if b.Max, err = barsNum(in, "max", "max"); err != nil {
		return err
	}
	b.Invert, _ = in["invert"].(bool)
	if v, ok := in["legend"].(bool); ok {
		b.Legend = &v
	}
	tones, ok := in["tones"]
	if !ok || tones == nil {
		return nil
	}
	list, ok := tones.([]any)
	if !ok || len(list) != 2 {
		return errors.New("bars: tones must be a list of two numbers")
	}
	for _, t := range list {
		f, err := toFloat(t)
		if err != nil {
			return fmt.Errorf("bars: tones: %w", err)
		}
		b.Tones = append(b.Tones, f)
	}
	return nil
}

// marks reads the band and the reference line.
func (b *barsBody) marks(in map[string]any) error {
	if band, ok := in["band"].(map[string]any); ok {
		from, err := barsNum(band, "from", "band.from")
		if err != nil {
			return err
		}
		to, err := barsNum(band, "to", "band.to")
		if err != nil {
			return err
		}
		if from == nil || to == nil {
			return errors.New("bars: band needs from and to")
		}
		b.Band = &barsBand{From: *from, To: *to, Label: dataText(band["label"])}
	}
	if ref, ok := in["ref"].(map[string]any); ok {
		v, err := barsNum(ref, "value", "ref.value")
		if err != nil {
			return err
		}
		if v == nil {
			return errors.New("bars: ref needs a value")
		}
		b.Ref = &barsRef{Value: *v, Label: dataText(ref["label"])}
	}
	return nil
}

// series reads the parts of a stacked row and gives their value fields. No
// series gives nil.
func (b *barsBody) series(in map[string]any) ([]string, error) {
	series, _ := in["series"].([]any)
	var keys []string
	for i, it := range series {
		m, ok := it.(map[string]any)
		if !ok || dataText(m["key"]) == "" {
			return nil, fmt.Errorf("bars: series[%d] needs a key", i)
		}
		keys = append(keys, dataText(m["key"]))
		b.Series = append(b.Series, barsSeries{Name: dataText(m["name"]), Color: m["color"]})
	}
	return keys, nil
}

// row reads row i of the data.
func (f barsFields) row(l reportLocale, i int, m map[string]any) (barsRow, error) {
	lv := dataPath(m, f.label)
	r := barsRow{Label: dataText(lv)}
	var err error
	if f.date != "" && lv != nil {
		if r.Label, err = l.date(f.date, lv); err != nil {
			return r, fmt.Errorf("bars: rows[%d]: %w", i, err)
		}
	}
	if f.text != "" {
		r.Text = dataText(dataPath(m, f.text))
	}
	if f.note != "" {
		r.Note = dataText(dataPath(m, f.note))
	}
	if f.tone != "" {
		r.Tone = dataText(dataPath(m, f.tone))
	}
	name := fmt.Sprintf("rows[%d]", i)
	if f.keys == nil {
		r.Value, err = barsNum(m, f.key, name+"."+f.key)
		return r, err
	}
	r.Values = make([]*float64, len(f.keys))
	for k, sk := range f.keys {
		if r.Values[k], err = barsNum(m, sk, name+"."+sk); err != nil {
			return r, err
		}
	}
	return r, nil
}

// reportChart builds the body of a t-chart block: the spec, plus the block
// keys values (inline rows) and height. title fills an empty spec title. A
// category x axis with no sort keeps the order of the rows.
func reportChart(in map[string]any) (string, error) {
	spec, ok := in["spec"].(map[string]any)
	if !ok || spec["mark"] == nil {
		return "", errors.New("chart: spec.mark is required")
	}
	body := maps.Clone(spec)
	if t := dataText(in["title"]); t != "" && dataText(body["title"]) == "" {
		body["title"] = t
	}
	if x, ok := body["x"].(map[string]any); ok && x["sort"] == nil {
		switch dataText(x["type"]) {
		case "", "nominal", "ordinal":
			x = maps.Clone(x)
			x["sort"] = "data"
			body["x"] = x
		}
	}
	if v := in["values"]; v != nil {
		list, ok := v.([]any)
		if !ok || slices.ContainsFunc(list, func(row any) bool { _, obj := row.(map[string]any); return !obj }) {
			return "", errors.New("chart: values must be a list of objects")
		}
		body["values"] = list
	}
	if v := in["height"]; v != nil {
		h, err := toFloat(v)
		if err != nil || h < 40 || h > 2000 {
			return "", fmt.Errorf("chart: height %v must be a number from 40 to 2000", v)
		}
		body["height"] = h
	}
	return reportJSON(body)
}

// toFloat reads a number of the data or of a template literal.
func toFloat(v any) (float64, error) {
	switch x := v.(type) {
	case float64:
		return x, nil
	case float32:
		return float64(x), nil
	case int:
		return float64(x), nil
	case int64:
		return float64(x), nil
	case json.Number:
		return x.Float64()
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil {
			return 0, fmt.Errorf("%q is not a number", x)
		}
		return f, nil
	}
	if v == nil {
		return 0, errors.New("the value is missing; give a number")
	}
	return 0, fmt.Errorf("%v is not a number", v)
}

// report returns the report block of the manifest of h, or nil.
func (h *head) report() *ReportSpec {
	if h == nil || h.manifest == "" {
		return nil
	}
	m, _ := ParseManifest([]byte(h.manifest)) // the service wrote a valid manifest
	if m == nil {
		return nil
	}
	return m.Report
}

// applyReport guards a save that touches a report and fills the template
// into the entry of the new version.
func (s *Service) applyReport(ctx context.Context, cur *Artifact, h *head, m *Manifest, o PutOpts, set map[string]File, fresh map[string]staged) error {
	curSpec := h.report()
	var newSpec *ReportSpec
	if m != nil {
		newSpec = m.Report
	}
	if curSpec == nil && newSpec == nil {
		return nil
	}
	if err := s.guardReport(ctx, cur, curSpec, newSpec, o, fresh); err != nil {
		return err
	}
	if newSpec == nil {
		return nil
	}
	return s.renderReport(m, set, fresh, o.photos)
}

// guardReport applies decision 5. The user, the assistant, and a run of the
// agent that owns the artifact (or owns its job) change anything. A job run
// only fills the data file of an existing report.
func (s *Service) guardReport(ctx context.Context, cur *Artifact, curSpec, newSpec *ReportSpec, o PutOpts, fresh map[string]staged) error {
	switch o.Origin.RunKind {
	case runs.KindAgent:
		if cur == nil || s.agentOwns(ctx, cur, o.Origin.OwnerID) {
			return nil
		}
	case runs.KindJob:
		if curSpec != nil && newSpec != nil && o.Mode == SavePatch && len(o.Remove) == 0 && len(fresh) == 1 {
			if _, ok := fresh[curSpec.Data]; ok {
				return nil
			}
		}
	default:
		return nil
	}
	name := o.Name
	if cur != nil {
		name = cur.Name
	}
	if agent := s.OwnerAgent(ctx, cur); agent != "" {
		return fmt.Errorf("%w: ask the user, the assistant, or agent %s to change the template or the schema of %s", ErrReportLocked, agent, name)
	}
	return fmt.Errorf("%w: ask the user or the assistant to change the template or the schema of %s", ErrReportLocked, name)
}

// agentOwns reports whether agent agentID owns a, or owns the job that owns a.
func (s *Service) agentOwns(ctx context.Context, a *Artifact, agentID string) bool {
	switch a.OwnerKind {
	case OwnerAgent:
		return a.OwnerID == agentID
	case OwnerJob:
		if s.jobs == nil {
			return false
		}
		row, err := s.jobs.JobByID(ctx, a.OwnerID)
		return err == nil && row.OwnerID != "" && row.OwnerID == agentID
	}
	return false
}

// OwnerAgent is the name of the agent that owns a or its job, or "".
func (s *Service) OwnerAgent(ctx context.Context, a *Artifact) string {
	if a == nil || s.jobs == nil || a.OwnerID == "" {
		return ""
	}
	row, err := s.jobs.JobByID(ctx, a.OwnerID)
	if err != nil {
		return ""
	}
	switch a.OwnerKind {
	case OwnerAgent:
		return row.Name
	case OwnerJob:
		return row.OwnerName
	}
	return ""
}

// renderReport fills the template with the data of the set and writes the
// result as the entry. A save of the template, the schema, the example, or
// the manifest also fills the example. photos are the downloaded card photos.
func (s *Service) renderReport(m *Manifest, set map[string]File, fresh map[string]staged, photos map[string]staged) error {
	spec := *m.Report
	if _, ok := fresh[m.Entry]; ok {
		return invalid("files", "%s of a report comes from %s; change the template", m.Entry, spec.Template)
	}
	b, err := s.loadReport(spec, set)
	if err != nil {
		return err
	}
	for _, p := range []string{spec.Template, spec.Schema, spec.Example, ManifestPath} {
		if _, ok := fresh[p]; ok && p != "" {
			if err := b.check(); err != nil {
				return err
			}
			break
		}
	}
	out, err := b.render(b.data)
	if err != nil {
		return err
	}
	for p := range set {
		if strings.HasPrefix(p, photoPrefix) {
			delete(set, p)
			delete(fresh, p)
		}
	}
	md := out.Markdown
	if !out.NoData {
		var used []staged
		md, used = cardPhotos(md, photos)
		for _, st := range used {
			set[st.path] = File{Path: st.path, SHA256: st.sha, SizeBytes: st.size, MIME: fileMIME(st.path, st.head)}
			fresh[st.path] = st
		}
	}
	st, err := s.putBlob(m.Entry, md)
	if err != nil {
		return err
	}
	set[m.Entry] = File{Path: m.Entry, SHA256: st.sha, SizeBytes: st.size, MIME: fileMIME(m.Entry, st.head)}
	fresh[m.Entry] = st
	return nil
}

// loadReport reads the files of a report from a file set. The template and
// the schema must be there; the data and the example are optional.
func (s *Service) loadReport(spec ReportSpec, set map[string]File) (reportBundle, error) {
	b := reportBundle{spec: spec}
	for _, f := range []struct {
		path     string
		dst      *[]byte
		required bool
	}{{spec.Template, &b.template, true}, {spec.Schema, &b.schema, true}, {spec.Data, &b.data, false}, {spec.Example, &b.example, spec.Example != ""}} {
		file, ok := set[f.path]
		if !ok {
			if f.required {
				return b, invalid("files", "%s is missing", f.path)
			}
			continue
		}
		raw, err := s.readBlob(file.SHA256)
		if err != nil {
			return b, err
		}
		*f.dst = raw
	}
	return b, nil
}

// cardPhotos points the image of each card at its downloaded copy and keeps
// the address in image-source. A photo that did not download gets an empty
// image. It returns the photos that the doc uses.
func cardPhotos(md []byte, photos map[string]staged) ([]byte, []staged) {
	blocks, _ := ParseDoc(md)
	var out []byte
	var used []staged
	last := 0
	for _, b := range blocks {
		if b.Element != cardElement {
			continue
		}
		card, src, ok := cardImage(b.Body)
		if !ok {
			continue
		}
		card["image-source"] = src
		card["image"] = ""
		if st, ok := photos[src]; ok {
			card["image"] = st.path
			if !slices.ContainsFunc(used, func(u staged) bool { return u.path == st.path }) {
				used = append(used, st)
			}
		}
		body, err := reportJSON(card)
		if err != nil {
			continue
		}
		text := md[b.Start:b.End]
		first := bytes.IndexByte(text, '\n')
		closing := bytes.TrimRight(text, "\n")
		closing = closing[bytes.LastIndexByte(closing, '\n')+1:]
		out = append(out, md[last:b.Start]...)
		out = append(out, text[:first+1]...)
		out = append(out, body+"\n"...)
		out = append(out, closing...)
		if bytes.HasSuffix(text, []byte("\n")) {
			out = append(out, '\n')
		}
		last = b.End
	}
	if last == 0 {
		return md, nil
	}
	return append(out, md[last:]...), used
}

const cardElement = "t-card"

// cardImage reads the body of a card and its https image address.
func cardImage(body []byte) (map[string]any, string, bool) {
	var card map[string]any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&card); err != nil {
		return nil, "", false
	}
	src, _ := card["image"].(string)
	if !strings.HasPrefix(src, "https://") {
		return nil, "", false
	}
	return card, src, true
}

// FillOpts is one fill of a report: the new data file.
type FillOpts struct {
	ID     string
	Data   []byte
	Note   string
	Origin Origin
}

// Fill saves Data as the data file of report ID, as a patch of the newest
// version. The save fills the template.
func (s *Service) Fill(ctx context.Context, o FillOpts) (Version, error) {
	a, err := s.Get(ctx, o.ID)
	if err != nil {
		return Version{}, err
	}
	spec, err := a.reportSpec()
	if err != nil {
		return Version{}, err
	}
	if !jsonObject(o.Data) {
		return Version{}, invalid("data", "is not a JSON object")
	}
	return s.Put(ctx, PutOpts{Workspace: a.Workspace, ArtifactID: a.ID, Mode: SavePatch, Note: o.Note,
		Files: []FileInput{{Path: spec.Data, Data: o.Data}}, Base: &a.LatestVersion, Origin: o.Origin})
}

// RenderOpts is one fill of a saved version that saves nothing. Version 0 is
// the newest version.
type RenderOpts struct {
	ID      string
	Version int
	Data    []byte
}

// RenderReport fills version o.Version of a report with o.Data, else with its
// data file, else with its example.
func (s *Service) RenderReport(ctx context.Context, o RenderOpts) (ReportOutput, Version, error) {
	a, err := s.Get(ctx, o.ID)
	if err != nil {
		return ReportOutput{}, Version{}, err
	}
	v, err := s.Version(ctx, a.ID, cmp.Or(o.Version, a.LatestVersion))
	if err != nil {
		return ReportOutput{}, Version{}, err
	}
	b, err := s.reportAt(ctx, a, v)
	if err != nil {
		return ReportOutput{}, Version{}, err
	}
	data := o.Data
	switch {
	case len(data) > 0 && !jsonObject(data):
		return ReportOutput{}, Version{}, invalid("data", "is not a JSON object")
	case len(data) == 0 && len(bytes.TrimSpace(b.data)) > 0:
		data = b.data
	case len(data) == 0:
		data = b.example
	}
	out, err := b.render(data)
	return out, v, err
}

// reportAt loads the report files of version v of a.
func (s *Service) reportAt(ctx context.Context, a Artifact, v Version) (reportBundle, error) {
	if v.Manifest == nil || v.Manifest.Report == nil {
		return reportBundle{}, invalid("artifact", "%s is not a report", a.Name)
	}
	files, err := s.versionFiles(ctx, s.st.DB(), a.ID, v.N)
	if err != nil {
		return reportBundle{}, err
	}
	set := make(map[string]File, len(files))
	for _, f := range files {
		set[f.Path] = f
	}
	return s.loadReport(*v.Manifest.Report, set)
}

// reportSpec is the report block of the newest version of a.
func (a Artifact) reportSpec() (ReportSpec, error) {
	if a.Latest == nil || a.Latest.Manifest == nil || a.Latest.Manifest.Report == nil {
		return ReportSpec{}, invalid("artifact", "%s is not a report", a.Name)
	}
	return *a.Latest.Manifest.Report, nil
}

// IsReport reports whether the newest version of a is a report.
func (a Artifact) IsReport() bool {
	_, err := a.reportSpec()
	return err == nil
}

func jsonObject(raw []byte) bool {
	var obj map[string]any
	return json.Unmarshal(raw, &obj) == nil && obj != nil
}
