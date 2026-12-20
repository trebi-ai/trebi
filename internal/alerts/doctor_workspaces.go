package alerts

import (
	"context"
	"fmt"

	"github.com/trebi-ai/trebi/internal/workspaces"
)

// workspaceAdminFindings reports each live workspace that has no admin with
// an address: its alerts reach no one and no sender is trusted. It does not
// depend on the email channel.
func workspaceAdminFindings(ctx context.Context, ws *workspaces.Service) []DoctorFinding {
	list, err := ws.List(ctx)
	if err != nil {
		return nil
	}
	var out []DoctorFinding
	for _, w := range list {
		if w.Orphaned || w.ArchivedAt != nil || len(ws.Admins(&w)) > 0 {
			continue
		}
		out = append(out, DoctorFinding{
			ID: "workspace-no-admin-" + w.ID, Severity: "warn", Code: "workspace_no_admin",
			Message: fmt.Sprintf("workspace %q has no admin; its alerts reach no one and no sender is trusted. %s", w.Name, adminFix(ws, &w)),
		})
	}
	return out
}

// adminFix names what gives the workspace an admin with an address: a
// command, or the change of a trebi.yaml that does not load.
func adminFix(ws *workspaces.Service, w *workspaces.Workspace) string {
	if _, _, _, _, err := ws.Route(w); err != nil {
		return "No command can change it until the file loads. " + err.Error() + "."
	}
	for _, p := range w.People {
		if p.Admin() {
			return fmt.Sprintf("Run: trebi workspace person set %s %s --ids <address> with each id of the person; the list replaces the old one", w.Name, p.Name)
		}
	}
	if len(w.People) > 0 {
		return fmt.Sprintf("Run: trebi workspace person set %s %s --role admin", w.Name, w.People[0].Name)
	}
	// workspace set takes an id; person set takes a name too.
	return fmt.Sprintf(`Run: trebi workspace set %s --people '[{"name":"you","ids":["you@example.com"],"role":"admin"}]'`, w.ID)
}
