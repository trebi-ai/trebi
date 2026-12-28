package config

import (
	"reflect"
	"slices"
	"testing"

	"github.com/trebi-ai/trebi/internal/notify"
)

func TestSetPath_RoundTrip(t *testing.T) {
	t.Parallel()
	cfg := defaultConfig()
	cfg.applyDefaults()
	if err := cfg.SetPath("defaults.session.timeout", "45m"); err != nil {
		t.Fatal(err)
	}
	if cfg.Defaults.Session.Timeout != "45m" {
		t.Fatal(cfg.Defaults.Session.Timeout)
	}
	if err := cfg.SetPath("tools.claude.bridge.resources.rules", "false"); err != nil {
		t.Fatal(err)
	}
	if cfg.Tools.Claude.Bridge.Resources["rules"] != "false" {
		t.Fatalf("%v", cfg.Tools.Claude.Bridge.Resources)
	}
	if err := cfg.SetPath("tools.claude.power_model", " OFF "); err != nil || cfg.Tools.Claude.PowerModel != "off" {
		t.Fatalf("power_model: %v %q", err, cfg.Tools.Claude.PowerModel)
	}
	if err := cfg.SetPath("defaults.session.if_running", "retry"); err == nil {
		t.Fatal("want bad if_running error")
	}
	if err := cfg.SetPath("no.such.path", "x"); err == nil {
		t.Fatal("want unknown key")
	}
	if err := cfg.SetPath("api.host", "0.0.0.0"); err != nil {
		t.Fatal(err)
	}
	if cfg.API.Host != "0.0.0.0" {
		t.Fatal(cfg.API.Host)
	}
	if err := cfg.SetPath("api.port", "7433"); err != nil {
		t.Fatal(err)
	}
	if cfg.API.ListenAddr() != "0.0.0.0:7433" {
		t.Fatal(cfg.API.ListenAddr())
	}
	if err := cfg.SetPath("api.host", "not a host!"); err == nil {
		t.Fatal("want bad api.host error")
	}
	if err := cfg.SetPath("api.tls.insecure", "true"); err != nil {
		t.Fatal(err)
	}
	if !cfg.API.TLS.Insecure {
		t.Fatal("tls.insecure")
	}
	if err := cfg.SetPath("api.tls.cert", "/tmp/cert.pem"); err != nil {
		t.Fatal(err)
	}
	if err := cfg.SetPath("api.tls.key", "/tmp/key.pem"); err != nil {
		t.Fatal(err)
	}
	if !cfg.API.TLSEnabled() {
		t.Fatal("tls")
	}
	if err := cfg.SetPath("notify.route", `[{"via":"whatsapp","to":"+1555"},{"via":"email","to":"ops@acme.com"}]`); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Notify.Route) != 2 || cfg.Notify.Route[1].To != "ops@acme.com" {
		t.Fatalf("%+v", cfg.Notify.Route)
	}
	if err := cfg.SetPath("notify.route", `["email"]`); err == nil {
		t.Fatal("old channel list must fail")
	}
	if err := cfg.SetPath("notify.route", "-"); err != nil || cfg.Notify.Route != nil {
		t.Fatalf("clear %v %+v", err, cfg.Notify.Route)
	}
	if err := cfg.SetPath("notify.alerts", `{"inbox":["Usage"],"off":["pause_ended"]}`); err != nil {
		t.Fatal(err)
	}
	if got := cfg.Notify.Alerts; !reflect.DeepEqual(got, notify.Levels{Inbox: []string{"usage"}, Off: []string{"pause_ended"}}) {
		t.Fatalf("%+v", got)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`{"off":["waiting"]}`, `{"to":["a@b.co"]}`, `{"off":["nope"]}`, `[1]`, `{`} {
		if err := cfg.SetPath("notify.alerts", bad); err == nil {
			t.Fatalf("notify.alerts %s must fail", bad)
		}
	}
	if err := cfg.SetPath("notify.alerts", "-"); err != nil || !cfg.Notify.Alerts.Empty() {
		t.Fatalf("clear %v %+v", err, cfg.Notify.Alerts)
	}
	if err := cfg.SetPath("notify.approval_after", "soon"); err == nil {
		t.Fatal("bad approval_after must fail")
	}
	if err := cfg.SetPath("mobile.direct.discover", "false"); err != nil || cfg.Mobile.Direct.DiscoverOn() {
		t.Fatalf("set discover: %v %v", err, cfg.Mobile.Direct.DiscoverOn())
	}
	if err := cfg.UnsetPath("mobile.direct.discover"); err != nil || !cfg.Mobile.Direct.DiscoverOn() {
		t.Fatalf("reset discover: %v %v", err, cfg.Mobile.Direct.DiscoverOn())
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateAuto(t *testing.T) {
	withTempBase(t)
	set := func(value string) {
		t.Helper()
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.SetPath("update.auto", value); err != nil {
			t.Fatal(err)
		}
		if err := cfg.Save(); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		value string // "" is an unset
		on    bool
	}{{"true", true}, {"false", false}, {"true", true}, {"off", false}, {"", true}} {
		set(c.value)
		cfg, declared, err := LoadWithDeclared()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Update.AutoOn() != c.on {
			t.Errorf("set %q: on = %v", c.value, cfg.Update.AutoOn())
		}
		// The file has the key only when it is off.
		if declared["update"] == c.on || declared["update.auto"] == c.on {
			t.Errorf("set %q: declared %v", c.value, declared)
		}
	}
	if err := defaultConfig().SetPath("update.auto", "maybe"); err == nil {
		t.Error("bad value accepted")
	}
}

func TestUserKeysSaveRoundTrip(t *testing.T) {
	withTempBase(t)
	cfg := defaultConfig()
	cfg.applyDefaults()
	for k, v := range map[string]string{"user.name": "Ana", "user.timezone": "Europe/Berlin", "user.interests": "email,reports"} {
		if err := cfg.SetPath(k, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.User.Name != "Ana" || got.User.TimeZone != "Europe/Berlin" || !slices.Equal(got.User.Interests, []string{"email", "reports"}) {
		t.Fatalf("user = %+v", got.User)
	}
}
