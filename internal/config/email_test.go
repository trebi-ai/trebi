package config

import (
	"strings"
	"testing"
	"time"
)

func TestEmailValidate(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		mod  func(*EmailConfig)
		want string
	}{
		{"valid", func(*EmailConfig) {}, ""},
		{"bad worker url", func(e *EmailConfig) { e.Worker = "mail.example" }, "email.worker"},
		{"bad token form", func(e *EmailConfig) { e.Token = "plain-value" }, "email.token"},
		{"empty secret name", func(e *EmailConfig) { e.Token = "secret:" }, "email.token"},
		{"missing domain", func(e *EmailConfig) { e.Domain = "" }, "email.domain"},
		{"domain with scheme", func(e *EmailConfig) { e.Domain = "https://mail.example.com" }, "email.domain"},
		{"poll too fast", func(e *EmailConfig) { e.PollInterval = "1s" }, "email.poll_interval"},
		{"poll too slow", func(e *EmailConfig) { e.PollInterval = "11m" }, "email.poll_interval"},
		{"poll unparsable", func(e *EmailConfig) { e.PollInterval = "fast" }, "email.poll_interval"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := defaultConfig()
			cfg.applyDefaults()
			cfg.Email = validEmailBlock()
			tc.mod(&cfg.Email)
			err := cfg.Validate()
			if tc.want == "" {
				if err != nil {
					t.Fatalf("want valid, got %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}
}

// TestEmailPartialBlock: a worker-less block is hosted mail tuning while the
// cloud link is on, and a config error when cloud.enabled is false.
func TestEmailPartialBlock(t *testing.T) {
	t.Parallel()
	cfg := defaultConfig()
	cfg.applyDefaults()
	cfg.Email = EmailConfig{FromName: "Ops"}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("hosted tuning must validate: %v", err)
	}
	off := false
	cfg.Cloud.Enabled = &off
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "email.worker") {
		t.Fatalf("want email.worker error, got %v", err)
	}
}

func TestEmailSetPathAndShow(t *testing.T) {
	t.Parallel()
	cfg := defaultConfig()
	cfg.applyDefaults()
	set := func(k, v string) {
		t.Helper()
		if err := cfg.SetPath(k, v); err != nil {
			t.Fatalf("set %s: %v", k, err)
		}
	}
	set("email.worker", "https://trebi-mail.example.workers.dev")
	set("email.token", "secret:trebi_mail")
	set("email.domain", "mail.example.com")
	set("email.poll_interval", "45s")
	set("email.require_dmarc", "false")
	set("email.from_name", "Ops")
	if !cfg.Email.Enabled() {
		t.Fatal("block must be enabled")
	}
	if d, err := cfg.Email.PollIntervalDuration(); err != nil || d != 45*time.Second {
		t.Fatalf("poll: %v, %v", d, err)
	}
	if cfg.Email.DMARCRequired() {
		t.Fatal("require_dmarc false must stick")
	}
	if cfg.Email.FromSenderName() != "Ops" {
		t.Fatalf("from name: %q", cfg.Email.FromSenderName())
	}
	by := map[string]PathEntry{}
	for _, e := range cfg.PathEntries(nil) {
		by[e.Key] = e
	}
	if by["email.worker"].Value != "https://trebi-mail.example.workers.dev" {
		t.Fatalf("show worker: %+v", by["email.worker"])
	}
	if by["email.require_dmarc"].Value != "false" {
		t.Fatalf("show dmarc: %+v", by["email.require_dmarc"])
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
}

func validEmailBlock() EmailConfig {
	return EmailConfig{
		Worker: "https://trebi-mail.example.workers.dev",
		Token:  "secret:trebi_mail",
		Domain: "mail.example.com",
	}
}
