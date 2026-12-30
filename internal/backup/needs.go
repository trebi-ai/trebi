package backup

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/followups"
	"github.com/trebi-ai/trebi/internal/machines"
	"github.com/trebi-ai/trebi/internal/moves"
	"github.com/trebi-ai/trebi/internal/pauses"
	"github.com/trebi-ai/trebi/internal/store"
)

// Kinds of a Need.
const (
	NeedHarness    = "harness_login"
	NeedConnection = "connection_login"
	NeedProgram    = "program"
	NeedPhone      = "phone"
	NeedHooks      = "hooks"
	NeedAddresses  = "addresses"
)

const keepNeeds = 30 * 24 * time.Hour // after the restore

// Need is one thing that a person does on this machine after a restore.
type Need struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
	Count  int    `json:"count,omitempty"`
	Done   bool   `json:"done"`
	Link   string `json:"link"`
}

// Needs is the reply of GET /v1/backups/needs. Paused are the workspaces that
// a restore holds until StartWorkspaces.
type Needs struct {
	Needs  []Need   `json:"needs"`
	Paused []string `json:"paused"`
}

// restoreNeeds is what one restore knows of the other machine.
type restoreNeeds struct {
	Check     machines.CheckRequest `json:"check"`
	Taken     []string              `json:"taken,omitempty"` // the names of the connections that stayed out
	Phones    int                   `json:"phones,omitempty"`
	Hooks     int                   `json:"hooks,omitempty"` // that did not come
	Addresses int                   `json:"addresses,omitempty"`

	set string
	at  string
}

func (n restoreNeeds) text() (string, error) {
	b, err := json.Marshal(n)
	return string(b), err
}

// Needs lists what the restored workspaces need on this machine. After the
// start of the workspaces, it lists only what is not done.
func (s *Service) Needs(ctx context.Context) (Needs, error) {
	out := Needs{Needs: []Need{}, Paused: []string{}}
	held, err := s.held(ctx)
	if err != nil {
		return out, err
	}
	for _, p := range held {
		out.Paused = append(out.Paused, p.Target)
	}
	list, err := s.restored(ctx)
	if err != nil || len(list) == 0 {
		return out, err
	}
	for _, find := range []func(context.Context, []restoreNeeds) ([]Need, error){s.harnessNeeds, s.itemNeeds, s.countNeeds} {
		needs, err := find(ctx, list)
		if err != nil {
			return out, err
		}
		out.Needs = append(out.Needs, needs...)
	}
	if len(held) == 0 {
		out.Needs = slices.DeleteFunc(out.Needs, func(n Need) bool { return n.Done })
	}
	return out, nil
}

// StartWorkspaces ends the pauses of the restores. What came due during a
// pause does not run: a follow-up is skipped, and a schedule gets its next time.
func (s *Service) StartWorkspaces(ctx context.Context) (started []string, err error) {
	held, err := s.held(ctx)
	if err != nil {
		return nil, err
	}
	started = []string{}
	for _, p := range held {
		now := s.opts.Now().UTC()
		_, err := s.st.AppendEntity(ctx, func(tx *sql.Tx) error {
			if _, err := tx.Exec(`UPDATE follow_ups SET state = ?1, close_reason = 'restored', closed_at = ?2, claimed_at = NULL, revision = revision + 1, updated_at = ?2
				WHERE workspace_id = ?3 AND state = ?4 AND julianday(due_at) <= julianday(?2)`,
				string(followups.StateSkipped), stampOf(now), p.Target, string(followups.StateWaiting)); err != nil {
				return err
			}
			return s.opts.Schedules.SetNextFuture(ctx, tx, p.Target, now)
		}, store.BusEvent{Topic: topicUpdated, Entity: "backup", EntityID: p.Target, Action: "updated"})
		if err != nil {
			return started, err
		}
		if _, err := s.opts.Pauses.Resume(ctx, p.ID); err != nil && !errors.Is(err, pauses.ErrEnded) {
			return started, err
		}
		started = append(started, p.Target)
	}
	return started, nil
}

// held lists the pauses of the restores that are done.
func (s *Service) held(ctx context.Context) ([]pauses.Pause, error) {
	active, err := s.opts.Pauses.Active(ctx)
	if err != nil {
		return nil, err
	}
	out := []pauses.Pause{}
	for _, p := range active {
		if p.Source != pauses.SourceRestore {
			continue
		}
		open, err := moves.Restoring(ctx, s.st, p.Target)
		if err != nil {
			return nil, err
		}
		if !open {
			out = append(out, p)
		}
	}
	return out, nil
}

// restored reads the newest restore of each set that is still in use here.
func (s *Service) restored(ctx context.Context) ([]restoreNeeds, error) {
	var out []restoreNeeds
	err := s.each(ctx, func(rows *sql.Rows) error {
		var n restoreNeeds
		var text string
		if err := rows.Scan(&n.set, &text, &n.at); err != nil {
			return err
		}
		if slices.ContainsFunc(out, func(o restoreNeeds) bool { return o.set == n.set }) {
			return nil
		}
		out = append(out, n)
		return json.Unmarshal([]byte(text), &out[len(out)-1])
	}, `SELECT r.workspace_id, r.needs_json, r.ended_at FROM backup_restores r LEFT JOIN workspaces w ON w.id = r.workspace_id AND w.archived_at IS NULL
		WHERE r.phase = ? AND r.needs_json <> '' AND r.ended_at >= ? AND (w.id IS NOT NULL OR r.workspace_id LIKE '`+machineSet+`%')
		ORDER BY r.ended_at DESC, r.rowid DESC`, moves.PhaseDone, stampOf(s.opts.Now().Add(-keepNeeds)))
	return out, err
}

// harnessNeeds checks the harnesses of the restored agents, and the default one.
func (s *Service) harnessNeeds(ctx context.Context, list []restoreNeeds) ([]Need, error) {
	names := []string{}
	for _, n := range list {
		rows, err := s.st.DB().QueryContext(ctx, `SELECT DISTINCT harness FROM job_index WHERE workspace_id = ? AND archived_at IS NULL AND retired_at IS NULL AND COALESCE(harness, '') <> ''`, n.set)
		if err != nil {
			return nil, err
		}
		more, err := texts(rows)
		if err != nil {
			return nil, err
		}
		names = append(names, more...)
	}
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	if f := strings.Fields(cfg.Defaults.Command); len(f) > 0 {
		names = append(names, f[0])
	}
	slices.Sort(names)
	have, err := s.opts.Machines.Capabilities(ctx)
	if err != nil {
		return nil, err
	}
	var out []Need
	for _, name := range slices.Compact(names) {
		need := Need{Kind: NeedHarness, Name: name, Title: "Install " + name, Detail: "This machine does not have it.", Link: "/settings/harnesses?configure=" + url.QueryEscape(name)}
		if i := slices.IndexFunc(have.Harnesses, func(h machines.HarnessCap) bool { return h.Name == name }); i >= 0 {
			h := have.Harnesses[i]
			label := cmp.Or(h.Label, name)
			need.Title, need.Done = "Log in to "+label, h.State == machines.StateReady
			switch h.State {
			case machines.StateNotInstalled:
				need.Title = "Install " + label
			case machines.StateOff:
				need.Title, need.Detail = "Turn on "+label, "It is off on this machine."
			case machines.StateReady:
				need.Detail = "It is logged in."
			default:
				need.Detail = "The restored agents run with it."
			}
		}
		out = append(out, need)
	}
	return out, nil
}

// asked puts the needs of the restores together, each one time.
func asked(list []restoreNeeds) (ask machines.CheckRequest) {
	for _, n := range list {
		for _, c := range n.Check.Connectors {
			if !slices.ContainsFunc(ask.Connectors, func(o machines.NeedConnector) bool { return cmp.Or(o.Slug, o.ID) == cmp.Or(c.Slug, c.ID) }) {
				ask.Connectors = append(ask.Connectors, c)
			}
		}
		for _, t := range n.Check.Tools {
			if !slices.ContainsFunc(ask.Tools, func(o machines.NeedTool) bool { return o.Name == t.Name }) {
				ask.Tools = append(ask.Tools, t)
			}
		}
		for _, m := range n.Check.MCP {
			if !slices.ContainsFunc(ask.MCP, func(o machines.NeedMCP) bool { return o.Name == m.Name }) {
				ask.MCP = append(ask.MCP, m)
			}
		}
	}
	return ask
}

// itemNeeds checks the connections and the programs that the runs used.
func (s *Service) itemNeeds(ctx context.Context, list []restoreNeeds) ([]Need, error) {
	ask := asked(list)
	titles, taken := map[string]string{}, []string{}
	for _, c := range ask.Connectors {
		name := cmp.Or(c.Slug, c.ID)
		titles[name] = cmp.Or(c.Title, name)
	}
	for _, n := range list {
		taken = append(taken, n.Taken...)
	}
	res, err := s.opts.Machines.Check(ctx, ask)
	if err != nil {
		return nil, err
	}
	var conns, programs []Need
	for _, it := range res.Items {
		switch {
		case it.Kind == machines.CheckKindConnector:
			need := Need{Kind: NeedConnection, Name: it.Name, Title: "Log in to " + titles[it.Name], Done: it.State == machines.CheckFound, Link: "/connectors"}
			if it.Detail != "" {
				need.Link += "/" + url.PathEscape(it.Detail)
			}
			switch {
			case slices.Contains(taken, it.Name):
				need.Detail = "This machine has another connection with this name. The one of the backup did not come."
			case it.State == machines.CheckMissing:
				need.Title, need.Detail = "Connect "+titles[it.Name], "This machine does not have the connection."
			}
			conns = append(conns, need)
		case it.State != machines.StateUnknown:
			programs = append(programs, Need{Kind: NeedProgram, Name: it.Name, Title: "Install " + it.Name, Detail: fmt.Sprintf("%d runs of the last 30 days used it.", it.Runs),
				Done: it.State == machines.CheckFound, Link: "/settings/tools"})
		}
	}
	return append(conns, programs...), nil
}

// countNeeds gives the phones, the webhooks and the mail addresses that stay behind.
func (s *Service) countNeeds(ctx context.Context, list []restoreNeeds) ([]Need, error) {
	var out []Need
	have := func(query string, args ...any) (n int, err error) {
		err = s.st.DB().QueryRowContext(ctx, query, args...).Scan(&n)
		return n, err
	}
	for _, n := range list {
		if n.Phones > 0 {
			here, err := have(`SELECT COUNT(*) FROM mobile_clients`)
			if err != nil {
				return nil, err
			}
			out = append(out, Need{Kind: NeedPhone, Name: "phone", Title: "Pair your phone", Detail: "A phone pairs with one machine at a time.", Count: n.Phones, Done: here > 0, Link: "/settings/phones"})
		}
		if n.Hooks == 0 && n.Addresses == 0 {
			continue
		}
		w, err := s.ws.Get(ctx, n.set)
		if err != nil {
			return nil, err
		}
		if n.Hooks > 0 {
			here, err := have(`SELECT COUNT(*) FROM cloud_hooks WHERE workspace_id = ? AND created_at > ?`, n.set, n.at)
			if err != nil {
				return nil, err
			}
			out = append(out, Need{Kind: NeedHooks, Name: w.Name, Title: "Make the webhooks of " + w.Name + " again", Detail: "Their old addresses do not reach this machine.",
				Count: n.Hooks, Done: here >= n.Hooks, Link: "/settings/cloud"})
		}
		if n.Addresses > 0 {
			here, err := have(`SELECT COUNT(*) FROM cloud_addresses WHERE workspace_id = ?`, n.set)
			if err != nil {
				return nil, err
			}
			out = append(out, Need{Kind: NeedAddresses, Name: w.Name, Title: "Make the mail address of " + w.Name + " again", Detail: "The old address does not reach this machine.",
				Count: n.Addresses, Done: here > 0, Link: "/settings/cloud"})
		}
	}
	return out, nil
}
