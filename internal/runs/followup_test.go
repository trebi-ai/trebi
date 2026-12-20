package runs_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/storetest"
)

func TestCreateStoresFollowUpID(t *testing.T) {
	t.Parallel()
	st, err := storetest.OpenPath(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := runs.New(st, nil, nil)
	run, err := svc.Create(context.Background(), runs.CreateOpts{
		WorkspaceID: "ws1", JobID: "ag1", JobName: "ellis", Kind: runs.KindAgent,
		Reason: runs.ReasonFollowUp, Harness: "fake", FollowUpID: "fu_1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if run.FollowUpID != "fu_1" || run.Reason != runs.ReasonFollowUp {
		t.Fatalf("run=%+v", run)
	}
	got, err := svc.Get(context.Background(), run.ID)
	if err != nil || got.FollowUpID != "fu_1" {
		t.Fatalf("get=%+v err=%v", got, err)
	}
	b, _ := json.Marshal(got)
	if !strings.Contains(string(b), `"follow_up_id":"fu_1"`) || !strings.Contains(string(b), `"reason":"follow_up"`) {
		t.Fatalf("json %s", b)
	}
}
