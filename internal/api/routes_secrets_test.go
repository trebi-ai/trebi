package api_test

import (
	"context"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/connectors/protocol"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/secretsvc"
)

// memVault is a connector source that keeps items in memory.
type memVault struct {
	locked  atomic.Bool
	mu      sync.Mutex
	items   map[string]string
	updates []string
	actions map[string]string
	folders []string
}

func (v *memVault) Sources(context.Context) ([]secrets.Source, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return []secrets.Source{{ID: "vault", Title: "Vault", Kind: secrets.KindConnector, State: secrets.StateReady, CacheSeconds: 60,
		Actions: v.actions, Folders: v.folders}}, nil
}

func (v *memVault) SetActions(_ context.Context, _ string, a map[string]string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.actions = a
	return nil
}

func (v *memVault) SetFolders(_ context.Context, _ string, f []string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.folders = f
	return nil
}

func (v *memVault) Resolve(_ context.Context, _ string, refs []string) (map[string]string, []string, error) {
	if v.locked.Load() {
		return nil, nil, protocol.NewError(protocol.CodeAuthRequired, "locked")
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	out, missing := map[string]string{}, []string(nil)
	for _, r := range refs {
		if val, ok := v.items[r]; ok {
			out[r] = val
		} else {
			missing = append(missing, r)
		}
	}
	return out, missing, nil
}

func (v *memVault) List(context.Context, string, secrets.ItemFilter) (secrets.ItemPage, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	var page secrets.ItemPage
	for r := range v.items {
		page.Items = append(page.Items, secrets.SourceItem{Ref: r, Name: r})
	}
	page.Total = len(page.Items)
	return page, nil
}

func (v *memVault) Set(_ context.Context, _, folder, name, _ string, val secrets.Secret) (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	ref := strings.Trim(folder+"/"+name, "/")
	v.items[ref] = string(val)
	return ref, nil
}

func (v *memVault) Update(_ context.Context, _, ref string, val secrets.Secret) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.items[ref] = string(val)
	v.updates = append(v.updates, ref)
	return nil
}

func (v *memVault) Delete(_ context.Context, _, ref string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.items, ref)
	return nil
}

func TestSecretsListParams(t *testing.T) {
	_, base := startTestServer(t)
	for _, n := range []string{"alpha", "beta", "gamma"} {
		if code, body, _ := doJSON(t, "PUT", base+"/v1/secrets/"+n, map[string]any{"value": "v"}); code != 200 {
			t.Fatalf("put %s: %d %v", n, code, body)
		}
	}
	code, body, _ := doJSON(t, "GET", base+"/v1/secrets?limit=2", nil)
	if code != 200 || body["total"] != float64(3) || len(body["items"].([]any)) != 2 {
		t.Fatalf("page 1: %d %v", code, body)
	}
	next, _ := body["next_cursor"].(string)
	if next == "" {
		t.Fatalf("no next_cursor: %v", body)
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/secrets?limit=2&cursor="+url.QueryEscape(next), nil)
	items, _ := body["items"].([]any)
	if code != 200 || len(items) != 1 || items[0].(map[string]any)["name"] != "gamma" || body["next_cursor"] != "" {
		t.Fatalf("page 2: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/secrets?query=bet", nil)
	if items, _ := body["items"].([]any); code != 200 || len(items) != 1 {
		t.Fatalf("query: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/secrets?source=nope", nil)
	if items, _ := body["items"].([]any); code != 200 || len(items) != 0 {
		t.Fatalf("source filter: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/secrets?cursor=%25%25bad", nil)
	if code != 400 || errCode(body) != "validation" {
		t.Fatalf("bad cursor: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/secrets?limit=100000", nil)
	if code != 200 || body["total"] != float64(3) {
		t.Fatalf("limit cap: %d %v", code, body)
	}
}

func TestSecretPutBindAndProvider(t *testing.T) {
	srv, base, dir := startAPI(t)
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	vault := newMemVault("Dev/Github", "Dev/Other")
	srv.BindSecrets(secretsvc.New(st, secrets.HomeDir(), vault, nil))

	code, body, _ := doJSON(t, "PUT", base+"/v1/secrets/GH_TOKEN", map[string]any{"source": "vault", "ref": "Dev/Github"})
	if code != 200 || body["source"] != "vault" || body["ref"] != "Dev/Github" || body["name"] != "GH_TOKEN" {
		t.Fatalf("bind: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/secrets?source=vault", nil)
	items, _ := body["items"].([]any)
	if code != 200 || len(items) != 1 || items[0].(map[string]any)["ref"] != "Dev/Github" {
		t.Fatalf("list: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "PUT", base+"/v1/secrets/GH_TOKEN", map[string]any{"source": "vault", "ref": "Dev/Github", "value": "new"})
	if code != 200 {
		t.Fatalf("update: %d %v", code, body)
	}
	if len(vault.updates) != 1 || vault.items["Dev/Github"] != "new" {
		t.Fatalf("provider update: %v %v", vault.updates, vault.items)
	}
	code, body, _ = doJSON(t, "PUT", base+"/v1/secrets/GH_NEW", map[string]any{"source": "vault", "folder": "Dev", "value": "x"})
	if code != 200 || body["ref"] != "Dev/GH_NEW" {
		t.Fatalf("new item: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "PUT", base+"/v1/secrets/NOPE", map[string]any{"source": "vault", "ref": "Dev/None"})
	if code != 404 || errCode(body) != "not_found" {
		t.Fatalf("missing item: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "PUT", base+"/v1/secrets/NOPE", map[string]any{"source": "ghost", "ref": "x"})
	if code != 404 || errCode(body) != "not_found" {
		t.Fatalf("unknown source: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "PUT", base+"/v1/secrets/NOPE", map[string]any{"source": "vault"})
	if code != 400 || errCode(body) != "validation" {
		t.Fatalf("no value: %d %v", code, body)
	}
	vault.locked.Store(true)
	code, body, _ = doJSON(t, "PUT", base+"/v1/secrets/LOCKED", map[string]any{"source": "vault", "ref": "Dev/Other"})
	if code != http.StatusConflict || errCode(body) != "source_locked" {
		t.Fatalf("locked: %d %v", code, body)
	}
	vault.locked.Store(false)

	code, body, _ = doJSON(t, "DELETE", base+"/v1/secrets/GH_TOKEN?confirm=1", nil)
	if code != 200 || body["deleted"] != "GH_TOKEN" {
		t.Fatalf("delete: %d %v", code, body)
	}
	if _, ok := vault.items["Dev/Github"]; !ok {
		t.Fatal("delete without remove_value removed the item")
	}
	if code, body, _ := doJSON(t, "DELETE", base+"/v1/secrets/GH_NEW?confirm=1&remove_value=true", nil); code != 200 {
		t.Fatalf("delete value: %d %v", code, body)
	}
	if _, ok := vault.items["Dev/GH_NEW"]; ok {
		t.Fatal("remove_value kept the item")
	}

	frames := collectBus(t, base, "secret.updated,secret.deleted", 500*time.Millisecond)
	var sawUpdate, sawDelete bool
	for _, f := range frames {
		attrs, _ := f["attrs"].(map[string]any)
		if len(attrs) == 0 {
			t.Fatalf("frame has no attrs: %v", f)
		}
		if _, ok := attrs["value"]; ok {
			t.Fatalf("frame leaks a value: %v", f)
		}
		switch {
		case f["topic"] == "secret.updated" && attrs["name"] == "GH_TOKEN" && attrs["source"] == "vault":
			sawUpdate = true
		case f["topic"] == "secret.deleted" && attrs["name"] == "GH_TOKEN" && attrs["source"] == "vault":
			sawDelete = true
		}
	}
	if !sawUpdate || !sawDelete {
		t.Fatalf("bus frames: update=%v delete=%v %v", sawUpdate, sawDelete, frames)
	}
}

func TestSecretSourcesRoutes(t *testing.T) {
	srv, base, dir := startAPI(t)
	st := mustOpenStore(t, filepath.Join(dir, "trebi.db"))
	srv.BindSecrets(secretsvc.New(st, secrets.HomeDir(), newMemVault("Dev/Github"), nil))
	code, body, _ := doJSON(t, "GET", base+"/v1/secrets/sources", nil)
	if srcs, _ := body["sources"].([]any); code != 200 || len(srcs) != 2 {
		t.Fatalf("sources: %d %v", code, body)
	}
	code, body, _ = doJSON(t, "GET", base+"/v1/secrets/sources/vault/items", nil)
	if items, _ := body["items"].([]any); code != 200 || len(items) != 1 {
		t.Fatalf("items: %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "GET", base+"/v1/secrets/sources/ghost/items", nil); code != 404 {
		t.Fatalf("unknown source items: %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "POST", base+"/v1/secrets/sources/vault/refresh", nil); code != 200 || body["id"] != "vault" {
		t.Fatalf("refresh: %d %v", code, body)
	}
	if code, body, _ = doJSON(t, "GET", base+"/v1/secrets/activity", nil); code != 200 {
		t.Fatalf("activity: %d %v", code, body)
	}
}

func newMemVault(refs ...string) *memVault {
	v := &memVault{items: map[string]string{}}
	for _, r := range refs {
		v.items[r] = "v-" + r
	}
	return v
}
