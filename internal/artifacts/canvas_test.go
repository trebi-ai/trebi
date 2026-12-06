package artifacts

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

const htmlMIME = "text/html; charset=utf-8"

func TestBoardPage(t *testing.T) {
	t.Parallel()
	const tag = `<script type="module" src="/_t/elements@1/board.js"></script>`
	for _, tc := range []struct{ name, in, want string }{
		{"head", "<!doctype html><html><head><title>A</title></head></html>", "<!doctype html><html><head>" + tag + "<title>A</title></head></html>"},
		{"head with attrs", "<!DOCTYPE html>\n<HEAD lang=en><p>A</p>", "<!DOCTYPE html>\n<HEAD lang=en>" + tag + "<p>A</p>"},
		{"header is not head", "<!doctype html><header>A</header>", "<!doctype html>" + tag + "<header>A</header>"},
		{"doctype only", "<!doctype html>\n<p>A</p>", "<!doctype html>" + tag + "\n<p>A</p>"},
		{"neither", "<p>A</p>", tag + "<p>A</p>"},
	} {
		got := string(boardPage([]byte(tc.in), "1"))
		if got != tc.want || strings.Count(got, tag) != 1 {
			t.Errorf("%s: %q", tc.name, got)
		}
	}
}

func TestParseCanvas(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("testdata/canvas/plan.json")
	if err != nil {
		t.Fatal(err)
	}
	var sample struct {
		Boards map[string]json.RawMessage `json:"boards"`
	}
	if err := json.Unmarshal(src, &sample); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{CanvasEntry: "application/json"}
	for p := range sample.Boards {
		files[p] = htmlMIME
	}
	c, errs := ParseCanvas(src, files)
	if len(errs) != 0 {
		t.Fatalf("the Claude sample: %v", errs)
	}
	if c.V != 3 || len(c.Boards) != 12 || len(c.Order) != 12 || len(c.Notes) != 5 || c.Order[0] != "Main.dc.html" {
		t.Fatalf("canvas: v=%d boards=%d order=%v notes=%d", c.V, len(c.Boards), c.Order, len(c.Notes))
	}
	if b := c.Boards["Architecture.dc.html"]; b.X != 1520 || b.W != 1600 || b.H != 1000 || b.Title != "Structure" {
		t.Fatalf("board: %+v", b)
	}
	if n := c.Notes["row2"]; n.Kind != NoteTitle || n.Text != "Core platform" || n.MaxW != 4480 || n.Y != 1200 {
		t.Fatalf("note: %+v", n)
	}

	two := map[string]string{"a.html": htmlMIME, "b.html": htmlMIME, "c.html": htmlMIME, "pic.png": "image/png"}
	board := func(p string, w string) string {
		return fmt.Sprintf(`%q:{"x":0,"y":0,"w":%s,"h":100,"title":"T"}`, p, w)
	}
	many := make([]string, 201)
	for i := range many {
		p := fmt.Sprintf("b%d.html", i)
		two[p] = htmlMIME
		many[i] = board(p, "100")
	}
	cases := []struct {
		name, src, field string
	}{
		{"missing board file", `{"boards":{` + board("gone.html", "100") + `}}`, "canvas.boards.gone.html"},
		{"not HTML", `{"boards":{` + board("pic.png", "100") + `}}`, "canvas.boards.pic.png"},
		{"zero width", `{"boards":{` + board("a.html", "0") + `}}`, "canvas.boards.a.html.w"},
		{"too wide", `{"boards":{` + board("a.html", "20001") + `}}`, "canvas.boards.a.html.w"},
		{"NaN", `{"boards":{` + board("a.html", "NaN") + `}}`, "canvas"},
		{"infinite", `{"boards":{` + board("a.html", "1e999") + `}}`, "canvas.boards.a.html.w"},
		{"text number", `{"boards":{"a.html":{"x":"1","w":10,"h":10}}}`, "canvas.boards.a.html.x"},
		{"201 boards", `{"boards":{` + strings.Join(many, ",") + `}}`, "canvas.boards"},
		{"unknown order", `{"boards":{` + board("a.html", "100") + `},"order":["a.html","x.html"]}`, "canvas.order[1]"},
		{"bad note kind", `{"notes":{"n":{"x":0,"y":0,"text":"Hi","kind":"title9"}}}`, "canvas.notes.n.kind"},
		{"not json", `{`, "canvas"},
	}
	for _, tc := range cases {
		_, errs := ParseCanvas([]byte(tc.src), two)
		if len(errs) == 0 || errs[0].Field != tc.field {
			t.Errorf("%s: errors %v, want field %s", tc.name, errs, tc.field)
		}
	}
	notes := make([]string, 501)
	for i := range notes {
		notes[i] = fmt.Sprintf(`"n%d":{"text":"x"}`, i)
	}
	if _, errs := ParseCanvas([]byte(`{"notes":{`+strings.Join(notes, ",")+`}}`), two); len(errs) != 1 || errs[0].Field != "canvas.notes" {
		t.Errorf("501 notes: %v", errs)
	}

	c, errs = ParseCanvas([]byte(`{"boards":{`+board("c.html", "100")+`,`+board("a.html", "100")+`,`+board("b.html", "100")+`},"order":["b.html"],"extra":{"x":1}}`), two)
	if len(errs) != 0 || !slices.Equal(c.Order, []string{"b.html", "a.html", "c.html"}) {
		t.Fatalf("a board missing from order goes at the end: %v %v", c.Order, errs)
	}
	if c, errs = ParseCanvas([]byte(`{}`), two); len(errs) != 0 || len(c.Boards) != 0 {
		t.Fatalf("an empty canvas is valid: %v", errs)
	}
}
