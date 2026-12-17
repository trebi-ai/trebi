package artifacts

import (
	"regexp"
)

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
