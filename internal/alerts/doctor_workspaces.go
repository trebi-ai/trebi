package alerts

import (
	"context"
	"fmt"

	"github.com/trebi-ai/trebi/internal/workspaces"
)

// workspaceAdminFindings reports each live workspace that has no admin. It
// does not depend on the email channel.
func workspaceAdminFindings(ctx context.Context, ws *workspaces.Service) []DoctorFinding {
	list, err := ws.List(ctx)
	if err != nil {
		return nil
	}
	var out []DoctorFinding
	for _, w := range list {
		if w.Orphaned || w.ArchivedAt != nil || len(w.Admins) > 0 {
			continue
		}
		out = append(out, DoctorFinding{
			ID: "workspace-no-admin-" + w.ID, Severity: "warn", Code: "workspace_no_admin",
			Message: fmt.Sprintf("workspace %q has no admin; its alerts reach no one and no sender is trusted. Run: trebi workspace set %s --admins '[\"you@example.com\"]'", w.Name, w.Name),
		})
	}
	return out
}
