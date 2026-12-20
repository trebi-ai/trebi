package alerts

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/mobile"
	"github.com/trebi-ai/trebi/internal/storetest"
)

// TestDoctorPhoneNoPerson: the doctor reports each phone that is linked to
// no person and names the command that sets one. A phone with a person and
// another machine give no finding.
func TestDoctorPhoneNoPerson(t *testing.T) {
	home.SetBase(t.TempDir())
	t.Cleanup(func() { home.SetBase("") })
	dir := t.TempDir()
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	add := func(id, name, platform, person string) {
		t.Helper()
		if _, err := st.DB().ExecContext(ctx, `INSERT INTO mobile_clients (id, cloud_client_id, name, platform, public_key, scope, person, created_at)
			VALUES (?, ?, ?, ?, ?, 'full', ?, '2026-12-20T10:00:00Z')`, id, "cloud-"+id, name, platform, []byte(id), person); err != nil {
			t.Fatal(err)
		}
	}
	add("ph_old", "Old phone", mobile.PlatformIOS, "")
	add("ph_new", "Pixel", mobile.PlatformAndroid, "Fritz")
	add("ph_mac", "Studio Mac", mobile.PlatformMachine, "")

	var got []string
	for _, f := range New(st, Options{Now: time.Now}).CollectDoctorFindings() {
		if f.Code == "phone_no_person" {
			got = append(got, f.ID+"|"+f.Severity+"|"+f.Message)
		}
	}
	if len(got) != 1 {
		t.Fatalf("findings: %v", got)
	}
	for _, want := range []string{"phone-no-person-ph_old|warn|", `phone "Old phone" is linked to no person`, "trebi mobile person ph_old <name>"} {
		if !strings.Contains(got[0], want) {
			t.Errorf("the finding lacks %q: %s", want, got[0])
		}
	}
}
