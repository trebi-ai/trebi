package records

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"log/slog"
	"slices"
	"sync"
	"time"

	core "github.com/trebi-ai/trebi-artifacts"
)

// Hub sends the changes of the record files to the open sockets. One loop reads the feed of each app that has a socket.
type Hub struct {
	// Tick is the time between two reads of the feeds. Set it before Run. Zero is the default.
	Tick time.Duration

	onPoke func(artifactID string)
	pool   *Pool
	log    *slog.Logger
	wake   chan struct{}

	mu   sync.Mutex // guards apps, each feed, and the reads of the feeds
	apps map[string]*appFeed
}

// appFeed is the change feed of one app. It lives while the app has a socket.
type appFeed struct {
	path    string
	db      *sql.DB // one read connection, so that data_version counts the writes of all others
	version int64   // PRAGMA data_version at the last read
	seq     int64   // the last change that the sockets got
	subs    map[*Sub]struct{}
}

// Sub is one socket of an app.
type Sub struct {
	hub        *Hub
	artifactID string
	types      []string // the record types that it asks for; none is all
	network    bool     // a viewer of the private network
	reader     Reader
	scoped     []string // the each_person types
	frames     chan core.LiveFrame
	done       chan int
}

const (
	defaultTick  = 250 * time.Millisecond
	hubMaintain  = time.Hour
	handleIdle   = 10 * time.Minute
	feedAge      = 7 * 24 * time.Hour
	feedKeep     = 10_000
	maxSockets   = 256
	socketBuffer = 1024
)

// ErrTooManySockets is an app that has the most sockets that it takes.
var ErrTooManySockets = errors.New("this app has too many open pages")

// NewHub makes a hub for the files of p.
func NewHub(p *Pool) *Hub {
	return &Hub{pool: p, apps: map[string]*appFeed{}, wake: make(chan struct{}, 1), log: slog.Default().With("source", "apps")}
}

// Run sends the changes and keeps the record files, until ctx ends. Then it closes each socket and each handle.
func (h *Hub) Run(ctx context.Context) {
	tick := time.NewTicker(cmp.Or(h.Tick, defaultTick))
	defer tick.Stop()
	maintain := time.NewTicker(hubMaintain)
	defer maintain.Stop()
	for {
		select {
		case <-ctx.Done():
			h.CloseAll(core.CloseNewVersion)
			h.pool.CloseAll()
			return
		case <-maintain.C:
			h.maintain(ctx)
			continue
		case <-tick.C:
		case <-h.wake:
		}
		h.mu.Lock()
		for id, f := range h.apps {
			h.tail(ctx, id, f)
		}
		h.mu.Unlock()
	}
}

// Subscribe opens a socket on the records of t, for its reader. Its first frame is hello. Then it gets the changes after after, or resync when they are gone. A negative after asks for no old change. network marks a viewer of the private network. Errors: ErrTooManySockets.
func (h *Hub) Subscribe(ctx context.Context, t Target, after int64, types []string, network bool) (*Sub, error) {
	artifactID, path := t.ArtifactID, t.Path
	var scoped []string
	for _, rt := range t.Spec.Types() {
		if rt.Scope == ScopeEachPerson {
			scoped = append(scoped, rt.Name)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if f := h.apps[artifactID]; f != nil {
		h.tail(ctx, artifactID, f) // the other sockets get what the replay of this one holds
	}
	f, opened := h.apps[artifactID], false
	if f == nil {
		db, err := openRead(path)
		if err == nil && db == nil {
			err = fs.ErrNotExist
		}
		if err != nil {
			return nil, err
		}
		db.SetMaxOpenConns(1)
		f, opened = &appFeed{path: path, db: db, subs: map[*Sub]struct{}{}}, true
	}
	s, err := h.join(ctx, f, opened, after, &Sub{hub: h, artifactID: artifactID, types: types, network: network, reader: t.Reader, scoped: scoped, done: make(chan int, 1)})
	switch {
	case err == nil:
		h.apps[artifactID] = f
	case opened:
		_ = f.db.Close()
	}
	return s, err
}

// OnPoke calls f at each Poke. f must not block. Set it before the first write.
func (h *Hub) OnPoke(f func(artifactID string)) { h.onPoke = f }

// Poke reads the feed of an app now, after a write of Trebi.
func (h *Hub) Poke(artifactID string) {
	if h.onPoke != nil {
		h.onPoke(artifactID)
	}
	h.mu.Lock()
	_, open := h.apps[artifactID]
	h.mu.Unlock()
	if !open {
		return
	}
	select {
	case h.wake <- struct{}{}:
	default: // a read is due
	}
}

// CloseApp closes the sockets of an app with code. ClosePolicy closes only those of the private network: the owner keeps access.
func (h *Hub) CloseApp(artifactID string, code int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closeApp(artifactID, code)
}

// CloseAll is CloseApp for each app.
func (h *Hub) CloseAll(code int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for id := range h.apps {
		h.closeApp(id, code)
	}
}

// Frames gives the frames to send.
func (s *Sub) Frames() <-chan core.LiveFrame { return s.frames }

// Done gives the close code when the hub ends the socket.
func (s *Sub) Done() <-chan int { return s.done }

// Close takes the socket off the hub.
func (s *Sub) Close() {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	s.hub.end(s, 0)
}

// change is a frame and the owner of its record.
type change struct {
	core.LiveFrame
	owner string
}

// send queues one frame, when the reader of the socket sees its record. It reports false when the socket does not keep up.
func (s *Sub) send(c change) bool {
	fr := c.LiveFrame
	if fr.Type == core.LiveChange {
		if len(s.types) > 0 && !slices.Contains(s.types, fr.Record) {
			return true
		}
		left, r := fr.Action == actionLeft, s.reader
		switch {
		case !slices.Contains(s.scoped, fr.Record):
			if left {
				return true
			}
		case r.Guest || (r.Admin && left) || (!r.Admin && (r.Person == "" || r.Person != c.owner)):
			return true
		case left:
			fr.Action = "removed"
		}
	}
	select {
	case s.frames <- fr:
		return true
	default:
		return false
	}
}

func (h *Hub) join(ctx context.Context, f *appFeed, opened bool, after int64, s *Sub) (*Sub, error) {
	if len(f.subs) >= maxSockets {
		return nil, ErrTooManySockets
	}
	var appVersion int
	var head int64
	if err := f.db.QueryRowContext(ctx, `SELECT app_version, `+HeadQuery+` FROM _trebi_schema WHERE id=1`).Scan(&appVersion, &head); err != nil {
		return nil, err
	}
	if opened {
		f.seq = head
	}
	var replay []change
	if after >= 0 {
		var err error
		if replay, err = f.since(ctx, after, f.seq); err != nil {
			return nil, err
		}
	}
	s.frames = make(chan core.LiveFrame, 1+len(replay)+socketBuffer)
	s.send(change{LiveFrame: core.LiveFrame{V: core.Protocol, Type: core.LiveHello, AppVersion: appVersion, Seq: f.seq}})
	for _, fr := range replay {
		s.send(fr)
	}
	f.subs[s] = struct{}{}
	return s, nil
}

// tail sends the new changes of f. The caller holds mu.
func (h *Hub) tail(ctx context.Context, artifactID string, f *appFeed) {
	var version, head int64
	err := f.db.QueryRowContext(ctx, `PRAGMA data_version`).Scan(&version)
	if err == nil && version == f.version {
		return
	}
	if err == nil {
		err = f.db.QueryRowContext(ctx, `SELECT `+HeadQuery).Scan(&head)
	}
	var frames []change
	if err == nil {
		frames, err = f.since(ctx, f.seq, head)
	}
	if err != nil {
		h.log.DebugContext(ctx, "records feed", "artifact_id", artifactID, "err", err) // the next tick reads again
		return
	}
	f.version, f.seq = version, head
	for s := range f.subs {
		for _, fr := range frames {
			if !s.send(fr) {
				h.end(s, core.CloseNewVersion) // the page connects again and gets the changes as a replay
				break
			}
		}
	}
}

// HeadQuery is the column of the last seq of the feed. A prune does not lower it.
const HeadQuery = `COALESCE((SELECT seq FROM sqlite_sequence WHERE name='_trebi_changes'), 0)`

// since gives the changes after after, up to head. When it cannot give each one, it gives one resync.
func (f *appFeed) since(ctx context.Context, after, head int64) ([]change, error) {
	resync := []change{{LiveFrame: core.LiveFrame{V: core.Protocol, Type: core.LiveResync, Seq: head}}}
	switch {
	case after == head:
		return nil, nil
	case after > head || head-after > feedKeep:
		return resync, nil
	}
	rows, err := f.db.QueryContext(ctx, `SELECT seq, type, id, action, revision, COALESCE(owner,'') FROM _trebi_changes WHERE seq > ? AND seq <= ? ORDER BY seq`, after, head)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []change
	for rows.Next() {
		fr := change{LiveFrame: core.LiveFrame{V: core.Protocol, Type: core.LiveChange}}
		if err := rows.Scan(&fr.Seq, &fr.Record, &fr.ID, &fr.Action, &fr.Revision, &fr.owner); err != nil {
			return nil, err
		}
		out = append(out, fr)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 || out[0].Seq != after+1 {
		return resync, nil
	}
	return out, nil
}

func (h *Hub) closeApp(artifactID string, code int) {
	f := h.apps[artifactID]
	if f == nil {
		return
	}
	for s := range f.subs {
		if code != core.ClosePolicy || s.network {
			h.end(s, code)
		}
	}
}

// end takes s off its feed, and tells it code when code is not 0. The last socket closes the feed.
func (h *Hub) end(s *Sub, code int) {
	f := h.apps[s.artifactID]
	if f == nil {
		return
	}
	if _, ok := f.subs[s]; !ok {
		return
	}
	delete(f.subs, s)
	if code != 0 {
		s.done <- code // one place, one time for each socket
	}
	if len(f.subs) == 0 {
		_ = f.db.Close()
		delete(h.apps, s.artifactID)
	}
}

// maintain cuts each open feed to its age and size, then closes the handles that nothing uses.
func (h *Hub) maintain(ctx context.Context) {
	h.mu.Lock()
	var paths []string
	for _, f := range h.apps {
		paths = append(paths, f.path)
	}
	h.mu.Unlock()
	for _, path := range paths {
		if _, err := h.pool.Open(ctx, path); err != nil { // also a file that only a service writes
			h.log.DebugContext(ctx, "records feed", "path", path, "err", err)
		}
	}
	before := time.Now().Add(-feedAge).UTC().Format(datetimeLayout)
	for path, db := range h.pool.handles() {
		if _, err := db.ExecContext(ctx, `DELETE FROM _trebi_changes WHERE at < ? OR seq <= (SELECT MAX(seq) FROM _trebi_changes) - ?`, before, feedKeep); err != nil {
			h.log.DebugContext(ctx, "records feed prune", "path", path, "err", err)
		}
	}
	h.pool.Sweep(handleIdle)
}
