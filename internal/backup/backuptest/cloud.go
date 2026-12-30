// Package backuptest has the backup store of Trebi Cloud in memory, for tests.
// It follows the wire contract with its own JSON, so it finds a client that
// does not.
package backuptest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// DeviceID is the id that the cloud gives to the first machine. The second
// one gets dev_2.
const DeviceID = "dev_1"

const packLimit = 16 << 20

type fields = map[string]any

// Cloud is one account.
type Cloud struct {
	URL string

	mu       sync.Mutex
	packs    map[string][]byte
	puts     int
	keyCheck string
	quota    int
	commits  []fields // the newest last
	onPut    func()
	down     bool
	bodies   strings.Builder
	devices  int
}

// New starts a cloud with 10 GiB of room.
func New(t testing.TB) *Cloud {
	t.Helper()
	c := &Cloud{packs: map[string][]byte{}, quota: 10 << 30}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/devices", c.link)
	mux.HandleFunc("POST /v1/backup/packs/check", c.check)
	mux.HandleFunc("PUT /v1/backup/packs/{id}", c.put)
	mux.HandleFunc("GET /v1/backup/packs/{id}", c.get)
	mux.HandleFunc("GET /v1/backup/pack-list/{after}", c.list)
	mux.HandleFunc("PUT /v1/backup/key-check", c.putKeyCheck)
	mux.HandleFunc("POST /v1/backup/snapshots", c.commit)
	mux.HandleFunc("GET /v1/backup/sets", c.sets)
	mux.HandleFunc("GET /v1/backup/sets/{set}/snapshots", c.snapshots)
	mux.HandleFunc("DELETE /v1/backup/sets/{set}", c.deleteSet)
	mux.HandleFunc("DELETE /v1/backup", c.deleteAll)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.bodies.WriteString(r.URL.String() + "\n")
		down := c.down
		c.mu.Unlock()
		if down {
			fail(w, 500, "internal", nil)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	c.URL = srv.URL
	return c
}

// SetQuota changes the room of the account.
func (c *Cloud) SetQuota(n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.quota = n
}

// SetKeyCheck makes another key the key of the account.
func (c *Cloud) SetKeyCheck(v string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.keyCheck = v
}

// SetDown makes each call fail.
func (c *Cloud) SetDown(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.down = v
}

// OnPut runs fn before each pack that comes in.
func (c *Cloud) OnPut(fn func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.onPut = fn
}

// Puts counts the packs that came in.
func (c *Cloud) Puts() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.puts
}

// Packs gives the ids of the packs.
func (c *Cloud) Packs() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ids()
}

// Pack gives the bytes of a pack.
func (c *Cloud) Pack(id string) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.packs[id]
}

// SetPack replaces the bytes of a pack. Nil removes it.
func (c *Cloud) SetPack(id string, data []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if data == nil {
		delete(c.packs, id)
		return
	}
	c.packs[id] = data
}

// Commits gives the bodies of the backups of a set, the newest last.
func (c *Cloud) Commits(set string) []map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.of(set)
}

// Seen gives each address and each JSON body that came in.
func (c *Cloud) Seen() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bodies.String()
}

func (c *Cloud) ids() []string {
	out := []string{}
	for id := range c.packs {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func (c *Cloud) of(set string) []fields {
	return slices.DeleteFunc(slices.Clone(c.commits), func(f fields) bool { return f["set"] != set })
}

func (c *Cloud) used() (n int) {
	for _, b := range c.packs {
		n += len(b)
	}
	return n
}

func (c *Cloud) read(w http.ResponseWriter, r *http.Request) (fields, bool) {
	raw, err := io.ReadAll(r.Body)
	var body fields
	if err != nil || json.Unmarshal(raw, &body) != nil {
		fail(w, 400, "validation", nil)
		return nil, false
	}
	c.bodies.Write(raw)
	return body, true
}

func (c *Cloud) link(w http.ResponseWriter, _ *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.devices++
	reply(w, 200, fields{"device_id": fmt.Sprintf("dev_%d", c.devices)})
}

func (c *Cloud) check(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	body, ok := c.read(w, r)
	if !ok {
		return
	}
	ids, _ := body["packs"].([]any)
	if len(ids) > 1000 {
		fail(w, 400, "validation", nil)
		return
	}
	reply(w, 200, fields{"missing": c.missing(ids)})
}

func (c *Cloud) missing(ids []any) []string {
	out := []string{}
	for _, v := range ids {
		if id, _ := v.(string); c.packs[id] == nil {
			out = append(out, id)
		}
	}
	return out
}

func (c *Cloud) put(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	hook := c.onPut
	c.mu.Unlock()
	if hook != nil {
		hook()
	}
	data, err := io.ReadAll(r.Body)
	c.mu.Lock()
	defer c.mu.Unlock()
	id := r.PathValue("id")
	sum := sha256.Sum256(data)
	switch {
	case err != nil || r.ContentLength < 0:
		fail(w, 400, "validation", nil)
	case len(data) > packLimit:
		fail(w, 413, "too_large", nil)
	case hex.EncodeToString(sum[:]) != id:
		fail(w, 422, "pack_mismatch", nil)
	case c.packs[id] != nil:
		w.WriteHeader(204)
	case c.used()+len(data) > c.quota:
		fail(w, 413, "quota_exceeded", fields{"used": c.used(), "quota": c.quota})
	default:
		c.packs[id] = data
		c.puts++
		w.WriteHeader(204)
	}
}

func (c *Cloud) get(w http.ResponseWriter, r *http.Request) {
	data := c.Pack(r.PathValue("id"))
	if data == nil {
		fail(w, 404, "not_found", nil)
		return
	}
	_, _ = w.Write(data) // the client sees a short body
}

func (c *Cloud) list(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	const page = 2 // small, so a test reads more than one page
	ids := c.ids()
	if after := r.PathValue("after"); after != "start" {
		ids = slices.DeleteFunc(ids, func(id string) bool { return id <= after })
	}
	next := ""
	if len(ids) > page {
		ids, next = ids[:page], ids[page-1]
	}
	out := []fields{}
	for _, id := range ids {
		out = append(out, fields{"id": id, "bytes": len(c.packs[id])})
	}
	reply(w, 200, fields{"packs": out, "next": next})
}

func (c *Cloud) putKeyCheck(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	body, ok := c.read(w, r)
	if !ok {
		return
	}
	v, _ := body["key_check"].(string)
	if c.keyCheck != "" && c.keyCheck != v {
		fail(w, 409, "key_mismatch", nil)
		return
	}
	c.keyCheck = v
	w.WriteHeader(204)
}

func (c *Cloud) commit(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	body, ok := c.read(w, r)
	if !ok {
		return
	}
	packs, _ := body["packs"].([]any)
	seen := map[any]bool{}
	for _, id := range packs {
		if seen[id] || len(packs) > 5000 {
			fail(w, 400, "validation", nil)
			return
		}
		seen[id] = true
	}
	if body["key_check"] != c.keyCheck {
		fail(w, 409, "key_mismatch", nil)
		return
	}
	if missing := c.missing(packs); len(missing) > 0 {
		fail(w, 409, "missing_packs", fields{"missing": missing})
		return
	}
	body["device_id"] = device(r)
	c.commits = append(c.commits, body)
	reply(w, 201, fields{"id": body["id"]})
}

func (c *Cloud) sets(w http.ResponseWriter, _ *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []fields{}
	seen := map[any]bool{}
	for _, f := range slices.Backward(c.commits) {
		if set, _ := f["set"].(string); !seen[set] {
			seen[set] = true
			out = append(out, fields{"set": set, "kind": f["kind"], "count": len(c.of(set)), "latest": snapshot(f)})
		}
	}
	reply(w, 200, fields{"key_check": c.keyCheck, "usage": fields{"bytes": c.used(), "quota_bytes": c.quota}, "sets": out})
}

func (c *Cloud) snapshots(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []fields{}
	for _, f := range slices.Backward(c.of(r.PathValue("set"))) {
		out = append(out, snapshot(f))
	}
	reply(w, 200, fields{"snapshots": out})
}

func (c *Cloud) deleteSet(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.commits = slices.DeleteFunc(c.commits, func(f fields) bool { return f["set"] == r.PathValue("set") })
	w.WriteHeader(204)
}

func (c *Cloud) deleteAll(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	body, ok := c.read(w, r)
	if !ok {
		return
	}
	if body["confirm"] != "delete all backups" {
		fail(w, 400, "validation", nil)
		return
	}
	c.commits, c.keyCheck = nil, ""
	clear(c.packs)
	w.WriteHeader(204)
}

var names = map[string]string{DeviceID: "Mini", "dev_2": "Studio"} //nolint:gochecknoglobals // read-only

// device is the machine that signed the request.
func device(r *http.Request) string { return r.Header.Get("X-Trebi-Device") }

func snapshot(commit fields) fields {
	out := fields{"device_name": names[commit["device_id"].(string)], "device_online": true, "device_last_seen": "2026-12-26T06:00:00Z"}
	for _, k := range []string{"device_id", "id", "set", "kind", "day", "taken_at", "stream_bytes", "new_bytes", "root", "label"} {
		out[k] = commit[k]
	}
	return out
}

func fail(w http.ResponseWriter, status int, code string, extra fields) {
	body := fields{"code": code, "message": "the cloud says " + code}
	for k, v := range extra {
		body[k] = v
	}
	reply(w, status, fields{"error": body})
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v) // the client sees a short body
}
