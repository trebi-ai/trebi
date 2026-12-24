package runitems

import (
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	agentwire "github.com/trebi-ai/agent-wire"
)

// hidden replaces a part that can be a key.
const hidden = "…"

var (
	keyName   = regexp.MustCompile(`(?i)key|token|secret|pass\b|passw|pwd|auth|credential|bearer|cookie|header|signature|\bpat\b|^-H$`)
	keyPrefix = regexp.MustCompile(`\b(?:(?:sk|pk|rk|pat|ntn|whsec)[-_]|npm_|gh[pousr]_|github_pat_|glpat-|xox[a-z]-|lin_api_|eyJ|AKIA|ASIA|AIza|ya29\.)[A-Za-z0-9_-]{10,}`)
	uuid      = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	wordRun   = regexp.MustCompile(`[A-Za-z0-9]{16,}`)
	password  = regexp.MustCompile(`:.*@`)
	envWord   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	// plainValue is a path or a scoped package.
	plainValue = regexp.MustCompile(`^(?:(?:~|\.{1,2})?/[^\s=]*|@[a-z0-9][a-z0-9._-]*/[a-z0-9][a-z0-9._-]*(?:@[a-z0-9._^~-]+)?)$`)
	portValue  = regexp.MustCompile(`^[0-9]{1,5}$`)
)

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

// SafeCommand gives a command line for people. A name of a flag does not tell
// if its value is a key, so it shows only the values that cannot be one: a
// path, a package, or a port. It hides env values and each word that looks
// like a key.
func SafeCommand(cmd string, args []string) string {
	return safeWords(append([]string{cmd}, args...))
}

// tokenLike reports that s has a part that looks like a key: a known key
// prefix, a UUID, a password before a host, or a long run of letters and
// digits.
func tokenLike(s string) bool {
	if keyPrefix.MatchString(s) || uuid.MatchString(s) || password.MatchString(s) {
		return true
	}
	for _, r := range wordRun.FindAllString(s, -1) {
		if len(r) >= 32 || strings.ContainsAny(r, "0123456789") && strings.ContainsFunc(r, func(c rune) bool { return c > '9' }) {
			return true
		}
	}
	return false
}

// launcherFlags gives the flags of a program that take no value, and the flag
// that takes a module name. They count up to the first word that is no flag.
func launcherFlags(program string) []string {
	switch filepath.Base(program) {
	case "npx", "bunx":
		return []string{"-y", "--yes"}
	case "docker", "podman":
		return []string{"-i", "-t", "-it", "--interactive", "--tty", "--rm", "--init"}
	case "python", "python3":
		return []string{"-m", "-u"}
	}
	return nil
}

func safeWords(words []string) string {
	out := make([]string, 0, len(words))
	known := launcherFlags(words[0])
	before := "" // the flag that the next word can belong to
	for i, w := range words {
		name, value, assigned := strings.Cut(w, "=")
		switch {
		case before != "" && (keyName.MatchString(before) || !strings.HasPrefix(w, "-")):
			flag := before
			if before = ""; strings.HasPrefix(w, "-") {
				before = w // or this is a flag too, and flag takes no value
			}
			w = safeValue(flag, w)
		case !strings.HasPrefix(w, "-"):
			if i > 0 && w != "run" {
				known = nil
			}
			w = safeWord(w)
		case w == "-" || w == "--":
		case assigned:
			w = safeFlag(name, known) + "=" + safeValue(name, value)
		default:
			if !slices.Contains(known, w) {
				before = w
			}
			w = safeFlag(w, known)
		}
		out = append(out, w)
	}
	return strings.Join(out, " ")
}

// safeFlag hides a value that is in one word with its flag, for example the
// one of -ppassword.
func safeFlag(name string, known []string) string {
	switch {
	case tokenLike(name) || strings.ContainsFunc(name, unicode.IsSpace):
		return hidden
	case len(name) > 2 && name[1] != '-' && name != "-stdio" && name != "-jar" && !slices.Contains(known, name):
		return name[:2] + hidden
	}
	return name
}

func safeValue(flag, v string) string {
	switch {
	case keyName.MatchString(flag):
		return hidden
	case envWord.MatchString(v):
		return safeWord(v)
	case !tokenLike(v) && (plainValue.MatchString(v) || flag == "--port" && portValue.MatchString(v)):
		return v
	}
	return hidden
}

func safeWord(w string) string {
	name, _, assigned := strings.Cut(w, "=")
	fields := strings.Fields(w)
	switch {
	case len(fields) > 1 && !keyName.MatchString(w) && !strings.ContainsAny(w, "'\"\\"):
		return "'" + safeWords(fields) + "'"
	case len(fields) > 1:
		return hidden
	case envWord.MatchString(w) && !tokenLike(name):
		return name + "=" + hidden
	case strings.Contains(w, "://"):
		return SafeAddress(w)
	case assigned || tokenLike(w):
		return hidden
	}
	return w
}

// linkHasKey reports that the link of a skill holds a key. A user name with
// no password is normal for ssh.
func linkHasKey(raw string) bool {
	if u, err := url.Parse(raw); err == nil && u.Scheme == "ssh" {
		_, has := u.User.Password()
		return has
	}
	return !strings.HasPrefix(raw, "git@") && urlHasKey(raw)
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
	return tokenLike(u.Host) || tokenLike(u.Path) || tokenLike(u.Fragment) || tokenLike(u.Opaque)
}

// serverHasKey reports that the entry of a harness file can hold a key. Each
// header counts, because a request must carry it.
func serverHasKey(s agentwire.MCPServer) bool {
	if s.URL != "" {
		return len(s.Headers) > 0 || urlHasKey(s.URL)
	}
	var env []string
	for name, v := range s.Env {
		env = append(env, name+"="+v)
	}
	return haveKey(env) || haveKey(append([]string{s.Command}, s.Args...))
}

// haveKey reports that a word looks like a key, or is the value of a flag, an
// env variable, or a header with the name of a key. SafeCommand hides more,
// because it hides each value that it does not know.
func haveKey(words []string) bool {
	named := false // the word before is the name of a key
	for _, w := range words {
		w = strings.Trim(w, `'"`)
		if fields := strings.Fields(w); len(fields) > 1 {
			if named || haveKey(fields) {
				return true
			}
			continue
		}
		flag := strings.HasPrefix(w, "-")
		if named && !flag && w != "" {
			return true
		}
		if wordHasKey(w) {
			return true
		}
		named = !strings.Contains(w, "=") && keyName.MatchString(w) && (flag || strings.HasSuffix(w, ":"))
	}
	return false
}

func wordHasKey(w string) bool {
	name, value, assigned := strings.Cut(w, "=")
	if !assigned || strings.Contains(name, "://") {
		name, value = "", w
	}
	if value != "" && keyName.MatchString(name) || tokenLike(name) {
		return true
	}
	if strings.Contains(value, "://") {
		return urlHasKey(value)
	}
	return tokenLike(value)
}
