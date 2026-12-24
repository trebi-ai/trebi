package runitems

import (
	"net/url"
	"regexp"
	"strings"

	agentwire "github.com/trebi-ai/agent-wire"
)

// hidden replaces a part that can be a key.
const hidden = "…"

var (
	keyName   = regexp.MustCompile(`(?i)key|token|secret|pass\b|passw|pwd|auth|credential|bearer|cookie|header|signature|\bpat\b|^-H$`)
	keyPrefix = regexp.MustCompile(`\b(?:(?:sk|pk|rk|pat|ntn|whsec)[-_]|npm_|gh[pousr]_|github_pat_|glpat-|xox[a-z]-|lin_api_|eyJ|AKIA|ASIA|AIza|ya29\.)[A-Za-z0-9_-]{10,}`)
	uuid      = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	wordRun   = regexp.MustCompile(`[A-Za-z0-9]{16,}`)
)

// tokenLike reports that s has a part that looks like a key: a known key
// prefix, a UUID, or a long run of letters and digits.
func tokenLike(s string) bool {
	if keyPrefix.MatchString(s) || uuid.MatchString(s) {
		return true
	}
	for _, r := range wordRun.FindAllString(s, -1) {
		if len(r) >= 32 || strings.ContainsAny(r, "0123456789") && strings.ContainsFunc(r, func(c rune) bool { return c > '9' }) {
			return true
		}
	}
	return false
}

// SafeAddress gives the scheme, host, and path of a server address. It drops
// the user info, the query, and each part of the path that looks like a key.
func SafeAddress(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return hidden
	}
	host := u.Host
	if tokenLike(host) {
		host = hidden
	}
	parts := strings.Split(strings.TrimSuffix(u.Path, "/"), "/")
	for i, p := range parts {
		if tokenLike(p) {
			parts[i] = hidden
		}
	}
	return u.Scheme + "://" + host + strings.Join(parts, "/")
}

// SafeCommand gives a command line for people. It hides env values, the
// values of flags with a key-like name, and each word that looks like a key.
func SafeCommand(cmd string, args []string) string {
	return safeWords(append([]string{cmd}, args...))
}

func safeWords(words []string) string {
	out := make([]string, 0, len(words))
	hide := false
	for _, w := range words {
		name, _, assigned := strings.Cut(w, "=")
		flag := strings.HasPrefix(w, "-")
		switch {
		case hide:
			out = append(out, hidden)
		case assigned && !strings.Contains(name, "://") && (!flag || keyName.MatchString(name)):
			out = append(out, safeWord(name)+"="+hidden)
		default:
			out = append(out, safeWord(w))
		}
		hide = flag && !assigned && keyName.MatchString(w)
	}
	return strings.Join(out, " ")
}

func safeWord(w string) string {
	fields := strings.Fields(w)
	switch {
	case len(fields) > 1 && !keyName.MatchString(w):
		return "'" + safeWords(fields) + "'"
	case len(fields) > 1, !strings.Contains(w, "://") && tokenLike(w):
		return hidden
	case strings.Contains(w, "://"):
		return SafeAddress(w)
	}
	return w
}

// urlHasKey reports that an address can hold a key. A query counts only when
// a name or a value looks like one.
func urlHasKey(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || strings.Contains(raw, "${") || strings.Contains(raw, "{env:") {
		return true
	}
	for name, values := range u.Query() {
		if keyName.MatchString(name) || tokenLike(strings.Join(values, " ")) {
			return true
		}
	}
	return tokenLike(u.Host) || tokenLike(u.Path) || tokenLike(u.Fragment)
}

// serverHasKey reports that the entry of a harness file can hold a key. Each
// header counts, because a request must carry it.
func serverHasKey(s agentwire.MCPServer) bool {
	if s.URL != "" {
		return len(s.Headers) > 0 || urlHasKey(s.URL)
	}
	for name, v := range s.Env {
		if keyName.MatchString(name) || tokenLike(v) {
			return true
		}
	}
	return strings.Contains(SafeCommand(s.Command, s.Args), hidden)
}
