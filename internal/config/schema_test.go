package config

import (
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/home"
)

func TestSchemaCoversEveryKey(t *testing.T) {
	sc := NewSchema()
	ids := map[string]bool{}
	for _, s := range sc.Sections {
		ids[s.ID] = true
	}
	types := []string{TypeString, TypeInt, TypeBool, TypeDuration, TypeList, TypeMap, TypeJSON}
	for _, k := range sc.Keys {
		if !ids[k.Section] {
			t.Errorf("%s: section %q not listed", k.Key, k.Section)
		}
		if !slices.Contains(types, k.Type) {
			t.Errorf("%s: type %q", k.Key, k.Type)
		}
		if k.Description == "" || strings.HasPrefix(k.Description, "Bridge resource ") {
			t.Errorf("%s: no written description", k.Key)
		}
	}
	if !ids["user"] {
		t.Error("section user is missing")
	}
	if k, ok := sc.Key("user.interests"); !ok || k.Type != TypeList || k.Section != "user" {
		t.Errorf("user.interests = %+v", k)
	}
	if k, ok := sc.Key("mobile.direct.discover"); !ok || k.Type != TypeBool || !k.Restart || k.Default != "true" {
		t.Errorf("mobile.direct.discover = %+v, %v", k, ok)
	}
	if k, _ := sc.Key("tools.claude.effort"); !slices.Contains(k.Enum, "max") {
		t.Fatalf("tools.claude.effort enum = %v", k.Enum)
	}
}

// TestToolApproval pins tools.<name>.approval: ask or auto, auto by default.
func TestToolApproval(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Cleanup(func() { home.SetBase("") })
	cfg := defaultConfig()
	if got := cfg.HarnessApproval("grok"); got != "auto" {
		t.Fatalf("default approval = %q", got)
	}
	if err := cfg.SetPath("tools.grok.approval", "maybe"); err == nil {
		t.Fatal("bad approval accepted")
	}
	if err := cfg.SetPath("tools.grok.approval", "ask"); err != nil {
		t.Fatal(err)
	}
	if got := cfg.HarnessApproval("grok"); got != "ask" {
		t.Fatalf("approval = %q", got)
	}
	if k, _ := NewSchema().Key("tools.grok.approval"); !slices.Equal(k.Enum, []string{"ask", "auto"}) {
		t.Fatalf("schema enum = %v", k.Enum)
	}
	cfg.Tools.Pin("grok").Approval = "always"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "tools.grok.approval") {
		t.Fatalf("validate = %v", err)
	}
	if HarnessAsksApproval("grok") || !HarnessAsksApproval("omp") {
		t.Fatal("only grok cannot ask")
	}
}
