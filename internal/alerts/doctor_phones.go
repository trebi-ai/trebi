package alerts

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/trebi-ai/trebi/internal/mobile"
)

// phoneNoPersonFindings reports each phone that is linked to no person. A
// phone from before the person link has none until a person sets it. Another
// machine of the account has no person and gives no finding.
func phoneNoPersonFindings(ctx context.Context, db *sql.DB) []DoctorFinding {
	rows, err := db.QueryContext(ctx, `SELECT id, name FROM mobile_clients
		WHERE platform IN (?, ?, ?) AND person = '' ORDER BY created_at, id`, mobile.PlatformIOS, mobile.PlatformAndroid, mobile.PlatformDesktop)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []DoctorFinding
	for rows.Next() {
		var id, name string
		if rows.Scan(&id, &name) != nil {
			continue
		}
		out = append(out, DoctorFinding{
			ID: "phone-no-person-" + id, Severity: "warn", Code: "phone_no_person",
			Message: fmt.Sprintf("phone %q is linked to no person. Run: trebi mobile person %s <name> with the name of a person of a workspace", name, id),
		})
	}
	return out
}
