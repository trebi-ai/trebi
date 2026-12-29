package toolbed

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
)

// viewTTL is the age at which a tool view gets a refresh. A tool that the
// user installs outside Trebi in that time is still on the run PATH: append
// mode puts the daemon PATH before the view.
const viewTTL = 5 * time.Minute

// viewCache keeps the tool view of each work folder and set of needs. A view
// lists every package manager (Homebrew alone takes seconds), and the launches
// that a restart resumes all list them at the same time. Launches of one key
// wait for one list. An old view is used at once, and one refresh runs in the
// background. A change to the tools clears the cache.
type viewCache struct {
	now  func() time.Time
	log  *slog.Logger
	life context.Context // the lifetime of the builds; close ends it
	end  context.CancelFunc
	work sync.WaitGroup
	mu   sync.Mutex
	rows map[string]*viewRow
}

type viewRow struct {
	done       chan struct{}
	view       string
	err        error
	at         time.Time
	refreshing bool
}

func newViewCache(now func() time.Time) *viewCache {
	c := &viewCache{now: now, log: slog.Default().With("source", "toolbed"), rows: map[string]*viewRow{}}
	c.life, c.end = context.WithCancel(context.Background())
	return c
}

func viewKey(workDir, wsFile string, needs []string) string {
	names := slices.Clone(needs)
	slices.Sort(names)
	return workDir + "\x00" + wsFile + "\x00" + strings.Join(slices.Compact(names), "\x00")
}

// get gives the view of key, from the cache or from build. A view that is
// not usable is built again, and the caller waits. An error is not kept.
func (c *viewCache) get(key string, usable func(string) bool, build func(context.Context) (string, error)) (string, error) {
	c.mu.Lock()
	if r, ok := c.rows[key]; ok {
		select {
		case <-r.done:
			if r.err == nil && usable(r.view) {
				if c.now().Sub(r.at) >= viewTTL && !r.refreshing && c.life.Err() == nil {
					r.refreshing = true
					c.work.Go(func() { c.refresh(key, r, build) })
				}
				c.mu.Unlock()
				return r.view, nil
			}
		default:
			c.mu.Unlock()
			<-r.done
			return r.view, r.err
		}
	}
	r := &viewRow{done: make(chan struct{})}
	c.rows[key] = r
	c.mu.Unlock()
	r.view, r.err = build(c.life)
	r.at = c.now()
	close(r.done)
	return r.view, r.err
}

// refresh replaces the old row of key. A failure keeps the old view, and a
// clear in the meantime wins.
func (c *viewCache) refresh(key string, old *viewRow, build func(context.Context) (string, error)) {
	view, err := build(c.life)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		old.refreshing = false
		c.log.Warn("tool view refresh", "err", err)
		return
	}
	if c.rows[key] == old {
		c.rows[key] = &viewRow{done: old.done, view: view, at: c.now()}
	}
}

func (c *viewCache) clear() {
	c.mu.Lock()
	clear(c.rows)
	c.mu.Unlock()
}

// close cancels the builds and waits for the refreshes.
func (c *viewCache) close() {
	c.mu.Lock()
	c.end()
	c.mu.Unlock()
	c.work.Wait()
}
