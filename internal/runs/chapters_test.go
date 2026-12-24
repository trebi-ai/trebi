package runs

import (
	"encoding/json"
	"flag"
	"os"
	"testing"
)

var updateChapters = flag.Bool("update", false, "rewrite the chapter golden files")

func TestBuildChaptersGolden(t *testing.T) {
	const input, golden = "testdata/chapters/claude-timed-out.json", "testdata/chapters/claude-timed-out.golden.json"
	raw, err := os.ReadFile(input)
	if err != nil {
		t.Fatal(err)
	}
	var in ChapterInput
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(BuildChapters(in), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if *updateChapters {
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("chapters differ from %s; run with -update and review the diff\n%s", golden, got)
	}
}
