package apps

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"
	core "github.com/trebi-ai/trebi-artifacts"

	"github.com/trebi-ai/trebi/internal/artifacts"
)

// PageAttach is the page that runs page actions.
type PageAttach struct {
	AttachID, Viewer, View, Title string
	// ArtifactID and ThreadID are those of an app chat. A window of an agent chat sets ArtifactID to the item that it shows.
	ArtifactID, ThreadID string
	Actions              []core.PageAction
	At                   time.Time
}

// pendingCall is a page action that waits for its result.
type pendingCall struct {
	key    string
	result chan core.ChatPageResultArgs
}

// PageLinks links each key to its open page: the streams that get the page
// actions, the last attached page, and the calls that wait.
type PageLinks struct {
	wait time.Duration // for the result of a page action

	mu       sync.Mutex // guards attached, pending, and streams
	attached map[string]PageAttach
	pending  map[string]pendingCall
	streams  map[string]map[chan core.ChatFrame]struct{}
}

// NewPageLinks makes the page links. Zero takes the default wait.
func NewPageLinks(wait time.Duration) *PageLinks {
	return &PageLinks{wait: cmp.Or(wait, defaultPageWait),
		attached: map[string]PageAttach{}, pending: map[string]pendingCall{}, streams: map[string]map[chan core.ChatFrame]struct{}{}}
}

// Join opens one stream of the key. The channel gets its page actions, and the function closes it.
func (p *PageLinks) Join(key string) (<-chan core.ChatFrame, func()) {
	ch := make(chan core.ChatFrame, 16)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.streams[key] == nil {
		p.streams[key] = map[chan core.ChatFrame]struct{}{}
	}
	p.streams[key][ch] = struct{}{}
	return ch, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		delete(p.streams[key], ch)
		if len(p.streams[key]) == 0 {
			delete(p.streams, key)
		}
	}
}

// Attach makes a the page of the key, and gives its attach id. The last attach
// wins. Errors: *artifacts.InvalidError, artifacts.ErrTooLarge.
func (p *PageLinks) Attach(key string, a PageAttach) (string, error) {
	if len(a.Actions) > maxPageActions {
		return "", chatInvalid("actions", "are at most %d", maxPageActions)
	}
	names := map[string]bool{}
	for _, x := range a.Actions {
		var schema map[string]any
		switch {
		case !actionNameRE.MatchString(x.Name) || names[x.Name]:
			return "", chatInvalid("actions", "have a bad or a repeated name %q", x.Name)
		case x.Title == "":
			return "", chatInvalid("actions", "%s has no title", x.Name)
		case len(x.Input) > maxActionSchema:
			return "", fmt.Errorf("%w: the input of %s is at most 8 KiB", artifacts.ErrTooLarge, x.Name)
		case len(x.Input) > 0 && json.Unmarshal(x.Input, &schema) != nil:
			return "", chatInvalid("actions", "%s has an input that is not a schema", x.Name)
		}
		names[x.Name] = true
	}
	a.AttachID = "pat_" + ulid.Make().String()
	if a.At.IsZero() {
		a.At = time.Now()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	maps.DeleteFunc(p.attached, func(k string, old PageAttach) bool { return p.streams[k] == nil && a.At.Sub(old.At) > attachKeep })
	p.attached[key] = a
	return a.AttachID, nil
}

// Open gives the attached page of the key. It reports false with no page or no stream.
func (p *PageLinks) Open(key string) (PageAttach, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	a, ok := p.attached[key]
	if !ok || p.streams[key] == nil {
		return PageAttach{}, false
	}
	return a, true
}

// Call runs one page action on the page of the key and waits for its result.
// The attach is zero when the key has none. Errors: ErrPageClosed,
// ErrPageTimeout, *artifacts.InvalidError, the context error.
func (p *PageLinks) Call(ctx context.Context, key, name string, input json.RawMessage) (PageAttach, core.ChatPageResultArgs, error) {
	id, result := "pcl_"+ulid.Make().String(), make(chan core.ChatPageResultArgs, 1)
	var out core.ChatPageResultArgs
	a, err := p.start(key, id, name, input, result)
	if err != nil {
		return a, out, err
	}
	wait := time.NewTimer(p.wait)
	defer wait.Stop()
	select {
	case out = <-result:
	case <-wait.C:
		err = ErrPageTimeout
	case <-ctx.Done():
		err = ctx.Err()
	}
	p.mu.Lock()
	delete(p.pending, id)
	p.mu.Unlock()
	return a, out, err
}

// Result gives the result of a page action to the call that waits for it. A
// result of an unknown or ended call does nothing. Errors: artifacts.ErrTooLarge.
func (p *PageLinks) Result(key string, in core.ChatPageResultArgs) error {
	if len(in.Output) > maxPageOutput {
		return fmt.Errorf("%w: the output is at most 16 KiB", artifacts.ErrTooLarge)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if c, ok := p.pending[in.CallID]; ok && c.key == key {
		delete(p.pending, in.CallID)
		c.result <- in // one send for each call, into a buffer of one
	}
	return nil
}

// start sends the page_action frame to the streams of the key.
func (p *PageLinks) start(key, id, name string, input json.RawMessage, result chan core.ChatPageResultArgs) (PageAttach, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	a, ok := p.attached[key]
	switch {
	case !ok || p.streams[key] == nil:
		return a, ErrPageClosed
	case !slices.ContainsFunc(a.Actions, func(x core.PageAction) bool { return x.Name == name }):
		return a, chatInvalid("name", "the page has no action %q", name)
	}
	p.pending[id] = pendingCall{key: key, result: result}
	f := core.ChatFrame{Type: "page_action", At: time.Now().UTC().Format(time.RFC3339),
		PageCall: &core.PageCall{CallID: id, AttachID: a.AttachID, Name: name, Input: input}}
	for ch := range p.streams[key] {
		select {
		case ch <- f:
		default: // a stream that reads nothing gives a timeout
		}
	}
	return a, nil
}
