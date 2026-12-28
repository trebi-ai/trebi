package mobile

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/store"
	"github.com/trebi-ai/trebi/internal/storetest"
	"github.com/trebi-ai/trebi/internal/waittest"
)

type fakeCloud struct {
	mu        sync.Mutex
	target    Target
	revoked   []string
	revokeErr error
	calls     []string
}

func (c *fakeCloud) PairTarget() Target {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.target
}

func (c *fakeCloud) MintClaim(_ context.Context, uses int, ttl time.Duration) (string, time.Time, error) {
	return "trcl_claim", time.Now().Add(ttl), nil
}

func (c *fakeCloud) RevokeClient(_ context.Context, id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, "revoke")
	c.revoked = append(c.revoked, id)
	return c.revokeErr
}

type fakeSessions struct {
	mu     sync.Mutex
	closed []string
	log    *[]string
}

func (f *fakeSessions) CloseClient(id, code string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = append(f.closed, id+":"+code)
	if f.log != nil {
		*f.log = append(*f.log, "close")
	}
}

func (f *fakeSessions) Connected(string) bool { return true }

func (f *fakeSessions) DirectError() error { return nil }

func (f *fakeSessions) DirectAddrs() []string { return nil }

// fakePeople knows a fixed set of names, with no regard for case.
type fakePeople struct{ known []string }

func (p fakePeople) PersonKnown(_ context.Context, name string) (bool, error) {
	for _, k := range p.known {
		if strings.EqualFold(k, name) {
			return true, nil
		}
	}
	return false, nil
}

func TestPairOfferLifecycle(t *testing.T) {
	svc, cloud, st := newTestService(t)
	ctx := context.Background()
	now := time.Now()
	svc.now = func() time.Time { return now }

	o, err := svc.Pair(ctx, PairInput{})
	if err != nil {
		t.Fatal(err)
	}
	if o.Uses != DefaultUses || o.ExpiresAt.Sub(now) > DefaultTTL+time.Second {
		t.Fatalf("defaults = %+v", o)
	}
	psk, ok := svc.OfferPSK(o.ID)
	if !ok || len(psk) != 32 {
		t.Fatal("offer psk missing")
	}

	// Limits.
	for _, in := range []PairInput{{TTL: 30 * time.Second}, {TTL: MaxTTL + time.Hour}, {Uses: MaxUses + 1}, {Uses: -1}} {
		if _, err := svc.Pair(ctx, in); !errors.Is(err, ErrValidation) {
			t.Errorf("pair %+v: err = %v, want validation", in, err)
		}
	}
	if _, err := svc.Pair(ctx, PairInput{TTL: MaxTTL, Uses: MaxUses}); err != nil {
		t.Fatalf("max offer: %v", err)
	}

	// Uses: a 2-use offer allows two redeems.
	two, err := svc.Pair(ctx, PairInput{Uses: 2, Name: "Lab tablet", Person: "Fritz"})
	if err != nil {
		t.Fatal(err)
	}
	c1, err := svc.Redeem(ctx, two.ID, enroll("cloud-1"), bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	if c1.Name != "Lab tablet" || c1.Scope != ScopeFull {
		t.Fatalf("client = %+v", c1)
	}
	if _, err := svc.Redeem(ctx, two.ID, enroll("cloud-2"), bytes.Repeat([]byte{2}, 32)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Redeem(ctx, two.ID, enroll("cloud-3"), bytes.Repeat([]byte{3}, 32)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("third redeem: %v", err)
	}
	if n := busCount(t, st, "mobile.paired"); n != 2 {
		t.Fatalf("mobile.paired = %d", n)
	}

	// Cancel.
	if err := svc.CancelOffer(o.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.OfferPSK(o.ID); ok {
		t.Fatal("cancelled offer still open")
	}
	if err := svc.CancelOffer(o.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cancel twice: %v", err)
	}

	// Expiry.
	short, err := svc.Pair(ctx, PairInput{TTL: MinTTL})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(MinTTL + time.Second)
	if _, ok := svc.OfferPSK(short.ID); ok {
		t.Fatal("expired offer still open")
	}

	// A restart (a new service) has no offers.
	live, err := svc.Pair(ctx, PairInput{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := New(st, cloud, nil).OfferPSK(live.ID); ok {
		t.Fatal("offer survived a restart")
	}

	// The 409 cases.
	for _, tc := range []struct {
		target Target
		want   error
	}{
		{Target{}, ErrNotLinked},
		{Target{Linked: true}, ErrRemoteAccess},
		{Target{Linked: true, RemoteAccess: true}, ErrMobileOff},
	} {
		cloud.mu.Lock()
		cloud.target = tc.target
		cloud.mu.Unlock()
		if _, err := svc.Pair(ctx, PairInput{}); !errors.Is(err, tc.want) {
			t.Errorf("pair with %+v: %v, want %v", tc.target, err, tc.want)
		}
	}
}

func TestRemoveOrder(t *testing.T) {
	svc, cloud, st := newTestService(t)
	ctx := context.Background()
	var order []string
	hub := &fakeSessions{log: &order}
	svc.WithSessions(hub)
	cloud.revokeErr = errors.New("cloud down")

	o, err := svc.Pair(ctx, PairInput{Person: "Fritz"})
	if err != nil {
		t.Fatal(err)
	}
	c, err := svc.Redeem(ctx, o.ID, enroll("cloud-1"), bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.Lookup(c.PublicKey); !ok {
		t.Fatal("lookup before remove")
	}
	if err := svc.Remove(ctx, c.ID); err != nil {
		t.Fatalf("remove with a cloud fault: %v", err)
	}
	order = append(order, cloud.calls...)
	if strings.Join(order, ",") != "close,revoke" {
		t.Fatalf("order = %v", order)
	}
	if hub.closed[0] != c.ID+":revoked" {
		t.Fatalf("closed = %v", hub.closed)
	}
	if cloud.revoked[0] != "cloud-1" {
		t.Fatalf("revoked = %v", cloud.revoked)
	}
	if _, err := svc.Get(ctx, c.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get after remove: %v", err)
	}
	if _, ok := svc.Lookup(c.PublicKey); ok {
		t.Fatal("lookup after remove")
	}
	if _, err := secrets.Get(pskSecret(c.ID)); err == nil {
		t.Fatal("psk secret not deleted")
	}
	if n := busCount(t, st, "mobile.removed"); n != 1 {
		t.Fatalf("mobile.removed = %d", n)
	}
	if err := svc.Remove(ctx, c.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("remove twice: %v", err)
	}

	// A cloud revoke removes locally with no cloud call.
	o, _ = svc.Pair(ctx, PairInput{Person: "Fritz"})
	c2, err := svc.Redeem(ctx, o.ID, enroll("cloud-2"), bytes.Repeat([]byte{8}, 32))
	if err != nil {
		t.Fatal(err)
	}
	svc.Revoked(ctx, "cloud-2")
	if _, err := svc.Get(ctx, c2.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal("revoked phone kept")
	}
	if len(cloud.revoked) != 1 {
		t.Fatalf("Revoked called the cloud: %v", cloud.revoked)
	}
}

func TestUpdateScope(t *testing.T) {
	svc, _, st := newTestService(t)
	ctx := context.Background()
	hub := &fakeSessions{}
	svc.WithSessions(hub)
	o, _ := svc.Pair(ctx, PairInput{Person: "Fritz"})
	c, err := svc.Redeem(ctx, o.ID, enroll("cloud-1"), bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	name := "Kitchen iPad"
	got, err := svc.Update(ctx, c.ID, UpdateInput{Name: &name})
	if err != nil || got.Name != name || len(hub.closed) != 0 {
		t.Fatalf("rename = %+v %v closed=%v", got, err, hub.closed)
	}
	read := ScopeRead
	got, err = svc.Update(ctx, c.ID, UpdateInput{Scope: &read})
	if err != nil || got.Scope != ScopeRead || len(hub.closed) != 1 {
		t.Fatalf("scope = %+v %v closed=%v", got, err, hub.closed)
	}
	bad := "admin"
	if _, err := svc.Update(ctx, c.ID, UpdateInput{Scope: &bad}); !errors.Is(err, ErrValidation) {
		t.Fatalf("bad scope: %v", err)
	}
	if n := busCount(t, st, "mobile.updated"); n != 2 {
		t.Fatalf("mobile.updated = %d", n)
	}
}

// TestPairPersonUnknown: the person of a link must be in a workspace. No
// person is allowed, because a link for another machine has none.
func TestPairPersonUnknown(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()
	for _, tc := range []struct {
		person string
		want   error
	}{
		{"", nil},
		{"Fritz", nil},
		{" fritz ", nil},
		{"Nobody", ErrPersonUnknown},
	} {
		o, err := svc.Pair(ctx, PairInput{Person: tc.person})
		if !errors.Is(err, tc.want) {
			t.Errorf("pair with %q: %v, want %v", tc.person, err, tc.want)
			continue
		}
		if err == nil && o.Person != strings.TrimSpace(tc.person) {
			t.Errorf("offer person = %q, want %q", o.Person, strings.TrimSpace(tc.person))
		}
	}
}

// TestRedeemPerson: a phone needs the person of its link and another machine
// needs none. A refused client keeps its use of the link.
func TestRedeemPerson(t *testing.T) {
	for _, tc := range []struct {
		name, person, platform string
		wantErr                error
		wantPerson             string
	}{
		{"ios with no person", "", PlatformIOS, ErrPersonRequired, ""},
		{"android with a person", "Fritz", PlatformAndroid, nil, "Fritz"},
		{"machine with no person", "", PlatformMachine, nil, ""},
		{"machine with a person", "Fritz", PlatformMachine, ErrValidation, ""},
		{"desktop with no person", "", PlatformDesktop, ErrPersonRequired, ""},
		{"desktop with a person", "Fritz", PlatformDesktop, nil, "Fritz"},
		{"platform that is not known", "Fritz", "watch", ErrValidation, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, _ := newTestService(t)
			ctx := context.Background()
			o, err := svc.Pair(ctx, PairInput{Person: tc.person})
			if err != nil {
				t.Fatal(err)
			}
			in := Enrollment{CloudClientID: "cloud-1", Name: "Pixel", Platform: tc.platform, PublicKey: bytes.Repeat([]byte{7}, 32)}
			c, err := svc.Redeem(ctx, o.ID, in, bytes.Repeat([]byte{9}, 32))
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("redeem: %v, want %v", err, tc.wantErr)
			}
			if err != nil {
				if _, ok := svc.OfferPSK(o.ID); !ok {
					t.Fatal("the refusal spent the one use of the link")
				}
				return
			}
			got, err := svc.Get(ctx, c.ID)
			if err != nil || c.Person != tc.wantPerson || got.Person != tc.wantPerson {
				t.Fatalf("person: client %q, stored %q (err %v), want %q", c.Person, got.Person, err, tc.wantPerson)
			}
		})
	}
}

// TestUpdatePerson: a phone gets a person that a workspace holds, a new
// person ends its sessions, and another machine refuses one.
func TestUpdatePerson(t *testing.T) {
	svc, _, st := newTestService(t)
	ctx := context.Background()
	hub := &fakeSessions{}
	svc.WithSessions(hub)
	pair := func(person, cloudID, platform string) Client {
		t.Helper()
		o, err := svc.Pair(ctx, PairInput{Person: person})
		if err != nil {
			t.Fatal(err)
		}
		c, err := svc.Redeem(ctx, o.ID, enrollAs(cloudID, platform), bytes.Repeat([]byte{7}, 32))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	phone := pair("Fritz", "c-phone-1", PlatformIOS)
	machine := pair("", "c-mac-2", PlatformMachine)

	emma := "Emma"
	got, err := svc.Update(ctx, phone.ID, UpdateInput{Person: &emma})
	if err != nil || got.Person != "Emma" {
		t.Fatalf("set: %+v %v", got, err)
	}
	looked, ok := svc.Lookup(phone.PublicKey)
	if !ok || looked.Person != "Emma" {
		t.Fatalf("lookup: %+v %v", looked, ok)
	}
	if len(hub.closed) != 1 || hub.closed[0] != phone.ID+":scope_changed" {
		t.Fatalf("a new person must end the sessions: %v", hub.closed)
	}
	if got, err = svc.Update(ctx, phone.ID, UpdateInput{Person: &emma}); err != nil || len(hub.closed) != 1 {
		t.Fatalf("the same person again: %+v %v closed=%v", got, err, hub.closed)
	}
	for _, tc := range []struct {
		name, id, person string
		want             error
	}{
		{"unknown person", phone.ID, "Nobody", ErrPersonUnknown},
		{"no person", phone.ID, "", ErrPersonRequired},
		{"a machine with a person", machine.ID, "Fritz", ErrValidation},
	} {
		if _, err := svc.Update(ctx, tc.id, UpdateInput{Person: &tc.person}); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
	}
	if got, err := svc.Get(ctx, phone.ID); err != nil || got.Person != "Emma" {
		t.Fatalf("a refused change moved the person: %+v %v", got, err)
	}
	none := ""
	if got, err := svc.Update(ctx, machine.ID, UpdateInput{Person: &none}); err != nil || got.Person != "" || len(hub.closed) != 1 {
		t.Fatalf("a machine with no person: %+v %v closed=%v", got, err, hub.closed)
	}
	if n := busCount(t, st, "mobile.updated"); n != 3 {
		t.Fatalf("mobile.updated = %d", n)
	}
}

// TestForPerson: the phones of a person, with no regard for case. Another
// machine is never in the list.
func TestForPerson(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()
	for _, c := range []struct{ person, cloudID, platform string }{
		{"Fritz", "c1", PlatformIOS},
		{"FRITZ", "c2", PlatformAndroid},
		{"Emma", "c3", PlatformIOS},
		{"", "c4", PlatformMachine},
		{"Fritz", "c5", PlatformDesktop},
	} {
		o, err := svc.Pair(ctx, PairInput{Person: c.person})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Redeem(ctx, o.ID, enrollAs(c.cloudID, c.platform), bytes.Repeat([]byte{7}, 32)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := svc.ForPerson(ctx, " fritz ")
	if err != nil {
		t.Fatal(err)
	}
	var clouds []string
	for _, c := range got {
		clouds = append(clouds, c.CloudClientID)
	}
	slices.Sort(clouds)
	if !slices.Equal(clouds, []string{"c1", "c2", "c5"}) {
		t.Fatalf("phones of Fritz: %v", clouds)
	}
	if got, err = svc.ForPerson(ctx, "Nobody"); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("phones of Nobody: %v %v", got, err)
	}
}

// TestPSKNeverServed: the JSON of phones and offers, and the bus rows,
// hold no psk and no key bytes.
func TestPSKNeverServed(t *testing.T) {
	svc, _, st := newTestService(t)
	ctx := context.Background()
	svc.WithSessions(&fakeSessions{})
	o, err := svc.Pair(ctx, PairInput{Person: "Fritz"})
	if err != nil {
		t.Fatal(err)
	}
	offerPSK, _ := svc.OfferPSK(o.ID)
	clientPSK := bytes.Repeat([]byte{0xA5}, 32)
	c, err := svc.Redeem(ctx, o.ID, enroll("cloud-9"), clientPSK)
	if err != nil {
		t.Fatal(err)
	}
	key, err := svc.StaticKey()
	if err != nil {
		t.Fatal(err)
	}
	list, _ := svc.List(ctx)
	one, _ := svc.Get(ctx, c.ID)
	looked, _ := svc.Lookup(c.PublicKey)
	o.Link = "" // the link is the one place the offer psk rides, on purpose
	var dump bytes.Buffer
	for _, v := range []any{list, one, looked, o} {
		raw, _ := json.Marshal(v)
		dump.Write(raw)
	}
	rows, err := st.DB().Query(`SELECT COALESCE(attrs_json, '') FROM event_log`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		dump.WriteString(s)
	}
	_ = rows.Close()
	text := dump.String()
	for name, secret := range map[string][]byte{"client psk": clientPSK, "offer psk": offerPSK, "static private": key.Private, "phone key": c.PublicKey} {
		for _, enc := range []string{base64.StdEncoding.EncodeToString(secret), base64.RawURLEncoding.EncodeToString(secret), hex.EncodeToString(secret)} {
			if strings.Contains(text, enc) {
				t.Errorf("%s leaked in served JSON", name)
			}
		}
	}
	// The static key persists as a 0600 secret and loads again.
	again, err := New(st, &fakeCloud{}, nil).StaticKey()
	if err != nil || !bytes.Equal(again.Public, key.Public) {
		t.Fatalf("static key reload: %v", err)
	}
	fi, err := os.Stat(filepath.Join(home.SecretsDir(), staticKeySecret))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("static key file: %v %v", fi, err)
	}
}

// TestParseLink reads the shared pairing link cases. A host case parses:
// the caller compares the host with its own cloud host.
func TestParseLink(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../relay/testdata/contract/pair-link.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Cases []struct {
			Name    string `json:"name"`
			Link    string `json:"link"`
			Release struct {
				OK       bool   `json:"ok"`
				Error    string `json:"error"`
				DeviceID string `json:"device_id"`
				Key      string `json:"daemon_key_hex"`
				PSK      string `json:"psk_hex"`
				Claim    string `json:"claim"`
				Offer    string `json:"offer_id"`
				Machine  string `json:"machine"`
			} `json:"release"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for _, c := range doc.Cases {
		p, err := ParseLink(c.Link)
		want := c.Release
		switch {
		case want.OK:
			if err != nil || p.DeviceID != want.DeviceID || hex.EncodeToString(p.DaemonKey) != want.Key ||
				hex.EncodeToString(p.PSK) != want.PSK || p.Claim != want.Claim || p.OfferID != want.Offer || p.Machine != want.Machine {
				t.Errorf("%s: %+v %v", c.Name, p, err)
			}
		case want.Error == "host_not_allowed":
			if err != nil || p.APIHost == "staging-api.trebi.ai" || p.APIHost == "api.trebi.ai" {
				t.Errorf("%s: host %q %v", c.Name, p.APIHost, err)
			}
		default:
			var le *LinkError
			if !errors.As(err, &le) || le.Code != want.Error {
				t.Errorf("%s: err = %v, want %s", c.Name, err, want.Error)
			}
		}
	}
}

// TestApproveMakesClientWithPerson: an approval makes one client with the
// person of the admin. A refused approval keeps the request.
func TestApproveMakesClientWithPerson(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()
	id, ch := request(ctx, t, svc, pairRequest(PlatformIOS, 7))
	for _, tc := range []struct {
		name string
		in   ApproveInput
		want error
	}{
		{"no person", ApproveInput{}, ErrPersonRequired},
		{"unknown person", ApproveInput{Person: "Nobody"}, ErrPersonUnknown},
		{"bad scope", ApproveInput{Person: "Fritz", Scope: "admin"}, ErrValidation},
		{"long name", ApproveInput{Person: "Fritz", Name: strings.Repeat("a", 65)}, ErrValidation},
	} {
		if _, err := svc.Approve(ctx, id, tc.in); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
	}
	c, err := svc.Approve(ctx, id, ApproveInput{Person: " Fritz "})
	if err != nil {
		t.Fatal(err)
	}
	if c.Person != "Fritz" || c.Scope != ScopeFull || c.Name != "Ana's laptop" || c.CloudClientID != "" || len(c.PSK) != 32 {
		t.Fatalf("client = %+v", c)
	}
	if d := <-ch; d.Denied || d.Client == nil || d.Client.ID != c.ID {
		t.Fatalf("decision = %+v", d)
	}
	got, ok := svc.Lookup(c.PublicKey)
	if !ok || got.ID != c.ID || got.Person != "Fritz" || got.CloudClientID != "" {
		t.Fatalf("lookup = %+v %v", got, ok)
	}
	if _, err := svc.Approve(ctx, id, ApproveInput{Person: "Fritz"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("approve twice: %v", err)
	}
	if err := svc.Deny(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deny after approve: %v", err)
	}
}

// TestApproveNeedsNoCloud: a machine with no link pairs each platform, and
// neither the approval nor the removal calls the cloud.
func TestApproveNeedsNoCloud(t *testing.T) {
	svc, cloud, _ := newTestService(t)
	cloud.target = Target{MobileOn: true}
	ctx := context.Background()
	for i, tc := range []struct{ platform, person string }{
		{PlatformIOS, "Fritz"}, {PlatformDesktop, "Emma"}, {PlatformMachine, ""},
	} {
		id, _ := request(ctx, t, svc, pairRequest(tc.platform, byte(i+1)))
		c, err := svc.Approve(ctx, id, ApproveInput{Person: tc.person, Scope: ScopeRead, Name: "Desk"})
		if err != nil || c.Platform != tc.platform || c.Scope != ScopeRead || c.Name != "Desk" {
			t.Fatalf("%s: %+v %v", tc.platform, c, err)
		}
		if err := svc.Remove(ctx, c.ID); err != nil {
			t.Fatal(err)
		}
	}
	if len(cloud.calls) != 0 {
		t.Fatalf("cloud calls = %v", cloud.calls)
	}
}

// TestRequestLimit: an unpaired device cannot fill the list, or the inbox of
// the admins with request after request.
func TestRequestLimit(t *testing.T) {
	svc, cloud, _ := newTestService(t)
	ctx := context.Background()
	now := time.Now()
	svc.now = func() time.Time { return now }
	var ids []string
	for i := range maxPendingPair {
		id, _ := request(ctx, t, svc, pairRequest(PlatformIOS, byte(i+1)))
		ids = append(ids, id)
	}
	if _, err := svc.Request(ctx, pairRequest(PlatformIOS, 9)); !errors.Is(err, ErrTooManyPending) {
		t.Fatalf("over the pending limit: %v", err)
	}
	for _, id := range ids {
		if err := svc.Deny(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	for range maxPairPerSpan - maxPendingPair {
		id, _ := request(ctx, t, svc, pairRequest(PlatformIOS, 9))
		if err := svc.Deny(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.Request(ctx, pairRequest(PlatformIOS, 9)); !errors.Is(err, ErrTooManyPending) {
		t.Fatalf("over the rate limit: %v", err)
	}
	now = now.Add(pairSpan)
	request(ctx, t, svc, pairRequest(PlatformIOS, 9))
	if _, err := svc.Request(ctx, pairRequest("watch", 9)); !errors.Is(err, ErrValidation) {
		t.Fatalf("bad platform: %v", err)
	}
	cloud.target = Target{}
	if _, err := svc.Request(ctx, pairRequest(PlatformIOS, 9)); !errors.Is(err, ErrMobileOff) {
		t.Fatalf("mobile off: %v", err)
	}
}

// TestPairPendingEvent: each change of the list is on the bus. A request that
// is denied, expired, or left leaves no client.
func TestPairPendingEvent(t *testing.T) {
	svc, _, st := newTestService(t)
	ctx := context.Background()
	now := time.Now()
	svc.now = func() time.Time { return now }

	r := pairRequest(PlatformIOS, 1)
	r.Name = "  \x1b\u202e" + strings.Repeat("é", 40) + "\n"
	denied, ch := request(ctx, t, svc, r)
	list, _ := svc.Pending(ctx)
	if list[0].Name != strings.Repeat("é", 32) || list[0].Words[0] != "ocean" || list[0].ExpiresAt.Sub(list[0].CreatedAt) != PairTTL {
		t.Fatalf("pending = %+v", list[0])
	}
	if err := svc.Deny(ctx, denied); err != nil {
		t.Fatal(err)
	}
	if d := <-ch; !d.Denied || d.Client != nil {
		t.Fatalf("decision = %+v", d)
	}

	gone, leave := context.WithCancel(ctx)
	left, _ := request(gone, t, svc, pairRequest(PlatformIOS, 2))
	leave()
	if _, err := svc.Approve(ctx, left, ApproveInput{Person: "Fritz"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("approve after the device left: %v", err)
	}
	waittest.Until(t, "the closed event", func() bool { return busCount(t, st, TopicPairPending) == 4 })

	old, _ := request(ctx, t, svc, pairRequest(PlatformIOS, 3))
	now = now.Add(PairTTL)
	if _, err := svc.Approve(ctx, old, ApproveInput{Person: "Fritz"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("approve after the time: %v", err)
	}
	if list, _ = svc.Pending(ctx); len(list) != 0 {
		t.Fatalf("pending = %+v", list)
	}
	if clients, err := svc.List(ctx); err != nil || len(clients) != 0 {
		t.Fatalf("clients = %+v %v", clients, err)
	}
}

func newTestService(t *testing.T) (*Service, *fakeCloud, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cloud := &fakeCloud{target: Target{APIHost: "api.trebi.ai", DeviceID: "dev-1", Machine: "Fritz Mac", Linked: true, RemoteAccess: true, MobileOn: true}}
	return New(st, cloud, &fakePeople{known: []string{"Fritz", "Emma"}}), cloud, st
}

func busCount(t *testing.T, st *store.Store, topic string) int {
	t.Helper()
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM event_log WHERE topic = ?`, topic).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func enroll(cloudID string) Enrollment {
	return enrollAs(cloudID, PlatformIOS)
}

// enrollAs is enroll for another platform.
func enrollAs(cloudID, platform string) Enrollment {
	pub := bytes.Repeat([]byte{cloudID[len(cloudID)-1]}, 32)
	return Enrollment{CloudClientID: cloudID, Name: "Fritz's iPad", Platform: platform, PublicKey: pub}
}

func pairRequest(platform string, key byte) PairRequest {
	return PairRequest{Name: "Ana's laptop", Platform: platform, Via: ViaLocal,
		PublicKey: bytes.Repeat([]byte{key}, 32), Words: [3]string{"ocean", "lamp", "tiger"}}
}

// request adds one pending request and gives its id and its channel.
func request(ctx context.Context, t *testing.T, svc *Service, r PairRequest) (string, <-chan Decision) {
	t.Helper()
	ch, err := svc.Request(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	list, err := svc.Pending(ctx)
	if err != nil || len(list) == 0 {
		t.Fatalf("pending = %v %v", list, err)
	}
	return list[len(list)-1].ID, ch
}

// TestMobileLogBound: the two files of a log stay below their limit, and a
// read goes on into the old file.
func TestMobileLogBound(t *testing.T) {
	dir := t.TempDir()
	home.SetBase(dir)
	t.Setenv("TREBI_HOME", dir)
	t.Cleanup(func() { home.SetBase("") })
	st, err := storetest.OpenPath(filepath.Join(dir, "trebi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.DB().Exec(`INSERT INTO mobile_clients (id, cloud_client_id, name, platform, public_key, scope, person, created_at)
		VALUES ('ph1', 'cl1', 'iPad', 'ios', x'01', 'full', 'Fritz', '2026-12-24T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	svc := New(st, &fakeCloud{}, fakePeople{})
	path := home.PhoneLogPath("ph1")
	at := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	n := 0
	add := func() {
		t.Helper()
		n++
		text := fmt.Sprintf("%d %s", n, strings.Repeat("x", 1900))
		if err := svc.AppendLog(t.Context(), "ph1", []LogEntry{{At: at, Kind: "app", Text: text}}); err != nil {
			t.Fatal(err)
		}
	}
	numbers := func(lines int) []int {
		t.Helper()
		got, err := svc.Log(t.Context(), "ph1", lines)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]int, len(got))
		for i, e := range got {
			num, _, _ := strings.Cut(e.Text, " ")
			out[i], _ = strconv.Atoi(num) //nolint:errcheck // a wrong text gives 0, and the compare fails
		}
		return out
	}
	// Until the second rotation, so that the oldest file went away.
	var turns int
	var before int64
	for turns < 2 {
		add()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() < before {
			turns++
		}
		before = info.Size()
	}
	for _, p := range []string{path, path + ".1"} {
		if info, err := os.Stat(p); err != nil || info.Size() > logFileCap {
			t.Fatalf("%s: %v %v", p, info, err)
		}
	}
	// The new file has one line: the other two come from the old file.
	if got := numbers(3); !slices.Equal(got, []int{n - 2, n - 1, n}) {
		t.Fatalf("last lines = %v, newest %d", got, n)
	}
}
