package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/procgroup"
)

// Tailnet is the private network of Tailscale on this machine. It runs the
// program of Tailscale. Two rules of the node put the app address on that
// network: the node proxies https://<node>/apps/ to the app address, with
// tailnetMark in the path, and https://<node>/_t/ to the page library, which
// the pages of React load.
type Tailnet struct {
	search string // a PATH value: Trebi looks for the program in each folder

	mu   sync.Mutex
	mode string // the mode of the last Serve or Off
	err  error  // its error; nil when the mode applied
	// last is the last answer of the node for one app address, with its time. Recent
	// gives it at once while it is young, and gives an older one too while one
	// refresh runs in the background. Serve and Off drop it.
	last       *nodeAnswer
	refreshing bool // a refresh of the node runs
	// node is the last name that the node gave. A change of the mode and a failed read keep it.
	node string
}

// nodeAnswer is what the node said: is the rule of the app address on it, and
// what is its name.
type nodeAnswer struct {
	addr string
	on   bool
	name string
	at   time.Time
}

// url is the address of the apps on the private network. It is empty when the
// node did not say its name.
func (a *nodeAnswer) url() string {
	if a.name == "" {
		return ""
	}
	return "https://" + a.name + tailnetMount + "/"
}

// nodeTTL is the time during which an answer of the node is young. A read of
// the node takes seconds, so the views of the apps do not ask it at each call.
const nodeTTL = 10 * time.Second

// TailnetStatus is the state of the private network for the app address.
type TailnetStatus struct {
	// Mode is the mode of the last apply: off or tailnet. It is empty before
	// the first apply.
	Mode string `json:"mode"`
	// On is true when the rule of the node points at the app address.
	On bool `json:"on"`
	// URL is https://<node>/apps/. It is empty when the name of the node is
	// unknown.
	URL string `json:"url,omitempty"`
	// Error is the error of the last apply. In the mode tailnet, it is also
	// the error of a read of the node.
	Error string `json:"error,omitempty"`
}

const (
	// tailnetMark starts the path of a request that the rule sends to the
	// app address. The path after it is the path under /apps/.
	tailnetMark = "/_tailnet/apps/"
	// tailnetMount is the path of the rule of the app address on the node.
	tailnetMount = "/apps"
	// libraryMount is the path of the rule of the page library on the node.
	libraryMount = "/_t"
	// httpsKey ends the key of each web map of the status that serves HTTPS.
	httpsKey = ":443"
	// tailnetTimeout limits one call of the program. A command can wait for
	// a person.
	tailnetTimeout = 10 * time.Second
	// tailnetOutput is the most output of one call that a caller keeps. The
	// status of a node lists each peer.
	tailnetOutput = 4 << 20
)

// ErrNoTailscale: this machine has no program of Tailscale.
var ErrNoTailscale = errors.New("tailscale is not on this machine")

// NewTailnet makes the wrapper of the program of Tailscale. search is a PATH
// value: the first folder that holds the program wins.
func NewTailnet(search string) *Tailnet {
	return &Tailnet{search: search}
}

// Off takes the app address at listenAddr off the private network: it removes
// the rules of the node that point at that address. A rule that points at
// another app address stays. It reads the rules first, so a node with no such
// rule gets no command. With no program on this machine, no rule is on the
// network.
func (t *Tailnet) Off(ctx context.Context, listenAddr string) error {
	err := t.off(ctx, listenAddr)
	t.record(config.AppsNetworkOff, err)
	return err
}

// Serve puts the address listenAddr on the private network: the node proxies
// https://<node>/apps/ to http://<listenAddr>/_tailnet/apps, the address with
// the mark, and https://<node>/_t/ to http://<listenAddr>/_t. The rules
// change no other rule of the node, and they stay after a stop of Trebi.
// Errors: ErrNoTailscale, the output of the program on a non-zero exit, and
// a rule that is not on the node after the commands.
func (t *Tailnet) Serve(ctx context.Context, listenAddr string) error {
	err := t.serve(ctx, listenAddr)
	t.record(config.AppsNetworkTailnet, err)
	return err
}

// Status is the state of the private network for the app address at
// listenAddr, as the node says it now. On is true when the rule of the node
// points at that address. Each call reads the node.
func (t *Tailnet) Status(ctx context.Context, listenAddr string) TailnetStatus {
	return t.read(ctx, listenAddr, false)
}

// Recent is the state of the private network for the app address at listenAddr,
// as the node last said it. The first call reads the node and waits for it. A
// later call gets the last answer at once, also when it is older than nodeTTL,
// and starts one refresh in the background when it is: a page that lists the
// apps does not wait for the node at each call.
func (t *Tailnet) Recent(ctx context.Context, listenAddr string) TailnetStatus {
	t.mu.Lock()
	st := TailnetStatus{Mode: t.mode}
	if t.err != nil {
		st.Error = t.err.Error()
	}
	last := t.last
	t.mu.Unlock()
	if last == nil || last.addr != listenAddr {
		return t.read(ctx, listenAddr, true)
	}
	// The rule is on: the mode holds.
	if st.Mode == config.AppsNetworkTailnet && last.on {
		st.Error = ""
	}
	st.On, st.URL = last.on, last.url()
	if time.Since(last.at) >= nodeTTL {
		t.refresh(ctx, listenAddr)
	}
	return st
}

// Host is the DNS name of this node on its tailnet, as the node last said it
// for the app address at listenAddr. The first call reads the node and waits
// for it. It is empty when the node does not say its name, or when this
// machine has no program of Tailscale.
func (t *Tailnet) Host(ctx context.Context, listenAddr string) string {
	// A refresh must outlive the request that asks for the name.
	st := t.Recent(context.WithoutCancel(ctx), listenAddr)
	name, _ := strings.CutPrefix(st.URL, "https://")
	return strings.TrimSuffix(name, tailnetMount+"/")
}

// Node is the last known DNS name of this node, with no wait. It is empty
// before the first answer. An answer that is absent or older than nodeTTL
// starts a refresh in the background.
func (t *Tailnet) Node(ctx context.Context, listenAddr string) string {
	t.mu.Lock()
	node, old := t.node, t.last == nil || time.Since(t.last.at) >= nodeTTL
	t.mu.Unlock()
	if old {
		t.refresh(context.WithoutCancel(ctx), listenAddr)
	}
	return node
}

// Warm reads the node in the background when no answer of it is here, so that
// the first reader of Recent does not wait for the node.
func (t *Tailnet) Warm(ctx context.Context, listenAddr string) {
	t.mu.Lock()
	none := t.last == nil
	t.mu.Unlock()
	if none {
		t.refresh(ctx, listenAddr)
	}
}

// read reads the node for the state of the private network. keep stores the
// answer for Recent. Only the mode tailnet needs the node: an error of a read
// is for that mode.
func (t *Tailnet) read(ctx context.Context, listenAddr string, keep bool) TailnetStatus {
	t.mu.Lock()
	st := TailnetStatus{Mode: t.mode}
	if t.err != nil {
		st.Error = t.err.Error()
	}
	t.mu.Unlock()
	needsNode := st.Mode == config.AppsNetworkTailnet

	answer := nodeAnswer{addr: listenAddr, at: time.Now()}
	on, err := t.on(ctx, listenAddr)
	if err != nil {
		if needsNode {
			st.Error = err.Error()
		}
		return st
	}
	answer.on = on
	st.On = on
	if needsNode && on {
		st.Error = "" // the rule is on: the mode holds
	}
	name, err := t.nodeName(ctx)
	switch {
	case err != nil:
		if needsNode {
			st.Error = err.Error()
		}
	case name != "":
		answer.name = name
		st.URL = "https://" + name + tailnetMount + "/"
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if err == nil {
		t.node = name
	}
	if keep {
		t.last = &answer
	}
	return st
}

// refresh reads the node in the background for Recent. One refresh runs at a
// time. It ends with its two calls of the program, each under tailnetTimeout, or
// when the caller's context ends. A read that fails keeps the old answer: the
// next reader asks again.
func (t *Tailnet) refresh(ctx context.Context, listenAddr string) {
	t.mu.Lock()
	if t.refreshing {
		t.mu.Unlock()
		return
	}
	t.refreshing = true
	t.mu.Unlock()
	go func() {
		defer func() {
			t.mu.Lock()
			t.refreshing = false
			t.mu.Unlock()
		}()
		_ = t.read(ctx, listenAddr, true)
	}()
}

// bin is the path of the program of Tailscale. Each call looks again, so an
// install of Tailscale after the start works. Errors: ErrNoTailscale.
func (t *Tailnet) bin() (string, error) {
	for _, dir := range filepath.SplitList(t.search) {
		if dir == "" {
			continue
		}
		// The macOS app names its program Tailscale.
		for _, name := range []string{"tailscale", "Tailscale"} {
			if bin, err := exec.LookPath(filepath.Join(dir, name)); err == nil {
				return bin, nil
			}
		}
	}
	return "", ErrNoTailscale
}

// nodeName is the DNS name of this node on its tailnet, without the final
// dot. It is empty when the node does not say.
func (t *Tailnet) nodeName(ctx context.Context) (string, error) {
	out, err := t.run(ctx, "status", "--json")
	if err != nil {
		return "", err
	}
	var st struct {
		Self *struct {
			DNSName string `json:"DNSName"`
		} `json:"Self"`
	}
	if err := decodeJSON(out, &st); err != nil {
		return "", fmt.Errorf("tailscale status: %w", err)
	}
	if st.Self == nil {
		return "", nil
	}
	return strings.TrimSuffix(st.Self.DNSName, "."), nil
}

// off removes the rules of the node that point at the app address listenAddr.
// The program answers an error when the node has no such rule: that is not a
// failure.
func (t *Tailnet) off(ctx context.Context, listenAddr string) error {
	set, err := t.rules(ctx)
	if errors.Is(err, ErrNoTailscale) {
		return nil // with no program on this machine, no rule is on the network
	}
	if err != nil {
		// The rules of the node are unknown. A write can make nothing better.
		return err
	}
	for _, r := range targets(listenAddr) {
		if set[r.mount] != r.target {
			continue // no rule, or a rule of another app address
		}
		out, err := t.run(ctx, "serve", "--yes", "--set-path", r.mount, "off")
		if err == nil {
			continue
		}
		if low := strings.ToLower(string(out)); strings.Contains(low, "handler does not exist") || strings.Contains(low, "not found") {
			continue
		}
		return err
	}
	return nil
}

// on reports whether the rule of the app address on the node points at
// listenAddr.
func (t *Tailnet) on(ctx context.Context, listenAddr string) (bool, error) {
	set, err := t.rules(ctx)
	return set[tailnetMount] == tailnetTarget(listenAddr), err
}

// rules gives the rules of the app address that are on the node: the target
// of each one, by path. The rules are on HTTPS, the port that serve uses by
// default.
func (t *Tailnet) rules(ctx context.Context) (map[string]string, error) {
	out, err := t.run(ctx, "serve", "status", "--json")
	if err != nil {
		return nil, err
	}
	var st struct {
		Web map[string]struct { // by host and port
			Handlers map[string]struct {
				Proxy string `json:"Proxy"`
			} `json:"Handlers"`
		} `json:"Web"`
	}
	if err := decodeJSON(out, &st); err != nil {
		return nil, fmt.Errorf("tailscale serve status: %w", err)
	}
	set := map[string]string{}
	for hostPort, web := range st.Web {
		if !strings.HasSuffix(hostPort, httpsKey) {
			continue
		}
		for _, mount := range [2]string{tailnetMount, libraryMount} {
			if h, ok := web.Handlers[mount]; ok {
				set[mount] = h.Proxy
			}
		}
	}
	return set, nil
}

// decodeJSON reads the JSON document in the output of a command of Tailscale.
// A program of a version other than the server prints a warning line before
// the document: the output starts at the document.
func decodeJSON(out []byte, v any) error {
	if i := bytes.IndexByte(out, '{'); i > 0 {
		out = out[i:]
	}
	return json.Unmarshal(out, v)
}

// record keeps the mode of the last Serve or Off and its error.
func (t *Tailnet) record(mode string, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.mode, t.err, t.last = mode, err, nil
}

// run runs one command of the program and returns its output. A non-zero
// exit is an error that holds the output.
func (t *Tailnet) run(ctx context.Context, args ...string) ([]byte, error) {
	bin, err := t.bin()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, tailnetTimeout)
	defer cancel()
	// The program of the macOS app needs a TERM in its environment. Without one, it
	// answers that the GUI failed to start. A daemon that launchd starts has no TERM.
	env := os.Environ()
	if strings.TrimSpace(os.Getenv("TERM")) == "" {
		env = append(env, "TERM=dumb")
	}
	out, err := procgroup.Command{Args: append([]string{bin}, args...), Env: env}.Run(ctx, tailnetOutput)
	if err == nil {
		return out, nil
	}
	if ctx.Err() != nil {
		// The limit or the caller ended the command. Its exit error alone
		// does not show why.
		err = errors.Join(err, ctx.Err())
	}
	if text := strings.Join(strings.Fields(string(out)), " "); text != "" {
		return out, fmt.Errorf("tailscale %s: %w: %s", args[0], err, text)
	}
	return out, fmt.Errorf("tailscale %s: %w", args[0], err)
}

// serve runs the commands that set the rules, then reads them. The program
// can exit with code 0 and set no rule: it does so when the tailnet has no
// HTTPS and the program must not wait for it.
func (t *Tailnet) serve(ctx context.Context, listenAddr string) error {
	var out []byte
	var err error
	for _, r := range targets(listenAddr) {
		if out, err = t.run(ctx, "serve", "--bg", "--yes", "--set-path", r.mount, r.target); err != nil {
			return err
		}
	}
	set, err := t.rules(ctx)
	if err != nil {
		return err
	}
	for _, r := range targets(listenAddr) {
		if set[r.mount] != r.target {
			return fmt.Errorf("tailscale serve set no rule for %s: %s", r.mount, strings.Join(strings.Fields(string(out)), " "))
		}
	}
	return nil
}

// rule is one rule of the node: its path and the target of its proxy.
type rule struct{ mount, target string }

// targets lists the rules of the app address addr in the order that Serve
// sets them: the app address with its mark, then the page library.
func targets(addr string) []rule {
	return []rule{{tailnetMount, tailnetTarget(addr)}, {libraryMount, "http://" + addr + libraryMount}}
}

// tailnetTarget is the proxy target of the rule for the app address addr.
func tailnetTarget(addr string) string {
	return "http://" + addr + strings.TrimSuffix(tailnetMark, "/")
}
