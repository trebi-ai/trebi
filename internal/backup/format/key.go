// Package format is the byte format of a backup: the recovery key, the
// locked pieces, the packs, and the backup file. It has no store and no
// network.
package format

import (
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
)

const (
	keySalt = "trebi-backup/1"
	keyMask = "[recovery key]"
	// keyChars is the length of the text with no dashes: 5 bits for each.
	keyChars = 32
)

// ErrBadKey is a text that is not a recovery key.
var ErrBadKey = errors.New("this is not a recovery key; it has 32 letters and digits")

// crockford has no I, L, O or U, so a person can read the key from paper.
var crockford = base32.NewEncoding("0123456789ABCDEFGHJKMNPQRSTVWXYZ").WithPadding(base32.NoPadding) //nolint:gochecknoglobals // read-only alphabet

// Key is the recovery key of the backups of an account. Each print, log and
// JSON form is a mask. Only Reveal gives the text.
type Key [20]byte

// NewKey makes a random key.
func NewKey() (Key, error) {
	var k Key
	_, err := rand.Read(k[:])
	return k, err
}

// ParseKey reads the text of a key. It ignores case, spaces and dashes, and
// reads I and L as 1 and O as 0.
func ParseKey(s string) (Key, error) {
	s = strings.NewReplacer(" ", "", "-", "", "\t", "", "\n", "", "\r", "", "I", "1", "L", "1", "O", "0").Replace(strings.ToUpper(s))
	raw, err := crockford.DecodeString(s)
	if err != nil || len(s) != keyChars {
		return Key{}, ErrBadKey // the text can be a key with one wrong letter, so it is not in the error
	}
	return Key(raw), nil
}

// Reveal gives the text of the key: 8 groups of 4.
func (k Key) Reveal() string {
	s := crockford.EncodeToString(k[:])
	groups := make([]string, 0, len(s)/4)
	for ; len(s) > 0; s = s[4:] {
		groups = append(groups, s[:4])
	}
	return strings.Join(groups, "-")
}

// Check is the value that tells if two machines have the same key. It does
// not give the key.
func (k Key) Check() string {
	b, err := k.derive("key-check", 16)
	if err != nil {
		return "" // not possible: the length is fixed and valid
	}
	return hex.EncodeToString(b)
}

func (Key) String() string { return keyMask }

// Format masks each verb, also %d and %#v.
func (Key) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, keyMask) }

// LogValue masks the key in a log.
func (Key) LogValue() slog.Value { return slog.StringValue(keyMask) }

// MarshalJSON masks the key in a reply.
func (Key) MarshalJSON() ([]byte, error) { return []byte(`"` + keyMask + `"`), nil }

func (k Key) derive(info string, n int) ([]byte, error) {
	return hkdf.Key(sha256.New, k[:], []byte(keySalt), info, n)
}
