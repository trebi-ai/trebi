package alerts_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/home"
)

func TestBackupLateFinding(t *testing.T) {
	home.SetBase(t.TempDir())
	t.Cleanup(func() { home.SetBase("") })
	svc, st := testSvc(t, alerts.Options{Now: time.Now})
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	on := true
	cfg.Backup.Enabled = &on
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	ago := func(d time.Duration) string { return time.Now().UTC().Add(-d).Format(time.RFC3339) }
	for _, set := range []struct {
		id, good, err string
		on, missed    int
	}{
		{"ws_fresh", ago(47 * time.Hour), "", 1, 1},
		{"ws_late", ago(49 * time.Hour), "this backup needs 5.0 GB, and 1.0 GB is free", 1, 2},
		{"ws_off", ago(49 * time.Hour), "", 0, 0},
		{"ws_never", "", "", 1, 2},
	} {
		if _, err := st.DB().Exec(`INSERT INTO workspaces (id, name, handle, path, created_at, updated_at) VALUES (?, ?, ?, ?, 't', 't')`, set.id, set.id, set.id, t.TempDir()); err != nil {
			t.Fatal(err)
		}
		if _, err := st.DB().Exec(`INSERT INTO backup_sets (set_id, kind, on_, last_good_at, missed, error, updated_at) VALUES (?, 'workspace', ?, ?, ?, ?, 't')`, set.id, set.on, set.good, set.missed, set.err); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	for _, f := range svc.CollectDoctorFindings() {
		if f.Code == "backup_late" {
			got = append(got, f.ID)
			if f.ID == "backup-late-ws_late" && !strings.Contains(f.Message, "5.0 GB") {
				t.Errorf("message = %q", f.Message)
			}
		}
	}
	if want := []string{"backup-late-ws_late", "backup-late-ws_never"}; !slices.Equal(got, want) {
		t.Errorf("findings = %v, want %v", got, want)
	}
}
