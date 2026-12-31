package stepactions

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/job"
	"github.com/trebi-ai/trebi/internal/runs"
	"github.com/trebi-ai/trebi/internal/state"
)

// Texts of a records step.
const (
	textScope   = "The step cannot read the records of %s. It reads the records of its own job, of its agent, and of the other jobs of that agent."
	textRows    = "The rows are over 1 MiB. Use a smaller limit."
	textColumns = "The items have columns. Set key to the columns that make two items the same."
)

// findLimit is the number of rows that a find gives with no limit.
const findLimit = 50

// records does one action on a table of the job of the run.
func (s *Service) records(ctx context.Context, c runs.ActionCall, a connectors.StepAction) (runs.ActionResult, error) {
	vals := a.Op.TextFields(c.Input)
	if _, ok := vals["items"]; ok {
		// A list can come as its JSON text, but never as one plain text.
		list, problems := job.Outputs{{Name: "items", Type: job.InputList}}.Validate(map[string]any{"items": c.Input["items"]})
		if len(problems) > 0 {
			return runs.ActionResult{}, final(errors.New("items: " + problems[0].Message))
		}
		vals["items"] = list["items"]
	}
	in, err := a.Op.Normalize(vals)
	if err != nil {
		return runs.ActionResult{}, final(err)
	}
	owner, err := s.recordsOwner(ctx, c, in)
	if err != nil {
		return runs.ActionResult{}, failure(err)
	}
	var out map[string]any
	switch a.Op.Name {
	case job.RecordsKeepNew:
		out, err = s.keepNew(ctx, owner, in)
	case job.RecordsFind:
		out, err = s.findRows(ctx, owner, in)
	default:
		err = s.saveRow(ctx, owner, in)
	}
	var rows *state.BatchError
	switch {
	case errors.As(err, &rows):
		return runs.ActionResult{}, final(errors.New(rows.Rows[0].Path + " " + rows.Rows[0].Msg))
	case errors.Is(err, state.ErrInvalid):
		return runs.ActionResult{}, final(errors.New(strings.TrimPrefix(err.Error(), state.ErrInvalid.Error()+": ")))
	case err != nil:
		return runs.ActionResult{}, failure(err)
	}
	res := runs.ActionResult{Note: runs.RecordsText(a.Op.Name, out)}
	if out != nil {
		res.Output, err = json.Marshal(out)
	}
	if len(res.Output) > maxOutput {
		return runs.ActionResult{}, &runs.ActionError{Text: textRows, Final: true}
	}
	return res, err
}

// recordsOwner gives the owner of the table: the job of the run, or the
// input owner when the job can read its records.
func (s *Service) recordsOwner(ctx context.Context, c runs.ActionCall, in map[string]any) (state.Owner, error) {
	ref, _ := in["owner"].(string)
	row, err := s.Workspaces.ResolveJob(ctx, c.Run.Workspace, cmp.Or(ref, c.Run.JobID))
	if errors.Is(err, sql.ErrNoRows) {
		return state.Owner{}, final(fmt.Errorf("there is no job or agent %s", ref))
	} else if err != nil {
		return state.Owner{}, err
	}
	if ok, err := s.Workspaces.StateReadable(ctx, c.Run.JobID, *row); err != nil {
		return state.Owner{}, err
	} else if !ok {
		return state.Owner{}, &runs.ActionError{Text: fmt.Sprintf(textScope, row.Name), Final: true}
	}
	o := state.Owner{ID: row.ID, WorkspaceID: row.WorkspaceID, RunID: c.Run.ID}
	if j, err := s.Workspaces.Load(ctx, *row); err == nil {
		o.Collections = j.State
	}
	return o, nil
}

// keepNew gives the items that the table does not hold, or that it holds for
// longer than again_after. It writes nothing.
func (s *Service) keepNew(ctx context.Context, o state.Owner, in map[string]any) (map[string]any, error) {
	table, _ := in["table"].(string)
	items, _ := in["items"].([]any)
	again, _ := in["again_after"].(string)
	columns := texts(in["key"])
	keys := make([]string, len(items))
	for i, item := range items {
		row, ok := item.(map[string]any)
		cols := columns
		if !ok {
			row, cols = map[string]any{"item": item}, []string{"item"}
		} else if len(cols) == 0 {
			return nil, &runs.ActionError{Text: textColumns, Final: true}
		}
		var err error
		if keys[i], err = rowKey(row, cols); err != nil {
			return nil, fmt.Errorf("%w in item %d of the list", err, i+1)
		}
	}
	found, err := s.State.Has(ctx, o, table, keys)
	if err != nil {
		return nil, err
	}
	limit, err := s.State.Range(ctx, o, again, "", "")
	if err != nil {
		return nil, err
	}
	fresh, seen := []any{}, map[string]bool{}
	for i, key := range keys {
		if at, ok := found[key]; ok {
			t, err := time.Parse(time.RFC3339, at)
			if err != nil {
				return nil, err
			}
			seen[key] = seen[key] || !t.Before(limit.Since)
		}
		if !seen[key] {
			fresh = append(fresh, items[i])
		}
		seen[key] = true
	}
	return map[string]any{"items": fresh, "count": len(fresh), "total": len(items)}, nil
}

// findRows gives the values of the rows, the newest first.
func (s *Service) findRows(ctx context.Context, o state.Owner, in map[string]any) (map[string]any, error) {
	q := state.Query{Sort: "-at", Limit: findLimit, Fields: []string{"key"}}
	q.Collection, _ = in["table"].(string)
	q.Since, _ = in["since"].(string)
	if n, ok := in["limit"].(int64); ok {
		q.Limit = int(n)
	}
	where, _ := in["where"].(map[string]any)
	var tests []string
	for _, k := range slices.Sorted(maps.Keys(where)) {
		name, _ := json.Marshal(k) // a text always encodes
		value, _ := json.Marshal(job.RenderValue(where[k]))
		tests = append(tests, fmt.Sprintf("v[%s] != null && String(v[%s]) === %s", name, name, value))
	}
	q.Where = strings.Join(tests, " && ")
	res, err := s.State.Query(ctx, o, q)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(res.Rows))
	for _, r := range res.Rows {
		key, _ := r["key"].(string)
		keys = append(keys, key)
	}
	rows, err := s.State.Get(ctx, o, q.Collection, keys)
	if err != nil {
		return nil, err
	}
	items := make([]json.RawMessage, 0, len(rows))
	for _, r := range rows {
		items = append(items, r.Value)
	}
	return map[string]any{"items": items, "count": len(items)}, nil
}

// saveRow writes one row with the present time.
func (s *Service) saveRow(ctx context.Context, o state.Owner, in map[string]any) error {
	table, _ := in["table"].(string)
	values, _ := in["values"].(map[string]any)
	key, err := rowKey(values, texts(in["key"]))
	if err != nil {
		return err
	}
	b, err := json.Marshal(values)
	if err != nil {
		return err
	}
	res, err := s.State.Put(ctx, o, table, []state.Row{{Key: key, At: time.Now().Format(time.RFC3339), Value: b}}, state.ModeUpsert)
	if err == nil && res.Inserted+res.Updated > 0 {
		s.Emit(ctx, state.ChangedEvent(o, table, res.Inserted, res.Updated, 0))
	}
	return err
}

// rowKey is the key of the row that has the values, from the columns.
func rowKey(values map[string]any, columns []string) (string, error) {
	fields := make(map[string]string, len(columns))
	for _, name := range columns {
		fields[name] = job.RenderValue(values[name])
	}
	return state.RowKey(fields)
}
