package daemon

import (
	"context"
	"database/sql"
	"errors"
	"path"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/store"
)

// secretJobs tells the secrets service which jobs read each secret name.
type secretJobs struct{ c *ControlPlane }

// Users maps each secret name to the live jobs that use it, with the next
// time that each job fires.
func (j secretJobs) Users(ctx context.Context) (map[string][]secrets.JobUse, error) {
	list, err := j.c.Workspaces.List(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string][]secrets.JobUse{}
	for _, w := range list {
		rows, err := j.c.Workspaces.ListJobs(ctx, w.ID)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if !row.Active || row.RetiredAt != "" || row.ArchivedAt != "" || row.OwnerArchivedAt != "" || row.ParseError != "" {
				continue
			}
			parsed := j.c.parseJob(ctx, row)
			if parsed == nil {
				continue
			}
			names := parsed.SecretRefs(j.c.Workspaces.OwnerKit(ctx, row.WorkspaceID, row.Name))
			if len(names) == 0 {
				continue
			}
			use := secrets.JobUse{Name: strings.TrimSpace(parsed.Title), NextFire: j.nextFire(ctx, row.WorkspaceID, row.ID)}
			if use.Name == "" {
				use.Name = path.Base(row.Name)
			}
			for _, n := range names {
				out[n] = append(out[n], use)
			}
		}
	}
	return out, nil
}

// Declared lists the secret names that the job declares in its env and in
// the kit of its owner.
func (j secretJobs) Declared(ctx context.Context, jobID string) ([]string, error) {
	row, err := j.c.Workspaces.JobByID(ctx, jobID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	parsed := j.c.parseJob(ctx, *row)
	if parsed == nil {
		return nil, nil
	}
	return parsed.SecretRefs(j.c.Workspaces.OwnerKit(ctx, row.WorkspaceID, row.Name)), nil
}

// nextFire is the earliest due time of the schedules of a job, or zero.
func (j secretJobs) nextFire(ctx context.Context, workspaceID, jobID string) time.Time {
	var due *string
	err := j.c.Store.DB().QueryRowContext(ctx,
		`SELECT MIN(next_due_at) FROM schedules WHERE workspace_id=? AND job_id=? AND next_due_at IS NOT NULL`,
		workspaceID, jobID).Scan(&due)
	if err != nil || due == nil {
		return time.Time{}
	}
	return store.ParseTS(*due)
}

// secretSource tells the alerts service whether a connection is a secret
// source, and which jobs read secrets from it.
func (c *ControlPlane) secretSource(ctx context.Context, ref string) (bool, []secrets.JobUse) {
	list, err := c.Secrets.Sources(ctx)
	if err != nil {
		return false, nil
	}
	for _, src := range list {
		if src.ID == ref && src.Kind == secrets.KindConnector {
			jobs, _ := c.Secrets.SourceUsers(ctx, ref)
			return true, jobs
		}
	}
	return false, nil
}
