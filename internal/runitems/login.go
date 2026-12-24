package runitems

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	mcpauth "github.com/trebi-ai/agent-toolbed/mcpauth"

	"github.com/trebi-ai/trebi/internal/alerts"
	"github.com/trebi-ai/trebi/internal/connectors"
	"github.com/trebi-ai/trebi/internal/store"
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
	name, srv, _, err := s.loginServer(ctx, id, Login.waits)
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
	_, srv, login, err := s.loginServer(ctx, id, func(l Login) bool { return l == LoginIn })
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

// loginServer gives the first address of an item whose login is as want says,
// else the address of the default harness.
func (s *Service) loginServer(ctx context.Context, id string, want func(Login) bool) (string, server, Login, error) {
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
	if e.kind != KindMCP {
		return "", server{}, "", ErrNoLogin
	}
	servers := e.servers(v)
	i := max(0, slices.IndexFunc(servers, func(srv server) bool { return want(s.login(v, srv)) }))
	srv := servers[i]
	login := s.login(v, srv)
	if login == LoginNone {
		return "", server{}, "", ErrNoLogin
	}
	return e.name, srv, login, nil
}

// Checks wakes the loop of Check after a new server address.
func (s *Service) Checks() <-chan struct{} { return s.checks }

// askNew wakes Check for an address that no check was asked for.
func (s *Service) askNew(v *view, e *entry) {
	if e.kind != KindMCP {
		return
	}
	for _, srv := range e.servers(v) {
		key := stateNeed + hashOf(srv.url)
		if srv.url == "" || v.state[key] != "" || s.asked[key] {
			continue
		}
		s.asked[key] = true
		select {
		case s.checks <- struct{}{}:
		default: // a check waits
		}
	}
}

// Check looks for changes of this machine. It asks each new address if it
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
		for _, srv := range e.servers(v) {
			key := stateNeed + hashOf(srv.url)
			if srv.url == "" || v.state[key] != "" {
				continue
			}
			need, err := detect(ctx, client, srv.url)
			if err != nil {
				s.log.Info("server does not answer", "name", e.name)
				continue // the next check asks again
			}
			v.state[key] = need
			w.setState(key, need)
		}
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

// detect asks a server if it needs a login. An error is no clear answer: the
// server can be down for some time.
func detect(ctx context.Context, c *mcpauth.Client, address string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, detectWait)
	defer cancel()
	srv, err := c.Detect(ctx, address)
	switch {
	case err != nil:
		return "", err
	case srv == nil:
		return needNone, nil
	}
	return needLogin, nil
}

// settleAlerts raises one inbox item for each server that waits for a login
// and one for the first review, and closes the items that ended. An item
// that a person closed comes back only when a login ends after that.
func (s *Service) settleAlerts(ctx context.Context, v *view) {
	if s.o.Alerts == nil {
		return
	}
	open, closed, err := s.inbox(ctx)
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
		if s.waits(v, e) {
			subject := loginSubject(e.name)
			if s.lastEnd(v, e).After(closed[subject]) {
				delete(closed, subject)
			}
			want[subject] = alerts.RaiseOpts{
				Kind:    alerts.KindMCPLogin,
				Body:    "Runs do not get the MCP server " + e.name + " until you log in. One login is for all runs.",
				Actions: []alerts.InboxAction{{Kind: alerts.ActionReAuth, Route: "/v1/tool-items/" + e.key().id() + "/login", Label: "Log in"}},
			}
		}
	}
	for subject, o := range want {
		if _, no := closed[subject]; no || open[subject] {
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

// lastEnd gives the time when the last login of a server ended.
func (s *Service) lastEnd(v *view, e *entry) time.Time {
	var last time.Time
	for _, srv := range e.servers(v) {
		if s.login(v, srv) != LoginEnded {
			continue
		}
		if st, err := s.status(srv); err == nil && st.Ended != nil && st.Ended.At.After(last) {
			last = st.Ended.At
		}
	}
	return last
}

// inbox gives the subjects of the open items, and the times when a person
// closed the other ones.
func (s *Service) inbox(ctx context.Context) (open map[string]bool, closed map[string]time.Time, err error) {
	rows, err := s.st.DB().QueryContext(ctx, `SELECT subject, COALESCE(done_at, ''), COALESCE(done_by, '') FROM inbox_items WHERE alert_kind IN (?,?)`,
		string(alerts.KindMCPLogin), string(alerts.KindToolsReview))
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	open, closed = map[string]bool{}, map[string]time.Time{}
	for rows.Next() {
		var subject, at, by string
		if err := rows.Scan(&subject, &at, &by); err != nil {
			return nil, nil, err
		}
		if at == "" {
			open[subject] = true
		} else if t := store.ParseTS(at); by == alerts.DoneByUser && !t.Before(closed[subject]) {
			closed[subject] = t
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
