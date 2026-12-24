package email

import (
	"strings"
	"testing"
)

func TestMintToken(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for range 100 {
		tok, err := mintToken()
		if err != nil {
			t.Fatal(err)
		}
		if len(tok) != tokenLen {
			t.Fatalf("token %q: want %d chars", tok, tokenLen)
		}
		for _, r := range tok {
			if !strings.ContainsRune(crockford, r) {
				t.Fatalf("token %q: %q outside the Crockford alphabet", tok, r)
			}
		}
		if seen[tok] {
			t.Fatalf("token %q minted twice", tok)
		}
		seen[tok] = true
	}
}

func TestSplitAndMask(t *testing.T) {
	t.Parallel()
	handle, token, err := splitLocalPart("ellis-x7k2qm")
	if err != nil || handle != "ellis" || token != "x7k2qm" {
		t.Fatalf("splitLocalPart = %q,%q,%v", handle, token, err)
	}
	if _, _, err := splitLocalPart("notoken"); err == nil {
		t.Error("local part without a dash must fail")
	}
	cases := []struct{ in, want string }{
		{"ellis-x7k2qm", "ellis-******"},
		{"ellis-x7k2qm+research", "ellis-******+research"},
		{"ws-000001", "ws-******"},
	}
	for _, c := range cases {
		if got := maskLocalPart(c.in); got != c.want {
			t.Errorf("maskLocalPart(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
