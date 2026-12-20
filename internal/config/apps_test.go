package config

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAppsConfigDefaults(t *testing.T) {
	t.Parallel()
	var c AppsConfig
	if c.ListenAddr() != "127.0.0.1:7435" || c.NetworkMode() != "off" {
		t.Fatalf("defaults: listen %q network %q", c.ListenAddr(), c.NetworkMode())
	}
	if cfg := defaultConfig(); cfg.Apps.ListenAddr() != DefaultAppsListen || cfg.Apps.NetworkMode() != AppsNetworkOff {
		t.Fatalf("the default config: %+v", cfg.Apps)
	}
	c = AppsConfig{Listen: "127.0.0.1:7444", Network: AppsNetworkTailnet}
	if c.ListenAddr() != "127.0.0.1:7444" || c.NetworkMode() != AppsNetworkTailnet {
		t.Fatalf("set: listen %q network %q", c.ListenAddr(), c.NetworkMode())
	}
}

func TestAppsConfigCheck(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		yaml string
		want string // field of the error; "" when the config is valid
	}{
		{name: "the defaults", yaml: ""},
		{name: "loopback", yaml: "apps:\n  listen: 127.0.0.1:7444\n  network: tailnet\n"},
		{name: "an IPv6 loopback", yaml: "apps:\n  listen: \"[::1]:7434\"\n", want: "apps.listen"},
		{name: "all interfaces", yaml: "apps:\n  listen: 0.0.0.0:7435\n", want: "apps.listen"},
		{name: "no host", yaml: "apps:\n  listen: \":7434\"\n", want: "apps.listen"},
		{name: "another machine", yaml: "apps:\n  listen: 192.168.1.10:7434\n", want: "apps.listen"},
		{name: "the API port", yaml: "apps:\n  listen: 127.0.0.1:7433\n", want: "apps.listen"},
		{name: "no port", yaml: "apps:\n  listen: 127.0.0.1\n", want: "apps.listen"},
		{name: "port 0", yaml: "apps:\n  listen: 127.0.0.1:0\n", want: "apps.listen"},
		{name: "a public network", yaml: "apps:\n  network: public\n", want: "apps.network"},
		{name: "a check timeout", yaml: "apps:\n  check_timeout: 2m\n"},
		{name: "a bad check timeout", yaml: "apps:\n  check_timeout: soon\n", want: "apps.check_timeout"},
		{name: "UI origins", yaml: "apps:\n  ui_origins: [http://localhost:5173, https://ui.example.com/]\n"},
		{name: "a UI origin with a path", yaml: "apps:\n  ui_origins: [\"http://localhost:5173/ui\"]\n", want: "apps.ui_origins"},
		{name: "a UI origin with no scheme", yaml: "apps:\n  ui_origins: [localhost:5173]\n", want: "apps.ui_origins"},
		{name: "a UI origin with a query", yaml: "apps:\n  ui_origins: [\"http://localhost:5173?a=b\"]\n", want: "apps.ui_origins"},
		{name: "a UI origin with a user", yaml: "apps:\n  ui_origins: [\"http://a@localhost:5173\"]\n", want: "apps.ui_origins"},
		{name: "a UI origin with another scheme", yaml: "apps:\n  ui_origins: [\"chrome://app\"]\n", want: "apps.ui_origins"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			cfg := defaultConfig()
			if err := decodeConfig([]byte(c.yaml), cfg); err != nil {
				t.Fatal(err)
			}
			err := cfg.Validate()
			var ce *ConfigError
			if c.want == "" {
				if err != nil {
					t.Fatalf("validate = %v", err)
				}
				return
			}
			if !errors.As(err, &ce) {
				t.Fatalf("validate = %v, want an error on %s", err, c.want)
			}
			if !slices.ContainsFunc(ce.Errors, func(fe FieldError) bool { return fe.Field == c.want }) {
				t.Fatalf("validate = %v, want an error on %s", err, c.want)
			}
		})
	}

	sc := NewSchema()
	if k, ok := sc.Key("apps.listen"); !ok || !k.Restart || k.Type != TypeString || k.Section != "apps" {
		t.Errorf("schema apps.listen = %+v, %v", k, ok)
	}
	if k, ok := sc.Key("apps.network"); !ok || k.Restart || !slices.Equal(k.Enum, []string{AppsNetworkOff, AppsNetworkTailnet}) {
		t.Errorf("schema apps.network = %+v, %v", k, ok)
	}
	if k, ok := sc.Key("apps.ui_origins"); !ok || !k.Restart || k.Type != TypeList || k.Section != "apps" {
		t.Errorf("schema apps.ui_origins = %+v, %v", k, ok)
	}
}

func TestAppsUIOriginList(t *testing.T) {
	t.Parallel()
	c := AppsConfig{UIOrigins: []string{" http://localhost:5173/ ", "", "https://ui.example.com"}}
	if got, want := c.UIOriginList(), []string{"http://localhost:5173", "https://ui.example.com"}; !slices.Equal(got, want) {
		t.Fatalf("UIOriginList = %q, want %q", got, want)
	}
	if got := (AppsConfig{}).UIOriginList(); len(got) != 0 {
		t.Fatalf("UIOriginList of no origin = %q, want an empty list", got)
	}
}

// TestAppsConfigRefusesIPv6 proves that an IPv6 app address is refused with the address to use in its place.
func TestAppsConfigRefusesIPv6(t *testing.T) {
	t.Parallel()
	cfg := defaultConfig()
	if err := decodeConfig([]byte("apps:\n  listen: \"[::1]:7434\"\n"), cfg); err != nil {
		t.Fatal(err)
	}
	err := cfg.Validate()
	var ce *ConfigError
	if !errors.As(err, &ce) {
		t.Fatalf("validate = %v, want an error on apps.listen", err)
	}
	for _, fe := range ce.Errors {
		if fe.Field == "apps.listen" && (!strings.Contains(fe.Msg, "IPv6") || !strings.Contains(fe.Msg, DefaultAppsListen)) {
			t.Errorf("the message = %q, want the reason and %s", fe.Msg, DefaultAppsListen)
		}
	}
}

func TestAppsConfigCheckTimeout(t *testing.T) {
	t.Parallel()
	var zero AppsConfig
	if zero.CheckTimeoutDuration() != DefaultAppsCheckTimeout || DefaultAppsCheckTimeout != 10*time.Minute {
		t.Fatalf("the default check timeout: %v", zero.CheckTimeoutDuration())
	}
	if d := (AppsConfig{CheckTimeout: " 90s "}).CheckTimeoutDuration(); d != 90*time.Second {
		t.Fatalf("a set check timeout: %v", d)
	}
	// A value that does not parse takes the default, and the validation names the key.
	if d := (AppsConfig{CheckTimeout: "soon"}).CheckTimeoutDuration(); d != DefaultAppsCheckTimeout {
		t.Fatalf("a bad check timeout takes the default: %v", d)
	}
	cfg := defaultConfig()
	if err := decodeConfig([]byte("apps:\n  check_timeout: soon\n"), cfg); err != nil {
		t.Fatal(err)
	}
	err := cfg.Validate()
	var ce *ConfigError
	if !errors.As(err, &ce) || !slices.ContainsFunc(ce.Errors, func(fe FieldError) bool { return fe.Field == "apps.check_timeout" }) {
		t.Fatalf("validate = %v, want an error on apps.check_timeout", err)
	}

	// config set and config unset go through the path.
	cfg = defaultConfig()
	if err := cfg.SetPath("apps.check_timeout", "nope"); err == nil {
		t.Error("a bad check timeout passes config set")
	}
	if err := cfg.SetPath("apps.check_timeout", "2m"); err != nil || cfg.Apps.CheckTimeoutDuration() != 2*time.Minute {
		t.Fatalf("set check_timeout: %v %v", err, cfg.Apps.CheckTimeoutDuration())
	}
	var row PathEntry
	for _, e := range cfg.PathEntries(nil) {
		if e.Key == "apps.check_timeout" {
			row = e
		}
	}
	if row.Value != "2m0s" || row.Default != "10m0s" {
		t.Errorf("show row = %+v", row)
	}
	if err := cfg.UnsetPath("apps.check_timeout"); err != nil || cfg.Apps.CheckTimeoutDuration() != DefaultAppsCheckTimeout {
		t.Fatalf("unset check_timeout: %v %v", err, cfg.Apps.CheckTimeoutDuration())
	}
	if k, ok := NewSchema().Key("apps.check_timeout"); !ok || k.Type != TypeDuration || !k.Restart || k.Section != "apps" || k.Default != "10m0s" {
		t.Errorf("schema apps.check_timeout = %+v, %v", k, ok)
	}
}

func TestAppsConfigSetPath(t *testing.T) {
	t.Parallel()
	cfg := defaultConfig()
	if err := cfg.SetPath("apps.listen", "0.0.0.0:7434"); err == nil {
		t.Error("an address on all interfaces passes config set")
	}
	if err := cfg.SetPath("apps.listen", "127.0.0.1:7433"); err == nil {
		t.Error("the API address passes config set")
	}
	if err := cfg.SetPath("apps.network", "public"); err == nil {
		t.Error("an unknown network passes config set")
	}
	if err := cfg.SetPath("apps.listen", "127.0.0.1:7444"); err != nil || cfg.Apps.ListenAddr() != "127.0.0.1:7444" {
		t.Fatalf("set listen: %v %q", err, cfg.Apps.ListenAddr())
	}
	if err := cfg.SetPath("apps.network", "tailnet"); err != nil || cfg.Apps.NetworkMode() != AppsNetworkTailnet {
		t.Fatalf("set network: %v %q", err, cfg.Apps.NetworkMode())
	}
	by := map[string]PathEntry{}
	for _, e := range cfg.PathEntries(nil) {
		by[e.Key] = e
	}
	if e := by["apps.listen"]; e.Value != "127.0.0.1:7444" || e.Default != DefaultAppsListen {
		t.Errorf("show row = %+v", e)
	}
	if e := by["apps.network"]; e.Value != AppsNetworkTailnet || e.Default != AppsNetworkOff {
		t.Errorf("show row = %+v", e)
	}
	if err := cfg.UnsetPath("apps.listen"); err != nil || cfg.Apps.ListenAddr() != DefaultAppsListen {
		t.Fatalf("unset listen: %v %q", err, cfg.Apps.ListenAddr())
	}
	if err := cfg.UnsetPath("apps.network"); err != nil || cfg.Apps.NetworkMode() != AppsNetworkOff {
		t.Fatalf("unset network: %v %q", err, cfg.Apps.NetworkMode())
	}
}
