package mdns

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/ipv4"
)

const recheckEvery = 5 * time.Second

// Advertiser answers discovery queries until closed.
type Advertiser struct {
	svc  Service
	only net.IP
	stop chan struct{}
	done chan struct{}
	once sync.Once
}

// Advertise starts announcing s on every network the computer is on, or only
// at the address only if that is set. The error is about the first attempt;
// it keeps trying, and follows the computer to other networks.
func Advertise(s Service, only net.IP) (*Advertiser, error) {
	s.Instance = CleanInstance(s.Instance)
	if _, err := s.announcement(net.IPv4zero, ttl); err != nil {
		return nil, err
	}
	a := &Advertiser{svc: s, only: only, stop: make(chan struct{}), done: make(chan struct{})}
	first := make(chan error, 1)
	go a.run(first)
	return a, <-first
}

// Close says goodbye, so others drop the host from their lists at once.
func (a *Advertiser) Close() {
	a.once.Do(func() { close(a.stop) })
	<-a.done
}

func (a *Advertiser) run(first chan<- error) {
	defer close(a.done)
	var cur *responder
	var curKey string
	report := func(err error) {
		if first != nil {
			first <- err
			first = nil
		}
	}
	tick := time.NewTicker(recheckEvery)
	defer tick.Stop()
	for {
		ifs := interfaces(a.only)
		key := ""
		for _, i := range ifs {
			key += fmt.Sprintf("%d=%s;", i.ifi.Index, i.net)
		}
		if cur == nil || key != curKey {
			// The networks changed: group memberships may be gone, start over.
			if cur != nil {
				cur.conn.Close()
				cur = nil
			}
			if len(ifs) > 0 {
				r, err := listen(a.svc, ifs)
				report(err)
				if err == nil {
					cur, curKey = r, key
					go r.serve()
					r.announce(ttl)
					// Repeated once, as Wi-Fi drops multicast easily.
					time.AfterFunc(time.Second, func() { r.announce(ttl) })
				}
			}
		}
		report(nil)
		select {
		case <-a.stop:
			if cur != nil {
				cur.close()
			}
			return
		case <-tick.C:
		}
	}
}

// responder is the socket for one set of networks.
type responder struct {
	svc  Service
	ifs  []iface
	conn *net.UDPConn
	mu   sync.Mutex // guards the multicast interface setting, and bye
	pc   *ipv4.PacketConn
	bye  bool
}

func listen(s Service, ifs []iface) (*responder, error) {
	// Shares port 5353 with the OS's own mDNS service and other programs.
	conn, err := net.ListenMulticastUDP("udp4", &ifs[0].ifi, group)
	if err != nil {
		return nil, err
	}
	pc := ipv4.NewPacketConn(conn)
	for _, i := range ifs[1:] {
		pc.JoinGroup(&i.ifi, group) // fails if joined already; other failures leave that network out
	}
	pc.SetMulticastTTL(255)
	pc.SetMulticastLoopback(true) // for clients on this computer
	return &responder{svc: s, ifs: ifs, conn: conn, pc: pc}, nil
}

func (r *responder) serve() {
	buf := make([]byte, 9000)
	for {
		n, src, err := r.conn.ReadFromUDP(buf)
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			// Windows reports ICMP errors of earlier replies here; carry on.
			time.Sleep(50 * time.Millisecond)
			continue
		}
		i := r.ifaceFor(src.IP)
		if i == nil {
			continue // not from one of our networks: never answer those
		}
		reply, unicast := r.svc.answer(buf[:n], i.ip, src.Port != group.Port)
		switch {
		case reply == nil:
		case unicast:
			r.conn.WriteToUDP(reply, src)
		default:
			r.multicast(i, reply)
		}
	}
}

func (r *responder) ifaceFor(src net.IP) *iface {
	for k := range r.ifs {
		if r.ifs[k].net.Contains(src) {
			return &r.ifs[k]
		}
	}
	return nil
}

func (r *responder) multicast(i *iface, msg []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.bye {
		return // nothing may follow the goodbye
	}
	r.send(i, msg)
}

func (r *responder) send(i *iface, msg []byte) {
	if r.pc.SetMulticastInterface(&i.ifi) == nil {
		r.conn.WriteToUDP(msg, group)
	}
}

func (r *responder) announce(ttl uint32) {
	for k := range r.ifs {
		if msg, err := r.svc.announcement(r.ifs[k].ip, ttl); err == nil {
			r.multicast(&r.ifs[k], msg)
		}
	}
}

func (r *responder) close() {
	r.announce(0)
	r.mu.Lock()
	r.bye = true
	r.mu.Unlock()
	r.conn.Close()
}

// IsLocalOnly reports whether a -bind address cannot be reached by others.
func IsLocalOnly(host string) bool {
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback()
}
