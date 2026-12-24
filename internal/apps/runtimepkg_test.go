package apps

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

var runtimeKinds = []RuntimeKind{RuntimeDeno, RuntimeUV}

func TestRuntimeReleasesHaveCurrent(t *testing.T) {
	t.Parallel()
	for _, kind := range runtimeKinds {
		current, _, err := CurrentPackage(kind)
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := KnownPackage(kind, current.Sum); !ok || got != current {
			t.Errorf("releases.json does not hold %+v: give the package a new version and add a line", current)
		}
	}
}

func TestRuntimeReleasesAppendOnly(t *testing.T) {
	t.Parallel()
	last := map[RuntimeKind][]int{}
	for _, r := range runtimeReleases {
		var v []int
		for _, part := range strings.Split(r.Version, ".") {
			n, err := strconv.Atoi(part)
			if err != nil {
				t.Fatalf("version %q: %v", r.Version, err)
			}
			v = append(v, n)
		}
		if slices.Compare(v, last[r.Kind]) <= 0 {
			t.Errorf("%s %s does not rise", r.Kind, r.Version)
		}
		last[r.Kind] = v
	}
}
