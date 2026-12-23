package mdns

import (
	"net"
	"strings"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

var testSvc = Service{Instance: "會議室 PC (9000)", Port: 9000, TXT: map[string]string{"version": "1.2", "tls": "1", "auth": "1"}}

func query(t *testing.T, name string, typ dnsmessage.Type, class dnsmessage.Class) []byte {
	t.Helper()
	m := dnsmessage.Message{Header: dnsmessage.Header{ID: 77}, Questions: []dnsmessage.Question{{Name: dnsmessage.MustNewName(name), Type: typ, Class: class}}}
	b, err := m.Pack()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestAnswerRoundTrip(t *testing.T) {
	ip := net.IPv4(192, 168, 1, 10)
	reply, unicast := testSvc.answer(query(t, "_SimpleFTP._tcp.local.", dnsmessage.TypePTR, dnsmessage.ClassINET), ip, true)
	if reply == nil || !unicast {
		t.Fatalf("reply %v unicast %v", reply, unicast)
	}
	var m dnsmessage.Message
	if err := m.Unpack(reply); err != nil {
		t.Fatal(err)
	}
	if m.ID != 77 || len(m.Questions) != 1 {
		t.Errorf("one-shot reply must repeat the ID and question: %+v", m.Header)
	}
	hosts := parseResponse(reply, ip)
	if len(hosts) != 1 {
		t.Fatalf("hosts %v", hosts)
	}
	h := hosts[0]
	if h.Instance != testSvc.Instance || h.URL() != "https://192.168.1.10:9000" || h.TXT["version"] != "1.2" {
		t.Errorf("got %+v, URL %s", h, h.URL())
	}
	// Relayed by another machine: use the advertised address.
	if h := parseResponse(reply, net.IPv4(192, 168, 1, 1))[0]; h.Addrs[0] != "192.168.1.10:9000" {
		t.Errorf("relayed: %v", h.Addrs)
	}
}

func TestAnswerSelection(t *testing.T) {
	ip := net.IPv4(10, 0, 0, 2)
	for _, c := range []struct {
		name          string
		typ           dnsmessage.Type
		class         dnsmessage.Class
		want, unicast bool
	}{
		{ServiceType, dnsmessage.TypePTR, dnsmessage.ClassINET, true, false},
		{ServiceType, dnsmessage.TypePTR, dnsmessage.ClassINET | unicastBit, true, true},
		{ServiceType, dnsmessage.TypeA, dnsmessage.ClassINET, false, false},
		{servicesName, dnsmessage.TypePTR, dnsmessage.ClassINET, true, false},
		{testSvc.Instance + "." + ServiceType, dnsmessage.TypeSRV, dnsmessage.ClassINET, true, false},
		{"_http._tcp.local.", dnsmessage.TypePTR, dnsmessage.ClassINET, false, false},
	} {
		r, u := testSvc.answer(query(t, c.name, c.typ, c.class), ip, false)
		if (r != nil) != c.want || u != c.unicast {
			t.Errorf("%s %v: answered %v, unicast %v", c.name, c.typ, r != nil, u)
		}
	}
	// Garbage and other hosts' responses are ignored.
	ann, _ := testSvc.announcement(ip, ttl)
	for _, b := range [][]byte{nil, {1, 2, 3}, ann} {
		if r, _ := testSvc.answer(b, ip, false); r != nil {
			t.Errorf("answered %v", b)
		}
	}
}

func TestGoodbyeIsNotAHost(t *testing.T) {
	bye, err := testSvc.announcement(net.IPv4(10, 0, 0, 2), 0)
	if err != nil {
		t.Fatal(err)
	}
	if h := parseResponse(bye, net.IPv4(10, 0, 0, 2)); len(h) != 0 {
		t.Errorf("got %v", h)
	}
}

func TestCleanInstance(t *testing.T) {
	for in, want := range map[string]string{"a.b": "a-b", " x\x1b[2J ": "x[2J", "": "SimpleFTP"} {
		if got := CleanInstance(in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
	long := CleanInstance(strings.Repeat("電", 40))
	if len(long) != 63 {
		t.Errorf("length %d", len(long))
	}
	if _, err := (Service{Instance: long, Port: 1}).announcement(net.IPv4zero, 1); err != nil {
		t.Error(err)
	}
}
