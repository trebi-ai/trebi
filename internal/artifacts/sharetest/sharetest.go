// Package sharetest has a fake cloud link for the tests of a hosted share.
package sharetest

import (
	"context"
	"io"
	"slices"
	"strconv"
	"sync"

	"github.com/trebi-ai/trebi/internal/cloudlink"
	"github.com/trebi-ai/trebi/internal/entitle"
)

// Cloud keeps what a share sends. It is linked and has the hosted_shares grant until a test calls SetGrant.
type Cloud struct {
	mu        sync.Mutex
	state     entitle.State
	deleteErr error
	blobs     map[string][]byte
	puts      []string
	creates   []cloudlink.ShareRequest
	updates   []cloudlink.ShareRequest
	runtime   map[string]cloudlink.ShareRuntimeRequest
	deleted   []string

	gate    chan struct{} // a non-nil gate blocks CreateShare until it closes
	entered chan struct{}

	passwords map[string]string // saved password cloud id to its value
	pwVersion map[string]int
	pwCreates int
	pwErr     error
	shareAuth map[string]string // share id to the saved password cloud id
	sharePV   map[string]int
}

// New returns a linked cloud with the grant.
func New() *Cloud {
	c := &Cloud{
		blobs:   map[string][]byte{},
		runtime: map[string]cloudlink.ShareRuntimeRequest{},

		passwords: map[string]string{},
		pwVersion: map[string]int{},
		shareAuth: map[string]string{},
		sharePV:   map[string]int{},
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
		if _, ok := c.blobs[sha]; !ok {
			out = append(out, sha)
		}
	}
	return out, nil
}

// PutBlob reads the file and keeps its bytes.
func (c *Cloud) PutBlob(_ context.Context, sha string, _ int64, open func() (io.ReadCloser, error)) error {
	rc, err := open()
	if err != nil {
		return err
	}
	data, err := io.ReadAll(rc)
	_ = rc.Close() // the read error decides
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.blobs[sha] = data
	c.puts = append(c.puts, sha)
	return nil
}

// Blob returns the bytes that PutBlob got for a hash.
func (c *Cloud) Blob(sha string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	data, ok := c.blobs[sha]
	return data, ok
}

// GateCreate makes CreateShare wait until the test closes the returned gate.
// The entered channel gets a value when a create starts to wait.
func (c *Cloud) GateCreate() (gate, entered chan struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gate, c.entered = make(chan struct{}), make(chan struct{}, 1)
	return c.gate, c.entered
}

// CreateShare keeps the request. The nth create answers the share shr_<n>.
// A saved auth must name a saved password that the cloud knows.
func (c *Cloud) CreateShare(ctx context.Context, req cloudlink.ShareRequest) (cloudlink.ShareRecord, error) {
	c.mu.Lock()
	gate, entered := c.gate, c.entered
	c.mu.Unlock()
	if gate != nil {
		entered <- struct{}{}
		select {
		case <-gate:
		case <-ctx.Done():
			return cloudlink.ShareRecord{}, ctx.Err()
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.creates = append(c.creates, req)
	if err := c.checkAuth(req.Auth); err != nil {
		return cloudlink.ShareRecord{}, err
	}
	id := "shr_" + strconv.Itoa(len(c.creates))
	c.setAuth(id, req.Auth)
	c.sharePV[id] = 1
	return cloudlink.ShareRecord{ID: id, URL: "https://share.example/s/" + id, PasswordVersion: 1}, nil
}

// UpdateShare keeps the request. A request with a password, or a change of
// the auth, raises the password version.
func (c *Cloud) UpdateShare(_ context.Context, id string, req cloudlink.ShareRequest) (cloudlink.ShareRecord, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.updates = append(c.updates, req)
	if err := c.checkAuth(req.Auth); err != nil {
		return cloudlink.ShareRecord{}, err
	}
	if c.sharePV[id] == 0 {
		c.sharePV[id] = 1
	}
	if req.Password != "" || c.shareAuth[id] != req.Auth.PasswordID {
		c.sharePV[id]++
	}
	c.setAuth(id, req.Auth)
	return cloudlink.ShareRecord{ID: id, URL: "https://share.example/s/" + id, PasswordVersion: c.sharePV[id]}, nil
}

// CreateSharePassword keeps the value. The nth create answers the id pw_<n>.
func (c *Cloud) CreateSharePassword(_ context.Context, req cloudlink.SharePasswordRequest) (cloudlink.SharePasswordRecord, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.state.Linked {
		return cloudlink.SharePasswordRecord{}, cloudlink.ErrNotLinked
	}
	c.pwCreates++
	id := "pw_" + strconv.Itoa(c.pwCreates)
	c.passwords[id], c.pwVersion[id] = req.Password, 1
	return cloudlink.SharePasswordRecord{ID: id, PasswordVersion: 1, Shares: []cloudlink.SharePasswordShare{}}, nil
}

// ChangeSharePassword sets the value and raises the password version of each share that names it.
func (c *Cloud) ChangeSharePassword(_ context.Context, id string, req cloudlink.SharePasswordRequest) (cloudlink.SharePasswordRecord, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case !c.state.Linked:
		return cloudlink.SharePasswordRecord{}, cloudlink.ErrNotLinked
	case c.pwErr != nil:
		return cloudlink.SharePasswordRecord{}, c.pwErr
	}
	if _, ok := c.passwords[id]; !ok {
		return cloudlink.SharePasswordRecord{}, &cloudlink.APIError{Status: 404, Code: "not_found", Message: "no saved password"}
	}
	c.passwords[id] = req.Password
	c.pwVersion[id]++
	rec := cloudlink.SharePasswordRecord{ID: id, PasswordVersion: c.pwVersion[id], Shares: []cloudlink.SharePasswordShare{}}
	for _, sid := range c.sharesOf(id) {
		c.sharePV[sid]++
		rec.Shares = append(rec.Shares, cloudlink.SharePasswordShare{ID: sid, PasswordVersion: c.sharePV[sid]})
	}
	return rec, nil
}

// DeleteSharePassword removes a saved password that no share names.
func (c *Cloud) DeleteSharePassword(_ context.Context, id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.passwords[id]; !ok {
		return &cloudlink.APIError{Status: 404, Code: "not_found", Message: "no saved password"}
	}
	if len(c.sharesOf(id)) > 0 {
		return &cloudlink.APIError{Status: 409, Code: cloudlink.CodeInUse, Message: "a share uses the password"}
	}
	delete(c.passwords, id)
	return nil
}

// SetPasswordErr makes ChangeSharePassword return err. A nil err clears it.
func (c *Cloud) SetPasswordErr(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pwErr = err
}

// ForgetPasswords drops the saved passwords, as a link to another account does.
func (c *Cloud) ForgetPasswords() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.passwords = map[string]string{}
}

// Password returns the value of a saved password and whether the cloud knows it.
func (c *Cloud) Password(id string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.passwords[id]
	return v, ok
}

// PasswordCreates counts the calls of CreateSharePassword.
func (c *Cloud) PasswordCreates() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pwCreates
}

// DeleteShare returns the error of SetDeleteErr, or keeps the id.
func (c *Cloud) DeleteShare(_ context.Context, id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.deleteErr != nil {
		return c.deleteErr
	}
	c.deleted = append(c.deleted, id)
	delete(c.shareAuth, id)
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

func (c *Cloud) checkAuth(auth cloudlink.ShareAuth) error {
	if auth.Kind != cloudlink.ShareAuthSaved {
		return nil
	}
	if _, ok := c.passwords[auth.PasswordID]; !ok {
		return &cloudlink.APIError{Status: 400, Code: cloudlink.CodeUnknownPassword, Message: "password_id is not a saved password of this machine"}
	}
	return nil
}

func (c *Cloud) setAuth(id string, auth cloudlink.ShareAuth) {
	if auth.Kind == cloudlink.ShareAuthSaved {
		c.shareAuth[id] = auth.PasswordID
		return
	}
	delete(c.shareAuth, id)
}

func (c *Cloud) sharesOf(id string) []string {
	var out []string
	for sid, pid := range c.shareAuth {
		if pid == id {
			out = append(out, sid)
		}
	}
	slices.Sort(out)
	return out
}
