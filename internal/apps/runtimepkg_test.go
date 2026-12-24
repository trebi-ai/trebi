package apps

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestRuntimeReleasesHaveCurrent(t *testing.T) {
	t.Parallel()
	current, _, err := CurrentPackage()
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := KnownPackage(current.Sum); !ok || got != current {
		t.Errorf("releases.json does not hold %+v: give the package a new version and add a line", current)
	}
}

func TestRuntimeReleasesAppendOnly(t *testing.T) {
	t.Parallel()
	var last []int
	for _, r := range runtimeReleases {
		var v []int
		for _, part := range strings.Split(r.Version, ".") {
			n, err := strconv.Atoi(part)
			if err != nil {
				t.Fatalf("version %q: %v", r.Version, err)
			}
			v = append(v, n)
		}
		if slices.Compare(v, last) <= 0 {
			t.Errorf("%s does not rise", r.Version)
		}
		last = v
	}
}
