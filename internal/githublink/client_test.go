package githublink

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/trebi-ai/trebi/internal/connectors/manifest"
	"github.com/trebi-ai/trebi/internal/githublink/ghfake"
)

func TestParse(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("ab", 20)
	cases := []struct {
		in      string
		repo    string
		ref     string
		path    string
		refPath []string
	}{
		{"https://github.com/o/r", "o/r", "", "", nil},
		{"github.com/o/r.git", "o/r", "", "", nil},
		{"https://github.com/o/r/tree/main/vitally-cli", "o/r", "", "", []string{"main", "vitally-cli"}},
		{"https://github.com/o/r/tree/main/a/b/", "o/r", "", "", []string{"main", "a", "b"}},
		{"https://github.com/o/r/blob/main/a/trebi-connector.yaml", "o/r", "", "", []string{"main", "a"}},
		{"o/r/a/b@v1.2.0", "o/r", "v1.2.0", "a/b", nil},
		{"https://github.com/o/r/tree/" + sha + "/a", "o/r", "", "", []string{sha, "a"}},
		{"https://github.com/o/r#readme", "o/r", "", "", nil},
	}
	for _, tc := range cases {
		src, refPath, err := Parse(tc.in)
		if err != nil {
			t.Fatalf("%s: %v", tc.in, err)
		}
		if src.Repo != tc.repo || src.Ref != tc.ref || src.Path != tc.path || src.Commit != "" || !slices.Equal(refPath, tc.refPath) {
			t.Fatalf("%s: %+v %v", tc.in, src, refPath)
		}
	}
	for _, bad := range []string{
		"", "https://gitlab.com/o/r", "https://gist.github.com/o/abc", "https://github.com/o/r/tree/main/../x",
		"https://github.com/o/r?tab=readme", "https://github.com/o", "https://github.com/-o-/r", "https://github.com/o/r/issues/1",
		"o/r/../x", "ftp://github.com/o/r", "o/r/a@../x",
	} {
		_, _, err := Parse(bad)
		var ve *manifest.ValidationError
		if !errors.As(err, &ve) || ve.Fields[0].Field != "url" {
			t.Fatalf("%q: want a url validation error, got %v", bad, err)
		}
	}
}

func TestSourceURL(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("c", 40)
	for _, tc := range []struct {
		src  Source
		want string
	}{
		{Source{Repo: "o/r"}, "https://github.com/o/r"},
		{Source{Repo: "o/r", Path: "a"}, "https://github.com/o/r/tree/HEAD/a"},
		{Source{Repo: "o/r", Ref: "main", Path: "a"}, "https://github.com/o/r/tree/main/a"},
		{Source{Repo: "o/r", Ref: "main", Path: "a", Commit: sha}, "https://github.com/o/r/tree/" + sha + "/a"},
	} {
		if got := tc.src.URL(); got != tc.want {
			t.Fatalf("%+v: %s", tc.src, got)
		}
	}
}

// fakeLogin is a Login with a fixed token that counts Forget.
type fakeLogin struct {
	token  atomic.Value
	forget atomic.Int32
}

func (l *fakeLogin) Token(context.Context) (string, error) { return l.token.Load().(string), nil }
func (l *fakeLogin) Forget()                               { l.forget.Add(1) }

func TestGitHubResolveSlashBranch(t *testing.T) {
	t.Parallel()
	gh := ghfake.New()
	defer gh.Close()
	sha := gh.Push("o/r", "feature/x", map[string]ghfake.File{"tool/a.txt": {Body: "a"}})
	c := NewClient(nil, gh.API.URL, nil)
	src, refPath, err := Parse("https://github.com/o/r/tree/feature/x/tool")
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Resolve(context.Background(), src, refPath)
	if err != nil {
		t.Fatal(err)
	}
	if got.Ref != "feature/x" || got.Path != "tool" || got.Commit != sha {
		t.Fatalf("resolved %+v", got)
	}
	if _, err := c.Resolve(context.Background(), src, []string{"nope", "a"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing ref: %v", err)
	}
}

func TestGitHubFetchFolder(t *testing.T) {
	t.Parallel()
	gh := ghfake.New()
	defer gh.Close()
	files := map[string]ghfake.File{
		"README.md":           {Body: "root"},
		"tool/main.go":        {Body: "package main"},
		"tool/run.sh":         {Body: "#!/bin/sh", Exec: true},
		"tool/docs/x.md":      {Body: "x"},
		"tool/link":           {Link: "docs/x.md"},
		"other/secret.txt":    {Body: "no"},
		"toolbox/not-me.txt":  {Body: "no"},
		"tool/sub/deeper.txt": {Body: "d"},
	}
	sha := gh.Push("o/r", "main", files)
	c := NewClient(nil, gh.API.URL, nil)
	src := Source{Repo: "o/r", Ref: "main", Path: "tool", Commit: sha}
	dir := t.TempDir()
	digest, err := c.Fetch(context.Background(), src, dir, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, _ error) error {
		if !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			got = append(got, filepath.ToSlash(rel))
		}
		return nil
	})
	want := []string{"docs/x.md", "link", "main.go", "run.sh", "sub/deeper.txt"}
	if !slices.Equal(got, want) {
		t.Fatalf("files %v, want %v", got, want)
	}
	if st, _ := os.Stat(filepath.Join(dir, "run.sh")); st.Mode()&0o100 == 0 {
		t.Fatalf("run.sh lost the exec bit: %v", st.Mode())
	}
	// The same files with another compression give the same digest.
	gh.Compression(gzip.BestCompression)
	dir2 := t.TempDir()
	digest2, err := c.Fetch(context.Background(), src, dir2, DefaultLimits())
	if err != nil || digest2 != digest || !strings.HasPrefix(digest, "sha256:") {
		t.Fatalf("digest %s vs %s: %v", digest, digest2, err)
	}
	// A folder that is not in the tree is not found.
	if _, err := c.Fetch(context.Background(), Source{Repo: "o/r", Path: "nope", Commit: sha}, t.TempDir(), DefaultLimits()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing folder: %v", err)
	}
}

func TestUntarRefusals(t *testing.T) {
	t.Parallel()
	cases := map[string]map[string]ghfake.File{
		"traversal": {"a/../../x": {Body: "x"}},
		"absolute":  {"/etc/x": {Body: "x"}},
		"link out":  {"a/l": {Link: "../../etc/passwd"}},
		"link abs":  {"a/l": {Link: "/etc/passwd"}},
	}
	for name, files := range cases {
		data, err := ghfake.Tarball("top", files, gzip.DefaultCompression)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := UntarGz(bytes.NewReader(data), t.TempDir(), "*/", Limits{}); err == nil {
			t.Fatalf("%s: want an error", name)
		}
	}
	many := map[string]ghfake.File{}
	for i := range 5 {
		many[fmt.Sprintf("f%d", i)] = ghfake.File{Body: "12345"}
	}
	data, _ := ghfake.Tarball("top", many, gzip.DefaultCompression)
	if _, err := UntarGz(bytes.NewReader(data), t.TempDir(), "*/", Limits{Entries: 4}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("entries: %v", err)
	}
	if _, err := UntarGz(bytes.NewReader(data), t.TempDir(), "*/", Limits{Size: 20}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("size: %v", err)
	}
	r := &capReader{r: bytes.NewReader(data), max: 10}
	if _, err := UntarGz(r, t.TempDir(), "*/", Limits{}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("download: %v", err)
	}
}

func TestGitHubToken(t *testing.T) {
	t.Parallel()
	gh := ghfake.New()
	defer gh.Close()
	sha := gh.Push("o/priv", "main", map[string]ghfake.File{"a.txt": {Body: "a"}})
	gh.Private("o/priv", "tok")

	// No login: a private repository is not found, and the message names
	// the GitHub CLI login.
	anon := NewClient(nil, gh.API.URL, nil)
	_, err := anon.Resolve(context.Background(), Source{Repo: "o/priv", Ref: "main"}, nil)
	var se *Error
	if !errors.As(err, &se) || !errors.Is(err, ErrNotFound) || se.Token || !strings.Contains(se.Message, "GitHub CLI") {
		t.Fatalf("anon: %v", err)
	}
	for _, r := range gh.Requests() {
		if r.Auth != "" {
			t.Fatalf("a token went with no login: %+v", r)
		}
	}

	// With a login, the token goes to the API and the codeload host only.
	login := newFakeLogin("tok")
	c := fixtureClient(gh.API.URL, login)
	if _, err := c.Fetch(context.Background(), Source{Repo: "o/priv", Commit: sha}, t.TempDir(), DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	reqs := gh.Requests()
	last := reqs[len(reqs)-1]
	if last.Auth != "Bearer tok" || !strings.Contains(last.Path, "legacy.tar.gz") {
		t.Fatalf("codeload request %+v", last)
	}
	other, _ := url.Parse(gh.Codeload.URL)
	other.Host = "localhost:" + other.Port()
	if tok := c.tokenFor(context.Background(), other); tok != "" {
		t.Fatalf("the token goes to %s", other)
	}

	// A 401 forgets the login and tries once more with the fresh token.
	swap := &swapLogin{fakeLogin: newFakeLogin("stale"), next: "tok"}
	c = fixtureClient(gh.API.URL, swap)
	got, err := c.Resolve(context.Background(), Source{Repo: "o/priv", Ref: "main"}, nil)
	if err != nil || got.Commit != sha || swap.forget.Load() != 1 {
		t.Fatalf("retry: %+v %v forget=%d", got, err, swap.forget.Load())
	}
}

// swapLogin gives the next token after Forget.
func TestGitHubReleaseAsset(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	gh := ghfake.New()
	defer gh.Close()
	gh.Push("o/priv", "main", map[string]ghfake.File{"a.txt": {Body: "a"}})
	gh.Release("o/priv", "v1.0.0", map[string][]byte{"app.tar.gz": []byte("app"), "SHA256SUMS": []byte("sums")})
	gh.Private("o/priv", "tok")

	if _, err := NewClient(nil, gh.API.URL, nil).ReleaseAsset(ctx, "o/priv", "v1.0.0", "app.tar.gz"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("anon: %v", err)
	}
	c := fixtureClient(gh.API.URL, newFakeLogin("tok"))
	for name, want := range map[string]string{"app.tar.gz": "app", "SHA256SUMS": "sums"} {
		got, err := c.ReleaseAsset(ctx, "o/priv", "v1.0.0", name)
		if err != nil || string(got) != want {
			t.Fatalf("%s = %q %v", name, got, err)
		}
	}
	if _, err := c.ReleaseAsset(ctx, "o/priv", "v1.0.0", "other"); err == nil || !strings.Contains(err.Error(), "no file other") {
		t.Fatalf("missing asset: %v", err)
	}
	if _, err := c.ReleaseAsset(ctx, "o/priv", "v9", "app.tar.gz"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing release: %v", err)
	}
}

type swapLogin struct {
	*fakeLogin
	next string
}

func (l *swapLogin) Forget() {
	l.fakeLogin.Forget()
	l.token.Store(l.next)
}

func TestGitHubRateLimit(t *testing.T) {
	t.Parallel()
	gh := ghfake.New()
	defer gh.Close()
	gh.RateLimit(true)
	c := NewClient(nil, gh.API.URL, nil)
	_, err := c.Resolve(context.Background(), Source{Repo: "o/r"}, nil)
	var se *Error
	if !errors.As(err, &se) || !errors.Is(err, ErrRateLimited) || se.RetryAfter <= 0 {
		t.Fatalf("rate limit: %v", err)
	}
}

func TestGitHubManifestAndHead(t *testing.T) {
	t.Parallel()
	gh := ghfake.New()
	defer gh.Close()
	first := gh.Push("o/r", "main", map[string]ghfake.File{"tool/trebi-connector.yaml": {Body: "version: 0.1.0"}})
	second := gh.Push("o/r", "main", map[string]ghfake.File{"tool/trebi-connector.yaml": {Body: "version: 0.2.0"}})
	c := NewClient(nil, gh.API.URL, nil)
	src := Source{Repo: "o/r", Ref: "main", Path: "tool", Commit: first}
	head, err := c.Head(context.Background(), src)
	if err != nil || head != second {
		t.Fatalf("head %s %v", head, err)
	}
	b, err := c.File(context.Background(), src, head, "trebi-connector.yaml")
	if err != nil || string(b) != "version: 0.2.0" {
		t.Fatalf("manifest %q %v", b, err)
	}
}

func TestNewClientFixtureDropsLogin(t *testing.T) {
	t.Parallel()
	l := newFakeLogin("tok")
	if c := NewClient(nil, "http://127.0.0.1:1/", l); c.login != nil || c.API() != "http://127.0.0.1:1" {
		t.Fatalf("fixture client: login %v, api %s", c.login, c.API())
	}
	if c := NewClient(nil, "", l); c.login == nil || c.API() != DefaultAPI {
		t.Fatalf("default client: login %v, api %s", c.login, c.API())
	}
	if c := NewClient(nil, DefaultAPI+"/", l); c.login == nil {
		t.Fatal("the default API with a slash lost the login")
	}
}

func TestFetchLimitsArgument(t *testing.T) {
	t.Parallel()
	gh := ghfake.New()
	defer gh.Close()
	files := map[string]ghfake.File{}
	for i := range 5 {
		files[fmt.Sprintf("tool/f%d", i)] = ghfake.File{Body: "12345"}
	}
	sha := gh.Push("o/r", "main", files)
	c := NewClient(nil, gh.API.URL, nil)
	src := Source{Repo: "o/r", Path: "tool", Commit: sha}
	if _, err := c.Fetch(context.Background(), src, t.TempDir(), Limits{Entries: 4}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("entries: %v", err)
	}
	if _, err := c.Fetch(context.Background(), src, t.TempDir(), Limits{Size: 20}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("size: %v", err)
	}
	if _, err := c.Fetch(context.Background(), src, t.TempDir(), Limits{Archive: 10}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("archive: %v", err)
	}
	if _, err := c.Fetch(context.Background(), src, t.TempDir(), Limits{Entries: 5, Size: 25}); err != nil {
		t.Fatalf("within limits: %v", err)
	}
}

func newFakeLogin(tok string) *fakeLogin {
	l := &fakeLogin{}
	l.token.Store(tok)
	return l
}

// fixtureClient is a client with a login for a fixture server. NewClient
// drops the login for such a server, so the test sets it.
func fixtureClient(api string, l Login) *Client {
	c := NewClient(nil, api, nil)
	c.login = l
	return c
}
