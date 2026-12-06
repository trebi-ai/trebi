// Package sharetest has a fake cloud link for the tests of a hosted share.
package sharetest

import (
	"context"
	"io"
	"sync"

	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/entitle"
)

// Cloud keeps what a share sends. It is linked and has the hosted_shares grant until a test calls SetGrant.
type Cloud struct {
	mu        sync.Mutex
	state     entitle.State
	deleteErr error
	blobs     map[string]bool
	puts      []string
	creates   []cloudlink.ShareRequest
	updates   []cloudlink.ShareRequest
	runtime   map[string]cloudlink.ShareRuntimeRequest
	deleted   []string
}

// New returns a linked cloud with the grant.
func New() *Cloud {
	c := &Cloud{
		blobs:   map[string]bool{},
		runtime: map[string]cloudlink.ShareRuntimeRequest{},
	}
	c.SetGrant(true, true)
	return c
}

// SetGrant sets the link and the hosted_shares grant of the account.
func (c *Cloud) SetGrant(linked, hostedShares bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.state = entitle.State{Linked: linked}
	if hostedShares {
		c.state.Features = []entitle.Feature{entitle.HostedShares}
	}
}

// SetDeleteErr makes DeleteShare return err. A nil err clears it.
func (c *Cloud) SetDeleteErr(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deleteErr = err
}

// Entitlement returns the state that SetGrant made.
func (c *Cloud) Entitlement() entitle.State {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

// MissingBlobs lists the hashes that no PutBlob sent.
func (c *Cloud) MissingBlobs(_ context.Context, shas []string) ([]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, sha := range shas {
		if !c.blobs[sha] {
			out = append(out, sha)
		}
	}
	return out, nil
}

// PutBlob reads the file and keeps its hash.
func (c *Cloud) PutBlob(_ context.Context, sha string, _ int64, open func() (io.ReadCloser, error)) error {
	rc, err := open()
	if err != nil {
		return err
	}
	_ = rc.Close()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.blobs[sha] = true
	c.puts = append(c.puts, sha)
	return nil
}

// CreateShare keeps the request and answers the share shr_1.
func (c *Cloud) CreateShare(_ context.Context, req cloudlink.ShareRequest) (cloudlink.ShareRecord, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.creates = append(c.creates, req)
	return cloudlink.ShareRecord{ID: "shr_1", URL: "https://share.example/s/shr_1", PasswordVersion: 1}, nil
}

// UpdateShare keeps the request. A request with a password makes password version 2.
func (c *Cloud) UpdateShare(_ context.Context, id string, req cloudlink.ShareRequest) (cloudlink.ShareRecord, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.updates = append(c.updates, req)
	pv := 1
	if req.Password != "" {
		pv = 2
	}
	return cloudlink.ShareRecord{ID: id, URL: "https://share.example/s/" + id, PasswordVersion: pv}, nil
}

// DeleteShare returns the error of SetDeleteErr, or keeps the id.
func (c *Cloud) DeleteShare(_ context.Context, id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.deleteErr != nil {
		return c.deleteErr
	}
	c.deleted = append(c.deleted, id)
	return nil
}

// PublishRuntime keeps the manifest of one runtime build.
func (c *Cloud) PublishRuntime(_ context.Context, key string, req cloudlink.ShareRuntimeRequest) (cloudlink.ShareRuntimeResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.runtime[key] = req
	return cloudlink.ShareRuntimeResponse{Version: req.Version, Updated: true}, nil
}

// TakePuts returns the hashes that PutBlob got since the last call.
func (c *Cloud) TakePuts() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.puts
	c.puts = nil
	return out
}

// Creates returns the requests of CreateShare.
func (c *Cloud) Creates() []cloudlink.ShareRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]cloudlink.ShareRequest(nil), c.creates...)
}

// Updates returns the requests of UpdateShare.
func (c *Cloud) Updates() []cloudlink.ShareRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]cloudlink.ShareRequest(nil), c.updates...)
}

// Deleted returns the ids that DeleteShare ended.
func (c *Cloud) Deleted() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.deleted...)
}

// Runtime returns the manifest that PublishRuntime got for a key.
func (c *Cloud) Runtime(key string) (cloudlink.ShareRuntimeRequest, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	req, ok := c.runtime[key]
	return req, ok
}
