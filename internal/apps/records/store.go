package records

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite" // the driver
)

// Target is where the records of an app are: its file, its types, and the version that made the tables.
type Target struct {
	Path    string
	Spec    Spec
	Version int
}

// Pool holds one handle for each record file.
type Pool struct {
	mu  sync.Mutex
	dbs map[string]*pooled
}

type pooled struct {
	db   *sql.DB
	used time.Time
}

// NewPool makes an empty pool.
func NewPool() *Pool { return &Pool{dbs: map[string]*pooled{}} }

// Open gives the handle of the file at path, and makes the file when it is absent.
func (p *Pool) Open(ctx context.Context, path string) (*sql.DB, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if h := p.dbs[path]; h != nil {
		h.used = time.Now()
		return h.db, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	db.SetMaxOpenConns(4)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	p.dbs[path] = &pooled{db: db, used: time.Now()}
	return db, nil
}

// Close closes the handle of path, or of each file under the folder path.
func (p *Pool) Close(path string) {
	p.closeIf(func(file string, _ *pooled) bool {
		return file == path || strings.HasPrefix(file, path+string(filepath.Separator))
	})
}

// CloseAll closes each handle.
func (p *Pool) CloseAll() {
	p.closeIf(func(string, *pooled) bool { return true })
}

// Sweep closes each handle that nothing opened for idle.
func (p *Pool) Sweep(idle time.Duration) {
	p.closeIf(func(_ string, h *pooled) bool { return time.Since(h.used) >= idle })
}

func (p *Pool) closeIf(match func(string, *pooled) bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for file, h := range p.dbs {
		if match(file, h) {
			_ = h.db.Close()
			delete(p.dbs, file)
		}
	}
}
