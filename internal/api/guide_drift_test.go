package api

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/guides"
	"github.com/trebi-ai/trebi/internal/guides/guidestest"
	"github.com/trebi-ai/trebi/internal/tools"
)

func TestGuideTranslationDrift(t *testing.T) {
	t.Parallel()
	catalog := tools.NewCatalog()
	dir := filepath.Join("..", "guides")
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		src := string(data)
		for _, inv := range guidestest.Invocations(path, src) {
			tool, action, local, ok := mcpMatch(catalog, inv.Words)
			if local && strings.Join(inv.Words, " ") == "config validate" && slices.ContainsFunc(inv.Flags, isDraftFlag) {
				// A draft check goes through the daemon.
				tool, action, local = "config", "validate_draft", false
				_, ok = catalog[tool][action]
			}
			if local {
				if !hasLocalOnly(src, inv.Line) {
					t.Errorf("%s:%d: local-only %q missing **local only** marker", e.Name(), inv.Line, inv.Raw)
				}
				continue
			}
			if !ok {
				t.Errorf("%s:%d: no MCP action %s.%s for %q", e.Name(), inv.Line, tool, action, inv.Raw)
				continue
			}
			for _, flag := range inv.Flags {
				if skipFlag[strings.ReplaceAll(flag, "-", "_")] {
					continue
				}
				if len(flag) == 1 {
					t.Errorf("%s:%d: short flag -%s in %q; guides use long flags", e.Name(), inv.Line, flag, inv.Raw)
				}
			}
		}
	}
}

func TestGuideCrossReferences(t *testing.T) {
	t.Parallel()
	topics := map[string]bool{}
	for _, g := range guides.List() {
		topics[g.Topic] = true
	}
	footerTopics := map[string]bool{}
	docs, err := filepath.Glob("../tools/mcpdocs/*.md")
	if err != nil {
		t.Fatal(err)
	}
	footerRE := regexp.MustCompile("`([a-z0-9]+(?:-[a-z0-9]+)*)`")
	for _, path := range docs {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		idx := strings.Index(text, "## Related guides")
		if idx < 0 {
			t.Errorf("%s: missing Related guides footer", path)
			continue
		}
		for _, m := range footerRE.FindAllStringSubmatch(text[idx:], -1) {
			topic := m[1]
			if !topics[topic] {
				t.Errorf("%s: Related guides names unknown topic %q", path, topic)
			}
			footerTopics[topic] = true
		}
	}
	for topic := range topics {
		if !footerTopics[topic] {
			t.Errorf("topic %q is not named in any mcpdocs Related guides footer", topic)
		}
	}

	skill, err := os.ReadFile(filepath.Join("..", "..", "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for topic := range topics {
		counts[topic] = strings.Count(string(skill), "`"+topic+"`")
	}
	// Slim skill must name every topic once in the Guides index. Before the
	// restructure the fat SKILL.md may name none — allow zero or one.
	named := 0
	for _, n := range counts {
		if n > 0 {
			named++
		}
		if n > 1 {
			t.Errorf("SKILL.md names a topic %d times; want 0 (pre-slim) or 1", n)
		}
	}
	if named != 0 && named != len(topics) {
		t.Errorf("SKILL.md names %d/%d guide topics; want all or none", named, len(topics))
	}
}

var skipFlag = map[string]bool{
	"json": true, // no-op remotely
}

var localOnlyPrefixes = []string{
	"app check",
	"app new",
	"guide",
	"workspace use",
	"workspace current",
	"workspace unlink",
	"runs attach",
	"assistant chat",
	"assistant sessions",
	"assistant close",
	"assistant history",
	"job tail",
	"job status",
	"job schedule",
	"service install",
	"service start",
	"service stop",
	"service restart",
	"service uninstall",
	"service daemon",
	"service migrate-db",
	"config path",
	"config validate",
	"config bridge",
	"conversation switch",
	"mcp",
}

var exactFolds = map[string]string{
	"bus":                    "system.bus_poll",
	"doctor":                 "system.doctor",
	"doctor fix":             "system.doctor_fix",
	"alerts":                 "inbox.alerts",
	"rules test":             "event.rules_test",
	"rules test-batch":       "event.rules_test_batch",
	"rules fire":             "event.rules_fire",
	"service logs":           "system.logs",
	"service drain":          "system.drain",
	"service undrain":        "system.undrain",
	"service shutdown":       "system.shutdown",
	"service restart-daemon": "system.restart",
	"service status":         "system.health",
	"cloud status":           "system.cloud_status",
	"cloud link":             "system.cloud_link",
	"cloud unlink":           "system.cloud_unlink",
	"assistant interrupt":    "conversation.interrupt",
	"assistant read-now":     "conversation.read_now",
	"cloud addresses":        "system.cloud_addresses",
	"hooks create":           "system.hook_create",
	"hooks list":             "system.hook_list",
	"hooks delete":           "system.hook_delete",
	"harness auth status":    "harness.auth",
	"harness auth logout":    "harness.logout",
	"harness auth mode":      "harness.patch",
	"harness auth login":     "harness.login_start",
	"inbox read":             "inbox.apply",
	"inbox unread":           "inbox.apply",
	"inbox archive":          "inbox.apply",
	"inbox unarchive":        "inbox.apply",
	"inbox ls":               "inbox.list",
	"status":                 "system.overview",
	"state":                  "state.summary",
	"decisions ls":           "decision.list",
	"decisions show":         "decision.get",
	"decisions kinds":        "decision.kinds",
	"decisions stats":        "decision.stats",
	"decisions test":         "decision.test",
	"decisions feedback":     "decision.feedback",
	"app show":               "app.get",
	"channel send":           "connector.send",
	"note":                   "journal.note",
	"note delete":            "journal.note_delete",
	"note list":              "journal.list",
	"recall":                 "journal.recall",
	"recall show":            "journal.show",
	"follow-up add":          "follow_up.add",
	"follow-up ls":           "follow_up.list",
	"follow-up show":         "follow_up.show",
	"follow-up edit":         "follow_up.edit",
	"follow-up run":          "follow_up.run",
	"follow-up cancel":       "follow_up.cancel",
	"follow-up make-job":     "follow_up.make_job",
	"person sign-in":         "workspace.person_sign_in",
	"person sign-out":        "workspace.person_sign_out",
	"person password":        "workspace.person_password_remove", // only a person sets one
}

func mcpMatch(catalog tools.Catalog, words []string) (tool, action string, local, ok bool) {
	if len(words) == 0 {
		return "", "", false, false
	}
	path := strings.Join(words, " ")
	for _, p := range localOnlyPrefixes {
		if path == p || strings.HasPrefix(path, p+" ") {
			return "", "", true, true
		}
	}
	if fold := foldPrefix(path); fold != "" {
		tool, action, _ = strings.Cut(fold, ".")
		_, ok = catalog[tool][action]
		return tool, action, false, ok
	}
	rest := words
	switch {
	case len(words) >= 2 && words[0] == "job" && words[1] == "file":
		tool, rest = "file", words[2:]
	case len(words) >= 2 && words[0] == "skill" && words[1] == "file":
		tool, rest = "file", words[2:]
	default:
		tool = words[0]
		if tool == "runs" {
			tool = "run"
		}
		rest = words[1:]
	}
	actions, have := catalog[tool]
	if !have {
		return tool, joinAction(rest), false, false
	}
	for n := len(rest); n >= 0; n-- {
		act := "list"
		if n > 0 {
			act = joinAction(rest[:n])
		}
		if _, exists := actions[act]; exists {
			return tool, act, false, true
		}
	}
	return tool, joinAction(rest), false, false
}

func joinAction(words []string) string {
	return strings.ReplaceAll(strings.Join(words, "_"), "-", "_")
}

func foldPrefix(path string) string {
	best, fold := "", ""
	for p, f := range exactFolds {
		if path == p || strings.HasPrefix(path, p+" ") {
			if len(p) > len(best) {
				best, fold = p, f
			}
		}
	}
	return fold
}

var localOnlyRE = regexp.MustCompile(`(?i)local only`)

func hasLocalOnly(src string, line int) bool {
	lines := strings.Split(src, "\n")
	for d := -4; d <= 8; d++ {
		i := line - 1 + d
		if i >= 0 && i < len(lines) && localOnlyRE.MatchString(lines[i]) {
			return true
		}
	}
	return false
}

func isDraftFlag(f string) bool { return f == "set" || f == "unset" || f == "file" }
