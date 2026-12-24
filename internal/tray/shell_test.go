package tray

import (
	"testing"
)

func TestRouteFromLink(t *testing.T) {
	t.Parallel()
	tests := []struct {
		link, want string
		err        bool
	}{
		{link: "trebi://", want: "/"},
		{link: "trebi://run/abc?tab=session&request=r1", want: "/run/abc?tab=session&request=r1"},
		{link: "trebi://inbox", want: "/inbox"},
		{link: "trebi://inbox/", want: "/inbox"},
		{link: "trebi://../x", want: "/x"},
		{link: "trebi:run/abc", want: "/run/abc"},
		{link: "http://x", err: true},
		{link: "ai.trebi.shell://open", err: true},
	}
	for _, tt := range tests {
		got, err := RouteFromLink(tt.link)
		if (err != nil) != tt.err {
			t.Errorf("%s: err %v, want err %v", tt.link, err, tt.err)
			continue
		}
		if got != tt.want {
			t.Errorf("%s: %q, want %q", tt.link, got, tt.want)
		}
	}
}
