// Package redact replaces the secret values of a run with a marker. The
// values stay in memory.
package redact

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/trebi-ai/trebi/internal/secrets"
)

// MinLen is the shortest value that a Set redacts. A shorter value matches
// too much normal text.
const MinLen = 8

// Marker is the replacement text of the secret called name.
func Marker(name string) string { return "‹secret:" + name + "›" }

// Set holds the values to hide, with their JSON and URL escaped forms. It is
// safe for concurrent use. A nil Set returns its input.
type Set struct {
	log *slog.Logger

	mu       sync.RWMutex
	byName   map[string]string
	replacer *strings.Replacer
}

// New builds a Set from the secrets that a run uses, and the recovery key.
func New(used map[string]secrets.Secret) *Set {
	s := &Set{log: slog.Default().With("source", "redact"), byName: map[string]string{}}
	s.Add(used)
	return s
}

// Add puts more values into the Set, and the recovery key of the backups: an
// agent can read its file.
func (s *Set) Add(used map[string]secrets.Secret) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, v := range used {
		if len(v) < MinLen {
			if v != "" {
				s.log.Info("secret.too_short_to_redact", "name", name)
			}
			continue
		}
		s.byName[name] = string(v)
	}
	for name, v := range secrets.HomeDir().BackupKeyForms() {
		s.byName[name] = string(v)
	}
	s.replacer = s.build()
}

// forms lists the value, its JSON escaped forms (with and without HTML
// escape), and its URL escaped form.
func forms(v string) []string {
	out := []string{v}
	add := func(f string) {
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	if b, err := json.Marshal(v); err == nil {
		add(string(b[1 : len(b)-1]))
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err == nil {
		q := strings.TrimSpace(buf.String())
		add(q[1 : len(q)-1])
	}
	add(url.QueryEscape(v))
	return out
}

// String returns in with each value replaced by its marker.
func (s *Set) String(in string) string {
	if s == nil {
		return in
	}
	s.mu.RLock()
	r := s.replacer
	s.mu.RUnlock()
	if r == nil {
		return in
	}
	return r.Replace(in)
}

// Bytes is String for a byte slice.
func (s *Set) Bytes(in []byte) []byte {
	if s == nil {
		return in
	}
	s.mu.RLock()
	r := s.replacer
	s.mu.RUnlock()
	if r == nil {
		return in
	}
	return []byte(r.Replace(string(in)))
}

// build makes one replacer. The longest value is first, so that a value
// that holds another value wins.
func (s *Set) build() *strings.Replacer {
	type pair struct{ from, to string }
	var pairs []pair
	for name, v := range s.byName {
		marker := Marker(name)
		for _, form := range forms(v) {
			pairs = append(pairs, pair{form, marker})
		}
	}
	if len(pairs) == 0 {
		return nil
	}
	slices.SortFunc(pairs, func(a, b pair) int {
		if d := len(b.from) - len(a.from); d != 0 {
			return d
		}
		return strings.Compare(a.from, b.from)
	})
	args := make([]string, 0, 2*len(pairs))
	for _, p := range pairs {
		args = append(args, p.from, p.to)
	}
	return strings.NewReplacer(args...)
}
