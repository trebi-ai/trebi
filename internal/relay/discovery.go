package relay

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/netip"
	"strconv"
	"strings"

	"github.com/hashicorp/mdns"
)

// Discovery on the local network (CONTRACT.md "Discovery").
const (
	// discoveryService is the DNS-SD service type of a Trebi machine.
	discoveryService = "_trebi._tcp"
	// discoveryV is the format version in the TXT record.
	discoveryV = 1
)

// AdvertiseOptions configures the advertisement of one machine. KeyHash is
// (*Hub).KeyHash; Port is the port of the direct listener.
type AdvertiseOptions struct {
	Port    int
	KeyHash string
}

// ErrNoInterface is when no network interface supports multicast.
var ErrNoInterface = errors.New("relay: no network interface supports multicast")

// Advertise publishes this machine on the local network until ctx ends, as
// the mDNS service _trebi._tcp.local. The TXT record is v=1, id=<KeyHash>,
// p=<Port>; it has no user name and no host name. The A and AAAA records
// hold the direct addresses of the machine. The result is ErrNoInterface
// when no interface can carry the service.
func Advertise(ctx context.Context, opts AdvertiseOptions) error {
	logger := slog.Default().With("source", "relay")
	ifaces, err := multicastInterfaces()
	if err != nil {
		return fmt.Errorf("discovery interfaces: %w", err)
	}
	if len(ifaces) == 0 {
		return ErrNoInterface
	}
	var addrs []netip.Addr
	for _, ifc := range ifaces {
		addrs = append(addrs, ifcAddrs(ifc)...)
	}
	svc, err := opts.service(addrs)
	if err != nil {
		return fmt.Errorf("discovery service: %w", err)
	}
	libLog := log.New(mdnsWriter{logger}, "", 0)
	var (
		servers []*mdns.Server
		lastErr error
	)
	for i := range ifaces {
		s, err := mdns.NewServer(&mdns.Config{Zone: svc, Iface: &ifaces[i], Logger: libLog})
		if err != nil {
			lastErr = err
			continue
		}
		servers = append(servers, s)
	}
	if len(servers) == 0 {
		return fmt.Errorf("%w: %w", ErrNoInterface, lastErr)
	}
	logger.Info("mobile.discovery.listen", "service", svc.Instance+"."+discoveryService+".local.", "port", svc.Port, "ifaces", len(servers), "addrs", addrs)
	<-ctx.Done()
	for _, s := range servers {
		_ = s.Shutdown() // the sockets close; nothing is left to fail
	}
	return nil
}

// service builds the DNS-SD record set. The instance label and the SRV
// target come from the key hash, so they carry no user name and no host
// name. addrs are the direct addresses of the machine.
func (o AdvertiseOptions) service(addrs []netip.Addr) (*mdns.MDNSService, error) {
	port := o.Port
	if port == 0 {
		port = DefaultDirectPort
	}
	ips := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		ips = append(ips, net.IP(a.AsSlice()))
	}
	txt := []string{fmt.Sprintf("v=%d", discoveryV), "id=" + o.KeyHash, "p=" + strconv.Itoa(port)}
	return mdns.NewMDNSService("Trebi-"+o.KeyHash, discoveryService, "local.", "trebi-"+o.KeyHash+".local.", port, ips, txt)
}

// mdnsWriter routes the log lines of the mDNS responder to the debug log.
type mdnsWriter struct{ log *slog.Logger }

func (w mdnsWriter) Write(p []byte) (int, error) {
	w.log.Debug("mobile.discovery.log", "msg", strings.TrimSuffix(string(p), "\n"))
	return len(p), nil
}

// multicastInterfaces lists the up interfaces that accept multicast and
// have a direct address. A phone reaches the machine through them.
func multicastInterfaces() ([]net.Interface, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []net.Interface
	for _, ifc := range ifs {
		if ifc.Flags&net.FlagUp != 0 && ifc.Flags&(net.FlagLoopback|net.FlagMulticast) == net.FlagMulticast && len(ifcAddrs(ifc)) > 0 {
			out = append(out, ifc)
		}
	}
	return out, nil
}
