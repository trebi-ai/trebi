// Package records owns the record tables of an app: the description of the types, the value rules, and the migrations of the SQLite file.
package records

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/currency"

	core "github.com/trebi-ai/trebi-artifacts"
)

// FieldType is the type of a field.
type FieldType string

// The field types.
const (
	FieldText     FieldType = "text"
	FieldLongText FieldType = "long_text"
	FieldNumber   FieldType = "number"
	FieldMoney    FieldType = "money"
	FieldDate     FieldType = "date"
	FieldDatetime FieldType = "datetime"
	FieldDuration FieldType = "duration"
	FieldChoice   FieldType = "choice"
	FieldYesNo    FieldType = "yes_no"
	FieldLink     FieldType = "link"
	FieldImage    FieldType = "image"
	FieldFile     FieldType = "file"
	FieldTags     FieldType = "tags"
	FieldRepeat   FieldType = "repeat"
	FieldPerson   FieldType = "person" // the name of a person of the workspace
)

// Field is one field of a type. MaxRunes is the `max` of a text, and Max is the `max` of a number.
type Field struct {
	Name     string
	Type     FieldType
	Label    string
	Help     string
	Unit     string
	Currency string
	To       string
	OnRemove string
	Was      string
	Required bool
	Index    bool
	Default  json.RawMessage
	Options  []string
	Max, Min *float64
	Decimals *int
	MaxRunes int
	// MaxMB is the `max_mb` of an image or a file, and Accept the kinds of a file.
	MaxMB  int
	Accept []string
}

// Scope says which records of a type a person sees. Empty is ScopeShared.
type Scope string

// The scopes of a type.
const (
	ScopeShared     Scope = "shared"
	ScopeEachPerson Scope = "each_person"
)

// Type is one record type. Title is empty when the id names a record.
type Type struct {
	Name   string
	Label  string
	Title  string
	Sort   string
	Was    string
	Drop   []string
	Remove bool
	Emit   []string // the changes that start an event
	Fields []Field
	Scope  Scope
	// noOwner marks an applied table from before the owner column.
	noOwner bool
	// Snapshot tunes the fast copy of the records. It changes no table.
	Snapshot *SnapshotSpec
}

// SnapshotSpec is the `snapshot` of a type. Every is a duration from 1m to 24h, and Sort names a date, datetime, or number field.
type SnapshotSpec struct {
	Off   bool   `json:"off,omitempty"`
	Every string `json:"every,omitempty"`
	Sort  string `json:"sort,omitempty"`
}

// The changes that `emit` of a type can name.
const (
	EmitCreated = "created"
	EmitChanged = "changed"
	EmitRemoved = "removed"
)

// Spec is the `records` block of an app description. It keeps the order of the keys.
type Spec struct{ types []Type }

// SpecError holds each fault of a records block.
type SpecError struct{ Fields []core.FieldError }

// FieldValueError is a value that a field does not take.
type FieldValueError struct{ Field, Message string }

// Repeat is a subset of an RFC 5545 rule. Until is a date, such as 2026-12-31.
type Repeat struct {
	Freq       string
	Interval   int
	Count      int
	ByDay      []string
	ByMonthDay []int
	Until      string
}

// fieldJSON is the wire form of a field. Max is a rune count or a number.
type fieldJSON struct {
	Type     FieldType       `json:"type"`
	Label    string          `json:"label,omitempty"`
	Help     string          `json:"help,omitempty"`
	Required bool            `json:"required,omitempty"`
	Default  json.RawMessage `json:"default,omitempty"`
	Index    bool            `json:"index,omitempty"`
	Was      string          `json:"was,omitempty"`
	Unit     string          `json:"unit,omitempty"`
	Currency string          `json:"currency,omitempty"`
	Options  []string        `json:"options,omitempty"`
	To       string          `json:"to,omitempty"`
	OnRemove string          `json:"on_remove,omitempty"`
	Min      *float64        `json:"min,omitempty"`
	Max      *float64        `json:"max,omitempty"`
	Decimals *int            `json:"decimals,omitempty"`
	MaxMB    *int            `json:"max_mb,omitempty"`
	Accept   []string        `json:"accept,omitempty"`
}

// object is a JSON object with the order of its keys.
type object struct {
	keys []string
	vals map[string]json.RawMessage
}

// faults collects the faults of a block.
type faults []core.FieldError

const (
	maxTypes, maxFields        = 32, 100
	textRunes, textRunesLimit  = 1000, 10000
	longTextRunes              = 100000
	maxOptions, maxOptionRunes = 200, 100
	maxTags, maxTagRunes       = 50, 64
	maxSortKeys                = 3
	maxFileMB                  = 100
	ownerColumn                = "owner"
	actionLeft                 = "left" // of the feed: a record that left its owner
	onRemoveBlock              = "block"
	onRemoveClear              = "clear"
	defaultSort                = "-created_at"
	dateLayout                 = "2006-01-02"
	datetimeLayout             = "2006-01-02T15:04:05.000Z"
	rootField                  = "manifest.records"
)

var (
	nameRE     = regexp.MustCompile(`^[a-z][a-z0-9_]{0,30}$`)
	recordIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	numberRE   = regexp.MustCompile(`^-?[0-9]{1,30}(\.[0-9]{1,30})?([eE][+-]?[0-9]{1,2})?$`)
	daysRE     = regexp.MustCompile(`^([0-9]{1,9})d(.*)$`)
	byDayRE    = regexp.MustCompile(`^([+-]?[1-9][0-9]?)?(MO|TU|WE|TH|FR|SA|SU)$`)

	reservedFields = []string{"id", "type", "revision", "created_at", "updated_at", "title", "owner", "viewer"}         //nolint:gochecknoglobals // read-only: names that Trebi uses
	typeKeys       = []string{"label", "title", "sort", "was", "drop", "remove", "emit", "fields", "snapshot", "scope"} //nolint:gochecknoglobals // read-only: keys of a type
	commonKeys     = []string{"type", "label", "help", "required", "default", "index", "was"}                           //nolint:gochecknoglobals // read-only: keys of each field
	typeOptions    = map[FieldType][]string{                                                                            //nolint:gochecknoglobals // read-only: keys of one field type
		FieldText: {"max"}, FieldLongText: {"max"}, FieldNumber: {"unit", "min", "max", "decimals"}, FieldMoney: {"currency"},
		FieldDate: nil, FieldDatetime: nil, FieldDuration: nil, FieldChoice: {"options"}, FieldYesNo: nil,
		FieldLink: {"to", "on_remove"}, FieldImage: {"max_mb"}, FieldFile: {"max_mb", "accept"}, FieldTags: {"options"}, FieldRepeat: nil, FieldPerson: nil,
	}
	imageExts = []string{".png", ".jpg", ".jpeg", ".gif", ".webp", ".heic", ".avif"}     //nolint:gochecknoglobals // read-only: image extensions
	fileKinds = []string{"image", "pdf", "text", "csv", "json", "zip", "audio", "video"} //nolint:gochecknoglobals // read-only: kinds of `accept`
	weekdays  = []string{"MO", "TU", "WE", "TH", "FR", "SA", "SU"}                       //nolint:gochecknoglobals // read-only: RFC 5545 days, Monday first
)

// ParseSpec decodes and checks a records block. It gives one FieldError for each fault.
func ParseSpec(raw json.RawMessage) (Spec, []core.FieldError) {
	var f faults
	var s Spec
	if len(raw) == 0 || isNull(raw) {
		return s, nil
	}
	block, err := parseObject(raw)
	if err != nil {
		f.add(rootField, err.Error())
		return s, f
	}
	if len(block.keys) > maxTypes {
		f.add(rootField, fmt.Sprintf("has %d types; the limit is %d", len(block.keys), maxTypes))
		return s, f
	}
	for _, name := range block.keys {
		s.types = append(s.types, f.parseType(name, block.vals[name]))
	}
	for _, t := range s.types {
		at := rootField + "." + t.Name
		if t.Was != "" && slices.Contains(block.keys, t.Was) {
			if other, ok := s.Type(t.Was); ok {
				f.add(at+".was", fmt.Sprintf("%q is still a type", other.Name))
			}
		}
		for _, fd := range t.Fields {
			if _, ok := s.Type(fd.To); fd.Type == FieldLink && fd.To != "" && !ok {
				f.add(at+".fields."+fd.Name+".to", fmt.Sprintf("%q is not a record type", fd.To))
			}
		}
	}
	if len(f) > 0 {
		return Spec{}, f
	}
	return s, nil
}

// Type gives the type of a name. A type with remove is not one.
func (s Spec) Type(name string) (Type, bool) {
	for _, t := range s.types {
		if t.Name == name && !t.Remove {
			return t, true
		}
	}
	return Type{}, false
}

// Types lists the types in the order of the block, without the types with remove.
func (s Spec) Types() []Type {
	return slices.DeleteFunc(slices.Clone(s.types), func(t Type) bool { return t.Remove })
}

// Removed reports whether the block deletes the type of a name.
func (s Spec) Removed(name string) bool {
	return slices.ContainsFunc(s.types, func(t Type) bool { return t.Name == name && t.Remove })
}

// IsZero reports an app description with no records block. JSON then leaves the key out.
func (s Spec) IsZero() bool { return len(s.types) == 0 }

// Hash is the sha256 of the types as they are after a migration: the keys was, drop, and remove do not count. An empty spec gives "".
func (s Spec) Hash() string {
	live := s.live()
	if len(live.types) == 0 {
		return ""
	}
	raw, err := json.Marshal(live)
	if err != nil {
		return "" // each default passed its field, so the spec marshals
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// EachPerson reports whether a type shows each person only their own records.
func (s Spec) EachPerson() bool {
	return slices.ContainsFunc(s.Types(), func(t Type) bool { return t.Scope == ScopeEachPerson })
}

// Emits reports whether a type starts events.
func (s Spec) Emits() bool {
	return slices.ContainsFunc(s.Types(), func(t Type) bool { return len(t.Emit) > 0 })
}

// Info is the answer of the records root. counts holds the number of records of each type. The caller sets AppVersion.
func (s Spec) Info(counts map[string]int64) core.RecordTypes {
	out := core.RecordTypes{Types: []core.RecordTypeInfo{}}
	for _, t := range s.Types() {
		info := core.RecordTypeInfo{Name: t.Name, Label: t.Label, Title: t.Title, Sort: t.Sort, Count: counts[t.Name], Fields: []core.RecordFieldInfo{}}
		for _, f := range t.Fields {
			fi := core.RecordFieldInfo{Name: f.Name, Label: f.Label, Type: string(f.Type), Required: f.Required, Unit: f.Unit,
				Currency: f.Currency, Options: f.Options, To: f.To, OnRemove: f.OnRemove, Max: f.Max, Min: f.Min, Decimals: f.Decimals}
			if f.MaxRunes > 0 {
				n := float64(f.MaxRunes)
				fi.Max = &n
			}
			if f.Type == FieldImage || f.Type == FieldFile {
				fi.MaxMB, fi.Accept = int(f.MaxBytes()>>20), f.Accepts()
			}
			info.Fields = append(info.Fields, fi)
		}
		out.Types = append(out.Types, info)
	}
	return out
}

// MarshalJSON writes the block with its keys in order.
func (s Spec) MarshalJSON() ([]byte, error) {
	return writeObject(len(s.types), func(i int) (string, any) { return s.types[i].Name, s.types[i] })
}

// UnmarshalJSON reads a block with ParseSpec. The error is a *SpecError.
func (s *Spec) UnmarshalJSON(b []byte) error {
	v, errs := ParseSpec(b)
	if len(errs) > 0 {
		return &SpecError{Fields: errs}
	}
	*s = v
	return nil
}

// live is the spec without its migration steps.
func (s Spec) live() Spec {
	var out Spec
	for _, t := range s.Types() {
		t.Was, t.Drop, t.Emit, t.Snapshot = "", nil, nil, nil // emit and snapshot change no table
		t.noOwner = false
		t.Fields = slices.Clone(t.Fields)
		for i := range t.Fields {
			t.Fields[i].Was = ""
		}
		out.types = append(out.types, t)
	}
	return out
}

// MarshalJSON writes a type with its fields in order.
func (t Type) MarshalJSON() ([]byte, error) {
	var fields json.RawMessage
	if len(t.Fields) > 0 {
		var err error
		if fields, err = writeObject(len(t.Fields), func(i int) (string, any) { return t.Fields[i].Name, t.Fields[i] }); err != nil {
			return nil, err
		}
	}
	return json.Marshal(struct {
		Label    string          `json:"label,omitempty"`
		Title    string          `json:"title,omitempty"`
		Sort     string          `json:"sort,omitempty"`
		Was      string          `json:"was,omitempty"`
		Drop     []string        `json:"drop,omitempty"`
		Remove   bool            `json:"remove,omitempty"`
		Emit     []string        `json:"emit,omitempty"`
		Fields   json.RawMessage `json:"fields,omitempty"`
		Snapshot *SnapshotSpec   `json:"snapshot,omitempty"`
		Scope    Scope           `json:"scope,omitempty"`
	}{t.Label, t.Title, t.Sort, t.Was, t.Drop, t.Remove, t.Emit, fields, t.Snapshot, t.Scope})
}

// Field gives the field of a name.
func (t Type) Field(name string) (Field, bool) {
	i := slices.IndexFunc(t.Fields, func(f Field) bool { return f.Name == name })
	if i < 0 {
		return Field{}, false
	}
	return t.Fields[i], true
}

// MarshalJSON writes a field as the block has it.
func (f Field) MarshalJSON() ([]byte, error) {
	w := fieldJSON{Type: f.Type, Label: f.Label, Help: f.Help, Required: f.Required, Default: f.Default, Index: f.Index, Was: f.Was,
		Unit: f.Unit, Currency: f.Currency, Options: f.Options, To: f.To, OnRemove: f.OnRemove, Min: f.Min, Max: f.Max, Decimals: f.Decimals, Accept: f.Accept}
	if f.MaxMB > 0 {
		w.MaxMB = &f.MaxMB
	}
	if f.MaxRunes > 0 {
		n := float64(f.MaxRunes)
		w.Max = &n
	}
	return json.Marshal(w)
}

// Store checks a JSON value or a text form, and gives the value to store: a string, a float64, an int64, or nil for no value. The error is a *FieldValueError.
func (f Field) Store(raw json.RawMessage) (any, error) {
	if len(raw) == 0 || isNull(raw) {
		return nil, nil
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	err := dec.Decode(&v)
	if err == nil {
		v, err = f.value(v)
	}
	if err != nil {
		return nil, &FieldValueError{Field: f.Name, Message: err.Error()}
	}
	return v, nil
}

// Wire gives the JSON value of a stored value.
func (f Field) Wire(v any) json.RawMessage {
	if b, ok := v.([]byte); ok {
		v = string(b)
	}
	switch x := v.(type) {
	case int64:
		switch f.Type {
		case FieldYesNo:
			v = x != 0
		case FieldMoney:
			s := new(big.Rat).SetFrac(big.NewInt(x), pow10(f.Scale())).FloatString(f.Scale())
			if strings.Contains(s, ".") {
				s = strings.TrimSuffix(strings.TrimRight(s, "0"), ".")
			}
			return json.RawMessage(s)
		}
	case string:
		if f.Type == FieldTags {
			return json.RawMessage(x)
		}
	}
	out, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage("null")
	}
	return out
}

// Scale is the number of decimals of the currency of a money field.
func (f Field) Scale() int {
	unit, err := currency.ParseISO(f.Currency)
	if err != nil {
		return 2
	}
	scale, _ := currency.Standard.Rounding(unit)
	return scale
}

// value checks one decoded JSON value.
func (f Field) value(v any) (any, error) { //nolint:gocyclo // one case for each field type
	text, isText := v.(string)
	if n, ok := v.(json.Number); ok {
		switch f.Type {
		case FieldNumber, FieldMoney, FieldDuration:
			text, isText = n.String(), true
		}
	}
	switch f.Type {
	case FieldYesNo:
		return yesNo(v)
	case FieldTags:
		return f.tags(v)
	}
	if !isText {
		return nil, errors.New("must be " + f.wants())
	}
	switch f.Type {
	case FieldText, FieldLongText, FieldPerson:
		return f.text(text)
	case FieldNumber:
		return f.number(text)
	case FieldMoney:
		return f.money(text)
	case FieldDuration:
		return duration(text)
	case FieldDate:
		if _, err := time.Parse(dateLayout, text); err != nil {
			return nil, errors.New("must be " + f.wants())
		}
	case FieldDatetime:
		t, err := time.Parse(time.RFC3339Nano, text)
		if err != nil || t.UTC().Year() < 0 || t.UTC().Year() > 9999 {
			return nil, errors.New("must be " + f.wants())
		}
		return t.UTC().Format(datetimeLayout), nil
	case FieldChoice:
		if !slices.Contains(f.Options, text) {
			return nil, f.notAnOption(text)
		}
	case FieldLink:
		if !recordIDRE.MatchString(text) {
			return nil, errors.New("must be " + f.wants())
		}
	case FieldImage, FieldFile:
		return f.filePath(text)
	case FieldRepeat:
		r, err := ParseRepeat(text)
		if err != nil {
			return nil, err
		}
		return r.String(), nil
	}
	return text, nil
}

// wants says which value the field takes.
func (f Field) wants() string {
	switch f.Type {
	case FieldNumber, FieldMoney:
		return "a number"
	case FieldDate:
		return "a date, such as 2026-12-20"
	case FieldDatetime:
		return "a date and time, such as 2026-12-20T13:05:00Z"
	case FieldDuration:
		return "a duration, such as 90, 45m, 1h30m, or 2d"
	case FieldLink:
		return "the id of a record"
	case FieldPerson:
		return "the name of a person"
	}
	return "text"
}

func (f Field) text(s string) (any, error) {
	if f.Type == FieldText || f.Type == FieldPerson {
		s = strings.TrimSpace(s)
		if strings.ContainsRune(s, 0) {
			return nil, errors.New("must not hold a NUL character")
		}
	}
	if limit := cmp.Or(f.MaxRunes, textRunes); utf8.RuneCountInString(s) > limit {
		return nil, fmt.Errorf("must be at most %d characters", limit)
	}
	if s == "" {
		return nil, nil
	}
	return s, nil
}

func (f Field) number(s string) (any, error) {
	n, err := strconv.ParseFloat(s, 64)
	if !numberRE.MatchString(s) || err != nil || math.IsInf(n, 0) {
		return nil, errors.New("must be " + f.wants())
	}
	if f.Min != nil && n < *f.Min {
		return nil, fmt.Errorf("must be at least %v", *f.Min)
	}
	if f.Max != nil && n > *f.Max {
		return nil, fmt.Errorf("must be at most %v", *f.Max)
	}
	if f.Decimals != nil {
		if _, frac, _ := strings.Cut(strconv.FormatFloat(n, 'f', -1, 64), "."); len(frac) > *f.Decimals {
			return nil, fmt.Errorf("must have at most %d decimals", *f.Decimals)
		}
	}
	return n, nil
}

// money gives the amount in minor units.
func (f Field) money(s string) (any, error) {
	r, ok := new(big.Rat).SetString(s)
	if !numberRE.MatchString(s) || !ok {
		return nil, errors.New("must be " + f.wants())
	}
	r.Mul(r, new(big.Rat).SetInt(pow10(f.Scale())))
	if !r.IsInt() {
		return nil, fmt.Errorf("must have at most %d decimals for %s", f.Scale(), f.Currency)
	}
	if !r.Num().IsInt64() {
		return nil, errors.New("is too large")
	}
	return r.Num().Int64(), nil
}

func (f Field) tags(v any) (any, error) {
	var tags []string
	switch x := v.(type) {
	case string:
		if strings.TrimSpace(x) != "" {
			tags = strings.Split(x, ",")
		}
	case []any:
		for _, item := range x {
			s, ok := item.(string)
			if !ok {
				return nil, errors.New("must be a list of text")
			}
			tags = append(tags, s)
		}
	default:
		return nil, errors.New("must be a list of text")
	}
	if len(tags) > maxTags {
		return nil, fmt.Errorf("must have at most %d tags", maxTags)
	}
	for i := range tags {
		tags[i] = strings.TrimSpace(tags[i])
		switch n := utf8.RuneCountInString(tags[i]); {
		case n == 0 || n > maxTagRunes:
			return nil, fmt.Errorf("each tag must be 1 to %d characters", maxTagRunes)
		case slices.Contains(tags[:i], tags[i]):
			return nil, fmt.Errorf("%q is listed twice", tags[i])
		case len(f.Options) > 0 && !slices.Contains(f.Options, tags[i]):
			return nil, f.notAnOption(tags[i])
		}
	}
	if len(tags) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(tags)
	return string(raw), err
}

func (f Field) notAnOption(s string) error {
	return fmt.Errorf("%q is not one of: %s", s, strings.Join(f.Options, ", "))
}

// MaxBytes is the most bytes of an upload to an image or a file field.
func (f Field) MaxBytes() int64 {
	switch {
	case f.MaxMB > 0:
		return int64(f.MaxMB) << 20
	case f.Type == FieldImage:
		return 15 << 20
	}
	return 25 << 20
}

// Accepts gives the kinds of file that an image or a file field takes.
func (f Field) Accepts() []string {
	switch {
	case f.Type == FieldImage:
		return []string{"image"}
	case len(f.Accept) > 0:
		return f.Accept
	}
	return []string{"image", "pdf"}
}

// filePath checks a path under files/ of the data folder.
func (f Field) filePath(s string) (any, error) {
	if !strings.HasPrefix(s, "files/") || path.Clean(s) != s || strings.ContainsAny(s, "\\\x00") {
		return nil, errors.New("must be a file path under files/, such as files/car-1.jpg")
	}
	if f.Type == FieldImage && !slices.Contains(imageExts, strings.ToLower(path.Ext(s))) {
		return nil, errors.New("must be an image file: " + strings.Join(imageExts, ", "))
	}
	return s, nil
}

// ParseRepeat reads a rule such as FREQ=MONTHLY;INTERVAL=6.
func ParseRepeat(s string) (Repeat, error) { //nolint:gocyclo // one case for each key and each rule
	r := Repeat{Interval: 1}
	seen := map[string]bool{}
	for _, part := range strings.Split(s, ";") {
		key, val, ok := strings.Cut(part, "=")
		if !ok || seen[key] {
			return Repeat{}, fmt.Errorf("%q is not a repeat rule, such as FREQ=MONTHLY;INTERVAL=6", s)
		}
		seen[key] = true
		ok = true
		switch key {
		case "FREQ":
			r.Freq, ok = val, slices.Contains([]string{"DAILY", "WEEKLY", "MONTHLY", "YEARLY"}, val)
		case "INTERVAL":
			r.Interval, ok = count(val)
		case "COUNT":
			r.Count, ok = count(val)
		case "UNTIL":
			t, err := time.Parse("20060102", val)
			if err != nil {
				t, err = time.Parse(dateLayout, val)
			}
			r.Until, ok = t.Format(dateLayout), err == nil
		case "BYDAY":
			r.ByDay = strings.Split(val, ",")
			ok = !slices.ContainsFunc(r.ByDay, func(d string) bool { return !byDayRE.MatchString(d) })
		case "BYMONTHDAY":
			for _, d := range strings.Split(val, ",") {
				n, err := strconv.Atoi(d)
				if err != nil || n == 0 || n < -31 || n > 31 {
					ok = false
				}
				r.ByMonthDay = append(r.ByMonthDay, n)
			}
		default:
			return Repeat{}, fmt.Errorf("a repeat rule does not take %s", key)
		}
		if !ok {
			return Repeat{}, fmt.Errorf("%s=%s is not valid", key, val)
		}
	}
	ordinal := slices.ContainsFunc(r.ByDay, func(d string) bool { return len(d) > 2 })
	switch {
	case r.Freq == "":
		return Repeat{}, errors.New("a repeat rule needs FREQ")
	case r.Count > 0 && r.Until != "":
		return Repeat{}, errors.New("a repeat rule takes COUNT or UNTIL, not both")
	case ordinal && r.Freq != "MONTHLY" && r.Freq != "YEARLY":
		return Repeat{}, errors.New("a numbered day needs FREQ=MONTHLY or FREQ=YEARLY")
	case len(r.ByMonthDay) > 0 && r.Freq == "WEEKLY":
		return Repeat{}, errors.New("BYMONTHDAY does not go with FREQ=WEEKLY")
	}
	return r, nil
}

// String writes the rule with its keys in a fixed order.
func (r Repeat) String() string {
	out := []string{"FREQ=" + r.Freq}
	if r.Interval > 1 {
		out = append(out, "INTERVAL="+strconv.Itoa(r.Interval))
	}
	if len(r.ByDay) > 0 {
		out = append(out, "BYDAY="+strings.Join(r.ByDay, ","))
	}
	if len(r.ByMonthDay) > 0 {
		days := make([]string, len(r.ByMonthDay))
		for i, d := range r.ByMonthDay {
			days[i] = strconv.Itoa(d)
		}
		out = append(out, "BYMONTHDAY="+strings.Join(days, ","))
	}
	if r.Count > 0 {
		out = append(out, "COUNT="+strconv.Itoa(r.Count))
	}
	if r.Until != "" {
		out = append(out, "UNTIL="+strings.ReplaceAll(r.Until, "-", ""))
	}
	return strings.Join(out, ";")
}

// Next gives the date of the rule after after, which is a date of the rule. COUNT is the number of dates that remain, after included.
func (r Repeat) Next(after time.Time) (time.Time, bool) {
	if r.Count == 1 {
		return time.Time{}, false
	}
	// start is the first day of the period of after.
	y, m, d := after.Date()
	start := time.Date(y, m, d, after.Hour(), after.Minute(), after.Second(), after.Nanosecond(), after.Location())
	switch r.Freq {
	case "WEEKLY":
		start = start.AddDate(0, 0, -mondayFirst(after))
	case "MONTHLY":
		start = start.AddDate(0, 0, 1-d)
	case "YEARLY":
		start = start.AddDate(0, 0, 1-after.YearDay())
	}
	step := max(r.Interval, 1)
	for i := range 500 { // a rule with no date in 500 periods has none
		var from, to time.Time
		switch n := i * step; r.Freq {
		case "DAILY":
			from = start.AddDate(0, 0, n)
			to = from.AddDate(0, 0, 1)
		case "WEEKLY":
			from = start.AddDate(0, 0, 7*n)
			to = from.AddDate(0, 0, 7)
		case "MONTHLY":
			from = start.AddDate(0, n, 0)
			to = from.AddDate(0, 1, 0)
		default:
			from = start.AddDate(n, 0, 0)
			to = from.AddDate(1, 0, 0)
		}
		for day := from; day.Before(to); day = day.AddDate(0, 0, 1) {
			if !day.After(after) || !r.on(day, after) {
				continue
			}
			if r.Until != "" && day.Format(dateLayout) > r.Until {
				return time.Time{}, false
			}
			return day, true
		}
	}
	return time.Time{}, false
}

// on reports whether day of a period is a date of the rule. anchor gives the parts that the rule does not name.
func (r Repeat) on(day, anchor time.Time) bool { //nolint:gocyclo // one check for each part of the rule
	if len(r.ByDay) == 0 && len(r.ByMonthDay) == 0 {
		switch r.Freq {
		case "WEEKLY":
			return day.Weekday() == anchor.Weekday()
		case "MONTHLY":
			return day.Day() == anchor.Day()
		case "YEARLY":
			return day.Month() == anchor.Month() && day.Day() == anchor.Day()
		}
		return true
	}
	if len(r.ByMonthDay) > 0 {
		last := time.Date(day.Year(), day.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
		if !slices.ContainsFunc(r.ByMonthDay, func(n int) bool { return n == day.Day() || n == day.Day()-last-1 }) {
			return false
		}
	}
	if len(r.ByDay) == 0 {
		return true
	}
	// pos and size place day in its month or its year, for a numbered day.
	pos, size := day.Day(), time.Date(day.Year(), day.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
	if r.Freq == "YEARLY" {
		pos, size = day.YearDay(), time.Date(day.Year(), 12, 31, 0, 0, 0, 0, time.UTC).YearDay()
	}
	return slices.ContainsFunc(r.ByDay, func(rule string) bool {
		m := byDayRE.FindStringSubmatch(rule)
		if m == nil || m[2] != weekdays[mondayFirst(day)] {
			return false
		}
		n, _ := strconv.Atoi(m[1]) // empty is each such day
		return n == 0 || n == (pos-1)/7+1 || n == -((size-pos)/7+1)
	})
}

// Error joins the faults.
func (e *SpecError) Error() string {
	out := make([]string, len(e.Fields))
	for i, f := range e.Fields {
		out[i] = f.Field + ": " + f.Message
	}
	return strings.Join(out, "; ")
}

// Error names the field and its fault.
func (e *FieldValueError) Error() string { return e.Field + ": " + e.Message }

func (f *faults) add(field, msg string) {
	*f = append(*f, core.FieldError{Field: field, Message: msg})
}

func (f *faults) parseType(name string, raw json.RawMessage) Type { //nolint:gocyclo // one check for each rule of the block
	at := rootField + "." + name
	t := Type{Name: name}
	if !nameRE.MatchString(name) || strings.HasPrefix(name, "sqlite_") {
		f.add(at, fmt.Sprintf("%q must match %s and not start with sqlite_", name, nameRE))
	}
	o, err := parseObject(raw)
	if err != nil {
		f.add(at, err.Error())
		return t
	}
	var w struct {
		Label, Title, Sort, Was string
		Scope                   Scope
		Drop, Emit              []string
		Remove                  bool
	}
	for _, k := range o.keys {
		if !slices.Contains(typeKeys, k) {
			f.add(at+"."+k, "is not a key of a type")
		}
	}
	for k, dst := range map[string]any{"label": &w.Label, "title": &w.Title, "sort": &w.Sort, "was": &w.Was, "drop": &w.Drop, "remove": &w.Remove, "emit": &w.Emit, "scope": &w.Scope} {
		if v, ok := o.vals[k]; ok && json.Unmarshal(v, dst) != nil {
			f.add(at+"."+k, "has a value of the wrong kind")
		}
	}
	t.Label, t.Title, t.Sort, t.Was, t.Drop, t.Remove = w.Label, w.Title, w.Sort, w.Was, w.Drop, w.Remove
	if t.Was != "" && (!nameRE.MatchString(t.Was) || t.Was == name) {
		f.add(at+".was", "must be the old name of the type")
	}
	if t.Remove {
		return Type{Name: name, Remove: true}
	}
	for _, a := range w.Emit {
		if a != EmitCreated && a != EmitChanged && a != EmitRemoved {
			f.add(at+".emit", fmt.Sprintf("%q must be created, changed, or removed", a))
		}
	}
	t.Emit = w.Emit
	switch w.Scope {
	case "", ScopeShared: // the default stays empty, so that it changes no hash
	case ScopeEachPerson:
		t.Scope = w.Scope
	default:
		f.add(at+".scope", fmt.Sprintf("%q must be shared or each_person", w.Scope))
	}
	var fields object
	if v, ok := o.vals["fields"]; ok {
		if fields, err = parseObject(v); err != nil {
			f.add(at+".fields", err.Error())
			return t
		}
	}
	if n := len(fields.keys); n == 0 || n > maxFields {
		f.add(at+".fields", fmt.Sprintf("must have 1 to %d fields", maxFields))
		return t
	}
	for _, k := range fields.keys {
		t.Fields = append(t.Fields, f.parseField(at+".fields."+k, k, fields.vals[k]))
	}
	f.checkNames(at, &t, fields.keys)
	if v, ok := o.vals["snapshot"]; ok {
		t.Snapshot = f.parseSnapshot(at+".snapshot", v, t)
	}
	return t
}

func (f *faults) parseSnapshot(at string, raw json.RawMessage, t Type) *SnapshotSpec {
	var s SnapshotSpec
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&s) != nil {
		f.add(at, "takes off, every, and sort")
		return nil
	}
	if d, err := time.ParseDuration(s.Every); s.Every != "" && (err != nil || d < time.Minute || d > 24*time.Hour) {
		f.add(at+".every", "must be a duration from 1m to 24h")
	}
	if s.Sort != "" {
		if fd, _ := t.Field(s.Sort); fd.Type != FieldDate && fd.Type != FieldDatetime && fd.Type != FieldNumber {
			f.add(at+".sort", fmt.Sprintf("%q is not a date, date and time, or number field", s.Sort))
		}
	}
	return &s
}

// checkNames checks each key of a type that names a field, and sets the defaults.
func (f *faults) checkNames(at string, t *Type, fields []string) { //nolint:gocyclo // one check for each key that names a field
	for _, fd := range t.Fields {
		if fd.Was != "" && slices.Contains(fields, fd.Was) {
			f.add(at+".fields."+fd.Name+".was", fmt.Sprintf("%q is still a field", fd.Was))
		}
	}
	for _, d := range t.Drop {
		if !nameRE.MatchString(d) || slices.Contains(fields, d) {
			f.add(at+".drop", fmt.Sprintf("%q must be the name of a field that is gone", d))
		}
	}
	t.Label = cmp.Or(t.Label, labelOf(t.Name))
	if t.Title == "" {
		if i := slices.IndexFunc(t.Fields, func(fd Field) bool { return fd.Type == FieldText }); i >= 0 {
			t.Title = t.Fields[i].Name
		}
	} else if _, ok := t.Field(t.Title); !ok {
		f.add(at+".title", fmt.Sprintf("%q is not a field", t.Title))
	}
	t.Sort = cmp.Or(t.Sort, defaultSort)
	keys := strings.Split(t.Sort, ",")
	if len(keys) > maxSortKeys {
		f.add(at+".sort", fmt.Sprintf("takes at most %d keys", maxSortKeys))
	}
	for _, k := range keys {
		k = strings.TrimPrefix(k, "-")
		if _, ok := t.Field(k); !ok && k != "id" && k != "created_at" && k != "updated_at" {
			f.add(at+".sort", fmt.Sprintf("%q is not a field", k))
		}
	}
}

func (f *faults) parseField(at, name string, raw json.RawMessage) Field { //nolint:gocyclo // one check for each rule of the block
	out := Field{Name: name}
	if !nameRE.MatchString(name) {
		f.add(at, fmt.Sprintf("%q must match %s", name, nameRE))
	} else if slices.Contains(reservedFields, name) {
		f.add(at, fmt.Sprintf("%q is a name that Trebi uses", name))
	}
	o, err := parseObject(raw)
	if err != nil {
		f.add(at, err.Error())
		return out
	}
	var w fieldJSON
	if err := json.Unmarshal(raw, &w); err != nil {
		var te *json.UnmarshalTypeError
		if errors.As(err, &te) {
			f.add(at+"."+te.Field, "has a value of the wrong kind")
		} else {
			f.add(at, "is not valid")
		}
		return out
	}
	options, known := typeOptions[w.Type]
	if !known {
		f.add(at+".type", fmt.Sprintf("%q is not a field type", w.Type))
		return out
	}
	for _, k := range o.keys {
		if !slices.Contains(commonKeys, k) && !slices.Contains(options, k) {
			f.add(at+"."+k, fmt.Sprintf("is not a key of a %s field", w.Type))
		}
	}
	out = Field{Name: name, Type: w.Type, Label: cmp.Or(w.Label, labelOf(name)), Help: w.Help, Required: w.Required, Index: w.Index, Was: w.Was,
		Unit: w.Unit, Currency: w.Currency, Options: w.Options, To: w.To, OnRemove: w.OnRemove, Min: w.Min, Max: w.Max, Decimals: w.Decimals}
	if w.Was != "" && (!nameRE.MatchString(w.Was) || w.Was == name) {
		f.add(at+".was", "must be the old name of the field")
	}
	f.checkOptions(at, w, &out)
	if len(w.Options) > maxOptions || slices.ContainsFunc(w.Options, func(s string) bool { return s == "" || utf8.RuneCountInString(s) > maxOptionRunes }) {
		f.add(at+".options", fmt.Sprintf("must be 1 to %d texts of at most %d characters", maxOptions, maxOptionRunes))
	}
	if len(w.Default) > 0 && !isNull(w.Default) {
		out.Default = w.Default
		if _, err := out.Store(w.Default); err != nil {
			var ve *FieldValueError
			if errors.As(err, &ve) {
				f.add(at+".default", ve.Message)
			}
		}
	}
	return out
}

// checkOptions checks the keys of one field type, and sets their defaults in out.
func (f *faults) checkOptions(at string, w fieldJSON, out *Field) { //nolint:gocyclo // one case for each field type
	switch w.Type {
	case FieldText, FieldLongText:
		def, limit := textRunes, textRunesLimit
		if w.Type == FieldLongText {
			def, limit = longTextRunes, longTextRunes
		}
		out.Max, out.MaxRunes = nil, def
		if w.Max != nil {
			if *w.Max != math.Trunc(*w.Max) || *w.Max < 1 || *w.Max > float64(limit) {
				f.add(at+".max", fmt.Sprintf("must be a whole number from 1 to %d", limit))
			} else {
				out.MaxRunes = int(*w.Max)
			}
		}
	case FieldNumber:
		if w.Decimals != nil && (*w.Decimals < 0 || *w.Decimals > 6) {
			f.add(at+".decimals", "must be from 0 to 6")
		}
		if w.Min != nil && w.Max != nil && *w.Min > *w.Max {
			f.add(at+".min", "must not be more than max")
		}
	case FieldMoney:
		if unit, err := currency.ParseISO(w.Currency); err != nil || unit.String() != w.Currency {
			f.add(at+".currency", "must be a currency code, such as BRL")
		}
	case FieldImage, FieldFile:
		if w.MaxMB != nil {
			if *w.MaxMB < 1 || *w.MaxMB > maxFileMB {
				f.add(at+".max_mb", fmt.Sprintf("must be a whole number from 1 to %d", maxFileMB))
			} else {
				out.MaxMB = *w.MaxMB
			}
		}
		if w.Accept != nil && (len(w.Accept) == 0 || slices.ContainsFunc(w.Accept, func(k string) bool { return !slices.Contains(fileKinds, k) })) {
			f.add(at+".accept", "must list one or more of: "+strings.Join(fileKinds, ", "))
		}
		out.Accept = w.Accept
	case FieldChoice:
		if len(w.Options) == 0 {
			f.add(at+".options", "is required")
		}
	case FieldLink:
		if w.To == "" {
			f.add(at+".to", "is required")
		}
		out.OnRemove = cmp.Or(w.OnRemove, onRemoveBlock)
		if out.OnRemove != onRemoveBlock && out.OnRemove != onRemoveClear {
			f.add(at+".on_remove", "must be block or clear")
		}
	}
}

// parseObject reads a JSON object and keeps the order of its keys.
func parseObject(raw []byte) (object, error) {
	o := object{vals: map[string]json.RawMessage{}}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return o, errors.New("must be an object")
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return o, errors.New("is not valid JSON")
		}
		key, _ := t.(string) // the token in the place of a key is a string
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return o, errors.New("is not valid JSON")
		}
		if _, twice := o.vals[key]; twice {
			return o, fmt.Errorf("has the key %q twice", key)
		}
		o.keys, o.vals[key] = append(o.keys, key), v
	}
	if _, err := dec.Token(); err != nil && !errors.Is(err, io.EOF) {
		return o, errors.New("is not valid JSON")
	}
	return o, nil
}

// writeObject writes n pairs as a JSON object in order.
func writeObject(n int, pair func(int) (string, any)) ([]byte, error) {
	out := []byte{'{'}
	for i := range n {
		key, val := pair(i)
		k, err := json.Marshal(key)
		if err != nil {
			return nil, err
		}
		v, err := json.Marshal(val)
		if err != nil {
			return nil, err
		}
		if i > 0 {
			out = append(out, ',')
		}
		out = append(append(append(out, k...), ':'), v...)
	}
	return append(out, '}'), nil
}

func yesNo(v any) (any, error) {
	switch v {
	case true, "yes", "true", "1":
		return int64(1), nil
	case false, "no", "false", "0":
		return int64(0), nil
	}
	return nil, errors.New("must be yes or no")
}

// duration gives whole seconds.
func duration(s string) (any, error) {
	bad := errors.New("must be " + Field{Type: FieldDuration}.wants())
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		if n < 0 {
			return nil, bad
		}
		return n, nil
	}
	days := int64(0)
	if m := daysRE.FindStringSubmatch(s); m != nil {
		days, _ = strconv.ParseInt(m[1], 10, 64) // the regular expression admits digits only
		s = cmp.Or(m[2], "0s")
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 || d%time.Second != 0 {
		return nil, bad
	}
	return days*86400 + int64(d/time.Second), nil
}

// labelOf makes "Next due" from next_due.
func labelOf(name string) string {
	s := strings.ReplaceAll(name, "_", " ")
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func isNull(raw []byte) bool { return string(bytes.TrimSpace(raw)) == "null" }

func pow10(n int) *big.Int { return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(n)), nil) }

// mondayFirst is the day of the week from 0 for Monday.
func mondayFirst(t time.Time) int { return (int(t.Weekday()) + 6) % 7 }

// count reads an INTERVAL or a COUNT.
func count(s string) (int, bool) {
	n, err := strconv.Atoi(s)
	return n, err == nil && n >= 1 && n <= 999
}
