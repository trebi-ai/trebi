package cloudlink

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"time"
)

const (
	packLimit      = 16 << 20
	packCheckLimit = 1000
	takeHooksLimit = 500 // of one request
)

// Error codes of the backup routes.
const (
	CodeBackupRequired = "backup_required"
	CodeMissingPacks   = "missing_packs"
	CodeKeyMismatch    = "key_mismatch"
	CodeQuotaExceeded  = "quota_exceeded"
)

// ErrPackChanged is a pack whose bytes do not give its id.
var ErrPackChanged = errors.New("the cloud sent a damaged pack")

// PackInfo is one pack that the cloud holds.
type PackInfo struct {
	ID    string `json:"id"`
	Bytes int64  `json:"bytes"`
}

// PackPage is one page of the packs of the account. Next is empty on the last page.
type PackPage struct {
	Packs []PackInfo `json:"packs"`
	Next  string     `json:"next"`
}

// BackupRoot is the place of the root piece of a backup.
type BackupRoot struct {
	Piece string `json:"piece"`
	Pack  string `json:"pack"`
	Off   int    `json:"off"`
	Len   int    `json:"len"`
}

// BackupCommit is the body of POST /v1/backup/snapshots. Label is locked
// with the recovery key.
type BackupCommit struct {
	ID          string     `json:"id"`
	Set         string     `json:"set"`
	Kind        string     `json:"kind"`
	KeyCheck    string     `json:"key_check"`
	Day         string     `json:"day"`
	TakenAt     time.Time  `json:"taken_at"`
	StreamBytes int64      `json:"stream_bytes"`
	NewBytes    int64      `json:"new_bytes"`
	Root        BackupRoot `json:"root"`
	Label       string     `json:"label"`
	Packs       []string   `json:"packs"`
}

// BackupSnapshot is one backup of a set in the cloud.
type BackupSnapshot struct {
	ID             string     `json:"id"`
	Set            string     `json:"set"`
	Kind           string     `json:"kind"`
	DeviceID       string     `json:"device_id"`
	DeviceName     string     `json:"device_name"`
	DeviceOnline   bool       `json:"device_online"`
	DeviceLastSeen string     `json:"device_last_seen"`
	Day            string     `json:"day"`
	TakenAt        time.Time  `json:"taken_at"`
	StreamBytes    int64      `json:"stream_bytes"`
	NewBytes       int64      `json:"new_bytes"`
	Root           BackupRoot `json:"root"`
	Label          string     `json:"label"`
}

// BackupSet is one set of the account with its newest backup.
type BackupSet struct {
	Set    string         `json:"set"`
	Kind   string         `json:"kind"`
	Count  int            `json:"count"`
	Latest BackupSnapshot `json:"latest"`
}

// BackupUsage is the room of the account.
type BackupUsage struct {
	Bytes      int64 `json:"bytes"`
	QuotaBytes int64 `json:"quota_bytes"`
}

// BackupSets is the reply of GET /v1/backup/sets. KeyCheck is empty before
// the first backup of the account.
type BackupSets struct {
	KeyCheck string      `json:"key_check"`
	Usage    BackupUsage `json:"usage"`
	Sets     []BackupSet `json:"sets"`
}

// TakeResult is what the machine got with a workspace. From are the machines
// that held a part of it: none on a second call.
type TakeResult struct {
	WorkspaceID string   `json:"workspace_id"`
	From        []string `json:"from"`
	Addresses   int      `json:"addresses"`
	Hooks       int      `json:"hooks"`
	Messages    int      `json:"messages"`
}

// TakenWorkspace is a workspace of the account that another machine took.
type TakenWorkspace struct {
	WorkspaceID  string    `json:"workspace_id"`
	DeviceID     string    `json:"device_id"`
	DeviceName   string    `json:"device_name"`
	DeviceOnline bool      `json:"device_online"`
	TakenAt      time.Time `json:"taken_at"`
}

// CheckPacks gives the packs that the cloud does not hold, and keeps the
// others from the clean up (POST /v1/backup/packs/check).
func (c *Client) CheckPacks(ctx context.Context, ids []string) (missing []string, err error) {
	for len(ids) > 0 {
		n := min(len(ids), packCheckLimit)
		body, err := json.Marshal(map[string][]string{"packs": ids[:n]})
		if err != nil {
			return nil, err
		}
		var out struct {
			Missing []string `json:"missing"`
		}
		if err := c.call(ctx, http.MethodPost, "/v1/backup/packs/check", body, &out, true); err != nil {
			return nil, err
		}
		missing = append(missing, out.Missing...)
		ids = ids[n:]
	}
	return missing, nil
}

// PutPack sends one pack (PUT /v1/backup/packs/{id}).
func (c *Client) PutPack(ctx context.Context, id string, data []byte) error {
	open := func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }
	return c.stream(ctx, http.MethodPut, "/v1/backup/packs/"+url.PathEscape(id), int64(len(data)), open, nil)
}

// GetPack reads one pack and checks its bytes (GET /v1/backup/packs/{id}).
func (c *Client) GetPack(ctx context.Context, id string) ([]byte, error) {
	path := "/v1/backup/packs/" + url.PathEscape(id)
	resp, err := c.send(ctx, c.upload, http.MethodGet, path, nil, nil, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, apiError(resp)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, packLimit+1))
	if err != nil {
		return nil, fmt.Errorf("cloud api %s: %w", path, err)
	}
	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != id {
		return nil, fmt.Errorf("%w: %s", ErrPackChanged, id)
	}
	return data, nil
}

// ListPacks reads one page of the packs of the account. after is empty for
// the first page, then Next of the page before.
func (c *Client) ListPacks(ctx context.Context, after string) (PackPage, error) {
	if after == "" {
		after = "start"
	}
	var out PackPage
	err := c.call(ctx, http.MethodGet, "/v1/backup/pack-list/"+url.PathEscape(after), nil, &out, true)
	return out, err
}

// PutKeyCheck names the recovery key of the account by its check value. The
// cloud answers 409 key_mismatch when another key made the backups.
func (c *Client) PutKeyCheck(ctx context.Context, check string) error {
	body, err := json.Marshal(map[string]string{"key_check": check})
	if err != nil {
		return err
	}
	return c.call(ctx, http.MethodPut, "/v1/backup/key-check", body, nil, true)
}

// CommitBackup makes the backup complete (POST /v1/backup/snapshots). It is
// the last call of a backup.
func (c *Client) CommitBackup(ctx context.Context, req BackupCommit) error {
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	return c.call(ctx, http.MethodPost, "/v1/backup/snapshots", body, nil, true)
}

// BackupSets reads all sets of the account (GET /v1/backup/sets).
func (c *Client) BackupSets(ctx context.Context) (BackupSets, error) {
	var out BackupSets
	err := c.call(ctx, http.MethodGet, "/v1/backup/sets", nil, &out, true)
	return out, err
}

// BackupSnapshots reads the backups of a set, the newest first.
func (c *Client) BackupSnapshots(ctx context.Context, set string) ([]BackupSnapshot, error) {
	var out struct {
		Snapshots []BackupSnapshot `json:"snapshots"`
	}
	err := c.call(ctx, http.MethodGet, "/v1/backup/sets/"+url.PathEscape(set)+"/snapshots", nil, &out, true)
	return out.Snapshots, err
}

// DeleteBackupSet deletes all backups of a set.
func (c *Client) DeleteBackupSet(ctx context.Context, set string) error {
	return c.call(ctx, http.MethodDelete, "/v1/backup/sets/"+url.PathEscape(set), nil, nil, true)
}

// DeleteBackups deletes all backups of the account and its key check.
func (c *Client) DeleteBackups(ctx context.Context) error {
	return c.call(ctx, http.MethodDelete, "/v1/backup", []byte(`{"confirm":"delete all backups"}`), nil, true)
}

// TakeWorkspace makes this machine the owner of a workspace of the account,
// with its mail address, its webhooks, and the messages that wait for them.
func (c *Client) TakeWorkspace(ctx context.Context, wsID string, hooks []string) (TakeResult, error) {
	out := TakeResult{WorkspaceID: wsID}
	for first := true; first || len(hooks) > 0; first = false {
		n := min(len(hooks), takeHooksLimit)
		body, err := json.Marshal(map[string][]string{"hooks": append([]string{}, hooks[:n]...)})
		if err != nil {
			return out, err
		}
		hooks = hooks[n:]
		var got TakeResult
		if err := c.call(ctx, http.MethodPost, "/v1/workspaces/"+url.PathEscape(wsID)+"/take", body, &got, true); err != nil {
			if !first {
				break // this machine is the owner; the rest of the hooks did not come
			}
			return out, err
		}
		for _, id := range got.From {
			if !slices.Contains(out.From, id) {
				out.From = append(out.From, id)
			}
		}
		out.Addresses += got.Addresses
		out.Hooks += got.Hooks
		out.Messages += got.Messages
	}
	return out, nil
}

// TakenWorkspaces lists the workspaces that another machine of the account took.
func (c *Client) TakenWorkspaces(ctx context.Context) ([]TakenWorkspace, error) {
	var out struct {
		Workspaces []TakenWorkspace `json:"workspaces"`
	}
	err := c.call(ctx, http.MethodGet, "/v1/workspaces/taken", nil, &out, true)
	return out.Workspaces, err
}

// CheckPacks calls the client of the linked account.
func (s *Service) CheckPacks(ctx context.Context, ids []string) ([]string, error) {
	c, err := s.client()
	if err != nil {
		return nil, err
	}
	return c.CheckPacks(ctx, ids)
}

// PutPack calls the client of the linked account.
func (s *Service) PutPack(ctx context.Context, id string, data []byte) error {
	c, err := s.client()
	if err != nil {
		return err
	}
	return c.PutPack(ctx, id, data)
}

// GetPack calls the client of the linked account.
func (s *Service) GetPack(ctx context.Context, id string) ([]byte, error) {
	c, err := s.client()
	if err != nil {
		return nil, err
	}
	return c.GetPack(ctx, id)
}

// ListPacks calls the client of the linked account.
func (s *Service) ListPacks(ctx context.Context, after string) (PackPage, error) {
	c, err := s.client()
	if err != nil {
		return PackPage{}, err
	}
	return c.ListPacks(ctx, after)
}

// PutKeyCheck calls the client of the linked account.
func (s *Service) PutKeyCheck(ctx context.Context, check string) error {
	c, err := s.client()
	if err != nil {
		return err
	}
	return c.PutKeyCheck(ctx, check)
}

// CommitBackup calls the client of the linked account.
func (s *Service) CommitBackup(ctx context.Context, req BackupCommit) error {
	c, err := s.client()
	if err != nil {
		return err
	}
	return c.CommitBackup(ctx, req)
}

// BackupSets calls the client of the linked account.
func (s *Service) BackupSets(ctx context.Context) (BackupSets, error) {
	c, err := s.client()
	if err != nil {
		return BackupSets{}, err
	}
	return c.BackupSets(ctx)
}

// BackupSnapshots calls the client of the linked account.
func (s *Service) BackupSnapshots(ctx context.Context, set string) ([]BackupSnapshot, error) {
	c, err := s.client()
	if err != nil {
		return nil, err
	}
	return c.BackupSnapshots(ctx, set)
}

// DeleteBackupSet calls the client of the linked account.
func (s *Service) DeleteBackupSet(ctx context.Context, set string) error {
	c, err := s.client()
	if err != nil {
		return err
	}
	return c.DeleteBackupSet(ctx, set)
}

// DeleteBackups calls the client of the linked account.
func (s *Service) DeleteBackups(ctx context.Context) error {
	c, err := s.client()
	if err != nil {
		return err
	}
	return c.DeleteBackups(ctx)
}

// TakeWorkspace calls the client of the linked account.
func (s *Service) TakeWorkspace(ctx context.Context, wsID string, hooks []string) (TakeResult, error) {
	c, err := s.client()
	if err != nil {
		return TakeResult{}, err
	}
	return c.TakeWorkspace(ctx, wsID, hooks)
}

// TakenWorkspaces calls the client of the linked account.
func (s *Service) TakenWorkspaces(ctx context.Context) ([]TakenWorkspace, error) {
	c, err := s.client()
	if err != nil {
		return nil, err
	}
	return c.TakenWorkspaces(ctx)
}
