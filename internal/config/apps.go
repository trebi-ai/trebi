package config

import (
	"fmt"
	"net"
	"strconv"
	"strings"
)

// DefaultAppsListen is the default apps.listen. The port differs from
// mobile.direct.port (7434), which binds all interfaces on a plan with phones.
const DefaultAppsListen = "127.0.0.1:7435"

// The values of apps.network.
const (
	AppsNetworkOff     = "off"
	AppsNetworkTailnet = "tailnet"
)

// AppsConfig is the apps block: the address of the apps listener and the
// network that reaches it. The apps listener has no TLS and no auth, so it
// binds a loopback address; the private network goes through tailscale serve.
type AppsConfig struct {
	Listen  string `yaml:"listen,omitempty"`
	Network string `yaml:"network,omitempty"`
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

func (e *ConfigError) checkApps(c AppsConfig, api APIConfig) {
	if m := c.NetworkMode(); m != AppsNetworkOff && m != AppsNetworkTailnet {
		e.add("apps.network", fmt.Sprintf("%q not in [%s, %s]", c.Network, AppsNetworkOff, AppsNetworkTailnet))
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
	} else if addr == api.ListenAddr() {
		e.add("apps.listen", fmt.Sprintf("%q is the address of the API (api.host, api.port)", addr))
	}
}

// setAppsKey handles apps.* keys; handled=false when path is not one. An empty
// apps.listen is the default address.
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
	default:
		return false, nil
	}
	return true, nil
}

func (l *pathEntryList) addApps(cfg *Config) {
	l.add("apps.listen", cfg.Apps.ListenAddr(), DefaultAppsListen)
	l.add("apps.network", cfg.Apps.NetworkMode(), AppsNetworkOff)
}
