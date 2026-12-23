package apps

import (
	"io/fs"
	"path"
	"regexp"

	core "github.com/trebi-ai/trebi-artifacts"
)

// secretForm is the exact form of one kind of key. A guess by randomness gives false alarms.
type secretForm struct {
	kind string // with its article
	re   *regexp.Regexp
}

var secretForms = []secretForm{ //nolint:gochecknoglobals // static table, never mutated
	{"a private key", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`)},
	{"an Anthropic key", regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{20}`)},
	{"an OpenAI project key", regexp.MustCompile(`\bsk-proj-[A-Za-z0-9_-]{20}`)},
	{"a GitHub token", regexp.MustCompile(`\b(gh[pousr]_[A-Za-z0-9]{36}|github_pat_[A-Za-z0-9_]{50})`)},
	{"a GitLab token", regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20}`)},
	{"an AWS key ID", regexp.MustCompile(`\b(AKIA|ASIA)[A-Z0-9]{16}`)},
	{"a Google API key", regexp.MustCompile(`\bAIza[A-Za-z0-9_-]{35}`)},
	{"a Slack token", regexp.MustCompile(`\bxox[abeprs]-[A-Za-z0-9-]{20}`)},
	{"a Stripe live key", regexp.MustCompile(`\b(sk|rk)_live_[A-Za-z0-9]{20}`)},
	{"an npm token", regexp.MustCompile(`\bnpm_[A-Za-z0-9]{36}`)},
}

// checkSecretText refuses a file of the bundle that holds a key. No error gives the text of the key.
func (m Manifest) checkSecretText(fsys fs.FS) []core.FieldError {
	paths, err := filesOf(fsys)
	if err != nil {
		return []core.FieldError{{Field: ".", Message: "secret check: " + err.Error()}}
	}
	var errs []core.FieldError
	for _, p := range paths {
		raw, err := fs.ReadFile(fsys, p)
		if err != nil {
			errs = append(errs, core.FieldError{Field: p, Message: "secret check: " + err.Error()})
			continue
		}
		for _, f := range secretForms {
			if f.re.Match(raw) {
				errs = append(errs, core.FieldError{Field: p, Message: "holds a text with the form of " + f.kind +
					". Keep the value in the secrets of Trebi and name the secret in `secrets` of trebi.json"})
			}
		}
	}
	return errs
}

// nativeFile reports whether the file at p is a compiled program part.
func nativeFile(p string) bool {
	switch path.Ext(p) {
	case ".node", ".so", ".dylib", ".dll":
		return true
	}
	return false
}

// checkNative refuses a native file of the bundle itself. The packages step reads node_modules.
func (m Manifest) checkNative(fsys fs.FS) []core.FieldError {
	paths, err := filesOf(fsys)
	if err != nil {
		return []core.FieldError{{Field: ".", Message: "native code check: " + err.Error()}}
	}
	var errs []core.FieldError
	for _, p := range paths {
		if nativeFile(p) {
			errs = append(errs, core.FieldError{Field: p,
				Message: "is native code, and an app cannot load it. Use a package in plain code or WebAssembly"})
		}
	}
	return errs
}
