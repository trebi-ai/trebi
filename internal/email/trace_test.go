package email

import (
	"strings"
	"testing"
)

func TestUILinks(t *testing.T) {
	t.Parallel()
	l := NewUILinks("http://mbp:7433/")
	if got := l.RunURL("run_1"); got != "http://mbp:7433/run/run_1" {
		t.Errorf("run = %q", got)
	}
	if got := l.ArtifactURL("art_1", 3); got != "http://mbp:7433/artifacts/art_1?v=3" {
		t.Errorf("artifact = %q", got)
	}
	empty := NewUILinks("")
	if empty.RunURL("run_1") != "" || empty.ArtifactURL("art_1", 3) != "" {
		t.Error("an empty base must give no links")
	}
}

func TestTraceShow(t *testing.T) {
	t.Parallel()
	art := &ArtifactRef{ID: "art_1", Version: 1}
	cases := []struct {
		name string
		t    Trace
		kind string
		want bool
	}{
		{"run only", Trace{RunID: "run_1"}, "", true},
		{"conversation only", Trace{ConversationID: "conv_1"}, "", true},
		{"doc artifact, no run", Trace{Artifact: art}, "doc", true},
		{"email draft, no run", Trace{Artifact: art}, "email", false},
		{"person, no artifact", Trace{}, "", false},
	}
	for _, c := range cases {
		if got := c.t.show(c.kind); got != c.want {
			t.Errorf("%s: show = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestTraceInject(t *testing.T) {
	t.Parallel()
	ls := TraceLines{{Label: "Run", Text: "run_1", URL: "http://x/run/run_1"}}
	got := ls.inject("<html><Body>hi</Body></html>", DefaultTheme())
	if !strings.HasPrefix(got, "<html><Body>hi<table") || !strings.HasSuffix(got, "</table></Body></html>") {
		t.Errorf("with body: %q", got)
	}
	got = ls.inject("<p>hi</p>", DefaultTheme())
	if !strings.HasPrefix(got, "<p>hi</p><table") || !strings.HasSuffix(got, "</table>") {
		t.Errorf("no body: %q", got)
	}
	if got := TraceLines(nil).inject("<p>hi</p>", DefaultTheme()); got != "<p>hi</p>" {
		t.Errorf("no lines: %q", got)
	}
}
