package tray

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// Notice is one native notification. Actions gives it Approve and Deny.
type Notice struct {
	ID, Title, Subtitle, Body, Route string
	Silent, Actions                  bool
}

// Desk is the part of the machine that the feed needs.
type Desk interface {
	// Post shows a notice.
	Post(n Notice)
	// Pull removes one.
	Pull(id string)
	// Ask shows the permission prompt.
	Ask()
	// Use tells how long nobody used this machine, and whether it can show
	// a notice.
	Use() (idle time.Duration, canNotify bool)
}

// Feed turns the bus of the daemon into notices on this machine, and tells
// the daemon when a person uses it.
type Feed struct {
	base   string
	client *http.Client
	desk   Desk
	log    *slog.Logger

	mu     sync.Mutex
	seen   map[string]bool   // ids of the items posted by this feed
	device map[string]string // the notices for this machine: id to inbox item
	synced bool
}

// NewFeed follows the bus of the daemon at base.
func NewFeed(base string, desk Desk) *Feed {
	return &Feed{
		base:   base,
		client: &http.Client{},
		desk:   desk,
		log:    slog.Default().With("source", "tray_feed"),
		seen:   map[string]bool{},
		device: map[string]string{},
	}
}

type busEvent struct {
	Topic string `json:"topic"`
	ID    string `json:"id"`
	Attrs struct {
		Status string   `json:"status"` // inbox.created
		Kind   string   `json:"kind"`   // inbox.created
		Op     string   `json:"op"`     // inbox.updated
		IDs    []string `json:"ids"`
	} `json:"attrs"`
}

const (
	feedBackoff = 2 * time.Second
	useEvery    = 30 * time.Second
	// usedFor is how long this machine counts as in use. With no use for
	// longer, the feed sends no report.
	usedFor = 2 * time.Minute
)

// Run reads the inbox and notice topics of the bus until ctx ends. It
// connects again after feedBackoff. Each connect starts at the latest event,
// so a restart does not post old items.
func (f *Feed) Run(ctx context.Context) {
	go f.reportUse(ctx)
	for {
		if err := f.follow(ctx); err != nil && ctx.Err() == nil {
			f.log.Debug("tray.feed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(feedBackoff):
		}
	}
}

// Answer approves or denies the item of a notice.
func (f *Feed) Answer(ctx context.Context, noticeID string, approve bool) error {
	f.mu.Lock()
	inboxID := f.device[noticeID]
	f.mu.Unlock()
	if inboxID == "" {
		return errors.New("the notice has no question")
	}
	item, err := f.item(ctx, inboxID)
	if err != nil {
		return err
	}
	kind := "deny"
	if approve {
		kind = "approve"
	}
	for _, a := range item.Actions {
		if a.Kind == kind {
			return f.call(ctx, http.MethodPost, a.Route, a.Body, nil)
		}
	}
	return fmt.Errorf("inbox item %s has no %s", inboxID, kind)
}

func (f *Feed) follow(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		f.base+"/v1/stream?cursor=latest&topics=inbox.created,inbox.updated,notice.updated,system.notifications_requested", nil)
	if err != nil {
		return err
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("stream: status %d", resp.StatusCode)
	}
	f.syncNotices(ctx)
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		data, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok {
			continue
		}
		var ev busEvent
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			continue
		}
		f.handle(ctx, ev)
	}
	return sc.Err()
}

// handle is one bus event in, at most one notice or some withdraws out. Of
// the new items, only failures and health items show here: the notice of a
// question comes from notice.updated. A read, archive, or prune withdraws
// the notices of its ids.
func (f *Feed) handle(ctx context.Context, ev busEvent) {
	switch ev.Topic {
	case "system.notifications_requested":
		f.desk.Ask()
	case "notice.updated":
		f.syncNotices(ctx)
	case "inbox.created":
		if ev.ID == "" || ev.Attrs.Status != "unread" || !slices.Contains([]string{"failure", "health", "watchdog"}, ev.Attrs.Kind) {
			return
		}
		item, err := f.item(ctx, ev.ID)
		if err != nil {
			f.log.Warn("tray.feed", "id", ev.ID, "err", err)
			return
		}
		f.mu.Lock()
		f.seen[item.ID] = true
		f.mu.Unlock()
		f.desk.Post(Notice{ID: item.ID, Title: item.Title, Body: cmp.Or(item.Body, item.Hint), Route: "/inbox/" + url.PathEscape(item.ID)})
	case "inbox.updated":
		switch ev.Attrs.Op {
		case "read", "archive", "prune":
		default:
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, id := range ev.Attrs.IDs {
			if f.seen[id] {
				delete(f.seen, id)
				f.desk.Pull(id)
			}
		}
	}
}

// syncNotices shows the notices that Trebi puts on this machine now, and
// removes those that left it. The first read shows no old ones.
func (f *Feed) syncNotices(ctx context.Context) {
	var list []struct {
		ID       string `json:"id"`
		Title    string `json:"title"`
		Subtitle string `json:"subtitle"`
		Body     string `json:"body"`
		Route    string `json:"route"`
		Place    string `json:"place"`
		InboxID  string `json:"inbox_id"`
		Silent   bool   `json:"silent"`
	}
	if err := f.call(ctx, http.MethodGet, "/v1/notices", nil, &list); err != nil {
		f.log.Warn("tray.feed", "err", err)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	now := map[string]string{}
	for _, n := range list {
		if n.Place != "system" {
			continue
		}
		now[n.ID] = n.InboxID
		if _, old := f.device[n.ID]; old || !f.synced {
			continue
		}
		post := Notice{ID: n.ID, Title: n.Title, Subtitle: n.Subtitle, Body: n.Body, Route: n.Route, Silent: n.Silent}
		if n.InboxID != "" {
			item, err := f.item(ctx, n.InboxID)
			post.Actions = err == nil && item.YesNo
		}
		f.desk.Post(post)
	}
	for id := range f.device {
		if _, still := now[id]; !still {
			f.desk.Pull(id)
		}
	}
	f.device, f.synced = now, true
}

// reportUse tells the daemon each useEvery that a person uses this machine.
func (f *Feed) reportUse(ctx context.Context) {
	tick := time.NewTicker(useEvery)
	defer tick.Stop()
	for first := true; ; first = false {
		if idle, canNotify := f.desk.Use(); first || idle < usedFor {
			body, _ := json.Marshal(map[string]any{"idle_s": idle.Seconds(), "can_notify": canNotify}) // plain values always encode
			if err := f.call(ctx, http.MethodPut, "/v1/presence", body, nil); err != nil && ctx.Err() == nil {
				f.log.Debug("tray.presence", "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// inboxItem is the part of an Inbox item that a notice needs.
type inboxItem struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Body    string `json:"body"`
	Hint    string `json:"hint"`
	YesNo   bool   `json:"yes_no"`
	Actions []struct {
		Kind  string          `json:"kind"`
		Route string          `json:"route"`
		Body  json.RawMessage `json:"body"`
	} `json:"actions"`
}

func (f *Feed) item(ctx context.Context, id string) (item inboxItem, err error) {
	err = f.call(ctx, http.MethodGet, "/v1/inbox/"+url.PathEscape(id), nil, &item)
	return item, err
}

// callTimeout is the limit of one call to the daemon.
const callTimeout = 5 * time.Second

// call sends one request to the daemon and decodes the answer into out.
func (f *Feed) call(ctx context.Context, method, route string, body []byte, out any) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, f.base+route, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("%s %s: status %d", method, route, resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decode %s: %w", route, err)
	}
	return nil
}

// Notification permission values that the tray reports to the daemon.
const (
	NotificationsNotDetermined = "not_determined"
	NotificationsDenied        = "denied"
	NotificationsAllowed       = "allowed"
)

// ReportNotifications tells the daemon at base the notification permission.
func ReportNotifications(ctx context.Context, client *http.Client, base, status string) error {
	body, err := json.Marshal(map[string]string{"status": status})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, base+"/v1/system/notifications", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("report notifications: status %d", resp.StatusCode)
	}
	return nil
}
