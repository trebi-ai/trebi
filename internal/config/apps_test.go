package config

import (
	"errors"
	"slices"
	"testing"
)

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
	if k, ok := sc.Key("apps.security_review"); !ok || k.Restart || k.Type != TypeBool {
		t.Errorf("schema apps.security_review = %+v, %v", k, ok)
	}
	if k, ok := sc.Key("apps.ui_origins"); !ok || !k.Restart || k.Type != TypeList || k.Section != "apps" {
		t.Errorf("schema apps.ui_origins = %+v, %v", k, ok)
	}
}
