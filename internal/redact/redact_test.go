package redact_test

import (
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/hometest"
	"github.com/trebi-ai/trebi/internal/redact"
	"github.com/trebi-ai/trebi/internal/secrets"
)

func TestMain(m *testing.M) { hometest.Main(m) }

func TestStringLongestFirst(t *testing.T) {
	t.Parallel()
	s := redact.New(map[string]secrets.Secret{
		"SHORT": "abcdefgh",
		"LONG":  "abcdefgh-and-more",
	})
	got := s.String("a=abcdefgh-and-more b=abcdefgh")
	equal(t, "a=‹secret:LONG› b=‹secret:SHORT›", got)
}

func TestJSONEscapedValue(t *testing.T) {
	t.Parallel()
	s := redact.New(map[string]secrets.Secret{"K": "pa\"ss&<word>\n12"})
	for _, in := range []string{
		`{"v":"pa\"ss&<word>\n12"}`,
		`{"v":"pa\"ss&<word>\n12"}`,
	} {
		equal(t, `{"v":"‹secret:K›"}`, s.String(in))
	}
	equal(t, `{"v":"‹secret:K›"}`, string(s.Bytes([]byte(`{"v":"pa\"ss&<word>\n12"}`))))
}

func TestURLEscapedValue(t *testing.T) {
	t.Parallel()
	v := "p@ss w/rd+12345"
	s := redact.New(map[string]secrets.Secret{"K": secrets.Secret(v)})
	equal(t, "GET /x?k=‹secret:K›", s.String("GET /x?k="+url.QueryEscape(v)))
}

func TestShortValueSkipped(t *testing.T) {
	t.Parallel()
	s := redact.New(map[string]secrets.Secret{"TINY": "1234567", "EMPTY": ""})
	equal(t, "1234567", s.String("1234567"))
}

// TestHidesRecoveryKey: each set hides the recovery key, also one with no value.
func TestHidesRecoveryKey(t *testing.T) {
	home.SetBase(t.TempDir())
	t.Cleanup(func() { home.SetBase("") })
	const key = "0123-4567-89AB-CDEF-GHJK-MNPQ-RSTV-WXYZ"
	if err := secrets.HomeDir().SetBackupKey(key); err != nil {
		t.Fatal(err)
	}
	got := redact.New(nil).String(key + " " + strings.ReplaceAll(key, "-", ""))
	equal(t, "‹secret:backup.key› ‹secret:backup.key.short›", got)
}

func TestAddConcurrent(t *testing.T) {
	t.Parallel()
	s := redact.New(nil)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			s.Add(map[string]secrets.Secret{"K": "abcdefghij"})
		}()
		go func() {
			defer wg.Done()
			_ = s.String("x abcdefghij y")
		}()
	}
	wg.Wait()
	equal(t, "x ‹secret:K› y", s.String("x abcdefghij y"))
}

func equal(t *testing.T, want, got string) {
	t.Helper()
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
