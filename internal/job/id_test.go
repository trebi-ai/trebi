package job_test

import (
	"testing"

	"github.com/trebi-ai/trebi/internal/job"
)

const testID = "jb_0123456789"

func TestWithID(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, in, want string
		wantErr        bool
	}{
		{name: "no frontmatter", in: "Do work.\n", want: "---\nid: " + testID + "\n---\nDo work.\n"},
		{name: "empty file", in: "", want: "---\nid: " + testID + "\n---\n"},
		{name: "frontmatter with no id", in: "---\nharness: claude\n---\n\nDo work.\n", want: "---\nid: " + testID + "\nharness: claude\n---\n\nDo work.\n"},
		{name: "old id not first", in: "---\nharness: claude\nid: jb_ffffffffff\ntitle: X\n---\nBody id: keep\n", want: "---\nid: " + testID + "\nharness: claude\ntitle: X\n---\nBody id: keep\n"},
		{name: "same id first", in: "---\nid: " + testID + "\nharness: claude\n---\n", want: "---\nid: " + testID + "\nharness: claude\n---\n"},
		{name: "nested id stays", in: "---\nharness: claude\nmeta:\n  id: inner\n---\n", want: "---\nid: " + testID + "\nharness: claude\nmeta:\n  id: inner\n---\n"},
		{name: "comment and rule stay", in: "---\nharness: claude # main\ntriggers:\n  - every: 1h\n---\n\nDo work.\n\n---\nNot frontmatter.\n",
			want: "---\nid: " + testID + "\nharness: claude # main\ntriggers:\n  - every: 1h\n---\n\nDo work.\n\n---\nNot frontmatter.\n"},
		{name: "crlf", in: "---\r\nharness: claude\r\nid: old\r\n---\r\nDo work.\r\n", want: "---\r\nid: " + testID + "\r\nharness: claude\r\n---\r\nDo work.\r\n"},
		{name: "crlf no frontmatter", in: "Do work.\r\n", want: "---\r\nid: " + testID + "\r\n---\r\nDo work.\r\n"},
		{name: "unclosed block", in: "---\nharness: claude\n\nDo work.\n", wantErr: true},
		{name: "dashes only", in: "---", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := job.WithID([]byte(tc.in), testID)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("want error, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Fatalf("got\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
}
