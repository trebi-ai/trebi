package config

import (
	"cmp"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DefaultAppsListen is the default apps.listen. The port differs from
// mobile.direct.port (7434), which binds all interfaces on a plan with phones.
const DefaultAppsListen = "127.0.0.1:7435"

// DefaultAppsCheckTimeout is the default apps.check_timeout: the time limit of one check of an app version.
const DefaultAppsCheckTimeout = 10 * time.Minute

// The values of apps.network.
const (
	AppsNetworkOff     = "off"
	AppsNetworkTailnet = "tailnet"
)

// AppsConfig is the apps block: the address of the apps listener, the network
// that reaches it, and the time limit of the check of an app version. The
// apps listener has no TLS and no auth, so it binds a loopback address; the
// private network goes through tailscale serve.
type AppsConfig struct {
	Listen  string `yaml:"listen,omitempty"`
	Network string `yaml:"network,omitempty"`
	// CheckTimeout is the time limit of one check of an app version, as a Go duration. Empty is the default.
	CheckTimeout string `yaml:"check_timeout,omitempty"`
	// SecurityReview false stops the security reviews that Trebi starts, and opens each cloud link of an app with no review. Nil is on.
	SecurityReview *bool `yaml:"security_review,omitempty"`
	// UIOrigins are the origins of a UI that another server serves, such as the
	// development server of the UI repository. They may frame an app page, as
	// the address of the API can.
	UIOrigins []string `yaml:"ui_origins,omitempty"`
	// Chat holds the limits of the chats of the apps.
	Chat AppsChatConfig `yaml:"chat,omitempty"`
}

// AppsChatConfig is the apps.chat block. Zero is the default.
type AppsChatConfig struct {
	MaxLive        int `yaml:"max_live,omitempty"`
	PerApp         int `yaml:"per_app,omitempty"`
	DailyTokensMax int `yaml:"daily_tokens_max,omitempty"`
}

// The defaults of apps.chat.
const (
	DefaultAppsChatMaxLive        = 4
	DefaultAppsChatPerApp         = 2
	DefaultAppsChatDailyTokensMax = 1_000_000
)

// DailyTokensLimit is the highest daily_tokens that an app can name.
func (c AppsChatConfig) DailyTokensLimit() int {
	return cmp.Or(c.DailyTokensMax, DefaultAppsChatDailyTokensMax)
}

// keys maps each apps.chat key to its field and default.
func (c *AppsChatConfig) keys() []appsChatKey {
	return []appsChatKey{
		{"apps.chat.max_live", &c.MaxLive, DefaultAppsChatMaxLive},
		{"apps.chat.per_app", &c.PerApp, DefaultAppsChatPerApp},
		{"apps.chat.daily_tokens_max", &c.DailyTokensMax, DefaultAppsChatDailyTokensMax},
	}
}

type appsChatKey struct {
	path  string
	value *int
	def   int
}

// ListenAddr is the bind address of the apps listener.
func (c AppsConfig) ListenAddr() string {
	if v := strings.TrimSpace(c.Listen); v != "" {
		return v
	}
	return DefaultAppsListen
}

// NetworkMode is the network that reaches the apps listener.
func (c AppsConfig) NetworkMode() string {
	if v := strings.TrimSpace(c.Network); v != "" {
		return v
	}
	return AppsNetworkOff
}

// CheckTimeoutDuration is the time limit of one check of an app version.
func (c AppsConfig) CheckTimeoutDuration() time.Duration {
	return positiveDuration(c.CheckTimeout, DefaultAppsCheckTimeout)
}

// SecurityReviewOn reports whether an app needs a security review before others open it.
func (c AppsConfig) SecurityReviewOn() bool { return c.SecurityReview == nil || *c.SecurityReview }

// UIOriginList is apps.ui_origins with no space and no trailing slash around
// each origin, as the content security policy of an app page names it.
func (c AppsConfig) UIOriginList() []string {
	out := make([]string, 0, len(c.UIOrigins))
	for _, o := range c.UIOrigins {
		if o = strings.TrimSuffix(strings.TrimSpace(o), "/"); o != "" {
			out = append(out, o)
		}
	}
	return out
}

func (e *ConfigError) checkApps(c AppsConfig, api APIConfig) {
	if m := c.NetworkMode(); m != AppsNetworkOff && m != AppsNetworkTailnet {
		e.add("apps.network", fmt.Sprintf("%q not in [%s, %s]", c.Network, AppsNetworkOff, AppsNetworkTailnet))
	}
	if err := durationErr("apps.check_timeout", c.CheckTimeout); err != nil {
		key, msg, _ := strings.Cut(err.Error(), ": ")
		e.add(key, msg)
	}
	for _, o := range c.UIOrigins {
		if !isOrigin(o) {
			e.add("apps.ui_origins", fmt.Sprintf("%q is not an origin such as http://localhost:5173", o))
		}
	}
	for _, k := range c.Chat.keys() {
		if *k.value < 0 {
			e.add(k.path, "must be 1 or more")
		}
	}
	addr := c.ListenAddr()
	host, port, err := net.SplitHostPort(addr)
	n, portErr := strconv.Atoi(port)
	if err != nil || portErr != nil || n < 1 || n > 65535 {
		e.add("apps.listen", fmt.Sprintf("%q is not an address with a port from 1 to 65535", addr))
		return
	}
	// An empty host binds all interfaces, so Loopback alone is not enough.
	if host == "" || !(APIConfig{Host: host}).Loopback() {
		e.add("apps.listen", fmt.Sprintf("%q is not a loopback address such as %s", addr, DefaultAppsListen))
	} else if ip := net.ParseIP(host); ip != nil && ip.To4() == nil {
		// The CLI of Tailscale writes the target host of a rule with no brackets, so a rule for an IPv6 address is not valid.
		e.add("apps.listen", fmt.Sprintf("%q is an IPv6 address; use 127.0.0.1, such as %s", addr, DefaultAppsListen))
	} else if addr == api.ListenAddr() {
		e.add("apps.listen", fmt.Sprintf("%q is the address of the API (api.host, api.port)", addr))
	}
}

// setAppsKey handles apps.* keys; handled=false when path is not one. An empty
// apps.listen is the default address, and an empty apps.check_timeout is the default time limit.
func (c *Config) setAppsKey(path, value string) (handled bool, err error) {
	switch path {
	case "apps.listen":
		c.Apps.Listen = clearOrValue(value)
		ce := &ConfigError{}
		ce.checkApps(c.Apps, c.API)
		if len(ce.Errors) > 0 {
			return true, fmt.Errorf("%s: %s", path, ce.Errors[0].Msg)
		}
	case "apps.network":
		v := strings.TrimSpace(value)
		switch clearOrValue(v) {
		case "", AppsNetworkOff, AppsNetworkTailnet:
		default:
			return true, fmt.Errorf("%s: %q not in [%s, %s]", path, value, AppsNetworkOff, AppsNetworkTailnet)
		}
		c.Apps.Network = clearOrValue(v)
	case "apps.check_timeout":
		v := clearOrValue(value)
		if err := durationErr(path, v); err != nil {
			return true, err
		}
		c.Apps.CheckTimeout = v
	case "apps.security_review":
		return true, c.Apps.setSecurityReview(path, clearOrValue(value))
	case "apps.ui_origins":
		list, err := parseStringSlice(value, true)
		if err != nil {
			return true, fmt.Errorf("%s: %w", path, err)
		}
		c.Apps.UIOrigins = list
		ce := &ConfigError{}
		ce.checkApps(c.Apps, c.API)
		if len(ce.Errors) > 0 {
			return true, fmt.Errorf("%s: %s", path, ce.Errors[0].Msg)
		}
	default:
		for _, k := range c.Apps.Chat.keys() {
			if k.path != path {
				continue
			}
			n := 0
			if v := clearOrValue(value); v != "" {
				var err error
				if n, err = strconv.Atoi(v); err != nil || n < 1 {
					return true, fmt.Errorf("%s: %q must be 1 or more", path, value)
				}
			}
			*k.value = n
			return true, nil
		}
		return false, nil
	}
	return true, nil
}

// setSecurityReview sets apps.security_review. An older Trebi refuses an unknown key, so the file has it only when it is off.
func (c *AppsConfig) setSecurityReview(path, value string) error {
	on := true
	if value != "" {
		var err error
		if on, err = parseBoolish(value); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	c.SecurityReview = nil
	if !on {
		c.SecurityReview = &on
	}
	return nil
}

// isOrigin says if s is an origin: an http or https scheme, a host, a port
// at most, and no path, query, fragment, or user.
func isOrigin(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https") &&
		(u.Path == "" || u.Path == "/") && !u.ForceQuery && u.RawQuery == "" && u.Fragment == "" && u.User == nil
}

func (l *pathEntryList) addApps(cfg *Config) {
	l.add("apps.listen", cfg.Apps.ListenAddr(), DefaultAppsListen)
	l.add("apps.network", cfg.Apps.NetworkMode(), AppsNetworkOff)
	l.add("apps.check_timeout", cfg.Apps.CheckTimeoutDuration().String(), DefaultAppsCheckTimeout.String())
	l.add("apps.security_review", strconv.FormatBool(cfg.Apps.SecurityReviewOn()), "true")
	for _, k := range cfg.Apps.Chat.keys() {
		l.add(k.path, strconv.Itoa(cmp.Or(*k.value, k.def)), strconv.Itoa(k.def))
	}
	l.add("apps.ui_origins", joinCSV(cfg.Apps.UIOriginList()), "")
}
