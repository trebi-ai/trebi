package cloudlink

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// TestBackupContract: each call of the backup and of the take-over sends the
// request of the contract, and reads all of its answer.
func TestBackupContract(t *testing.T) {
	t.Parallel()
	dir := filepath.Join("testdata", "contract")
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name+".v1.json"))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	var check struct{ Packs []string }
	mustDecodeStrict(t, dir, "backup-check-request.v1.json", &check)
	var commit BackupCommit
	mustDecodeStrict(t, dir, "backup-commit-request.v1.json", &commit)
	var take struct{ Hooks []string }
	mustDecodeStrict(t, dir, "workspace-take-request.v1.json", &take)

	for _, tc := range []struct {
		route, request, answer string
		call                   func(ctx context.Context, c *Client) (any, error)
	}{
		{"POST /v1/backup/packs/check", "backup-check-request", "backup-check-response", func(ctx context.Context, c *Client) (any, error) {
			missing, err := c.CheckPacks(ctx, check.Packs)
			return map[string]any{"missing": missing}, err
		}},
		{"GET /v1/backup/pack-list/start", "", "backup-pack-list-response", func(ctx context.Context, c *Client) (any, error) { return c.ListPacks(ctx, "") }},
		{"POST /v1/backup/snapshots", "backup-commit-request", "", func(ctx context.Context, c *Client) (any, error) { return nil, c.CommitBackup(ctx, commit) }},
		{"GET /v1/backup/sets", "", "backup-sets-response", func(ctx context.Context, c *Client) (any, error) { return c.BackupSets(ctx) }},
		{"GET /v1/backup/sets/ws_1/snapshots", "", "backup-snapshots-response", func(ctx context.Context, c *Client) (any, error) {
			list, err := c.BackupSnapshots(ctx, "ws_1")
			return map[string]any{"snapshots": list}, err
		}},
		{"POST /v1/workspaces/ws_3f9a1c2e/take", "workspace-take-request", "workspace-take-response", func(ctx context.Context, c *Client) (any, error) {
			return c.TakeWorkspace(ctx, "ws_3f9a1c2e", take.Hooks)
		}},
		{"GET /v1/workspaces/taken", "", "workspaces-taken-response", func(ctx context.Context, c *Client) (any, error) {
			list, err := c.TakenWorkspaces(ctx)
			return map[string]any{"workspaces": list}, err
		}},
	} {
		t.Run(tc.route, func(t *testing.T) {
			t.Parallel()
			var route string
			var body []byte
			c := contractClient(t, func(w http.ResponseWriter, r *http.Request) {
				route = r.Method + " " + r.URL.Path
				body, _ = io.ReadAll(r.Body) // a short body does not match
				if tc.answer != "" {
					_, _ = w.Write(read(tc.answer)) // the client sees a short body
				}
			})
			got, err := tc.call(context.Background(), c)
			if err != nil || route != tc.route {
				t.Fatalf("route %s, err %v", route, err)
			}
			if tc.request != "" {
				sameJSON(t, body, read(tc.request))
			}
			if tc.answer != "" {
				raw, err := json.Marshal(got)
				if err != nil {
					t.Fatal(err)
				}
				sameJSON(t, raw, read(tc.answer))
			}
		})
	}

	c := contractClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write(read("backup-missing-error")) // the client sees a short body
	})
	var fault *APIError
	if err := c.CommitBackup(context.Background(), commit); !errors.As(err, &fault) || fault.Code != CodeMissingPacks || len(fault.Missing) != 1 {
		t.Errorf("missing packs: %v", err)
	}
}

func contractClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return NewClient(newEndpoints([]string{srv.URL}), Identity{deviceID: "dev-1", key: ed25519.NewKeyFromSeed(knownSeed)})
}

func sameJSON(t *testing.T, got, want []byte) {
	t.Helper()
	var a, b any
	if err := json.Unmarshal(got, &a); err != nil {
		t.Fatal(err)
	}
	if err := json.NewDecoder(bytes.NewReader(want)).Decode(&b); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Errorf("JSON = %s\nwant %s", got, want)
	}
}
