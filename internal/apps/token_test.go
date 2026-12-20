package apps

import (
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/artifacts"
)

func TestTokens(t *testing.T) {
	t.Parallel()
	tokens := NewTokens()
	pulse := App{ArtifactID: "art_1", Name: "pulse"}
	notes := App{ArtifactID: "art_2", Name: "notes"}

	first := tokens.Mint(pulse, 1)
	second := tokens.Mint(pulse, 2)
	other := tokens.Mint(notes, 1)
	for _, token := range []string{first, second, other} {
		if len(token) != len(artifacts.AppTokenPrefix)+43 || token[:len(artifacts.AppTokenPrefix)] != artifacts.AppTokenPrefix {
			t.Errorf("token %q: want the prefix %q and 43 characters of base64url", token, artifacts.AppTokenPrefix)
		}
	}
	if first == second {
		t.Fatal("two starts of one app got the same token")
	}
	want := artifacts.AppGrant{ArtifactID: "art_1", N: 2, Name: "pulse"}
	if got, ok := tokens.Resolve(second); !ok || got != want {
		t.Fatalf("resolve %q: %+v %v, want %+v", second, got, ok, want)
	}

	tokens.Revoke(second)
	if _, ok := tokens.Resolve(second); ok {
		t.Error("a revoked token resolves")
	}
	if _, ok := tokens.Resolve(first); !ok {
		t.Error("the revoke of one token ended another token of the app")
	}
	if _, ok := tokens.Resolve(artifacts.AppTokenPrefix + "nope"); ok {
		t.Error("a token that the daemon did not mint resolves")
	}

	tokens.RevokeApp("art_1")
	for _, token := range []string{first, second} {
		if _, ok := tokens.Resolve(token); ok {
			t.Errorf("the token %q of the app resolves after RevokeApp", token)
		}
	}
	if got, ok := tokens.Resolve(other); !ok || got.ArtifactID != "art_2" {
		t.Errorf("RevokeApp ended the token of another app: %+v %v", got, ok)
	}
	tokens.RevokeApp("art_none")
	if _, ok := tokens.Resolve(other); !ok {
		t.Error("RevokeApp of an app with no token ended another token")
	}
}

// TestTokensMintUntil proves that a token with an end resolves until then, and that a stop of the app ends it before.
func TestTokensMintUntil(t *testing.T) {
	t.Parallel()
	tokens := NewTokens()
	pulse := App{ArtifactID: "art_1", Name: "pulse"}
	soon := tokens.MintUntil(pulse, 2, time.Now().Add(time.Hour))
	ended := tokens.MintUntil(pulse, 1, time.Now().Add(-time.Minute))
	want := artifacts.AppGrant{ArtifactID: "art_1", N: 2, Name: "pulse"}
	if got, ok := tokens.Resolve(soon); !ok || got != want {
		t.Fatalf("a token that did not end: %+v %v, want %+v", got, ok, want)
	}
	if got, ok := tokens.Resolve(ended); ok {
		t.Fatalf("a token that ended resolves: %+v", got)
	}
	tokens.RevokeApp("art_1")
	if _, ok := tokens.Resolve(soon); ok {
		t.Error("a token with an end stays after RevokeApp")
	}
}
