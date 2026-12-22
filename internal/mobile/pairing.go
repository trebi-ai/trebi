package mobile

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/oklog/ulid/v2"
	"github.com/trebi-ai/trebi/internal/store"
)

// Limits of the pairing on the same network. Each request comes from a device
// that is not paired, and each one reaches the admins.
const (
	// PairTTL is how long a request waits for an admin.
	PairTTL        = 5 * time.Minute
	maxPendingPair = 3
	maxPairPerSpan = 10
	pairSpan       = 10 * time.Minute
	maxPairName    = 64
)

// ViaLocal is a request from the same network.
const ViaLocal = "local"

// TopicPairPending tells that the list of pending requests changed.
const TopicPairPending = "mobile.pair.pending"

// ErrTooManyPending is a request over the limits.
var ErrTooManyPending = errors.New("mobile: too many pairing requests")

// PairRequest is what an unpaired device sends on the direct path.
type PairRequest struct {
	SessionID, Name, Platform, AppVersion string
	PublicKey                             []byte
	Words                                 [3]string
	Via                                   string
}

// PendingPair is a request that waits for an admin.
type PendingPair struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Platform  string    `json:"platform"`
	Via       string    `json:"via"`
	Words     []string  `json:"words"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Decision is the answer of an admin.
type Decision struct {
	Client *Client
	Denied bool
}

// ApproveInput is what the admin chooses. An empty scope is full, and an
// empty name keeps the name of the device.
type ApproveInput struct {
	Person, Scope, Name string
}

type pendingPair struct {
	PendingPair
	publicKey []byte
	// alive is the error of the request context: non-nil when the device left.
	alive   func() error
	done    chan Decision
	claimed bool // an approval is in progress
}

// Request keeps a pairing request in memory until an admin decides, or ctx
// ends. The channel gets the decision.
func (s *Service) Request(ctx context.Context, r PairRequest) (<-chan Decision, error) {
	if !s.cloud.PairTarget().MobileOn {
		return nil, ErrMobileOff
	}
	if err := checkPlatform(r.Platform); err != nil {
		return nil, err
	}
	now := s.now()
	p := &pendingPair{
		PendingPair: PendingPair{ID: ulid.Make().String(), Name: cleanName(r.Name), Platform: r.Platform, Via: r.Via,
			Words: r.Words[:], CreatedAt: now.UTC(), ExpiresAt: now.Add(PairTTL).UTC()},
		publicKey: r.PublicKey, alive: ctx.Err, done: make(chan Decision, 1),
	}
	s.mu.Lock()
	s.asked = slices.DeleteFunc(s.asked, func(t time.Time) bool { return now.Sub(t) >= pairSpan })
	if len(s.pending) >= maxPendingPair || len(s.asked) >= maxPairPerSpan {
		s.mu.Unlock()
		return nil, ErrTooManyPending
	}
	s.asked = append(s.asked, now)
	s.pending[p.ID] = p
	s.mu.Unlock()
	s.publishPair(ctx, p.ID, "added")
	context.AfterFunc(ctx, func() { s.abandon(context.WithoutCancel(ctx), p.ID) })
	return p.done, nil
}

// Pending lists the requests that wait, oldest first.
func (s *Service) Pending(context.Context) ([]PendingPair, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []PendingPair{}
	for _, p := range s.pending {
		if !p.claimed && p.alive() == nil && s.now().Before(p.ExpiresAt) {
			out = append(out, p.PendingPair)
		}
	}
	slices.SortFunc(out, func(a, b PendingPair) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

// Approve makes the client of a pending request. It needs no cloud link.
func (s *Service) Approve(ctx context.Context, id string, in ApproveInput) (Client, error) {
	s.mu.Lock()
	p, err := s.openLocked(id)
	s.mu.Unlock()
	if err != nil {
		return Client{}, err
	}
	c, err := s.approved(ctx, p.PendingPair, in)
	if err != nil {
		return Client{}, err
	}
	psk := make([]byte, 32)
	if _, err := rand.Read(psk); err != nil {
		return Client{}, err
	}
	s.mu.Lock()
	p, err = s.openLocked(id)
	if err == nil {
		p.claimed = true // one approval only
	}
	s.mu.Unlock()
	if err != nil {
		return Client{}, err
	}
	c.ID, c.PublicKey, c.PSK = ulid.Make().String(), p.publicKey, psk
	if err := s.insertClient(ctx, c, ""); err != nil {
		s.mu.Lock()
		p.claimed = false
		s.mu.Unlock()
		if p.alive() != nil {
			s.abandon(ctx, id)
		}
		return Client{}, err
	}
	s.mu.Lock()
	delete(s.pending, id)
	left := p.alive() != nil
	if !left {
		p.done <- Decision{Client: &c}
	}
	s.mu.Unlock()
	s.publishPair(ctx, id, "approved")
	if left { // no device holds the key of this client
		if err := s.Remove(ctx, c.ID); err != nil {
			return Client{}, err
		}
		return Client{}, ErrNotFound
	}
	return c, nil
}

// Deny ends a pending request.
func (s *Service) Deny(ctx context.Context, id string) error {
	s.mu.Lock()
	p, err := s.openLocked(id)
	if err == nil {
		delete(s.pending, id)
		p.done <- Decision{Denied: true}
	}
	s.mu.Unlock()
	if err != nil {
		return err
	}
	s.publishPair(ctx, id, "denied")
	return nil
}

// approved is the client that the choices of the admin give for p.
func (s *Service) approved(ctx context.Context, p PendingPair, in ApproveInput) (Client, error) {
	c := Client{Name: cmp.Or(strings.TrimSpace(in.Name), p.Name), Platform: p.Platform, Scope: cmp.Or(in.Scope, ScopeFull),
		Person: strings.TrimSpace(in.Person), CreatedAt: s.now().UTC().Truncate(time.Second)}
	if c.Scope != ScopeFull && c.Scope != ScopeRead {
		return Client{}, fmt.Errorf("%w: scope must be full or read", ErrValidation)
	}
	if len(c.Name) > maxPairName {
		return Client{}, fmt.Errorf("%w: name must be 1 to 64 characters", ErrValidation)
	}
	if err := personRule(c.Platform, c.Person); err != nil {
		return Client{}, err
	}
	if c.Person != "" {
		if err := s.knownPerson(ctx, c.Person); err != nil {
			return Client{}, err
		}
	}
	return c, nil
}

func (s *Service) openLocked(id string) (*pendingPair, error) {
	p, ok := s.pending[id]
	if !ok || p.claimed || p.alive() != nil || !s.now().Before(p.ExpiresAt) {
		return nil, ErrNotFound
	}
	return p, nil
}

// abandon drops a request whose device left or whose time ended.
func (s *Service) abandon(ctx context.Context, id string) {
	s.mu.Lock()
	p, ok := s.pending[id]
	ok = ok && !p.claimed
	if ok {
		delete(s.pending, id)
	}
	s.mu.Unlock()
	if ok {
		s.publishPair(ctx, id, "closed")
	}
}

func (s *Service) publishPair(ctx context.Context, id, action string) {
	if _, err := s.st.Append(context.WithoutCancel(ctx), store.BusEvent{Topic: TopicPairPending, Entity: "mobile_pairing", EntityID: id, Action: action}); err != nil {
		s.log.Warn("bus append", "topic", TopicPairPending, "err", err)
	}
}

// cleanName keeps the printable part of a name that an unpaired device sent.
func cleanName(name string) string {
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, name))
	if len(name) > maxPairName {
		name = strings.TrimSpace(strings.ToValidUTF8(name[:maxPairName], ""))
	}
	return cmp.Or(name, "Phone")
}
