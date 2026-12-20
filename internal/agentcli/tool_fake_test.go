package agentcli

import (
	"bytes"
	"reflect"
	"testing"
	"time"
)

// TestFakeTranscriptTools proves that a row with tools gives the calls of
// a turn of the role tools, and that a row with a role and a text works
// as before.
func TestFakeTranscriptTools(t *testing.T) {
	t.Parallel()
	script := `{"role":"user","text":"do it"}` + "\n" +
		`{"role":"assistant","text":"working"}` + "\n" +
		`{"role":"tools","tools":[{"name":"Bash","input":"{\"command\":\"jq . a.json\"}","output":"ok"},{"name":"Read","input":"{\"file_path\":\"/w/a.go\"}"}]}` + "\n" +
		`{"tools":[{"name":"Skill","input":"{\"skill\":\"deploy\"}","output":"loaded"}]}` + "\n" +
		`{"text":"no role"}` + "\n" + "\n" + `not json` + "\n"
	turns, err := fakeTool{}.ParseTranscript(bytes.NewReader([]byte(script)))
	if err != nil {
		t.Fatal(err)
	}
	want := []Turn{
		{Role: "user", Text: "do it"},
		{Role: "assistant", Text: "working"},
		{Role: "tools", Tools: []ToolCall{
			{Name: "Bash", Input: `{"command":"jq . a.json"}`, Output: "ok", Label: "Ran a command", Kind: "exec"},
			{Name: "Read", Input: `{"file_path":"/w/a.go"}`, Label: "Read a.go", Kind: "read"},
		}},
		// A row with tools and no role is a turn of the role tools.
		{Role: "tools", Tools: []ToolCall{{Name: "Skill", Input: `{"skill":"deploy"}`, Output: "loaded", Label: "Skill", Kind: "other"}}},
		{Role: "assistant", Text: "no role"},
	}
	if len(turns) != len(want) {
		t.Fatalf("%d turns, want %d: %+v", len(turns), len(want), turns)
	}
	for i := range want {
		turns[i].At = time.Time{} // the parser stamps the read time
		if !reflect.DeepEqual(turns[i], want[i]) {
			t.Errorf("turn %d = %+v, want %+v", i, turns[i], want[i])
		}
	}
}
