package apps

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"sync"
	"time"

	"github.com/trebi-ai/trebi/internal/artifacts"
)

// tokenBytes is the count of random bytes in an app token.
const tokenBytes = 32

// Tokens holds the app tokens that this daemon minted. Each start of a
// service gets a new token, and its hash stays here until a stop revokes it.
// The token of a tool run ends at its time. Nothing else holds a token, so a
// restart of the daemon ends them all.
type Tokens struct {
	mu     sync.Mutex
	byHash map[string]tokenGrant
}

// tokenGrant is what one token opens, and when the token ends. A zero Until is a token with no end.
type tokenGrant struct {
	grant artifacts.AppGrant
	until time.Time
}

// NewTokens makes an empty set of app tokens.
func NewTokens() *Tokens {
	return &Tokens{byHash: map[string]tokenGrant{}}
}

// Mint makes a new token for version n of the app a and keeps its grant.
func (t *Tokens) Mint(a App, n int) string {
	return t.mint(a, n, time.Time{})
}

// MintUntil makes a new token for version n of the app a that ends at until.
func (t *Tokens) MintUntil(a App, n int, until time.Time) string {
	return t.mint(a, n, until)
}

// Revoke ends one token. A token that is not known stays unknown.
func (t *Tokens) Revoke(token string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.byHash, tokenHash(token))
}

// RevokeApp ends each token of the app. Tokens of other apps stay.
func (t *Tokens) RevokeApp(artifactID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for h, g := range t.byHash {
		if g.grant.ArtifactID == artifactID {
			delete(t.byHash, h)
		}
	}
}

// Resolve gives the grant of a token that the daemon minted and that did not end. A token that ended is dropped.
func (t *Tokens) Resolve(token string) (artifacts.AppGrant, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	h := tokenHash(token)
	g, ok := t.byHash[h]
	if !ok {
		return artifacts.AppGrant{}, false
	}
	if !g.until.IsZero() && !time.Now().Before(g.until) {
		delete(t.byHash, h)
		return artifacts.AppGrant{}, false
	}
	return g.grant, true
}

func (t *Tokens) mint(a App, n int, until time.Time) string {
	var raw [tokenBytes]byte
	_, _ = rand.Read(raw[:]) // Go 1.24 and later: the read never fails
	token := artifacts.AppTokenPrefix + base64.RawURLEncoding.EncodeToString(raw[:])
	t.mu.Lock()
	defer t.mu.Unlock()
	t.byHash[tokenHash(token)] = tokenGrant{grant: artifacts.AppGrant{ArtifactID: a.ArtifactID, N: n, Name: a.Name}, until: until}
	return token
}

// tokenHash is the key of a token in the set: the token itself never stays in memory.
func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return string(sum[:])
}
