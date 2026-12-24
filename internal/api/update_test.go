package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"
)

func TestLookupGitHubLatest(t *testing.T) {
	t.Parallel()
	want := proAssetName("v0.3.0", runtime.GOOS, runtime.GOARCH)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "application/vnd.github+json" {
			t.Errorf("Accept=%q", r.Header.Get("Accept"))
		}
		fmt.Fprintf(w, `{"tag_name":"v0.3.0","assets":[{"name":%q,"browser_download_url":"https://example.com/%s"},{"name":"Trebi-0.3.0-universal.dmg","browser_download_url":"https://example.com/Trebi-0.3.0-universal.dmg"}]}`, want, want)
	}))
	t.Cleanup(ts.Close)
	tag, url, dmgURL, err := lookupGitHubLatest(t.Context(), ts.Client(), ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	if tag != "v0.3.0" {
		t.Fatalf("tag=%q", tag)
	}
	if url != "https://example.com/"+want {
		t.Fatalf("url=%q", url)
	}
	if dmgURL != "https://example.com/Trebi-0.3.0-universal.dmg" {
		t.Fatalf("dmgURL=%q", dmgURL)
	}
}
