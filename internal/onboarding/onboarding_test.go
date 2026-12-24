package onboarding_test

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/trebi-ai/trebi/internal/hometest"
	"github.com/trebi-ai/trebi/internal/onboarding"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
)

func TestMain(m *testing.M) { hometest.Main(m) }

func TestUpdateFields(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc := onboarding.New(openTest(t))
	step, job, done := onboarding.StepAI, "job_1", true

	st, err := svc.Update(ctx, onboarding.Patch{Step: &step, FirstJobID: &job, Hide: []onboarding.Card{onboarding.CardPro, onboarding.CardSetUp, onboarding.CardPro}})
	if err != nil {
		t.Fatal(err)
	}
	if st.Step != step || st.FirstJobID != job || st.Revision != 1 || !slices.Equal(st.Hidden, []onboarding.Card{onboarding.CardPro, onboarding.CardSetUp}) {
		t.Fatalf("after first patch: %+v", st)
	}

	st, err = svc.Update(ctx, onboarding.Patch{Completed: &done, Unhide: []onboarding.Card{onboarding.CardPro}})
	if err != nil {
		t.Fatal(err)
	}
	if st.CompletedAt == nil || st.Step != onboarding.StepDone || st.Revision != 2 || !slices.Equal(st.Hidden, []onboarding.Card{onboarding.CardSetUp}) {
		t.Fatalf("after second patch: %+v", st)
	}

	got, err := svc.Get(ctx)
	if err != nil || got.Revision != 2 || got.CompletedAt == nil || got.FirstJobID != job {
		t.Fatalf("Get = %+v %v", got, err)
	}

	notDone := false
	if st, err = svc.Update(ctx, onboarding.Patch{Completed: &notDone}); err != nil || st.CompletedAt != nil {
		t.Fatalf("clear completed: %+v %v", st, err)
	}
}

func openTest(t *testing.T) *store.Store {
	t.Helper()
	s, err := storetest.OpenPath(filepath.Join(t.TempDir(), "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}
