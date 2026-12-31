package config

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/platform"
)

// configKey is all that Trebi knows about one key of config.yaml. The keys of
// tools.<name> and decisions.kinds.<kind> have no row, because config.yaml
// gives their names.
type configKey struct {
	name string
	desc string
	meta keyMeta
	show func(c *Config) (value, def string)
	// set gets a trimmed value. An empty value is an unset.
	set func(c *Config, value string) error
}

// findKey returns the row of name, or nil.
func findKey(name string) *configKey {
	i := slices.IndexFunc(configKeys, func(k configKey) bool { return k.name == name })
	if i < 0 {
		return nil
	}
	return &configKeys[i]
}

// restart marks a key that the daemon reads only at start.
func (k configKey) restart() configKey {
	k.meta.restart = true
	return k
}

// shows replaces the shown value and default.
func (k configKey) shows(def string, value func(c *Config) string) configKey {
	k.show = func(c *Config) (string, string) { return value(c), def }
	return k
}

// textKey is free text. "-" is empty.
func textKey(name, desc, def string, field func(*Config) *string) configKey {
	return configKey{
		name: name, desc: desc, meta: keyMeta{typ: TypeString},
		show: func(c *Config) (string, string) { return cmp.Or(strings.TrimSpace(*field(c)), def), def },
		set:  func(c *Config, v string) error { *field(c) = clearOrValue(v); return nil },
	}
}

// choiceKey is one of values, or empty. read turns the value that a person
// types into the value of the list.
func choiceKey(name, desc, def string, values []string, read func(string) string, field func(*Config) *string) configKey {
	k := textKey(name, desc, def, field)
	k.meta.enum = values
	k.set = func(c *Config, v string) error {
		pick := read(v)
		if pick != "" && !slices.Contains(values, pick) {
			return fmt.Errorf("%s: %q not in [%s]", name, v, strings.Join(values, ", "))
		}
		*field(c) = pick
		return nil
	}
	return k
}

// switchKey is a switch that is on when it is not set.
func switchKey(name, desc string, field func(*Config) **bool) configKey {
	return configKey{
		name: name, desc: desc, meta: keyMeta{typ: TypeBool},
		show: func(c *Config) (string, string) {
			on := *field(c)
			return strconv.FormatBool(on == nil || *on), "true"
		},
		set: func(c *Config, v string) error {
			if clearOrValue(v) == "" {
				*field(c) = nil
				return nil
			}
			on, err := parseBoolish(name, v)
			if err != nil {
				return err
			}
			*field(c) = &on
			return nil
		},
	}
}

// limitKey is a duration that can be off. "0" and "off" turn it off.
func limitKey(name, desc, def string, field func(*Config) *string) configKey {
	k := textKey(name, desc, def, field)
	k.meta.typ = TypeDuration
	k.set = func(c *Config, v string) error {
		v = clearOrValue(v)
		ce := &ConfigError{}
		if ce.checkDuration(name, v, true); len(ce.Errors) > 0 {
			return errors.New(ce.Errors[0].Msg)
		}
		*field(c) = v
		return nil
	}
	return k
}

// durationKey is a duration with a default. check gives the error of a bad value.
func durationKey(name, desc string, def time.Duration, check func(key, value string) error, field func(*Config) *string) configKey {
	return configKey{
		name: name, desc: desc, meta: keyMeta{typ: TypeDuration},
		show: func(c *Config) (string, string) { return positiveDuration(*field(c), def).String(), def.String() },
		set: func(c *Config, v string) error {
			if err := check(name, v); err != nil {
				return err
			}
			*field(c) = v
			return nil
		},
	}
}

// positive checks a duration above 0. An empty value takes the default.
func positive(example string) func(key, value string) error {
	return func(key, value string) error {
		if value = strings.TrimSpace(value); value == "" {
			return nil
		}
		if d, err := time.ParseDuration(value); err != nil || d <= 0 {
			return fmt.Errorf("%s: want a positive duration, for example %s", key, example)
		}
		return nil
	}
}

// anyDuration checks a duration of any sign. One that is not above 0 takes the default.
func anyDuration(example string) func(key, value string) error {
	return func(key, value string) error {
		if _, err := time.ParseDuration(value); err != nil && value != "" {
			return fmt.Errorf("%s: want a duration, for example %s", key, example)
		}
		return nil
	}
}

// numberRule is what a numberKey accepts.
type numberRule struct {
	want  string // the error text
	empty string // the number of an unset; "" refuses the unset
	max   int64  // 0 is no limit
}

// numberKey is a number that is not negative. 0 takes the default.
func numberKey[T int | int64](name, desc string, def T, rule numberRule, field func(*Config) *T) configKey {
	return configKey{
		name: name, desc: desc, meta: keyMeta{typ: TypeInt},
		show: func(c *Config) (string, string) {
			n := *field(c)
			if n <= 0 {
				n = def
			}
			return fmt.Sprint(n), fmt.Sprint(def)
		},
		set: func(c *Config, v string) error {
			n, err := strconv.ParseInt(cmp.Or(v, rule.empty), 10, 64)
			if err != nil || n < 0 || rule.max > 0 && n > rule.max {
				return fmt.Errorf("%s: %s", name, rule.want)
			}
			*field(c) = T(n)
			return nil
		},
	}
}

// keepKey is a count of runs to keep. 0 keeps all. A bad value takes the default.
func keepKey(name, desc string, def int, field func(*Config) *int) configKey {
	k := numberKey(name, desc, def, numberRule{want: "want non-negative integer", empty: strconv.Itoa(def)}, field)
	set := k.set
	k.set = func(c *Config, v string) error { *field(c) = def; return set(c, v) }
	return k.shows(strconv.Itoa(def), func(c *Config) string { return strconv.Itoa(*field(c)) })
}

// portKey is a TCP port.
func portKey(name, desc, want string, def, low int, field func(*Config) **int) configKey {
	return configKey{
		name: name, desc: desc, meta: keyMeta{typ: TypeInt},
		show: func(c *Config) (string, string) {
			n := def
			if p := *field(c); p != nil {
				n = *p
			}
			return strconv.Itoa(n), strconv.Itoa(def)
		},
		set: func(c *Config, v string) error {
			if clearOrValue(v) == "" {
				*field(c) = nil
				return nil
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < low || n > 65535 {
				return fmt.Errorf("%s: %s", name, want)
			}
			*field(c) = &n
			return nil
		},
	}
}

// chatLimitKey is one apps.chat limit. "-" is empty.
func chatLimitKey(name, desc string, def int, field func(*AppsChatConfig) *int) configKey {
	k := numberKey(name, desc, def, numberRule{}, func(c *Config) *int { return field(&c.Apps.Chat) })
	k.set = func(c *Config, v string) error {
		n := 0
		if clearOrValue(v) != "" {
			var err error
			if n, err = strconv.Atoi(v); err != nil || n < 1 {
				return fmt.Errorf("%s: %q must be 1 or more", name, v)
			}
		}
		*field(&c.Apps.Chat) = n
		return nil
	}
	return k.restart()
}

// relatedKey is one key of defaults.related. The checks of its values need
// the other keys, so setRelated holds them.
func relatedKey(field, desc, typ string, value func(RelatedValues) string) configKey {
	return configKey{
		name: "defaults.related." + field, desc: desc, meta: keyMeta{typ: typ, restart: true},
		show: func(c *Config) (string, string) {
			return value(c.Defaults.Related.Resolved()), value(RelatedDefaults{}.Resolved())
		},
		set: func(c *Config, v string) error { return c.setRelated(field, v) },
	}
}

// configKeys are the keys of config.yaml, in the sequence that config show and the settings page use.
var configKeys = []configKey{ //nolint:gochecknoglobals // fixed table, never mutated
	{
		name: "defaults.command", desc: "Default harness CLI when a job omits command", meta: keyMeta{typ: TypeString},
		show: func(c *Config) (string, string) { return c.Defaults.Command, "claude" },
		set: func(c *Config, v string) error {
			if v == "" {
				return errors.New("defaults.command: empty")
			}
			c.Defaults.Command = v
			return nil
		},
	},
	textKey("defaults.workspace", "System sender workspace (id or name) for alerts with no workspace",
		"", func(c *Config) *string { return &c.Defaults.Workspace }),
	limitKey("defaults.session.timeout", "Max continuous agent idle before timed_out (s/m/h)",
		"", func(c *Config) *string { return &c.Defaults.Session.Timeout }),
	limitKey("defaults.session.max_duration", "Wall-clock hard cap from task start (s/m/h); default 24h, off = no limit",
		"", func(c *Config) *string { return &c.Defaults.Session.MaxDuration }).
		shows("24h", func(c *Config) string { return c.Defaults.Session.MaxDuration }),
	limitKey("defaults.session.keep_alive", "Hold session after COMPLETE for follow-ups",
		"", func(c *Config) *string { return &c.Defaults.Session.KeepAlive }),
	limitKey("defaults.session.nudge", "Idle delay before typing continue (default off; set e.g. 5m)",
		"", func(c *Config) *string { return &c.Defaults.Session.Nudge }),
	choiceKey("defaults.session.if_running", "Overlap policy: queue|skip|replace", "", []string{"queue", "skip", "replace"},
		func(v string) string { return strings.ToLower(clearOrValue(v)) }, func(c *Config) *string { return &c.Defaults.Session.IfRunning }),
	{
		name: "defaults.memory.require_note", meta: keyMeta{typ: TypeBool},
		desc: "A job run that sends a message, changes a record, or saves an artifact must write a note (default true)",
		show: func(c *Config) (string, string) { return strconv.FormatBool(c.Defaults.Memory.RequireNote), "true" },
		set: func(c *Config, v string) error {
			on, err := parseBoolish("defaults.memory.require_note", cmp.Or(v, "true"))
			if err != nil {
				return err
			}
			c.Defaults.Memory.RequireNote = on
			return nil
		},
	},
	numberKey("defaults.memory.max_bytes", "Cap on MEMORY.md bytes in the launch prompt; 0 = no cap (default 16384)", DefaultMemoryMaxBytes,
		numberRule{want: "want non-negative integer", empty: strconv.Itoa(DefaultMemoryMaxBytes)}, func(c *Config) *int { return &c.Defaults.Memory.MaxBytes }).
		shows(strconv.Itoa(DefaultMemoryMaxBytes), func(c *Config) string { return strconv.Itoa(c.Defaults.Memory.MaxBytes) }),
	numberKey("defaults.state.max_rows", "Rows in trebi state for each job or agent (default 100000)", DefaultStateMaxRows,
		numberRule{want: "want non-negative integer", empty: "0"}, func(c *Config) *int { return &c.Defaults.State.MaxRows }).restart(),
	numberKey("defaults.state.max_bytes", "Bytes in trebi state for each job or agent (default 52428800)", DefaultStateMaxBytes,
		numberRule{want: "want non-negative integer", empty: "0"}, func(c *Config) *int64 { return &c.Defaults.State.MaxBytes }).restart(),
	relatedKey("enabled", "Add the Related now lines to each launch of an agent or a job (default true)",
		TypeBool, func(r RelatedValues) string { return strconv.FormatBool(r.Enabled) }),
	relatedKey("window", "How far back the Related now match looks, 1h to 720h (default 48h)", TypeDuration, func(r RelatedValues) string {
		if r.Window%time.Hour == 0 {
			return strconv.Itoa(int(r.Window.Hours())) + "h"
		}
		return r.Window.String()
	}),
	relatedKey("max_lines", "Most Related now lines for one message, 1 to 5 (default 3)",
		TypeInt, func(r RelatedValues) string { return strconv.Itoa(r.MaxLines) }),
	relatedKey("note_runes", "Characters of a note in a Related now line, 40 to 500 (default 160)",
		TypeInt, func(r RelatedValues) string { return strconv.Itoa(r.NoteRunes) }),
	relatedKey("rare_ratio", "A word in at most this part of the journal rows is rare; one rare word gives a line (default 0.001)",
		TypeString, func(r RelatedValues) string { return fmt.Sprint(r.RareRatio) }),
	relatedKey("rare_min_docs", "A word in at most this count of rows is also rare (default 3)",
		TypeInt, func(r RelatedValues) string { return strconv.Itoa(r.RareMinDocs) }),
	relatedKey("common_ratio", "A word in more than this part of the rows is common and does not count (default 0.02)",
		TypeString, func(r RelatedValues) string { return fmt.Sprint(r.CommonRatio) }),
	relatedKey("min_normal", "Words that are not rare that a row must match to give a line, 1 to 5 (default 2)",
		TypeInt, func(r RelatedValues) string { return strconv.Itoa(r.MinNormal) }),
	relatedKey("max_terms", "Most words of one message that the match uses, 4 to 64 (default 24)",
		TypeInt, func(r RelatedValues) string { return strconv.Itoa(r.MaxTerms) }),
	keepKey("defaults.keep_runs", "Finished runs that keep their details, for each job or agent; 0 = all (default 30)",
		DefaultKeepRuns, func(c *Config) *int { return &c.Defaults.KeepRuns }),
	keepKey("defaults.keep_skips", "Skipped runs that each job or agent keeps; 0 = all (default 20)",
		DefaultKeepSkips, func(c *Config) *int { return &c.Defaults.KeepSkips }),

	{
		name: "api.host", desc: "HTTP bind host (default 127.0.0.1; 0.0.0.0 opens LAN)", meta: keyMeta{typ: TypeString, restart: true},
		show: func(c *Config) (string, string) { return c.API.HostOrDefault(), DefaultAPIHost },
		set: func(c *Config, v string) error {
			host := clearOrValue(v)
			if !validAPIHost(host) {
				return fmt.Errorf("api.host: invalid host %q", v)
			}
			c.API.Host = host
			return nil
		},
	},
	portKey("api.port", "HTTP bind port (default 7433; 0 = ephemeral, written to api.json)",
		"want integer 0-65535", DefaultAPIPort, 0, func(c *Config) **int { return &c.API.Port }).restart(),
	textKey("api.tls.cert", "PEM cert path; required with api.tls.key for non-loopback HTTPS",
		"", func(c *Config) *string { return &c.API.TLS.Cert }).restart(),
	textKey("api.tls.key", "PEM key path; required with api.tls.cert", "", func(c *Config) *string { return &c.API.TLS.Key }).restart(),
	{
		name: "api.tls.insecure", meta: keyMeta{typ: TypeBool, restart: true},
		desc: "Allow plaintext on a non-loopback bind (Tailscale/LAN); default false",
		show: func(c *Config) (string, string) { return strconv.FormatBool(c.API.TLS.Insecure), "false" },
		set: func(c *Config, v string) error {
			on, err := parseBoolish("api.tls.insecure", cmp.Or(clearOrValue(v), "false"))
			if err != nil {
				return err
			}
			c.API.TLS.Insecure = on
			return nil
		},
	},
	{
		name: "terminal", meta: keyMeta{typ: TypeString, enum: []string{"Terminal", "iTerm", "Ghostty"}},
		desc: "macOS app for trebi run attach (Terminal|iTerm|Ghostty)",
		show: func(c *Config) (string, string) { return c.Terminal, "Terminal" },
		set: func(c *Config, v string) error {
			if !validTerminal(v) {
				return fmt.Errorf("terminal: %q not in [Terminal, iTerm, Ghostty]", v)
			}
			c.Terminal = v
			return nil
		},
	},
	{
		name: "tools.fallback", meta: keyMeta{typ: TypeString, enum: []string{"path", "require"}},
		desc: "When pin missing: require (fail) or path (use PATH)",
		show: func(c *Config) (string, string) { return c.Tools.Fallback, "path" },
		set: func(c *Config, v string) error {
			if !validFallbackMode(v) {
				return fmt.Errorf("tools.fallback: %q not in [require, path]", v)
			}
			c.Tools.Fallback = v
			return nil
		},
	},
	{
		name: "harness.runtime", meta: keyMeta{typ: TypeString, enum: []string{"cli", "tui"}},
		desc: "Vendor run runtime: cli (subprocess wire, default) or tui (incident kill switch)",
		show: func(c *Config) (string, string) { return cmp.Or(strings.TrimSpace(c.Harness.Runtime), "cli"), "cli" },
		set: func(c *Config, v string) error {
			v = strings.ToLower(v)
			if v != "" && v != "cli" && v != "tui" {
				return errors.New("harness.runtime: want cli or tui")
			}
			c.Harness.Runtime = v
			return nil
		},
	},

	{
		name: "toolbed.strict_path", meta: keyMeta{typ: TypeBool, restart: true},
		desc: "Give each run only the tools of its workspace. Off (the default): a run uses the programs of this machine first, then the tools of its workspace",
		show: func(c *Config) (string, string) { return strconv.FormatBool(c.Toolbed.Strict()), "false" },
		set: func(c *Config, v string) error {
			on, err := parseBoolish("toolbed.strict_path", v)
			if err != nil {
				return err
			}
			c.Toolbed.StrictPath = &on
			return nil
		},
	},
	durationKey("toolbed.check_interval", "Cadence of the check for tools that changed on this machine (default 5m)",
		DefaultToolsCheckInterval, positive("5m"), func(c *Config) *string { return &c.Toolbed.CheckInterval }).restart(),

	{
		name: "apps.listen", meta: keyMeta{typ: TypeString, restart: true},
		desc: "Address of the app listener on this machine, as an IPv4 loopback address (default 127.0.0.1:7435; needs a restart)",
		show: func(c *Config) (string, string) { return c.Apps.ListenAddr(), DefaultAppsListen },
		set: func(c *Config, v string) error {
			c.Apps.Listen = clearOrValue(v)
			return c.appsErr("apps.listen")
		},
	},
	choiceKey("apps.network", "Put the app address on the private network through Tailscale: off or tailnet (default off)",
		AppsNetworkOff, []string{AppsNetworkOff, AppsNetworkTailnet}, clearOrValue, func(c *Config) *string { return &c.Apps.Network }),
	{
		name: "apps.check_timeout", meta: keyMeta{typ: TypeDuration, restart: true},
		desc: "Time limit of one check of an app version on save, from its install to its tests (default 10m; needs a restart)",
		show: func(c *Config) (string, string) {
			return c.Apps.CheckTimeoutDuration().String(), DefaultAppsCheckTimeout.String()
		},
		set: func(c *Config, v string) error {
			v = clearOrValue(v)
			if err := durationErr("apps.check_timeout", v); err != nil {
				return err
			}
			c.Apps.CheckTimeout = v
			return nil
		},
	},
	{
		name: "apps.security_review", meta: keyMeta{typ: TypeBool},
		desc: "Check apps with a second AI before others can open them (default true). Off: a cloud link of an app opens with no review",
		show: func(c *Config) (string, string) { return strconv.FormatBool(c.Apps.SecurityReviewOn()), "true" },
		set:  func(c *Config, v string) error { return c.Apps.setSecurityReview(clearOrValue(v)) },
	},
	chatLimitKey("apps.chat.max_live", "Live chat sessions of all apps at one time (default 4; needs a restart)",
		DefaultAppsChatMaxLive, func(c *AppsChatConfig) *int { return &c.MaxLive }),
	chatLimitKey("apps.chat.per_app", "Live chat sessions of one app at one time (default 2; needs a restart)",
		DefaultAppsChatPerApp, func(c *AppsChatConfig) *int { return &c.PerApp }),
	chatLimitKey("apps.chat.daily_tokens_max", "Highest daily tokens that an app can set for its chat, and the cap of an app that sets none (default 1000000; needs a restart)",
		DefaultAppsChatDailyTokensMax, func(c *AppsChatConfig) *int { return &c.DailyTokensMax }),
	{
		name: "apps.ui_origins", meta: keyMeta{typ: TypeList, restart: true},
		desc: "Origins of a UI that another server serves, such as http://localhost:5173 for a development server: each may show an app page in a frame (default none; needs a restart)",
		show: func(c *Config) (string, string) { return strings.Join(c.Apps.UIOriginList(), ","), "" },
		set: func(c *Config, v string) error {
			list, err := parseList("apps.ui_origins", v)
			if err != nil {
				return err
			}
			c.Apps.UIOrigins = list
			return c.appsErr("apps.ui_origins")
		},
	},

	{
		name: "notify.route", meta: keyMeta{typ: TypeJSON},
		desc: `Copies of each alert to explicit addresses and rooms, as JSON, e.g. [{"via":"whatsapp","to":"+1555"},{"via":"email","to":"ops@acme.com"}]. Each person also gets the item on the channels of their own order`,
		show: func(c *Config) (string, string) { return c.Notify.routeJSON(), "" },
		set:  func(c *Config, v string) error { return c.Notify.setRoute(v) },
	},
	{
		name: "notify.alerts", meta: keyMeta{typ: TypeJSON},
		desc: `What Trebi tells you about, as JSON: {on, inbox, off} lists of groups or alert kinds. on sends a message, inbox shows only in the inbox, off shows nothing`,
		show: func(c *Config) (string, string) { return c.Notify.alertsJSON(), "" },
		set:  func(c *Config, v string) error { return c.Notify.setAlerts(v) },
	},
	limitKey("notify.waiting_after", "Escalate waiting tasks through the notify route (default 5m; off/0 disables)",
		"5m", func(c *Config) *string { return &c.Notify.WaitingAfter }).restart(),
	numberKey("notify.usage_warn_at", "Harness usage percent that pages a warning (default 80)",
		80, numberRule{want: "want integer 0-100", max: 100}, func(c *Config) *int { return &c.Notify.UsageWarnAt }).restart(),
	switchKey("notify.this_machine", "Show the notifications of Trebi on this machine (default true)",
		func(c *Config) **bool { return &c.Notify.ThisMachine }),

	numberKey("files.max_bytes", "Workspace file PUT/GET size cap in bytes (default 10485760)",
		DefaultFilesMaxBytes, numberRule{want: "want non-negative integer"}, func(c *Config) *int64 { return &c.Files.MaxBytes }).restart(),
	numberKey("uploads.max_bytes", "Size limit of one file added to a message, in bytes (default 52428800)",
		DefaultUploadsMaxBytes, numberRule{want: "want non-negative integer"}, func(c *Config) *int64 { return &c.Uploads.MaxBytes }).restart(),
	{
		name: "workspaces.root", desc: "Directory for pathless workspace create (default ~/trebi)", meta: keyMeta{typ: TypeString},
		show: func(c *Config) (string, string) {
			return cmp.Or(strings.TrimSpace(c.Workspaces.Root), DefaultWorkspacesRoot), DefaultWorkspacesRoot
		},
		set: func(c *Config, v string) error { c.Workspaces.Root = v; return nil },
	},

	{
		name: "assistant.harness", desc: "Harness for new sessions: empty = auto, native, or an agent-wire harness name", meta: keyMeta{typ: TypeString},
		show: func(c *Config) (string, string) { return c.Assistant.Harness, "" },
		set: func(c *Config, v string) error {
			if v != "" && !knownHarness(v) {
				return fmt.Errorf("assistant.harness: %q is not a known harness", v)
			}
			c.Assistant.Harness = v
			return nil
		},
	},
	textKey("assistant.model", "Native assistant model; empty keeps the harness in a pane", "", func(c *Config) *string { return &c.Assistant.Model }),
	choiceKey("assistant.effort", "Reasoning effort: low|medium|high (empty = harness default)",
		"", []string{"low", "medium", "high"}, strings.TrimSpace, func(c *Config) *string { return &c.Assistant.Effort }),
	choiceKey("assistant.mode", "Permission mode: ask|auto_edit|auto",
		DefaultAssistantMode, []string{"ask", "auto_edit", "auto"}, strings.TrimSpace, func(c *Config) *string { return &c.Assistant.Mode }),
	durationKey("assistant.idle_close", "Close an idle session process after this (for example 15m)",
		DefaultAssistantIdleClose, anyDuration("15m"), func(c *Config) *string { return &c.Assistant.IdleClose }),
	durationKey("assistant.permission_timeout", "Deny a headless permission after this (for example 10m)",
		DefaultAssistantPermissionTimeout, anyDuration("10m"), func(c *Config) *string { return &c.Assistant.PermissionTimeout }),
	durationKey("assistant.start_timeout", "Fail a turn that shows no output after this (for example 30s)",
		DefaultAssistantStartTimeout, anyDuration("30s"), func(c *Config) *string { return &c.Assistant.StartTimeout }),
	numberKey("assistant.max_live", "Live agent processes across all workspaces",
		DefaultAssistantMaxLive, numberRule{want: "want integer >= 0", empty: "0"}, func(c *Config) *int { return &c.Assistant.MaxLive }).restart(),
	textKey("assistant.native.model", "Native loop model (empty = native off)", "", func(c *Config) *string { return &c.Assistant.Native.Model }),
	choiceKey("assistant.native.api_format", "Native API format: openai | anthropic",
		"openai", []string{"openai", "anthropic"}, strings.ToLower, func(c *Config) *string { return &c.Assistant.Native.APIFormat }).
		shows("openai", func(c *Config) string { return c.Assistant.Native.Format() }),
	{
		name: "assistant.native.base_url", desc: "Native API origin (empty = api.openai.com / api.anthropic.com, no /v1)", meta: keyMeta{typ: TypeString},
		show: func(c *Config) (string, string) {
			def := c.Assistant.Native.DefaultBaseURL()
			return cmp.Or(strings.TrimSpace(c.Assistant.Native.BaseURL), def), def
		},
		set: func(c *Config, v string) error { c.Assistant.Native.BaseURL = clearOrValue(v); return nil },
	},
	{
		name: "assistant.api_key", desc: "API key (write-only; stored in secrets, never returned)", meta: keyMeta{typ: TypeString, secret: true},
		show: func(c *Config) (string, string) {
			if c.Assistant.APIKeyPresent || c.Assistant.pendingKey != "" {
				return "********", ""
			}
			return "", ""
		},
		set: func(c *Config, v string) error { c.Assistant.setKey(clearOrValue(v)); return nil },
	},
	{
		name: "assistant.native.api_key_env", desc: "Env var holding the native API key, preferred over the stored secret", meta: keyMeta{typ: TypeString},
		show: func(c *Config) (string, string) { return c.Assistant.Native.APIKeyEnv, "" },
		set: func(c *Config, v string) error {
			c.Assistant.Native.APIKeyEnv = clearOrValue(v)
			// A later env pin replaces a stored secret so precedence can fall back.
			c.Assistant.ClearKey()
			c.Assistant.Native.APIKeyPresent = false
			return nil
		},
	},
	{
		name: "assistant.native.api_key_source", desc: "Live native key source label (read-only)", meta: keyMeta{typ: TypeString},
		show: func(c *Config) (string, string) { return c.Assistant.Native.KeySourceName(), KeySourceNone },
		set:  func(*Config, string) error { return errors.New("assistant.native.api_key_source: read-only") },
	},
	numberKey("assistant.native.max_tokens", "Native per-response token cap (8192 when unset)",
		DefaultAssistantMaxTokens, numberRule{want: "want integer > 0"}, func(c *Config) *int { return &c.Assistant.Native.MaxTokens }),
	numberKey("assistant.native.context_tokens", "Native context window for compaction (0 = no compaction)",
		0, numberRule{want: "want integer >= 0"}, func(c *Config) *int { return &c.Assistant.Native.ContextTokens }),
	{
		name: "assistant.native.web_search", desc: "Anthropic server web search tool (openai ignores it)", meta: keyMeta{typ: TypeBool},
		show: func(c *Config) (string, string) {
			return strconv.FormatBool(c.Assistant.Native.WebSearchEnabled()), "true"
		},
		set: func(c *Config, v string) error {
			on, err := parseBoolish("assistant.native.web_search", v)
			if err != nil {
				return err
			}
			c.Assistant.Native.WebSearch = &on
			return nil
		},
	},
	numberKey("assistant.native.limits.daily_tokens", "Native daily token cap (0 = unlimited)",
		0, numberRule{want: "want integer >= 0"}, func(c *Config) *int { return &c.Assistant.Native.Limits.DailyTokens }),
	numberKey("assistant.native.limits.max_turns", "Native tool-loop turn cap (0 = loop default)",
		0, numberRule{want: "want integer >= 0"}, func(c *Config) *int { return &c.Assistant.Native.Limits.MaxTurns }),

	textKey("email.worker", "trebi-mail Worker URL; present enables the email channel",
		"", func(c *Config) *string { return &c.Email.Worker }).restart(),
	textKey("email.token", "secret:<name> holding the shared Worker token", "", func(c *Config) *string { return &c.Email.Token }).restart(),
	textKey("email.domain", "Bare hostname the workspace addresses live on", "", func(c *Config) *string { return &c.Email.Domain }).restart(),
	limitKey("email.poll_interval", "Ingress poll period (default 30s; 5s to 10m)",
		DefaultEmailPollInterval.String(), func(c *Config) *string { return &c.Email.PollInterval }).restart(),
	switchKey("email.require_dmarc", "Reject inbound mail without a DMARC pass (default true)",
		func(c *Config) **bool { return &c.Email.RequireDMARC }).restart(),
	textKey("email.from_name", "Display name on outbound mail (default Trebi)", "Trebi", func(c *Config) *string { return &c.Email.FromName }).restart(),
	{
		name: "email.content_days", desc: "Days to keep email message text (default 45; 0 = do not keep)", meta: keyMeta{typ: TypeString},
		show: func(c *Config) (string, string) {
			return strconv.Itoa(c.Email.ContentDaysOrDefault()), strconv.Itoa(DefaultEmailContentDays)
		},
		set: func(c *Config, v string) error { return c.Email.setContentDays(v) },
	},

	textKey("cloud.api_url", "Hosted account endpoint (default https://staging-api.trebi.ai)",
		DefaultCloudAPIURL, func(c *Config) *string { return &c.Cloud.APIURL }).restart(),
	{
		name: "cloud.fallback_urls", meta: keyMeta{typ: TypeList},
		desc: "Second addresses for Trebi Cloud, used when this network blocks the main address. [] turns this off (default https://trebi-cloud-api-staging.ocral.workers.dev)",
		show: func(c *Config) (string, string) {
			return strings.Join(c.Cloud.FallbackURLsOrDefault(), ","), DefaultCloudFallbackURL
		},
		set: func(c *Config, v string) error {
			urls, err := parseList("cloud.fallback_urls", v)
			if err != nil {
				return err
			}
			c.Cloud.FallbackURLs = nil
			if urls != nil { // "[]" is an empty list: no fallback
				c.Cloud.FallbackURLs = &urls
			}
			return nil
		},
	},
	switchKey("cloud.enabled", "Dial the hosted workers; false keeps a linked device offline (default true)",
		func(c *Config) **bool { return &c.Cloud.Enabled }).restart(),
	switchKey("cloud.remote_mcp", "Allow Claude, ChatGPT, and other remote MCP clients to use this machine through Trebi Cloud (default true)",
		func(c *Config) **bool { return &c.Cloud.RemoteMCP }),
	switchKey("cloud.mobile", "Allow paired phones and tablets to use this machine through Trebi Cloud (default true)",
		func(c *Config) **bool { return &c.Cloud.Mobile }),
	switchKey("mobile.direct.enabled", "Let paired phones and tablets on the same network connect to this machine directly, which is faster. Trebi Cloud stays the fallback (default true; needs a restart)",
		func(c *Config) **bool { return &c.Mobile.Direct.Enabled }).restart(),
	portKey("mobile.direct.port", "Port for phones and tablets on the same network (default 7434; needs a restart)",
		"want a TCP port (1 to 65535)", DefaultDirectPort, 1, func(c *Config) **int { return &c.Mobile.Direct.Port }).restart(),
	switchKey("mobile.direct.discover", "Tell phones and tablets on the same network that this machine is here, so that they find it at once (default true; needs a restart)",
		func(c *Config) **bool { return &c.Mobile.Direct.Discover }).restart(),

	{
		name: "connectors.registries", meta: keyMeta{typ: TypeJSON},
		desc: `MCP registries the connector catalog reads: name=url pairs, or JSON [{"name","url","kind"}] with kind mcp-registry, smithery, or docker`,
		show: func(c *Config) (string, string) {
			return renderRegistries(c.Connectors.Registries), renderRegistries(DefaultRegistries())
		},
		set: func(c *Config, v string) error { return c.Connectors.setRegistries(v) },
	},
	durationKey("requests.expire_after", "A request with no answer expires after this (default 168h)",
		DefaultRequestsExpireAfter, positive("168h"), func(c *Config) *string { return &c.Requests.ExpireAfter }),
	durationKey("requests.retain", "Keep the report of a closed request this long (default 720h)",
		DefaultRequestsRetain, positive("168h"), func(c *Config) *string { return &c.Requests.Retain }),
	{
		name: "secrets.actions", meta: keyMeta{typ: TypeJSON},
		desc: `What agents may do with the secrets in Trebi, as JSON, e.g. {"set":"ask","delete":"off"}. Actions: list, set, update, delete, use. States: on, ask, off`,
		show: func(c *Config) (string, string) { return c.Secrets.actionsJSON(), "" },
		set:  func(c *Config, v string) error { return c.Secrets.setActions(v) },
	},
	durationKey("inbox.done_retention", "Delete a Done inbox item this long after it closes (default 720h)",
		DefaultInboxDoneRetention, positive("720h"), func(c *Config) *string { return &c.Inbox.DoneRetention }).restart(),

	choiceKey("decisions.decider", "Model for the safety checks: auto (native when set, else the default harness), harness, native, or off",
		"", deciderValues, strings.TrimSpace, func(c *Config) *string { return &c.Decisions.Decider }).
		shows("auto", func(c *Config) string { return c.Decisions.Decider }),
	durationKey("decisions.timeout", "Time limit of one safety check (default 20s)",
		DefaultDecisionsTimeout, durationErr, func(c *Config) *string { return &c.Decisions.Timeout }),
	{
		name: "decisions.model", desc: "Native model for the safety checks; empty = the native default", meta: keyMeta{typ: TypeString},
		show: func(c *Config) (string, string) { return c.Decisions.Model, "" },
		set:  func(c *Config, v string) error { c.Decisions.Model = v; return nil },
	},
	numberKey("decisions.samples", "Calls for each check; above 1 the answers are a vote (default 1)",
		1, numberRule{want: "want a number >= 0", empty: "0"}, func(c *Config) *int { return &c.Decisions.Samples }),
	numberKey("artifacts.max_bytes", "Size cap of one artifact file in bytes (default 26214400)",
		DefaultArtifactsBytes, numberRule{want: "want a number >= 0", empty: "0"}, func(c *Config) *int64 { return &c.Artifacts.MaxBytes }).restart(),
	numberKey("artifacts.keep_versions", "Versions to keep for each artifact (default 10)",
		DefaultArtifactsKeep, numberRule{want: "want a number >= 0", empty: "0"}, func(c *Config) *int { return &c.Artifacts.KeepVersions }).restart(),
	durationKey("artifacts.keep_snapshots", "Keep an old data version of a dataset this long (default 2160h)",
		DefaultArtifactsSnaps, durationErr, func(c *Config) *string { return &c.Artifacts.KeepSnapshots }).restart(),

	{
		name: "ui.public_url", meta: keyMeta{typ: TypeString, restart: true},
		desc: "Base URL of the links in alert mail (default: the daemon listener URL)",
		show: func(c *Config) (string, string) { return c.UI.PublicURL, "" },
		set:  func(c *Config, v string) error { return c.UI.setPublicURL(v) },
	},
	{
		name: "backup.enabled", meta: keyMeta{typ: TypeBool},
		desc: "Back up each workspace to Trebi Cloud every night, locked with your recovery key (default false). It starts only after you save the key in Settings, Backups",
		show: func(c *Config) (string, string) { return strconv.FormatBool(c.Backup.On()), "false" },
		set: func(c *Config, v string) error {
			if clearOrValue(v) == "" {
				c.Backup.Enabled = nil
				return nil
			}
			on, err := parseBoolish("backup.enabled", v)
			if err != nil {
				return err
			}
			c.Backup.Enabled = &on
			return nil
		},
	},
	{
		name: "backup.at", desc: "Time of day of the backup, on the clock of this machine (default 03:00)", meta: keyMeta{typ: TypeString},
		show: func(c *Config) (string, string) { return cmp.Or(c.Backup.At, DefaultBackupAt), DefaultBackupAt },
		set: func(c *Config, v string) error {
			v = clearOrValue(v)
			if _, err := time.Parse(clockLayout, v); err != nil && v != "" {
				return errors.New("backup.at: " + clockWant)
			}
			c.Backup.At = v
			return nil
		},
	},
	{
		name: "update.auto", meta: keyMeta{typ: TypeBool},
		desc: "Install a new version of the Trebi app when no agent works (default true). Off: Trebi only tells you about it",
		show: func(c *Config) (string, string) { return strconv.FormatBool(c.Update.AutoOn()), "true" },
		set:  func(c *Config, v string) error { return c.Update.setAuto(v) },
	},
	{
		name: "user.name", desc: "Your name, as the assistant and mail use it", meta: keyMeta{typ: TypeString},
		show: func(c *Config) (string, string) { return c.User.Name, "" },
		set:  func(c *Config, v string) error { return c.User.setName(clearOrValue(v)) },
	},
	{
		name: "user.timezone", meta: keyMeta{typ: TypeString},
		desc: "Your time zone for schedules with no zone, for example Europe/Berlin (default: the zone of this machine)",
		show: func(c *Config) (string, string) { return c.User.TimeZoneOrLocal(), platform.LocalTimeZone() },
		set:  func(c *Config, v string) error { return c.User.setTimeZone(clearOrValue(v)) },
	},
	{
		name: "user.interests", desc: "What you use Trebi for: email, reports, code, research, sales, watch", meta: keyMeta{typ: TypeList},
		show: func(c *Config) (string, string) { return strings.Join(c.User.Interests, ","), "" },
		set:  func(c *Config, v string) error { return c.User.setInterests(v) },
	},
}
