package apps

import (
	"errors"
	"testing"

	"github.com/trebi-ai/trebi/internal/artifacts"
)

func TestToolchainsFor(t *testing.T) {
	t.Parallel()
	uv, deno := Manifest{Runtime: Runtime{UV: &UVRuntime{}}}, Manifest{Runtime: Runtime{Deno: &DenoRuntime{}}}
	bun := Manifest{Runtime: Runtime{Bun: &BunRuntime{}}}
	all := Toolchains{UV: NewUV("", "", ""), Deno: NewDeno(nil, ""), Bun: NewBun(nil, "")}
	for _, tc := range []struct {
		t    Toolchains
		m    Manifest
		name string
		err  error
	}{
		{all, uv, "uv", nil},
		{all, deno, "deno", nil},
		{all, bun, "bun", nil},
		{Toolchains{}, uv, "", artifacts.ErrNoUV},
		{Toolchains{}, deno, "", artifacts.ErrNoDeno},
		{Toolchains{}, bun, "", artifacts.ErrNoBun},
		{all, Manifest{}, "", errNoRuntime},
	} {
		got, err := tc.t.For(tc.m)
		if !errors.Is(err, tc.err) || (err == nil && got.Name() != tc.name) {
			t.Errorf("For(%+v) = %v, %v", tc.m.Runtime, got, err)
		}
	}
}
