package apps

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"sync"

	"github.com/trebi-ai/trebi/internal/artifacts"
)

// tokenBytes is the count of random bytes in an app token.
const tokenBytes = 32

// Tokens holds the app tokens that this daemon minted. Each start of a
// service gets a new token, and its hash stays here until a stop revokes it.
// Nothing else holds a token, so a restart of the daemon ends them all.
type Tokens struct {
	mu     sync.Mutex
	byHash map[string]artifacts.AppGrant
}

// NewTokens makes an empty set of app tokens.
func NewTokens() *Tokens {
	return &Tokens{byHash: map[string]artifacts.AppGrant{}}
}

// Mint makes a new token for version n of the app a and keeps its grant.
func (t *Tokens) Mint(a App, n int) string {
	var raw [tokenBytes]byte
	_, _ = rand.Read(raw[:]) // Go 1.24 and later: the read never fails
	token := artifacts.AppTokenPrefix + base64.RawURLEncoding.EncodeToString(raw[:])
	t.mu.Lock()
	defer t.mu.Unlock()
	t.byHash[tokenHash(token)] = artifacts.AppGrant{ArtifactID: a.ArtifactID, N: n, Name: a.Name}
	return token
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
		if g.ArtifactID == artifactID {
			delete(t.byHash, h)
		}
	}
}

// Resolve gives the grant of a token, and reports if the daemon minted it.
func (t *Tokens) Resolve(token string) (artifacts.AppGrant, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	g, ok := t.byHash[tokenHash(token)]
	return g, ok
}

// tokenHash is the key of a token in the set: the token itself never stays in memory.
func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return string(sum[:])
}
