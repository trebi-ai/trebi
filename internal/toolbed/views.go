package toolbed

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/trebi-ai/trebi/internal/runs"
)

// viewTTL is how long a launch uses a tool view that an earlier launch made.
// A tool that the user installs outside Trebi in that time is still on the
// run PATH: append mode puts the daemon PATH before the view.
const viewTTL = 5 * time.Minute

// viewCache keeps the tool view of each work folder and set of needs. A view
// lists every package manager (Homebrew alone takes seconds), and the launches
// that a restart resumes all list them at the same time. Launches of one key
// wait for one list. A change to the tools clears the cache.
type viewCache struct {
	now  func() time.Time
	mu   sync.Mutex
	rows map[string]*viewRow
}

type viewRow struct {
	done   chan struct{}
	dir    string
	skills []runs.ToolSkill
	err    error
	at     time.Time
}

func newViewCache(now func() time.Time) *viewCache {
	return &viewCache{now: now, rows: map[string]*viewRow{}}
}

func viewKey(workDir, wsFile string, needs []string) string {
	names := slices.Clone(needs)
	slices.Sort(names)
	return workDir + "\x00" + wsFile + "\x00" + strings.Join(slices.Compact(names), "\x00")
}

// get gives the view of key, from the cache or from build. An error is not
// kept.
func (c *viewCache) get(key string, build func() (string, error)) (string, error) {
	dir, _, err := c.getSkills(key, func() (string, []runs.ToolSkill, error) {
		d, err := build()
		return d, nil, err
	})
	return dir, err
}

// getSkills gives the view and the tool skills of key in one cached open.
func (c *viewCache) getSkills(key string, build func() (string, []runs.ToolSkill, error)) (string, []runs.ToolSkill, error) {
	c.mu.Lock()
	if r, ok := c.rows[key]; ok {
		select {
		case <-r.done:
			if r.err == nil && c.now().Sub(r.at) < viewTTL {
				c.mu.Unlock()
				return r.dir, r.skills, nil
			}
		default:
			c.mu.Unlock()
			<-r.done
			return r.dir, r.skills, r.err
		}
	}
	r := &viewRow{done: make(chan struct{})}
	c.rows[key] = r
	c.mu.Unlock()
	r.dir, r.skills, r.err = build()
	r.at = c.now()
	close(r.done)
	return r.dir, r.skills, r.err
}

func (c *viewCache) clear() {
	c.mu.Lock()
	clear(c.rows)
	c.mu.Unlock()
}
