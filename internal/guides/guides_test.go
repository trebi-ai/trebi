package guides

import (
	"regexp"
	"testing"
)

var kebab = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func TestParseAll(t *testing.T) {
	t.Parallel()
	all, err := ParseAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 21 {
		t.Fatalf("got %d guides, want 21", len(all))
	}
	seen := map[string]bool{}
	for _, g := range all {
		if g.Topic == "" || g.Title == "" || g.Description == "" {
			t.Errorf("empty fields: %+v", g)
		}
		if !kebab.MatchString(g.Topic) {
			t.Errorf("topic %q is not kebab-case", g.Topic)
		}
		if seen[g.Topic] {
			t.Errorf("duplicate topic %q", g.Topic)
		}
		seen[g.Topic] = true
		if g.Body == "" || g.Body[len(g.Body)-1] != '\n' {
			t.Errorf("topic %q: empty body or missing trailing newline", g.Topic)
		}
	}
	if err := LoadError(); err != nil {
		t.Fatal(err)
	}
}
