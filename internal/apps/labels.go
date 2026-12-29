package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	core "github.com/trebi-ai/trebi-artifacts"
)

// Limits of the check of a text against the source.
const (
	maxSourceBytes   = 8 << 20 // of one version
	maxSourceVersion = 4
	maxSourceAnswers = 500
	hiddenWord       = ":id"
)

// sourceTexts finds texts in the saved source of a version of an app. Only the writer of Insights uses it.
type sourceTexts struct {
	files    VersionFiles
	versions []sourceVersion // the last used one is last
	answers  map[string]bool
}

type sourceVersion struct {
	key  string
	text []byte
}

// Has reports whether text is in the source of version, with no letter or digit next to it. A source that Trebi cannot read has no text.
func (s *sourceTexts) Has(ctx context.Context, a App, version int, text string) bool {
	// A number is in each source by chance.
	if !strings.ContainsFunc(text, unicode.IsLetter) {
		return false
	}
	key := a.ArtifactID + "/" + strconv.Itoa(version)
	if version == a.Version {
		key += "." + strconv.Itoa(a.Rev) // a save can change the files of the newest version
	}
	answer := key + "/" + text
	if found, ok := s.answers[answer]; ok {
		return found
	}
	source, err := s.source(ctx, key, a.ArtifactID, version)
	if err != nil {
		return false
	}
	found := slices.ContainsFunc(escapedForms(text), func(form string) bool { return hasWord(source, []byte(form)) })
	if s.answers == nil || len(s.answers) >= maxSourceAnswers {
		s.answers = map[string]bool{}
	}
	s.answers[answer] = found
	return found
}

func (s *sourceTexts) source(ctx context.Context, key, artifactID string, version int) ([]byte, error) {
	if i := slices.IndexFunc(s.versions, func(v sourceVersion) bool { return v.key == key }); i >= 0 {
		v := s.versions[i]
		s.versions = append(slices.Delete(s.versions, i, i+1), v)
		return v.text, nil
	}
	files, err := s.files.Files(ctx, artifactID, version)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	for _, f := range files {
		fmt.Fprintf(&out, "%s\x00", f.Path) // the name of a page is in its route
	}
	for _, f := range files {
		if !isSource(f.Path) || int64(out.Len())+f.SizeBytes > maxSourceBytes {
			continue
		}
		rc, _, err := s.files.OpenFile(ctx, artifactID, version, f.Path)
		if err != nil {
			return nil, err
		}
		_, err = io.Copy(&out, rc)
		_ = rc.Close()
		if err != nil {
			return nil, err
		}
		out.WriteByte(0)
	}
	if len(s.versions) >= maxSourceVersion {
		s.versions = slices.Delete(s.versions, 0, 1)
	}
	s.versions = append(s.versions, sourceVersion{key: key, text: out.Bytes()})
	return out.Bytes(), nil
}

// isSource reports whether p can hold a label. A test and a data file hold example records.
func isSource(p string) bool {
	if strings.HasPrefix(p, "tests/") {
		return false
	}
	switch path.Ext(p) {
	case ".html", ".js", ".mjs", ".jsx", ".ts", ".tsx", ".css":
		return true
	}
	return p == "trebi.json"
}

// escapedForms lists the forms that text can have in HTML, in JSON and in a script.
func escapedForms(text string) []string {
	quoted, _ := json.Marshal(text) // a string always has a JSON form
	ascii := strconv.QuoteToASCII(text)
	forms := []string{text, html.EscapeString(text), strings.ReplaceAll(html.EscapeString(text), "&#34;", "&quot;"),
		strings.Trim(string(quoted), `"`), ascii[1 : len(ascii)-1], strings.ReplaceAll(text, "'", `\'`)}
	slices.Sort(forms)
	return slices.Compact(forms)
}

func hasWord(source, word []byte) bool {
	edge := func(r rune, size int) bool { return size == 0 || !unicode.IsLetter(r) && !unicode.IsDigit(r) }
	for from := 0; ; {
		i := bytes.Index(source[from:], word)
		if i < 0 {
			return false
		}
		at := from + i
		if edge(utf8.DecodeLastRune(source[:at])) && edge(utf8.DecodeRune(source[at+len(word):])) {
			return true
		}
		from = at + 1
	}
}

// pageTexts keeps the texts of a page that the source of one version has.
type pageTexts struct {
	source  *sourceTexts
	app     App
	version int
}

func (t pageTexts) has(ctx context.Context, text string) bool {
	return t.source.Has(ctx, t.app, t.version, text)
}

func (t pageTexts) keep(ctx context.Context, text string) string {
	if text == "" || !t.has(ctx, text) {
		return ""
	}
	return text
}

// event drops each text of e that is not in the source.
func (t pageTexts) event(ctx context.Context, e core.PageEvent) core.PageEvent {
	e.Route, e.Path = t.route(ctx, e.Route), t.route(ctx, e.Path)
	e.Page = t.keep(ctx, e.Page)
	if e.From != "kit" || !slices.Contains(core.KitLabels, e.Name) {
		e.Name = t.keep(ctx, e.Name)
	}
	known := func(v string, list ...string) string {
		if slices.Contains(list, v) {
			return v
		}
		return ""
	}
	e.Role = known(e.Role, "button", "tab", "menuitem", "link", "checkbox", "radio", "column", "form")
	e.Mode = known(e.Mode, "item", "new", "edit")
	e.Method = known(e.Method, "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS")
	e.Fields = t.fields(ctx, e.Fields)
	return e
}

// route is an address below the app, with each word that is not in the source as :id.
func (t pageTexts) route(ctx context.Context, address string) string {
	if address == "" {
		return ""
	}
	page, hash, hashed := strings.Cut(address, "#")
	if _, rest, ok := strings.Cut(page, appBase(t.app.Name)); ok {
		page = rest
	}
	out := t.words(ctx, page)
	if hashed {
		out += "#" + t.words(ctx, hash)
	}
	if out == "" {
		return "/"
	}
	return out
}

func (t pageTexts) words(ctx context.Context, p string) string {
	p, _, _ = strings.Cut(p, "?")
	words := strings.Split(p, "/")
	for i, w := range words {
		switch w {
		case "", hiddenWord, "new", "edit", "_trebi", "records", "aggregate", "files":
			continue
		}
		if plain, err := url.PathUnescape(w); err != nil || !t.has(ctx, plain) {
			words[i] = hiddenWord
		}
	}
	return strings.Join(words, "/")
}

// fields keeps the numbers, the flags and the texts of the source.
func (t pageTexts) fields(ctx context.Context, raw json.RawMessage) json.RawMessage {
	var in map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if len(raw) == 0 || dec.Decode(&in) != nil {
		return nil
	}
	for k, v := range in {
		keep := t.has(ctx, k)
		switch v := v.(type) {
		case json.Number, bool:
		case string:
			keep = keep && t.has(ctx, v)
		default:
			keep = false
		}
		if !keep {
			delete(in, k)
		}
	}
	if len(in) == 0 {
		return nil
	}
	out, err := json.Marshal(in)
	if err != nil {
		return nil
	}
	return out
}
