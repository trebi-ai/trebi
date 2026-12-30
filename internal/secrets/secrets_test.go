package secrets_test

import (
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/secrets"
)

func TestSecretRedactionAndRoundTrip(t *testing.T) {
	home.SetBase(t.TempDir())
	t.Cleanup(func() { home.SetBase("") })

	if err := secrets.Set("api-key", "super-secret"); err != nil {
		t.Fatal(err)
	}
	names, err := secrets.List()
	if err != nil || len(names) != 1 || names[0] != "api-key" {
		t.Fatalf("%v %v", names, err)
	}
	v, err := secrets.Get("api-key")
	if err != nil || string(v) != "super-secret" {
		t.Fatal(err)
	}
	// LogValue must not leak
	if v.LogValue().String() == "super-secret" {
		t.Fatal("leaked")
	}
	if v.LogValue().Equal(slog.StringValue("[secret]")) == false {
		// just ensure it is not the raw secret
		if v.LogValue().String() != "[secret]" {
			t.Fatalf("%v", v.LogValue())
		}
	}
	if err := secrets.Delete("api-key"); err != nil {
		t.Fatal(err)
	}
}

// TestSecretCheckName proves a name that could leave the secrets directory is
// refused by every file operation.
func TestSecretCheckName(t *testing.T) {
	home.SetBase(t.TempDir())
	t.Cleanup(func() { home.SetBase("") })
	for _, good := range []string{"api-key", "assistant.api_key", "docker-mcp_TOKEN", "GH_TOKEN"} {
		if err := secrets.CheckName(good); err != nil {
			t.Errorf("%q: %v", good, err)
		}
	}
	for _, bad := range []string{"", "../x", "a/b", ".hidden", "..", "x_../../y"} {
		if err := secrets.CheckName(bad); !errors.Is(err, secrets.ErrBadName) {
			t.Errorf("%q passed", bad)
		}
		if err := secrets.Set(bad, "v"); !errors.Is(err, secrets.ErrBadName) {
			t.Errorf("set %q: %v", bad, err)
		}
		if _, err := secrets.Get(bad); !errors.Is(err, secrets.ErrBadName) {
			t.Errorf("get %q: %v", bad, err)
		}
		if err := secrets.Delete(bad); !errors.Is(err, secrets.ErrBadName) {
			t.Errorf("delete %q: %v", bad, err)
		}
	}
}

// TestBackupKeyIsReserved proves that only the BackupKey methods reach the
// recovery key, also with another case on a disk that ignores case.
func TestBackupKeyIsReserved(t *testing.T) {
	d := secrets.Dir(t.TempDir())
	if d.HasBackupKey() {
		t.Fatal("a new folder has a key")
	}
	if err := d.SetBackupKey("KEY-TEXT"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{secrets.BackupKeyName, "Backup.KEY"} {
		if v, err := d.Get(name); !errors.Is(err, secrets.ErrReserved) || v != "" {
			t.Errorf("get %s: %v", name, err)
		}
		if err := d.Set(name, "x"); !errors.Is(err, secrets.ErrReserved) {
			t.Errorf("set %s: %v", name, err)
		}
		if err := d.Delete(name); !errors.Is(err, secrets.ErrReserved) {
			t.Errorf("delete %s: %v", name, err)
		}
		if err := secrets.CheckUserName(name); !errors.Is(err, secrets.ErrReserved) {
			t.Errorf("user name %s: %v", name, err)
		}
		if d.Has(name) {
			t.Errorf("Has tells that %s exists", name)
		}
	}
	if names, err := d.List(); err != nil || len(names) != 0 {
		t.Errorf("the list shows %v (err %v)", names, err)
	}
	if v, err := d.BackupKey(); err != nil || string(v) != "KEY-TEXT" || !d.HasBackupKey() {
		t.Errorf("the key itself: err %v", err)
	}
}

func TestOwnerOf(t *testing.T) {
	label := func(id string) string { return "L:" + id }
	for name, want := range map[string]secrets.Owner{
		"harness.claude-zai.ANTHROPIC_AUTH_TOKEN": {Kind: secrets.OwnerHarness, Label: "L:claude-zai", Link: "/settings/harnesses?configure=claude-zai"},
		"harness.a.b.KEY":                         {Kind: secrets.OwnerHarness, Label: "L:a.b", Link: "/settings/harnesses?configure=a.b"},
		"cloud_device_key":                        {Kind: secrets.OwnerCloud, Label: "Trebi account", Link: "/settings/account"},
		"mobile_relay_key":                        {Kind: secrets.OwnerMobile, Label: "Phones and tablets", Link: "/settings/phones"},
		"machine_link_01ABC":                      {Kind: secrets.OwnerMachine, Label: "Machines", Link: "/settings/machines"},
		"assistant.api_key":                       {Kind: secrets.OwnerAssistant, Label: "Assistant", Link: "/settings/assistant"},
		"share_password_spw_1":                    {Kind: secrets.OwnerSharing, Label: "Saved passwords", Link: "/settings/sharing"},
	} {
		if got, ok := secrets.OwnerOf(name, label); !ok || got != want {
			t.Errorf("%s: %+v %v, want %+v", name, got, ok, want)
		}
	}
	for _, name := range []string{"GITHUB_TOKEN", "harness.KEY", "oauth.github"} {
		if got, ok := secrets.OwnerOf(name, label); ok {
			t.Errorf("%s: owner %+v, want none", name, got)
		}
	}
}

func TestLockedErrorUnwraps(t *testing.T) {
	var err error = &secrets.LockedError{Sources: []string{"bitwarden"}, Names: []string{"A"}}
	if !errors.Is(err, secrets.ErrSourceLocked) {
		t.Fatal("LockedError does not unwrap to ErrSourceLocked")
	}
	if got := err.Error(); !strings.Contains(got, "bitwarden") {
		t.Fatal(got)
	}
}

func TestRefName(t *testing.T) {
	if n, ok := secrets.RefName("secret:API_KEY"); !ok || n != "API_KEY" {
		t.Fatalf("%q %v", n, ok)
	}
	for _, v := range []string{"API_KEY", "secret:", ""} {
		if _, ok := secrets.RefName(v); ok {
			t.Fatalf("%q is not a reference", v)
		}
	}
}
