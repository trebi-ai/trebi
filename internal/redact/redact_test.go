package redact_test

import (
	"net/url"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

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
	require.Equal(t, "a=‹secret:LONG› b=‹secret:SHORT›", got)
}

func TestJSONEscapedValue(t *testing.T) {
	t.Parallel()
	s := redact.New(map[string]secrets.Secret{"K": "pa\"ss&<word>\n12"})
	for _, in := range []string{
		`{"v":"pa\"ss&<word>\n12"}`,
		`{"v":"pa\"ss&<word>\n12"}`,
	} {
		require.Equal(t, `{"v":"‹secret:K›"}`, s.String(in))
	}
	require.Equal(t, []byte(`{"v":"‹secret:K›"}`), s.Bytes([]byte(`{"v":"pa\"ss&<word>\n12"}`)))
}

func TestURLEscapedValue(t *testing.T) {
	t.Parallel()
	v := "p@ss w/rd+12345"
	s := redact.New(map[string]secrets.Secret{"K": secrets.Secret(v)})
	require.Equal(t, "GET /x?k=‹secret:K›", s.String("GET /x?k="+url.QueryEscape(v)))
}

func TestShortValueSkipped(t *testing.T) {
	t.Parallel()
	s := redact.New(map[string]secrets.Secret{"TINY": "1234567", "EMPTY": ""})
	require.Equal(t, "1234567", s.String("1234567"))
}

func TestNilSetKeepsInput(t *testing.T) {
	t.Parallel()
	var s *redact.Set
	require.Equal(t, "abc", s.String("abc"))
	require.Equal(t, []byte("abc"), s.Bytes([]byte("abc")))
	s.Add(map[string]secrets.Secret{"K": "abcdefghij"})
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
	require.Equal(t, "x ‹secret:K› y", s.String("x abcdefghij y"))
}
