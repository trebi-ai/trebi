package relay

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/flynn/noise"
	"github.com/miekg/dns"
)

// discoveryVector is discovery.v1.json: the service, the TXT keys, and one
// machine.
type discoveryVector struct {
	Service string           `json:"service_type"`
	Domain  string           `json:"domain"`
	Note    string           `json:"note"`
	Keys    []string         `json:"txt_keys"`
	Vector  discoveryMachine `json:"vector"`
}

// discoveryMachine is the responder static key of handshake.v1.json, the
// SHA-256 of the key, its first 16 hex digits, and the TXT record.
type discoveryMachine struct {
	DaemonKey string   `json:"daemon_key_hex"`
	SHA256    string   `json:"key_sha256_hex"`
	ID        string   `json:"id"`
	TXT       []string `json:"txt"`
}

// TestAdvertiseTXT pins discovery.v1.json. The TXT of the vector has the
// keys v, id, and p; id is the first 16 hex digits of the key hash. The
// exact TXT proves that no user name and no host name is in it.
func TestAdvertiseTXT(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join(contractDir, "handshake.v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var hs struct {
		ResponderStaticPublic string `json:"responder_static_public_hex"`
	}
	if err := json.Unmarshal(raw, &hs); err != nil {
		t.Fatal(err)
	}
	pub, err := hex.DecodeString(hs.ResponderStaticPublic)
	if err != nil || len(pub) != 32 {
		t.Fatalf("responder static key = %q", hs.ResponderStaticPublic)
	}
	h := NewHub(noise.DHKey{Public: pub}, nil, nil, nil, nil, nil, nil, "")
	sum := sha256.Sum256(pub)
	addrs := []netip.Addr{netip.MustParseAddr("192.168.1.10")}
	svc, err := (AdvertiseOptions{KeyHash: h.KeyHash()}).service(addrs)
	if err != nil {
		t.Fatal(err)
	}
	v := discoveryVector{
		Service: svc.Service, Domain: svc.Domain, Keys: []string{"v", "id", "p"},
		Note:   "mDNS (RFC 6762); the daemon answers PTR, SRV, TXT, A, and AAAA for <instance>.<service_type>.<domain>; txt_keys are the keys of the TXT record in this order; the vector uses the responder static key of handshake.v1.json: id is the first 16 hex digits of key_sha256_hex, the SHA-256 of the 32 key bytes; txt is the record at the default port",
		Vector: discoveryMachine{DaemonKey: hs.ResponderStaticPublic, SHA256: hex.EncodeToString(sum[:]), ID: h.KeyHash(), TXT: svc.TXT},
	}
	writeOrCheck(t, "discovery.v1.json", v)

	id := v.Vector.ID
	if want := v.Vector.SHA256[:16]; len(id) != 16 || id != want {
		t.Fatalf("id = %q, want the first 16 digits of %q", id, v.Vector.SHA256)
	}
	if want := []string{"v=1", "id=" + id, "p=7434"}; !slices.Equal(svc.TXT, want) {
		t.Fatalf("txt = %v, want %v", svc.TXT, want)
	}
	if svc.Instance != "Trebi-"+id || svc.HostName != "trebi-"+id+".local." {
		t.Fatalf("instance = %q, host = %q", svc.Instance, svc.HostName)
	}
	svc, err = (AdvertiseOptions{Port: 8123, KeyHash: id}).service(addrs)
	if err != nil || !slices.Equal(svc.TXT, []string{"v=1", "id=" + id, "p=8123"}) {
		t.Fatalf("txt at port 8123 = %v, %v", svc.TXT, err)
	}
}

// TestDiscoveryReply pins the target of an answer: the group for the mDNS
// port, else the sender.
func TestDiscoveryReply(t *testing.T) {
	t.Parallel()
	svc, err := (AdvertiseOptions{KeyHash: "0123456789abcdef"}).service([]netip.Addr{netip.MustParseAddr("192.168.1.10")})
	if err != nil {
		t.Fatal(err)
	}
	r := &responder{group: groupV4, zone: svc}
	own := &net.UDPAddr{IP: net.IPv4(192, 168, 1, 20), Port: mdnsPort}
	other := &net.UDPAddr{IP: own.IP, Port: 50000}
	for _, tc := range []struct {
		name     string
		question string
		from     *net.UDPAddr
		response bool
		to       *net.UDPAddr
		id       uint16
	}{
		{name: "mdns port", question: "_trebi._tcp.local.", from: own, to: groupV4},
		{name: "other port", question: "_trebi._tcp.local.", from: other, to: other, id: 7},
		{name: "unknown name", question: "_other._tcp.local.", from: own},
		{name: "a response", question: "_trebi._tcp.local.", from: own, response: true},
	} {
		query := new(dns.Msg).SetQuestion(tc.question, dns.TypePTR)
		query.Id, query.Response = 7, tc.response
		resp, to := r.reply(query, tc.from)
		if to != tc.to || (resp == nil) != (tc.to == nil) {
			t.Fatalf("%s: target = %v, want %v", tc.name, to, tc.to)
		}
		if resp != nil && (resp.Id != tc.id || len(resp.Answer) == 0) {
			t.Fatalf("%s: id = %d, answers = %d", tc.name, resp.Id, len(resp.Answer))
		}
	}
}
