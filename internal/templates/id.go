package templates

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
)

var (
	idRe       = regexp.MustCompile(`^tpl_[0-9a-f]{10}$`)
	nameRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	inputKeyRe = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)
)

// reservedNames are the route words of /v1/templates/{name}.
var reservedNames = []string{"catalog", "sources", "import", "check-updates"} //nolint:gochecknoglobals // static list

// NewID returns a template id: tpl_ and 10 hex digits.
func NewID() string {
	var b [5]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return "tpl_" + hex.EncodeToString(b[:])
}

// ValidID reports whether id has the shape of a template id.
func ValidID(id string) bool { return idRe.MatchString(id) }

// ValidName checks the name of a template folder or a template job folder.
func ValidName(name string) error {
	if !nameRe.MatchString(name) {
		return fmt.Errorf("%w: %q must use lowercase letters, digits and hyphens, start with a letter or digit, and have at most 64 characters", ErrBadName, name)
	}
	if slices.Contains(reservedNames, name) {
		return fmt.Errorf("%w: %q is a reserved name", ErrBadName, name)
	}
	return nil
}
