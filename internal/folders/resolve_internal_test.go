package folders

import (
	"strings"
	"testing"
)

func TestPointerTextGolden(t *testing.T) {
	t.Parallel()
	got := pointerText("sling", "sling-coder", []string{"sling-cmo", "sling-cs"})
	want := `Trebi: this folder is linked to the Trebi workspace "sling".
Trebi keeps the notes, decisions, and records of its agents: sling-coder (main), sling-cmo, sling-cs.
Do not read them now. Search them only when the user names something
that you do not know: a customer, a past fix, a decision, an earlier run.
  trebi recall "<words>" -w sling      search all agents of the workspace
  trebi recall show <id>               read one hit in full
To record a result or a decision:
  trebi note "<text>" --kind done -w sling --owner sling-coder
To ask an agent to do something later:
  trebi follow-up add sling-coder "<what>" --in 7d -w sling
The Trebi MCP tools do the same: journal (recall, show, note) and follow_up (add).`
	if got != want {
		t.Fatalf("pointer text:\n%s\nwant:\n%s", got, want)
	}
	lines := strings.Split(got, "\n")
	recall, show := lines[4], lines[5]
	if strings.Index(recall, "search all") != strings.Index(show, "read one") {
		t.Fatalf("comment columns differ:\n%q\n%q", recall, show)
	}
}

func TestPointerTextEdges(t *testing.T) {
	t.Parallel()
	one := pointerText("sling", "sling-coder", nil)
	if !strings.Contains(one, "its agents: sling-coder (main).\n") {
		t.Fatalf("one agent:\n%s", one)
	}
	if strings.Contains(one, ",.") {
		t.Fatalf("one agent has a trailing comma:\n%s", one)
	}
	archived := pointerText("sling", "", []string{"sling-cmo"})
	if strings.Contains(archived, "(main)") {
		t.Fatalf("archived main still marked main:\n%s", archived)
	}
	if !strings.Contains(archived, `--owner <agent>`) || !strings.Contains(archived, `follow-up add <agent>`) {
		t.Fatalf("archived main commands:\n%s", archived)
	}
	if !strings.Contains(archived, "its agents: sling-cmo.\n") {
		t.Fatalf("archived main list:\n%s", archived)
	}
	spaced := pointerText("my ws", "sling-coder", nil)
	if !strings.Contains(spaced, `workspace "my ws".`) {
		t.Fatalf("spaced workspace first line:\n%s", spaced)
	}
	if !strings.Contains(spaced, `-w "my ws"`) {
		t.Fatalf("spaced workspace command:\n%s", spaced)
	}
}
