package relay

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/flynn/noise"
	"github.com/trebi-ai/trebi/internal/mobile"
	"golang.org/x/crypto/blake2s"
)

// Pairing on the direct path (CONTRACT.md "Pairing on the same network").
const (
	// PairProtocol is the prologue of the pairing handshake.
	PairProtocol = "trebi-pair/2"
	PairV        = 2
	pairNonceLen = 32

	codePairDenied  = "pair_denied"
	codePairExpired = "pair_expired"
	codePairRefused = "pair_refused"
)

// PairCommit is the message 2 payload: the hash of the daemon nonce.
type PairCommit struct {
	V      int    `json:"v"`
	Commit string `json:"commit"`
}

// PairHello is the message 3 payload from the phone.
type PairHello struct {
	V          int    `json:"v"`
	Name       string `json:"name"`
	Platform   string `json:"platform"`
	AppVersion string `json:"app_version"`
	// Nonce is fresh random, so that nobody can tell the words in advance.
	Nonce string `json:"nonce"`
}

func (p PairHello) valid() bool {
	n, err := base64.StdEncoding.DecodeString(p.Nonce)
	return p.V == PairV && err == nil && len(n) == pairNonceLen
}

// PairWait is the "pair_wait" record. It opens the commit of message 2.
type PairWait struct {
	Type  string `json:"type"`
	Nonce string `json:"nonce"`
}

// PairCredentials is the "credentials" record that follows "pair_ok".
type PairCredentials struct {
	Type      string `json:"type"`
	ClientID  string `json:"client_id"`
	PSK       string `json:"psk"`
	Machine   string `json:"machine"`
	Scope     string `json:"scope"`
	Person    string `json:"person"`
	DaemonKey string `json:"daemon_key"`
	DeviceID  string `json:"device_id"`
	API       string `json:"api"`
}

//go:embed testdata/contract/sas-words.v1.json
var sasWordsJSON []byte

var sasList = sync.OnceValue(func() []string { //nolint:gochecknoglobals // embedded list, read once
	var doc struct {
		Words []string `json:"words"`
	}
	if err := json.Unmarshal(sasWordsJSON, &doc); err != nil || len(doc.Words) != 2048 {
		panic("relay: bad sas-words.v1.json") // embedded at build time
	}
	return doc.Words
})

// SASWords gives the three words that the phone and the machine both show.
func SASWords(handshakeHash []byte) [3]string {
	sum := blake2s.Sum256(append(bytes.Clone(handshakeHash), "trebi-sas"...))
	v := binary.BigEndian.Uint64(sum[:8]) >> 31 // 33 bits
	words := sasList()
	return [3]string{words[v>>22], words[v>>11&0x7ff], words[v&0x7ff]}
}

// PairConfig builds the Noise state of a pairing. A nil ephemeral makes a
// random key; the contract vectors pin it.
func PairConfig(initiator bool, static noise.DHKey, ephemeral *noise.DHKey) noise.Config {
	cfg := noise.Config{
		CipherSuite:   CipherSuite,
		Pattern:       noise.HandshakeXX,
		Initiator:     initiator,
		Prologue:      []byte(PairProtocol),
		StaticKeypair: static,
	}
	if ephemeral != nil {
		cfg.Random = bytes.NewReader(ephemeral.Private)
	}
	return cfg
}

// servePair runs one pairing: the handshake, then the wait for an admin. The
// caller set the read deadline of the handshake.
func (d *Direct) servePair(ctx context.Context, s *session, conn net.Conn) error {
	r, nonce, send, err := d.hub.pairHandshake(s, conn)
	if err != nil {
		return err
	}
	s.afterHandshake() // the pending limit now bounds this connection
	_ = conn.SetReadDeadline(time.Time{})
	s.mu.Lock()
	s.sendCS = send
	s.mu.Unlock()
	wait := PairWait{Type: "pair_wait", Nonce: base64.StdEncoding.EncodeToString(nonce)}
	if err := s.seal(func(cs *noise.CipherState) ([]byte, error) { return SealControl(cs, wait) }); err != nil {
		return err
	}
	return d.awaitPair(ctx, s, conn, r)
}

// pairHandshake runs the three messages. It gives the request of the phone,
// the nonce that message 2 committed to, and the send cipher.
func (h *Hub) pairHandshake(s *session, conn net.Conn) (mobile.PairRequest, []byte, *noise.CipherState, error) {
	fail := func(err error) (mobile.PairRequest, []byte, *noise.CipherState, error) {
		return mobile.PairRequest{}, nil, nil, err
	}
	var version [1]byte
	if _, err := io.ReadFull(conn, version[:]); err != nil || version[0] != PairV {
		return fail(fmt.Errorf("%w: pairing version", errRefused))
	}
	hs, err := noise.NewHandshakeState(PairConfig(false, h.key, h.ephemeral))
	if err != nil {
		return fail(err)
	}
	msg1, err := ReadFrame(conn)
	if err != nil {
		return fail(err)
	}
	if _, _, _, err := hs.ReadMessage(nil, msg1); err != nil {
		return fail(fmt.Errorf("%w: message 1: %v", errRefused, err))
	}
	nonce := make([]byte, pairNonceLen)
	if _, err := rand.Read(nonce); err != nil {
		return fail(err)
	}
	commit := blake2s.Sum256(nonce)
	payload, err := json.Marshal(PairCommit{V: PairV, Commit: base64.StdEncoding.EncodeToString(commit[:])})
	if err != nil {
		return fail(err)
	}
	msg2, _, _, err := hs.WriteMessage(nil, payload)
	if err != nil {
		return fail(err)
	}
	if err := s.wire.Send(msg2); err != nil {
		return fail(err)
	}
	msg3, err := ReadFrame(conn)
	if err != nil {
		return fail(err)
	}
	raw, _, send, err := hs.ReadMessage(nil, msg3)
	if err != nil {
		return fail(fmt.Errorf("%w: message 3: %v", errRefused, err))
	}
	var hello PairHello
	if err := json.Unmarshal(raw, &hello); err != nil || !hello.valid() {
		return fail(fmt.Errorf("%w: bad hello", errRefused))
	}
	return mobile.PairRequest{
		SessionID: s.sid, Name: hello.Name, Platform: hello.Platform, AppVersion: hello.AppVersion,
		PublicKey: hs.PeerStatic(), Words: SASWords(append(hs.ChannelBinding(), nonce...)), Via: mobile.ViaLocal,
	}, nonce, send, nil
}

// awaitPair asks the admins and sends the answer to the phone. The request
// ends with the wait time or with the connection.
func (d *Direct) awaitPair(ctx context.Context, s *session, conn net.Conn, r mobile.PairRequest) error {
	h := d.hub
	ctx, cancel := context.WithTimeout(ctx, h.pairWait)
	defer cancel()
	answer, err := h.pairer.Request(ctx, r)
	if err != nil {
		s.end("", codePairRefused)
		return err
	}
	go func() { // stop: s.end closes the connection
		_, _ = conn.Read(make([]byte, 1)) // the phone sends nothing more: a byte or a close ends the request
		cancel()
	}()
	var dec mobile.Decision
	select {
	case dec = <-answer:
	case <-ctx.Done():
		select {
		case dec = <-answer:
		default:
		}
		if dec.Client == nil && !dec.Denied {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				s.end("", codePairExpired)
			}
			return nil
		}
	}
	if dec.Client == nil {
		s.end("", codePairDenied)
		return nil
	}
	if err := h.sendCredentials(s, dec.Client); err != nil {
		// The phone did not get its key, so the client is of no use.
		return errors.Join(err, h.pairer.Remove(context.WithoutCancel(ctx), dec.Client.ID))
	}
	return nil
}

func (h *Hub) sendCredentials(s *session, c *mobile.Client) error {
	host, _ := os.Hostname() // an empty name is fine
	for _, rec := range []any{
		Control{Type: "pair_ok"},
		PairCredentials{
			Type: "credentials", ClientID: c.ID, PSK: base64.StdEncoding.EncodeToString(c.PSK),
			Machine: cmp.Or(h.cloud.DeviceName(), strings.TrimSuffix(host, ".local")), Scope: c.Scope, Person: c.Person,
			DaemonKey: base64.StdEncoding.EncodeToString(h.key.Public), DeviceID: h.cloud.DeviceID(), API: h.cloud.APIURL(),
		},
	} {
		if err := s.seal(func(cs *noise.CipherState) ([]byte, error) { return SealControl(cs, rec) }); err != nil {
			return err
		}
	}
	return nil
}
