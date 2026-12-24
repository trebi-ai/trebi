package email

import (
	"fmt"
	"strings"
	"testing"
)

func TestRendererMarkdown(t *testing.T) {
	t.Parallel()
	r := NewRenderer()
	for _, tc := range []struct {
		name, src string
		want, not []string
	}{
		{
			name: "inline styles",
			src:  "## Summary\n\nRuns are **up 12%**. See [the board](https://example.com).",
			want: []string{`<h2 style="`, `<strong>up 12%</strong>`, `<a href="https://example.com" style="`, "color:#2563eb"},
		},
		{
			name: "alert",
			src:  "> [!WARNING]\n> Two jobs failed.",
			want: []string{"border-left:4px solid", "Warning", "Two jobs failed."},
			not:  []string{"<svg"},
		},
		{
			name: "table keeps alignment",
			src:  "| Job | Runs |\n|---|--:|\n| digest | 42 |",
			want: []string{"<table style=", "text-align:right", "border:1px solid #d8dee4"},
		},
		{
			name: "task list",
			src:  "- [x] backups\n- [ ] rotate key",
			want: []string{"☑ backups", "☐ rotate key"},
			not:  []string{"<input"},
		},
		{
			name: "code block uses mono only inside pre",
			src:  "```sh\ntrebi runs list\n```",
			want: []string{"<pre style=", `<code class="language-sh" style="font-family:`},
		},
		{
			name: "raw html omitted",
			src:  "Hi <script>alert(1)</script> there.",
			not:  []string{"<script>alert"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := r.Markdown(tc.src, Page{})
			if err != nil {
				t.Fatal(err)
			}
			out := got.HTML
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Errorf("missing %q", w)
				}
			}
			for _, n := range tc.not {
				if strings.Contains(out, n) {
					t.Errorf("unexpected %q", n)
				}
			}
		})
	}
}

func TestRendererClip(t *testing.T) {
	t.Parallel()
	r := NewRenderer()
	para := "Run " + strings.Repeat("ok and ", 60) + "done.\n\n"
	short, err := r.Markdown(para, Page{Layout: LayoutReport})
	if err != nil {
		t.Fatal(err)
	}
	if short.Full != "" {
		t.Fatalf("a short mail is cut")
	}
	got, err := r.Markdown("# Top\n\n"+strings.Repeat(para, 400)+"Last line.", Page{Layout: LayoutReport})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.HTML) > ClipBytes || got.Full == "" || len(got.Full) <= ClipBytes {
		t.Fatalf("cut %d, full %d", len(got.HTML), len(got.Full))
	}
	for _, w := range []string{"<!DOCTYPE html>", ">Top</h1>", "too long to show in full", FullMailName, "</html>"} {
		if !strings.Contains(got.HTML, w) {
			t.Errorf("cut mail misses %q", w)
		}
	}
	if strings.Contains(got.HTML, "Last line.") || !strings.Contains(got.Full, "Last line.") {
		t.Errorf("the cut is not at the budget")
	}
	if strings.Count(got.HTML, "<p")-strings.Count(got.HTML, "</p>") != 0 {
		t.Errorf("the cut splits a block")
	}

	html, files := got.attach(nil)
	if html != got.HTML || len(files) != 1 || files[0].Name != FullMailName || string(files[0].Content) != got.Full {
		t.Errorf("attach with room: %d files", len(files))
	}
	full := make([]SendAttachment, MaxAttachments)
	if html, files = got.attach(full); html != got.Full || len(files) != MaxAttachments {
		t.Errorf("attach with no room sends the cut mail")
	}

	// Chart images are files, not bytes of the HTML.
	var charts strings.Builder
	for i := range 8 {
		fmt.Fprintf(&charts, "```t-chart #c%d\n{\"src\":\"cid:chart-c%d\",\"alt\":\"Chart %d\",\"width\":552,\"height\":220}\n```\n\n%s", i, i, i, para)
	}
	pics, err := r.Markdown(charts.String(), Page{Layout: LayoutReport})
	if err != nil {
		t.Fatal(err)
	}
	if pics.Full != "" || len(pics.HTML) > ClipBytes || strings.Count(pics.HTML, `<img src="cid:chart-c`) != 8 {
		t.Errorf("8 chart images: cut %v, %d bytes", pics.Full != "", len(pics.HTML))
	}
}
