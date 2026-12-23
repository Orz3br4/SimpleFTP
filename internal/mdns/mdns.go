// Package mdns lets SimpleFTP hosts be found on the local network without
// typing an address. It is a small subset of multicast DNS service discovery
// (RFC 6762 and 6763), IPv4 only: Advertise answers queries for one service,
// Browse asks who is there.
package mdns

import (
	"net"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/dns/dnsmessage"
)

// ServiceType is the DNS-SD type SimpleFTP hosts advertise.
const ServiceType = "_simpleftp._tcp.local."

const (
	servicesName = "_services._dns-sd._udp.local."

	ttl       = 120 // seconds; short, as hosts come and go
	legacyTTL = 10  // for one-shot queries, RFC 6762 section 6.7

	classMask  = 0x7fff
	cacheFlush = 0x8000 // top class bit of records only we can own
	unicastBit = 0x8000 // top class bit of questions
)

var group = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}

// Service is what a host advertises.
type Service struct {
	Instance string // shown to users; see CleanInstance
	Port     int
	TXT      map[string]string
}

// CleanInstance makes s usable as an instance name: one DNS label, at most 63
// bytes, without dots or control characters.
func CleanInstance(s string) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		switch {
		case r == '.':
			return '-'
		case r == utf8.RuneError || unicode.IsControl(r):
			return -1
		}
		return r
	}, s))
	for len(s) > 63 {
		_, n := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-n]
	}
	if s == "" {
		return "SimpleFTP"
	}
	return s
}

// hostLabel turns an instance name into an ASCII host name. The prefix keeps
// it apart from the computer's own <name>.local, which the OS may answer for.
func hostLabel(instance string) string {
	var b strings.Builder
	b.WriteString("simpleftp-")
	for _, r := range strings.ToLower(instance) {
		if b.Len() >= 63 {
			break
		}
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return strings.TrimRight(b.String(), "-")
}

// iface is one IPv4 address of a multicast-capable interface.
type iface struct {
	ifi net.Interface
	ip  net.IP
	net *net.IPNet
}

// interfaces lists the addresses to use; only restricts them to one if set.
func interfaces(only net.IP) []iface {
	var out []iface
	ifis, _ := net.Interfaces()
	for _, ifi := range ifis {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagMulticast == 0 || ifi.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifi.Addrs()
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip := n.IP.To4()
			if ip == nil || ip.IsLinkLocalUnicast() || only != nil && !only.Equal(ip) {
				continue
			}
			out = append(out, iface{ifi, ip, n})
		}
	}
	return out
}

// names holds the DNS names of a service.
type names struct{ service, instance, host, all dnsmessage.Name }

func (s Service) names() (n names, err error) {
	if n.service, err = dnsmessage.NewName(ServiceType); err != nil {
		return
	}
	if n.instance, err = dnsmessage.NewName(s.Instance + "." + ServiceType); err != nil {
		return
	}
	if n.host, err = dnsmessage.NewName(hostLabel(s.Instance) + ".local."); err != nil {
		return
	}
	n.all, err = dnsmessage.NewName(servicesName)
	return
}

func (s Service) txt() []string {
	out := []string{"txtvers=1"}
	for _, k := range []string{"version", "tls", "auth"} {
		if v, ok := s.TXT[k]; ok && len(k)+1+len(v) <= 255 {
			out = append(out, k+"="+v)
		}
	}
	return out
}

// records returns every record of the service. ip is the address on the
// network the answer goes to. legacy leaves out the cache-flush bit, which
// plain DNS resolvers do not understand.
func (s Service) records(ip net.IP, ttl uint32, legacy bool) ([]dnsmessage.Resource, error) {
	n, err := s.names()
	if err != nil {
		return nil, err
	}
	own := dnsmessage.ClassINET
	if !legacy {
		own |= cacheFlush
	}
	h := func(name dnsmessage.Name, c dnsmessage.Class) dnsmessage.ResourceHeader {
		return dnsmessage.ResourceHeader{Name: name, Class: c, TTL: ttl}
	}
	return []dnsmessage.Resource{
		{Header: h(n.service, dnsmessage.ClassINET), Body: &dnsmessage.PTRResource{PTR: n.instance}},
		{Header: h(n.instance, own), Body: &dnsmessage.SRVResource{Port: uint16(s.Port), Target: n.host}},
		{Header: h(n.instance, own), Body: &dnsmessage.TXTResource{TXT: s.txt()}},
		{Header: h(n.host, own), Body: &dnsmessage.AResource{A: [4]byte(ip.To4())}},
	}, nil
}

// announcement is an unasked-for response; ttl 0 says goodbye.
func (s Service) announcement(ip net.IP, ttl uint32) ([]byte, error) {
	rr, err := s.records(ip, ttl, false)
	if err != nil {
		return nil, err
	}
	m := dnsmessage.Message{Header: dnsmessage.Header{Response: true, Authoritative: true}, Answers: rr}
	return m.Pack()
}

// answer builds the reply to a query packet, or nil if it does not concern us.
// legacy means the query came from a one-shot resolver, not a full mDNS peer.
// unicast reports whether the reply should go to the sender only.
func (s Service) answer(query []byte, ip net.IP, legacy bool) (reply []byte, unicast bool) {
	var p dnsmessage.Parser
	hdr, err := p.Start(query)
	if err != nil || hdr.Response {
		return nil, false
	}
	qs, err := p.AllQuestions()
	if err != nil {
		return nil, false
	}
	t := uint32(ttl)
	if legacy {
		t = legacyTTL
	}
	rr, err := s.records(ip, t, legacy)
	if err != nil {
		return nil, false
	}
	n, _ := s.names()
	m := dnsmessage.Message{Header: dnsmessage.Header{Response: true, Authoritative: true}}
	seen := map[int]bool{}
	add := func(is ...int) {
		for _, i := range is {
			if !seen[i] {
				seen[i] = true
				m.Answers = append(m.Answers, rr[i])
			}
		}
	}
	unicast = true
	for _, q := range qs {
		if q.Class&classMask != dnsmessage.ClassINET && q.Class&classMask != dnsmessage.ClassANY {
			continue
		}
		is := func(name dnsmessage.Name, typ dnsmessage.Type) bool {
			return strings.EqualFold(q.Name.String(), name.String()) && (q.Type == typ || q.Type == dnsmessage.TypeALL)
		}
		before := len(m.Answers)
		if is(n.all, dnsmessage.TypePTR) {
			m.Answers = append(m.Answers, dnsmessage.Resource{
				Header: dnsmessage.ResourceHeader{Name: n.all, Class: dnsmessage.ClassINET, TTL: t},
				Body:   &dnsmessage.PTRResource{PTR: n.service},
			})
		}
		if is(n.service, dnsmessage.TypePTR) {
			add(0, 1, 2, 3) // everything needed to connect, to save round trips
		}
		if is(n.instance, dnsmessage.TypeSRV) {
			add(1, 3)
		}
		if is(n.instance, dnsmessage.TypeTXT) {
			add(2)
		}
		if is(n.host, dnsmessage.TypeA) {
			add(3)
		}
		if len(m.Answers) > before && q.Class&unicastBit == 0 {
			unicast = false
		}
	}
	if len(m.Answers) == 0 {
		return nil, false
	}
	if legacy {
		m.ID = hdr.ID
		m.Questions = qs
		unicast = true
	}
	reply, err = m.Pack()
	if err != nil {
		return nil, false
	}
	return reply, unicast
}
