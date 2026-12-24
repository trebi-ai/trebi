package config

import (
	"strings"
	"testing"
)

func TestCloudAPIURLs(t *testing.T) {
	t.Parallel()
	empty := []string{}
	custom := []string{" https://b.example ", ""}
	for _, tc := range []struct {
		name string
		cfg  CloudConfig
		want []string
	}{
		{"default", CloudConfig{}, []string{DefaultCloudAPIURL, DefaultCloudFallbackURL}},
		{"own api_url has no default fallback", CloudConfig{APIURL: "https://a.example"}, []string{"https://a.example"}},
		{"explicit empty list", CloudConfig{FallbackURLs: &empty}, []string{DefaultCloudAPIURL}},
		{"explicit list", CloudConfig{APIURL: "https://a.example", FallbackURLs: &custom}, []string{"https://a.example", "https://b.example"}},
	} {
		got := tc.cfg.APIURLs()
		if strings.Join(got, " ") != strings.Join(tc.want, " ") {
			t.Errorf("%s: APIURLs() = %v, want %v", tc.name, got, tc.want)
		}
	}
}
