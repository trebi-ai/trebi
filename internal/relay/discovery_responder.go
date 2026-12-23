package relay

import (
	"log/slog"
	"net"

	"github.com/hashicorp/mdns"
	"github.com/miekg/dns"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

const mdnsPort = 5353

var (
	groupV4 = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: mdnsPort} //nolint:gochecknoglobals // fixed mDNS address, never mutated
	groupV6 = &net.UDPAddr{IP: net.ParseIP("ff02::fb"), Port: mdnsPort}  //nolint:gochecknoglobals // fixed mDNS address, never mutated
)

// responder answers the queries of one interface and one group. The server
// of hashicorp/mdns sends each answer to the sender only. A Mac gives such a
// packet to the system, so an app with its own search never gets it.
type responder struct {
	conn  *net.UDPConn
	group *net.UDPAddr
	zone  mdns.Zone
	log   *slog.Logger
}

func listenResponder(ifc *net.Interface, group *net.UDPAddr, zone mdns.Zone, log *slog.Logger) (*responder, error) {
	network := "udp4"
	if group.IP.To4() == nil {
		network = "udp6"
	}
	conn, err := net.ListenMulticastUDP(network, ifc, group)
	if err != nil {
		return nil, err
	}
	// The answer leaves on this interface, and a search on this machine gets it.
	if network == "udp4" {
		p := ipv4.NewPacketConn(conn)
		err = p.SetMulticastInterface(ifc)
		_ = p.SetMulticastLoopback(true)
	} else {
		p := ipv6.NewPacketConn(conn)
		err = p.SetMulticastInterface(ifc)
		_ = p.SetMulticastLoopback(true)
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return &responder{conn: conn, group: group, zone: zone, log: log}, nil
}

// serve answers until the socket closes.
func (r *responder) serve() {
	buf := make([]byte, 65536)
	for {
		n, from, err := r.conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		var query dns.Msg
		if query.Unpack(buf[:n]) != nil {
			continue
		}
		resp, to := r.reply(&query, from)
		if resp == nil {
			continue
		}
		out, err := resp.Pack()
		if err == nil {
			_, err = r.conn.WriteToUDP(out, to)
		}
		if err != nil {
			r.log.Debug("mobile.discovery.reply", "err", err)
		}
	}
}

// reply is the answer to query and its target, or nil (RFC 6762 §6). A query
// from the mDNS port gets the answer by multicast. Each other query is a
// plain DNS query and gets it back.
func (r *responder) reply(query *dns.Msg, from *net.UDPAddr) (*dns.Msg, *net.UDPAddr) {
	if query.Response || query.Opcode != dns.OpcodeQuery {
		return nil, nil
	}
	var answer []dns.RR
	for _, q := range query.Question {
		answer = append(answer, r.zone.Records(q)...)
	}
	if len(answer) == 0 {
		return nil, nil
	}
	resp := &dns.Msg{
		MsgHdr:   dns.MsgHdr{Response: true, Authoritative: true},
		Compress: true,
		Answer:   answer,
	}
	if from.Port == mdnsPort {
		return resp, r.group
	}
	resp.Id, resp.Question = query.Id, query.Question
	return resp, from
}
