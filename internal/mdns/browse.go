package mdns

import (
	"cmp"
	"context"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/net/ipv4"
)

// Host is a SimpleFTP host found on the network.
type Host struct {
	Instance string
	Addrs    []string // host:port, the one that answered first in front
	TXT      map[string]string
}

// URL returns the address to connect to.
func (h Host) URL() string {
	scheme := "http"
	if h.TXT["tls"] == "1" {
		scheme = "https"
	}
	return scheme + "://" + h.Addrs[0]
}

// Browse asks every network which hosts are there and collects answers until
// ctx is done.
//
// It asks from an ordinary port, which makes hosts answer it directly. That
// avoids having to open port 5353, and Windows Firewall lets such answers in
// without a rule.
func Browse(ctx context.Context) ([]Host, error) {
	name, err := dnsmessage.NewName(ServiceType)
	if err != nil {
		return nil, err
	}
	q := dnsmessage.Message{Questions: []dnsmessage.Question{{Name: name, Type: dnsmessage.TypePTR, Class: dnsmessage.ClassINET}}}
	query, err := q.Pack()
	if err != nil {
		return nil, err
	}

	var (
		mu      sync.Mutex
		found   = map[string]*Host{}
		wg      sync.WaitGroup
		lastErr error
		opened  int
	)
	for _, i := range interfaces(nil) {
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: i.ip})
		if err != nil {
			lastErr = err
			continue
		}
		opened++
		pc := ipv4.NewPacketConn(conn)
		pc.SetMulticastInterface(&i.ifi)
		pc.SetMulticastTTL(255)
		pc.SetMulticastLoopback(true) // also find a host on this computer
		stop := context.AfterFunc(ctx, func() { conn.Close() })
		wg.Go(func() {
			// Asked three times, as Wi-Fi drops multicast easily.
			for _, wait := range []time.Duration{0, 300 * time.Millisecond, 700 * time.Millisecond} {
				select {
				case <-ctx.Done():
					return
				case <-time.After(wait):
					conn.WriteToUDP(query, group)
				}
			}
		})
		wg.Go(func() {
			defer stop()
			buf := make([]byte, 9000)
			for {
				n, src, err := conn.ReadFromUDP(buf)
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					time.Sleep(50 * time.Millisecond)
					continue
				}
				mu.Lock()
				for _, h := range parseResponse(buf[:n], src.IP) {
					if old := found[h.Instance]; old == nil {
						found[h.Instance] = &h
					} else if !slices.Contains(old.Addrs, h.Addrs[0]) {
						old.Addrs = append(old.Addrs, h.Addrs[0])
					}
				}
				mu.Unlock()
			}
		})
	}
	if opened == 0 && lastErr != nil {
		return nil, lastErr
	}
	wg.Wait()
	<-ctx.Done()
	out := make([]Host, 0, len(found))
	for _, h := range found {
		out = append(out, *h)
	}
	slices.SortFunc(out, func(a, b Host) int { return cmp.Compare(a.Instance, b.Instance) })
	return out, nil
}

// parseResponse extracts the hosts in a response from src.
func parseResponse(msg []byte, src net.IP) []Host {
	var m dnsmessage.Message
	if m.Unpack(msg) != nil || !m.Response {
		return nil
	}
	all := slices.Concat(m.Answers, m.Additionals)
	var out []Host
	for _, r := range all {
		ptr, ok := r.Body.(*dnsmessage.PTRResource)
		if !ok || r.Header.TTL == 0 || !strings.EqualFold(r.Header.Name.String(), ServiceType) {
			continue
		}
		full := ptr.PTR.String()
		cut := len(full) - len(ServiceType) - 1
		if cut <= 0 || !strings.EqualFold(full[cut:], "."+ServiceType) {
			continue
		}
		h := Host{Instance: CleanInstance(full[:cut]), TXT: map[string]string{}}
		port, target := 0, ""
		for _, r := range all {
			if !strings.EqualFold(r.Header.Name.String(), full) {
				continue
			}
			switch b := r.Body.(type) {
			case *dnsmessage.SRVResource:
				port, target = int(b.Port), b.Target.String()
			case *dnsmessage.TXTResource:
				for _, kv := range b.TXT {
					k, v, _ := strings.Cut(kv, "=")
					h.TXT[strings.ToLower(k)] = v
				}
			}
		}
		if port == 0 {
			continue
		}
		// The sender's own address surely works; the A record only matters
		// when something else, such as a router, relayed the answer.
		var addrs []string
		for _, r := range all {
			if a, ok := r.Body.(*dnsmessage.AResource); ok && strings.EqualFold(r.Header.Name.String(), target) {
				addrs = append(addrs, net.IP(a.A[:]).String())
			}
		}
		ip := src.String()
		if len(addrs) > 0 && !slices.Contains(addrs, ip) {
			ip = addrs[0]
		}
		h.Addrs = []string{net.JoinHostPort(ip, strconv.Itoa(port))}
		out = append(out, h)
	}
	return out
}
