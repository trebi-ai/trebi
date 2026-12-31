package config

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var updateKeys = flag.Bool("update", false, "rewrite the golden file of the config keys") //nolint:gochecknoglobals // test flag

// goldenKey is what a person sees of one config key. Set has one line for
// each edit: the new value, the shown value after it, the lines of
// config.yaml that differ from the default file, and the error.
type goldenKey struct {
	Key         string   `json:"key"`
	Value       string   `json:"value"`
	Default     string   `json:"default"`
	Description string   `json:"description"`
	Schema      string   `json:"schema"`
	Set         []string `json:"set"`
}

// TestConfigKeys pins each config key: how it shows, what a set or an unset
// does, and each error text. The tool keys are the same for each harness, so
// the file has them for claude only. Run it with -update after a change that
// you want, and read the diff.
func TestConfigKeys(t *testing.T) {
	withTempBase(t)
	t.Setenv("TZ", "UTC")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	base := goldenConfig(t)
	schema, baseFile := NewSchema(), fileLines(t, base)

	edit := func(c *Config, key, value string) string {
		var err error
		if value == "unset" {
			err = c.UnsetPath(key)
		} else {
			err = c.SetPath(key, value)
		}
		line := fmt.Sprintf("%-6s shows %s", value, shownValue(c, key))
		for _, l := range fileLines(t, c) {
			if !slices.Contains(baseFile, l) {
				line += " | " + l
			}
		}
		if err != nil {
			line += " | error: " + err.Error()
		}
		return line
	}
	var got []goldenKey
	for _, e := range base.PathEntries(nil) {
		if strings.HasPrefix(e.Key, "tools.") && !strings.HasPrefix(e.Key, "tools.claude.") && e.Key != "tools.fallback" {
			continue
		}
		g := goldenKey{Key: e.Key, Value: e.Value, Default: e.Default, Description: e.Description}
		row, ok := schema.Key(e.Key)
		if ok { // a decision kind has no schema row
			g.Schema = fmt.Sprintf("%s %v secret=%t restart=%t", row.Type, row.Enum, row.Secret, row.Restart)
		}
		row.Key = e.Key
		valid := validSetValue(row)
		for _, v := range []string{valid, "", "-", "[]", "0", "-1", "OFF", "45m", "A B", "70000", "unset"} {
			c := goldenConfig(t)
			if err := c.SetPath(e.Key, valid); err != nil && !strings.Contains(err.Error(), "read-only") {
				t.Fatalf("set %s to %q: %v", e.Key, valid, err)
			}
			g.Set = append(g.Set, edit(c, e.Key, v))
		}
		got = append(got, g)
	}
	for _, key := range []string{"", "nope", "defaults.related.nope", "decisions.kinds.nope", "decisions.kinds.mail.reply.nope",
		"tools.nope.auth", "tools.claude.nope", "tools.claude.env.A", "tools.claude.env.A B"} {
		c := goldenConfig(t)
		got = append(got, goldenKey{Key: key, Description: PathKeyDescription(key), Set: []string{edit(c, key, "1")}})
	}
	checkGoldenKeys(t, got)
}

// goldenConfig is a default config with one decision kind.
func goldenConfig(t *testing.T) *Config {
	t.Helper()
	c := defaultConfig()
	c.applyDefaults()
	if err := c.SetPath("decisions.kinds.mail.reply.samples", "2"); err != nil {
		t.Fatal(err)
	}
	return c
}

func shownValue(c *Config, key string) string {
	for _, e := range c.PathEntries(nil) {
		if e.Key == key {
			return e.Value
		}
	}
	return ""
}

// fileLines gives the config.yaml of c as one sorted line for each leaf.
func fileLines(t *testing.T, c *Config) []string {
	t.Helper()
	data, err := yaml.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var tree map[string]any
	if err := yaml.Unmarshal(data, &tree); err != nil {
		t.Fatal(err)
	}
	var out []string
	var walk func(prefix string, m map[string]any)
	walk = func(prefix string, m map[string]any) {
		for _, k := range slices.Sorted(maps.Keys(m)) {
			if sub, ok := m[k].(map[string]any); ok && len(sub) > 0 {
				walk(prefix+k+".", sub)
				continue
			}
			b, err := json.Marshal(m[k])
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, prefix+k+": "+string(b))
		}
	}
	walk("", tree)
	return out
}

// validSetValue returns a value that key accepts and that is not its default.
func validSetValue(k SchemaKey) string {
	special := map[string]string{
		"defaults.related.window":               "24h",
		"defaults.related.max_lines":            "4",
		"defaults.related.note_runes":           "200",
		"defaults.related.rare_ratio":           "0.002",
		"defaults.related.common_ratio":         "0.05",
		"defaults.related.min_normal":           "4",
		"api.host":                              "0.0.0.0",
		"apps.listen":                           "127.0.0.1:7999",
		"apps.ui_origins":                       "http://localhost:5173, https://ui.example.com",
		"notify.route":                          `[{"via":"email","to":"ops@example.com"}]`,
		"notify.alerts":                         `{"off":["pause_ended"]}`,
		"secrets.actions":                       `{"set":"ask"}`,
		"cloud.fallback_urls":                   "https://a.example.com,https://b.example.com",
		"connectors.registries":                 "internal=https://mcp.example.com",
		"decisions.kinds.mail.reply.hold_below": "0.5",
		"decisions.kinds.mail.reply.samples":    "3",
		"decisions.kinds.mail.reply.decider":    "native",
		"email.content_days":                    "30",
		"assistant.harness":                     "native",
		"backup.at":                             "04:30",
		"ui.public_url":                         "https://trebi.example.com/",
		"user.timezone":                         "Europe/Berlin",
		"user.interests":                        "email,code",
		"tools.claude.pause_at":                 "90",
	}
	if v, ok := special[k.Key]; ok {
		return v
	}
	if len(k.Enum) > 0 {
		return k.Enum[slices.IndexFunc(k.Enum, func(v string) bool { return v != k.Default })]
	}
	switch k.Type {
	case TypeInt:
		return "12"
	case TypeBool:
		return strconv.FormatBool(k.Default != "true")
	case TypeDuration:
		return "45m"
	}
	return "A B"
}

// checkGoldenKeys compares got with the golden file and names the first
// line that differs.
func checkGoldenKeys(t *testing.T, got []goldenKey) {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(got); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join("testdata", "keys.json")
	if *updateKeys {
		if err := os.WriteFile(file, buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	golden, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	want, have := strings.Split(string(golden), "\n"), strings.Split(buf.String(), "\n")
	key := ""
	for i := range min(len(want), len(have)) {
		if strings.HasPrefix(want[i], `  "key":`) {
			key = want[i]
		}
		if want[i] != have[i] {
			t.Fatalf("%s line %d (%s)\n got %s\nwant %s", file, i+1, strings.TrimSpace(key), have[i], want[i])
		}
	}
	if len(want) != len(have) {
		t.Fatalf("%s has %d lines, want %d", file, len(want), len(have))
	}
}
