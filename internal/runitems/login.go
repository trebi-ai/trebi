package runitems

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	mcpauth "github.com/trebi-ai/agent-toolbed/mcpauth"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/connectors"
)

const (
	subjectReview = "tools-review"
	// detectWait bounds one question to a server if it needs a login.
	detectWait = 10 * time.Second
)

func loginSubject(name string) string { return "mcp-login/" + name }

// waits tells that runs do not get the server before a login.
func (l Login) waits() bool { return l == LoginOut || l == LoginEnded }

// Login starts the browser login of a server. All runs share it.
func (s *Service) Login(ctx context.Context, id string) (connectors.LoginStart, error) {
	name, srv, _, err := s.loginServer(ctx, id)
	if err != nil {
		return connectors.LoginStart{}, err
	}
	start, err := s.o.Logins.BeginToolLogin(ctx, name, srv.url)
	if err != nil {
		return connectors.LoginStart{}, errors.Join(ErrDownload, err)
	}
	return start, nil
}

// Logout ends the login of a server.
func (s *Service) Logout(ctx context.Context, id string) (Item, error) {
	_, srv, login, err := s.loginServer(ctx, id)
	if err != nil {
		return Item{}, err
	}
	key, err := mcpauth.KeyFor(srv.url)
	if err != nil {
		return Item{}, err
	}
	if login != LoginOut {
		if err := s.o.Logins.OAuthClient().Logout(ctx, key); err != nil {
			return Item{}, err
		}
	}
	d, err := s.Get(ctx, id)
	if err != nil {
		return Item{}, err
	}
	s.emit(ctx, id)
	return d.Item, nil
}

// loginServer gives the server of an item that needs a login.
func (s *Service) loginServer(ctx context.Context, id string) (string, server, Login, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, err := s.load(ctx, false)
	if err != nil {
		return "", server{}, "", err
	}
	e, err := v.find(id)
	if err != nil {
		return "", server{}, "", err
	}
	srv := e.server(v.def())
	login := s.login(e, srv)
	if login == LoginNone {
		return "", server{}, "", ErrNoLogin
	}
	return e.name, srv, login, nil
}

// Checks wakes the loop of Check after a new server address.
func (s *Service) Checks() <-chan struct{} { return s.checks }

// Check looks for changes of this machine. It asks each new server if it
// needs a login, and raises and closes the inbox items.
func (s *Service) Check(ctx context.Context) error {
	s.mu.Lock()
	v, err := s.load(ctx, false)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	client := s.o.Logins.OAuthClient()
	var w writes
	for _, e := range v.entries {
		if e.kind != KindMCP || client == nil {
			continue
		}
		srv := e.server(v.def())
		if srv.url == "" || e.seen.loginNeed != "" {
			continue
		}
		need, err := detect(ctx, client, srv.url)
		if err != nil {
			s.log.Info("server does not answer", "name", e.name)
			continue // the next check asks again
		}
		w.add(`UPDATE run_item_seen SET login_need = ? WHERE kind = ? AND name = ? AND body_hash = ?`, need, e.kind, e.name, hashOf(srv.url))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.commit(ctx, w); err != nil {
		return err
	}
	if v, err = s.load(ctx, false); err != nil {
		return err
	}
	s.settleAlerts(ctx, v)
	items := make([]Item, 0, len(v.entries))
	for _, e := range v.entries {
		items = append(items, s.item(v, e))
	}
	b, err := json.Marshal(items)
	if err != nil {
		return err
	}
	last := s.last
	if s.last = hashOf(string(b)); last != s.last && last != "" {
		s.emit(ctx, "")
	}
	return nil
}

// detect asks a server if it needs a login. A server that answers but is
// not one that Trebi can log in to needs none.
func detect(ctx context.Context, c *mcpauth.Client, address string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, detectWait)
	defer cancel()
	srv, err := c.Detect(ctx, address)
	var down *url.Error
	switch {
	case errors.As(err, &down):
		return "", err
	case err != nil || srv == nil:
		return needNone, nil
	}
	return needLogin, nil
}

// settleAlerts raises one inbox item for each server that waits for a login
// and one for the first review, and closes the items that ended. An item
// that a person closed does not come back.
func (s *Service) settleAlerts(ctx context.Context, v *view) {
	if s.o.Alerts == nil {
		return
	}
	open, closed, err := s.asked(ctx)
	if err != nil {
		s.log.Warn("inbox items", "err", err)
		return
	}
	want := map[string]alerts.RaiseOpts{}
	for _, e := range v.entries {
		if e.found != nil && v.state[stateReviewed] == "" {
			want[subjectReview] = alerts.RaiseOpts{
				Kind:    alerts.KindToolsReview,
				Body:    "Runs use all skills, MCP servers and instructions of the harnesses on this machine. Turn off the ones that runs do not need.",
				Actions: []alerts.InboxAction{{Kind: alerts.ActionReview, Route: "/settings/tools", Label: "Review"}},
			}
		}
		if e.kind == KindMCP && v.inUse(e) && s.login(e, e.server(v.def())).waits() {
			want[loginSubject(e.name)] = alerts.RaiseOpts{
				Kind:    alerts.KindMCPLogin,
				Body:    "Runs do not get the MCP server " + e.name + " until you log in. One login is for all runs.",
				Actions: []alerts.InboxAction{{Kind: alerts.ActionReAuth, Route: "/v1/tool-items/" + e.key().id() + "/login", Label: "Log in"}},
			}
		}
	}
	for subject, o := range want {
		if open[subject] || closed[subject] {
			continue
		}
		o.Subject = subject
		if _, err := s.o.Alerts.Raise(ctx, o); err != nil {
			s.log.Warn("raise an inbox item", "kind", o.Kind, "err", err)
		}
	}
	for subject := range open {
		if _, ok := want[subject]; !ok {
			s.resolve(ctx, subject, "resolved")
		}
	}
}

// asked gives the subjects of the open items, and of the items that a
// person closed.
func (s *Service) asked(ctx context.Context) (open, closed map[string]bool, err error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT subject, done_at IS NULL, COALESCE(done_by, '') FROM inbox_items WHERE alert_kind IN (?,?)`,
		string(alerts.KindMCPLogin), string(alerts.KindToolsReview))
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	open, closed = map[string]bool{}, map[string]bool{}
	for rows.Next() {
		var subject, by string
		var isOpen bool
		if err := rows.Scan(&subject, &isOpen, &by); err != nil {
			return nil, nil, err
		}
		if isOpen {
			open[subject] = true
		} else if by == alerts.DoneByUser {
			closed[subject] = true
		}
	}
	return open, closed, rows.Err()
}

func (s *Service) resolve(ctx context.Context, subject, how string) {
	if s.o.Alerts == nil {
		return
	}
	if err := s.o.Alerts.ResolveSubject(ctx, subject, how); err != nil {
		s.log.Warn("close an inbox item", "subject", strings.SplitN(subject, "/", 2)[0], "err", err)
	}
}
