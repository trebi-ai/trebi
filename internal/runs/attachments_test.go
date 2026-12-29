package runs

import (
	"context"
	"slices"
	"testing"

	agentwire "github.com/trebi-ai/agent-wire"

	"github.com/trebi-ai/trebi/internal/agentcli"
	"github.com/trebi-ai/trebi/internal/uploads"
)

func TestPromptCLIAttachments(t *testing.T) {
	atts := uploads.Attachments{
		{ID: "upl_1", MIME: "image/png", Path: "/h/uploads/ws/upl_1.png"},
		{ID: "upl_2", Name: "q3.pdf", MIME: "application/pdf", Size: 5, Path: "/h/uploads/ws/upl_2.pdf"},
	}
	const image, file = "\n[Image: /h/uploads/ws/upl_1.png]", "\n[File: q3.pdf, /h/uploads/ws/upl_2.pdf]"
	cases := []struct {
		name     string
		harness  string
		refuse   bool
		wantText string
		wantWire bool
	}{
		{name: "claude takes images", harness: "claude", wantText: "look" + file, wantWire: true},
		{name: "pi gets paths", harness: agentcli.Pi, wantText: "look" + image + file},
		{name: "refused falls back to paths", harness: "codex", refuse: true, wantText: "look" + image + file},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, run, cr := cliReaperFixture(t, CreateOpts{WorkspaceID: "ws", JobID: "j", JobName: "j"})
			host := &stubHost{refuse: tc.refuse}
			cr.sess, cr.harness = stubSession(host), tc.harness
			ctx := context.Background()
			if _, err := svc.promptCLI(ctx, run.ID, cr, agentwire.Prompt{Text: "look"}, atts, OriginMessage); err != nil {
				t.Fatal(err)
			}
			if len(host.inputs) != 1 {
				t.Fatalf("inputs = %+v", host.inputs)
			}
			p := host.inputs[0]
			if p.Text != tc.wantText || (len(p.Attachments) == 1) != tc.wantWire {
				t.Fatalf("prompt = %+v", p)
			}
			if tc.wantWire && (p.Attachments[0].Path != atts[0].Path || p.Attachments[0].MIME != "image/png") {
				t.Fatalf("attachment = %+v", p.Attachments[0])
			}
			turns, err := svc.CLITurns(ctx, run.ID)
			if err != nil || len(turns) != 1 {
				t.Fatalf("turns = %+v, %v", turns, err)
			}
			want := uploads.Media{ID: "upl_2", Kind: uploads.KindFile, Name: "q3.pdf", Mime: "application/pdf", Size: 5}
			if u := turns[0]; u.Text != "look" || !slices.Equal(u.Attachments, []string{"upl_1"}) || !slices.Equal(u.Files, []uploads.Media{want}) {
				t.Fatalf("user turn = %+v", u)
			}
		})
	}
}
