package eval

import (
	"path/filepath"
	"runtime"
	"testing"
)

func TestCatalogLoads(t *testing.T) {
	t.Parallel()
	evals := catalogDir(t)
	tasks, err := LoadTasks(evals, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) < 20 {
		t.Fatalf("got %d tasks, want >= 20", len(tasks))
	}
	seen := map[string]bool{}
	for _, tsk := range tasks {
		if seen[tsk.ID] {
			t.Fatalf("duplicate id %s", tsk.ID)
		}
		seen[tsk.ID] = true
		if tsk.OraclePath() == "" {
			t.Fatalf("%s missing oracle", tsk.ID)
		}
	}
}

// Every judge dimension a task names must resolve to a rubric section on every
// surface the task runs. An unresolved use silently grades an empty rubric.
func TestTaskDimensionsResolve(t *testing.T) {
	t.Parallel()
	evals := catalogDir(t)
	tasks, err := LoadTasks(evals, "", "")
	if err != nil {
		t.Fatal(err)
	}
	j, err := newJudge(evals, "claude")
	if err != nil {
		t.Fatal(err)
	}
	for _, tsk := range tasks {
		for _, surf := range tsk.Surfaces {
			for _, d := range tsk.Judge.Dimensions {
				if d.Use == "" {
					continue
				}
				if _, ok := j.rubricFor(d.Use, surf); !ok {
					t.Errorf("%s/%s: dimension %q has no rubric section", tsk.ID, surf, d.Use)
				}
			}
		}
	}
}

// Every commands_jq must pass on its fixture transcript and fail on an empty
// command list, on each surface the check runs. The fixture goes through the
// same projection a trial uses, so an mcp-only check is validated too.

func catalogDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("caller")
	}
	return filepath.Join(filepath.Dir(file), "..", "..", "evals")
}
