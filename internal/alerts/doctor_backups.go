package alerts

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/trebi-ai/trebi/internal/store"
)

// backupLate is the age of the last good backup from which a set is late.
const backupLate = 48 * time.Hour

// backupFindings reports each backup set that is on and has no good backup
// for two days. The caller checks that the backup is on. A set with no
// backup at all is late after two days with a failed try.
func backupFindings(ctx context.Context, db *sql.DB, now time.Time) []DoctorFinding {
	rows, err := db.QueryContext(ctx, `SELECT b.set_id, COALESCE(w.name, ''), b.last_good_at, b.missed, b.error FROM backup_sets b
		LEFT JOIN workspaces w ON w.id = b.set_id
		WHERE b.on_ = 1 AND (w.archived_at IS NULL AND w.id IS NOT NULL OR b.set_id = (SELECT 'machine-' || device_id FROM cloud_link WHERE id = 1))
		ORDER BY b.set_id`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []DoctorFinding
	for rows.Next() {
		var set, name, good, reason string
		var missed int
		if rows.Scan(&set, &name, &good, &missed, &reason) != nil {
			continue
		}
		what, since := "This machine", "has no backup yet"
		if name != "" {
			what = fmt.Sprintf("Workspace %q", name)
		}
		if good != "" {
			at := store.ParseTS(good)
			if now.Sub(at) < backupLate {
				continue
			}
			since = "has no new backup since " + dayText(at)
		} else if missed < 2 {
			continue
		}
		if reason != "" {
			reason = ": " + reason
		}
		out = append(out, DoctorFinding{
			ID: "backup-late-" + set, Severity: "warn", Code: "backup_late",
			Message: fmt.Sprintf("%s %s%s.", what, since, reason),
		})
	}
	return out
}
