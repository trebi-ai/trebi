package artifacts

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// CanvasEntry is the entry file of a canvas when the manifest names none.
const CanvasEntry = "canvas.json"

// Limits of one canvas.
const (
	maxCanvasBoards = 200
	maxCanvasNotes  = 500
	maxBoardSide    = 20_000
)

// Note kinds of a canvas. A title1 note is the title of a row of boards.
const (
	NoteTitle = "title1"
	NoteText  = "note"
)

// Canvas is the parsed canvas.json of a canvas: artboards on one surface,
// with notes between them. It has the shape of the Claude canvas file, and
// unknown keys stay unused. Order lists every board.
type Canvas struct {
	V      int              `json:"v"`
	Title  string           `json:"title"`
	Boards map[string]Board `json:"boards"`
	Order  []string         `json:"order"`
	Notes  map[string]Note  `json:"notes"`
}

// Board is one artboard: an HTML file of the bundle at X, Y with size W, H.
type Board struct {
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	W     float64 `json:"w"`
	H     float64 `json:"h"`
	Title string  `json:"title"`
}

// Note is a text on the surface, a row title or a plain note.
type Note struct {
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
	Text string  `json:"text"`
	Kind string  `json:"kind"`
	MaxW float64 `json:"maxW"`
}

// canvasWire reads the numbers as text, so that each bad number gets its own error.
type canvasWire struct {
	V      json.Number                           `json:"v"`
	Title  string                                `json:"title"`
	Boards map[string]map[string]json.RawMessage `json:"boards"`
	Order  []string                              `json:"order"`
	Notes  map[string]map[string]json.RawMessage `json:"notes"`
}

// ParseCanvas reads and checks a canvas.json. files maps each path of the
// bundle to its MIME type. A board must be an HTML file of the bundle. A
// board that order does not list goes at the end, in path order.
func ParseCanvas(src []byte, files map[string]string) (Canvas, []FieldError) {
	var w canvasWire
	if err := json.Unmarshal(src, &w); err != nil {
		return Canvas{}, []FieldError{{Field: "canvas", Message: "is not valid: " + err.Error()}}
	}
	c := Canvas{Title: w.Title, Boards: map[string]Board{}, Notes: map[string]Note{}}
	var errs []FieldError
	if w.V != "" {
		v, err := strconv.Atoi(string(w.V))
		if err != nil {
			errs = append(errs, FieldError{Field: "canvas.v", Message: "must be a whole number"})
		}
		c.V = v
	}
	if len(w.Boards) > maxCanvasBoards {
		errs = append(errs, FieldError{Field: "canvas.boards", Message: fmt.Sprintf("has %d boards; the limit is %d", len(w.Boards), maxCanvasBoards)})
	}
	if len(w.Notes) > maxCanvasNotes {
		errs = append(errs, FieldError{Field: "canvas.notes", Message: fmt.Sprintf("has %d notes; the limit is %d", len(w.Notes), maxCanvasNotes)})
	}
	if len(errs) > 0 {
		return Canvas{}, errs
	}
	for _, p := range slices.Sorted(maps.Keys(w.Boards)) {
		b, berrs := parseBoard("canvas.boards."+p, p, w.Boards[p], files)
		errs = append(errs, berrs...)
		c.Boards[p] = b
	}
	for _, id := range slices.Sorted(maps.Keys(w.Notes)) {
		n, nerrs := parseNote("canvas.notes."+id, w.Notes[id])
		errs = append(errs, nerrs...)
		c.Notes[id] = n
	}
	seen := map[string]bool{}
	for i, p := range w.Order {
		switch _, ok := c.Boards[p]; {
		case !ok:
			errs = append(errs, FieldError{Field: fmt.Sprintf("canvas.order[%d]", i), Message: fmt.Sprintf("%q is not a board", p)})
		case seen[p]:
			errs = append(errs, FieldError{Field: fmt.Sprintf("canvas.order[%d]", i), Message: fmt.Sprintf("%q is listed twice", p)})
		default:
			c.Order = append(c.Order, p)
		}
		seen[p] = true
	}
	for _, p := range slices.Sorted(maps.Keys(c.Boards)) {
		if !seen[p] {
			c.Order = append(c.Order, p)
		}
	}
	if len(errs) > 0 {
		return Canvas{}, errs
	}
	return c, nil
}

func parseBoard(field, p string, raw map[string]json.RawMessage, files map[string]string) (Board, []FieldError) {
	var errs []FieldError
	mime, ok := files[p]
	switch {
	case !ok:
		errs = append(errs, FieldError{Field: field, Message: fmt.Sprintf("file %s is not in the bundle", p)})
	case !strings.HasPrefix(mime, "text/html"):
		errs = append(errs, FieldError{Field: field, Message: fmt.Sprintf("file %s must be an HTML file", p)})
	}
	var b Board
	num := func(key string, dst *float64) {
		v, msg := canvasNumber(raw[key])
		if msg != "" {
			errs = append(errs, FieldError{Field: field + "." + key, Message: msg})
		}
		*dst = v
	}
	num("x", &b.X)
	num("y", &b.Y)
	num("w", &b.W)
	num("h", &b.H)
	for key, v := range map[string]float64{"w": b.W, "h": b.H} {
		if v <= 0 || v > maxBoardSide {
			errs = append(errs, FieldError{Field: field + "." + key, Message: fmt.Sprintf("must be more than 0 and at most %d", maxBoardSide)})
		}
	}
	if t, ok := raw["title"]; ok && json.Unmarshal(t, &b.Title) != nil {
		errs = append(errs, FieldError{Field: field + ".title", Message: "must be text"})
	}
	slices.SortFunc(errs, func(a, b FieldError) int { return strings.Compare(a.Field, b.Field) })
	return b, errs
}

func parseNote(field string, raw map[string]json.RawMessage) (Note, []FieldError) {
	var errs []FieldError
	var n Note
	for key, dst := range map[string]*float64{"x": &n.X, "y": &n.Y, "maxW": &n.MaxW} {
		v, msg := canvasNumber(raw[key])
		if msg != "" {
			errs = append(errs, FieldError{Field: field + "." + key, Message: msg})
		}
		*dst = v
	}
	for key, dst := range map[string]*string{"text": &n.Text, "kind": &n.Kind} {
		if v, ok := raw[key]; ok && json.Unmarshal(v, dst) != nil {
			errs = append(errs, FieldError{Field: field + "." + key, Message: "must be text"})
		}
	}
	switch n.Kind {
	case "":
		n.Kind = NoteText
	case NoteTitle, NoteText:
	default:
		errs = append(errs, FieldError{Field: field + ".kind", Message: fmt.Sprintf("must be %s or %s", NoteTitle, NoteText)})
	}
	if n.MaxW < 0 {
		errs = append(errs, FieldError{Field: field + ".maxW", Message: "must not be negative"})
	}
	slices.SortFunc(errs, func(a, b FieldError) int { return strings.Compare(a.Field, b.Field) })
	return n, errs
}

// canvasNumber reads one finite number. A missing value is 0.
func canvasNumber(raw json.RawMessage) (float64, string) {
	if len(raw) == 0 || string(raw) == "null" {
		return 0, ""
	}
	var n json.Number
	// json.Number also takes a quoted number. A canvas number is never text.
	if raw[0] == '"' || json.Unmarshal(raw, &n) != nil {
		return 0, "must be a number"
	}
	v, err := strconv.ParseFloat(string(n), 64)
	if err != nil || math.IsInf(v, 0) || math.IsNaN(v) {
		return 0, "must be a finite number"
	}
	return v, ""
}

var (
	headTag    = regexp.MustCompile(`(?i)<head(\s[^>]*)?>`)
	doctypeTag = regexp.MustCompile(`(?i)<!doctype[^>]*>`)
)

// boardPage adds the board script of trebi-elements to a board page. The
// script forwards Escape, the arrow keys, and links to other boards to the
// canvas viewer, and posts page.ready.
func boardPage(page []byte, major string) []byte {
	return injectHead(page, []byte(`<script type="module" src="/_t/elements@`+major+`/board.js"></script>`))
}

// injectHead puts tags after the first head tag of page, else after the
// doctype, else at the start, so the page stays in standards mode.
func injectHead(page, tags []byte) []byte {
	at := 0
	if loc := headTag.FindIndex(page); loc != nil {
		at = loc[1]
	} else if loc := doctypeTag.FindIndex(page); loc != nil {
		at = loc[1]
	}
	out := make([]byte, 0, len(page)+len(tags))
	out = append(out, page[:at]...)
	out = append(out, tags...)
	return append(out, page[at:]...)
}
