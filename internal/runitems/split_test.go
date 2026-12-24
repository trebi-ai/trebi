package runitems_test

import (
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/runitems"
)

func TestSplit(t *testing.T) {
	t.Parallel()
	type want struct{ name, head, text string }
	for name, tc := range map[string]struct {
		file string
		want []want
	}{
		"empty file":  {" \n\n", nil},
		"no heading":  {"Use pnpm.\nRun tests.\n", []want{{"All of CLAUDE.md", "", "Use pnpm.\nRun tests."}}},
		"no space":    {"always use pnpm\n##Commits\nshort,, no emoji", []want{{"Start of the file", "", "always use pnpm"}, {"Commits", "##Commits", "short,, no emoji"}}},
		"open fence":  {"## A\n```\npnpm test\n\n## B ##\n* ask", []want{{"A", "## A", "```\npnpm test"}, {"B", "## B ##", "* ask"}}},
		"fence":       {"## A\n```\n## no\n```\n~~~\n# no\n~~~\n## B\nb", []want{{"A", "## A", "```\n## no\n```\n~~~\n# no\n~~~"}, {"B", "## B", "b"}}},
		"level three": {"## A\na\n### Style\nNo emoji.\n#tag", []want{{"A", "## A", "a\n### Style\nNo emoji.\n#tag"}}},
		"empty heading": {"Start.\n\n# Work\n\n## Commits\nShort.\n\n## End\n", []want{
			{"Start of the file", "", "Start."}, {"Commits", "# Work\n## Commits", "Short.\n## End"},
		}},
		"only headings": {"# A\n## B\n", []want{{"All of CLAUDE.md", "", "# A\n## B"}}},
		"equal names":   {"## A\n1\n## A\n2\n## A\n3", []want{{"A", "## A", "1"}, {"A (2)", "## A", "2"}, {"A (3)", "## A", "3"}}},
		"CRLF":          {"## A\r\n1\r\n2\r\n", []want{{"A", "## A", "1\n2"}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := runitems.Split([]byte(tc.file), "CLAUDE.md")
			if len(got) != len(tc.want) {
				t.Fatalf("got %d sections %+v, want %d", len(got), got, len(tc.want))
			}
			for i, w := range tc.want {
				g := got[i]
				if (want{g.Name, g.Head, g.Text}) != w {
					t.Errorf("section %d = %q %q %q, want %q", i, g.Name, g.Head, g.Text, w)
				}
				if g.Lines != strings.Count(w.text, "\n")+1 || g.Whole != strings.HasPrefix(w.name, "All of") || g.BodyHash == "" {
					t.Errorf("section %d = %+v", i, g)
				}
			}
		})
	}
}

func TestSafeText(t *testing.T) {
	t.Parallel()
	const key = "hx7Qm2Lw9TzR4vB8nK3c" // no known key format
	for name, tc := range map[string]struct {
		got, want string
	}{
		"plain address":   {runitems.SafeAddress("https://mcp.linear.app/mcp/"), "https://mcp.linear.app/mcp"},
		"port":            {runitems.SafeAddress("http://127.0.0.1:7433/mcp"), "http://127.0.0.1:7433/mcp"},
		"query":           {runitems.SafeAddress("https://a.dev/mcp?api_key=" + key), "https://a.dev/mcp"},
		"path":            {runitems.SafeAddress("https://a.dev/s/" + key + "/mcp"), "https://a.dev/s/…/mcp"},
		"uuid path":       {runitems.SafeAddress("https://a.dev/0b1f7c1e-1111-4a4a-8b8b-aaaaaaaaaaaa"), "https://a.dev/…"},
		"user info":       {runitems.SafeAddress("https://me:pw@a.dev/mcp"), "https://a.dev/mcp"},
		"no address":      {runitems.SafeAddress("${URL}"), "…"},
		"plain command":   {runitems.SafeCommand("npx", []string{"-y", "@modelcontextprotocol/server-filesystem@2025.11.25", "/Users/me/docs", "--port", "80"}), "npx -y @modelcontextprotocol/server-filesystem@2025.11.25 /Users/me/docs --port 80"},
		"flag":            {runitems.SafeCommand("srv", []string{"--api-key", "short", "--port", "1"}), "srv --api-key … --port 1"},
		"flag with equal": {runitems.SafeCommand("srv", []string{"--token=short"}), "srv --token=…"},
		"two key flags":   {runitems.SafeCommand("srv", []string{"--no-auth", "--token", "short"}), "srv --no-auth … …"},
		"env value":       {runitems.SafeCommand("env", []string{"GITHUB_TOKEN=short", "docker", "-e", "A=b"}), "env GITHUB_TOKEN=… docker -e A=…"},
		"header":          {runitems.SafeCommand("mcp-remote", []string{"https://a.dev/sse?k=1", "-H", "X: short"}), "mcp-remote https://a.dev/sse -H …"},
		"shell":           {runitems.SafeCommand("sh", []string{"-c", "exec srv --port 1", "MY_KEY=short srv"}), "sh -c … …"},
		"short flag":      {runitems.SafeCommand("srv", []string{"-p", "hunter2", "-phunter2", "-v"}), "srv -p … -p… -v"},
		"dsn":             {runitems.SafeCommand("srv", []string{"--dsn", "root:hunter2@tcp(db)/app", "root:hunter2@tcp(db)/app", "--db=root:hunter2@db"}), "srv --dsn … … --db=…"},
		"dsn address":     {runitems.SafeCommand("srv", []string{"--db", "postgres://db/app?p=hunter2", "postgres://me:hunter2@db/app"}), "srv --db … postgres://db/app"},
		"flag values":     {runitems.SafeCommand("srv", []string{"--dir", "/my/docs", "--pkg=@a/b", "--password", "/x", "--mode", "fast"}), "srv --dir /my/docs --pkg=@a/b --password … --mode …"},
		"docker":          {runitems.SafeCommand("docker", []string{"run", "-i", "--rm", "-e", "A_KEY", "mcp/fetch", "-i", "hunter2"}), "docker run -i --rm -e … mcp/fetch -i …"},
		"one string":      {runitems.SafeCommand("npx -y files -p hunter2", nil), "'npx -y files -p …'"},
		"nested quotes":   {runitems.SafeCommand("sh", []string{`srv --x "a hunter2"`}), "sh …"},
		"bare word":       {runitems.SafeCommand("srv", []string{key, "sk-ant-abcdefghijkl"}), "srv … …"},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: got %q, want %q", name, tc.got, tc.want)
		}
	}
}
