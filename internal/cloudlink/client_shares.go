package cloudlink

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

const (
	uploadTimeout  = 10 * time.Minute
	blobPutCap     = 64 << 20 // one PUT; a larger file goes in parts
	blobPartSize   = 32 << 20
	blobCheckLimit = 500
)

// MissingBlobsError is a 409 missing_blobs answer. The caller uploads the
// listed files and sends the request again.
type MissingBlobsError struct {
	Missing []string
}

func (e *MissingBlobsError) Error() string {
	return fmt.Sprintf("cloud api 409 %s: %d files are not in storage", CodeMissingBlobs, len(e.Missing))
}

// shareError turns a missing_blobs envelope into a MissingBlobsError.
func shareError(err error) error {
	var api *APIError
	if errors.As(err, &api) && api.Code == CodeMissingBlobs {
		return &MissingBlobsError{Missing: api.Missing}
	}
	return err
}

// CreateShare makes a share (POST /v1/shares).
func (c *Client) CreateShare(ctx context.Context, req ShareRequest) (ShareRecord, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return ShareRecord{}, err
	}
	var out ShareRecord
	if err := c.call(ctx, http.MethodPost, "/v1/shares", body, &out, true); err != nil {
		return ShareRecord{}, shareError(err)
	}
	return out, nil
}

// UpdateShare replaces the settings and the file list of a share (PUT /v1/shares/{id}).
func (c *Client) UpdateShare(ctx context.Context, id string, req ShareRequest) (ShareRecord, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return ShareRecord{}, err
	}
	var out ShareRecord
	if err := c.call(ctx, http.MethodPut, "/v1/shares/"+url.PathEscape(id), body, &out, true); err != nil {
		return ShareRecord{}, shareError(err)
	}
	return out, nil
}

// DeleteShare ends a share (DELETE /v1/shares/{id}).
func (c *Client) DeleteShare(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodDelete, "/v1/shares/"+url.PathEscape(id), nil, nil, true)
}

// CreateSharePassword saves a password that many shares can name (POST /v1/shares/passwords).
func (c *Client) CreateSharePassword(ctx context.Context, req SharePasswordRequest) (SharePasswordRecord, error) {
	return c.sharePassword(ctx, http.MethodPost, "/v1/shares/passwords", req)
}

// ChangeSharePassword sets a new value of a saved password (PUT /v1/shares/passwords/{id}).
// It ends the viewer tokens of each share that names it.
func (c *Client) ChangeSharePassword(ctx context.Context, id string, req SharePasswordRequest) (SharePasswordRecord, error) {
	return c.sharePassword(ctx, http.MethodPut, "/v1/shares/passwords/"+url.PathEscape(id), req)
}

// DeleteSharePassword removes a saved password (DELETE /v1/shares/passwords/{id}).
// The cloud answers 409 in_use while a share names it.
func (c *Client) DeleteSharePassword(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodDelete, "/v1/shares/passwords/"+url.PathEscape(id), nil, nil, true)
}

func (c *Client) sharePassword(ctx context.Context, method, path string, req SharePasswordRequest) (SharePasswordRecord, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return SharePasswordRecord{}, err
	}
	var out SharePasswordRecord
	if err := c.call(ctx, method, path, body, &out, true); err != nil {
		return SharePasswordRecord{}, err
	}
	return out, nil
}

// MissingBlobs returns the hashes that the cloud does not hold
// (POST /v1/shares/blobs/check, at most 500 hashes for each call).
func (c *Client) MissingBlobs(ctx context.Context, shas []string) ([]string, error) {
	missing := []string{}
	for len(shas) > 0 {
		n := min(len(shas), blobCheckLimit)
		body, err := json.Marshal(ShareBlobsRequest{SHAs: shas[:n]})
		if err != nil {
			return nil, err
		}
		var out ShareBlobsResponse
		if err := c.call(ctx, http.MethodPost, "/v1/shares/blobs/check", body, &out, true); err != nil {
			return nil, err
		}
		missing = append(missing, out.Missing...)
		shas = shas[n:]
	}
	return missing, nil
}

// PutBlob uploads one file by hash. open returns the file bytes and is
// called once for each attempt. A file above 64 MiB goes in parts of 32 MiB.
func (c *Client) PutBlob(ctx context.Context, sha string, size int64, open func() (io.ReadCloser, error)) error {
	path := "/v1/shares/blobs/" + url.PathEscape(sha)
	if size <= blobPutCap {
		return c.stream(ctx, http.MethodPut, path, size, open, nil)
	}
	var started struct {
		UploadID string `json:"upload_id"`
	}
	if err := c.call(ctx, http.MethodPost, path+"/uploads", nil, &started, true); err != nil {
		return err
	}
	src, err := open()
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	type part struct {
		N    int    `json:"n"`
		ETag string `json:"etag"`
	}
	var parts []part
	base := path + "/uploads/" + url.PathEscape(started.UploadID)
	for n, left := 1, size; left > 0; n++ {
		length := min(left, blobPartSize)
		var out struct {
			ETag string `json:"etag"`
		}
		chunk := func() (io.ReadCloser, error) { return io.NopCloser(io.LimitReader(src, length)), nil }
		if err := c.stream(ctx, http.MethodPut, fmt.Sprintf("%s/parts/%d", base, n), length, chunk, &out); err != nil {
			return err
		}
		parts = append(parts, part{N: n, ETag: out.ETag})
		left -= length
	}
	body, err := json.Marshal(map[string]any{"parts": parts})
	if err != nil {
		return err
	}
	return c.call(ctx, http.MethodPost, base+"/complete", body, nil, true)
}

// PublishRuntime sends the manifest of a runtime build (PUT /v1/shares/runtime/{key}).
// key is <lib>@<major>. The files must be in storage already.
func (c *Client) PublishRuntime(ctx context.Context, key string, req ShareRuntimeRequest) (ShareRuntimeResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return ShareRuntimeResponse{}, err
	}
	var out ShareRuntimeResponse
	if err := c.call(ctx, http.MethodPut, "/v1/shares/runtime/"+url.PathEscape(key), body, &out, true); err != nil {
		return ShareRuntimeResponse{}, shareError(err)
	}
	return out, nil
}

// stream sends one signed request with a raw body of size bytes. As in do,
// only a failed connect tries the next address.
func (c *Client) stream(ctx context.Context, method, path string, size int64, open func() (io.ReadCloser, error), out any) error {
	base := c.ep.Current()
	for tries := 1; ; tries++ {
		body, err := open()
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, method, base+path, body)
		if err != nil {
			_ = body.Close()
			return err
		}
		req.ContentLength = size
		req.Header.Set("User-Agent", apiUserAgent)
		req.Header.Set("Content-Type", "application/octet-stream")
		SignRequest(req, c.id, time.Now().UTC())
		resp, err := c.upload.Do(req)
		if err != nil {
			if tries < c.ep.Len() && ctx.Err() == nil && connectFailed(err) {
				if next, ok := c.ep.Failed(base); ok && next != base {
					base = next
					continue
				}
			}
			return fmt.Errorf("cloud api %s: %w", path, err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode == http.StatusTooManyRequests {
			return retryAfterError(resp)
		}
		if resp.StatusCode >= 300 {
			return apiError(resp)
		}
		if out == nil {
			return nil
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, apiBodyCap))
		if err != nil {
			return fmt.Errorf("cloud api %s: %w", path, err)
		}
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("cloud api %s: %w", path, err)
		}
		return nil
	}
}
