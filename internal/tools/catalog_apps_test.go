package tools

import (
	"context"
	"strings"
	"testing"
)

func TestRecordActionInputs(t *testing.T) {
	t.Parallel()
	list := appActions()["record_list"]
	in := func(where any) Input { return Input{"app": "car-care", "record": "service", "where": []any{where}} }
	text, err := list.Build(in("kind:in:oil|tyre"))
	if err != nil {
		t.Fatal(err)
	}
	object, err := list.Build(in(map[string]any{"field": "kind", "op": "in", "value": []any{"oil", "tyre"}}))
	if err != nil || object.Path != text.Path {
		t.Fatalf("where as an object: %s %v, want %s", object.Path, err, text.Path)
	}
	if _, err := list.Build(Input{"app": "car-care"}); err == nil {
		t.Fatal("a list with no record type passes")
	}
}

func TestExportTooLarge(t *testing.T) {
	t.Parallel()
	disp := &fakeDisp{status: 200, body: make([]byte, maxInlineExport+1)}
	res := NewRegistry(disp).Call(context.Background(), "app", "export", Input{"app": "car-care", "record": "service"})
	if res.Status != 413 || !strings.Contains(string(res.Body), `"too_large"`) || !strings.Contains(string(res.Body), "--out") {
		t.Fatalf("%d %s", res.Status, res.Body)
	}
}
