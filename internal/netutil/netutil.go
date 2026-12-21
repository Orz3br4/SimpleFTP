// Package netutil finds the addresses other LAN devices can reach this machine at.
package netutil

import (
	"net"
	"sort"
	"strings"
)

// Addr is a local IPv4 address and the network interface it belongs to.
type Addr struct {
	IP    string
	Iface string
}

// Names of interfaces that are usually virtual and not reachable from other
// devices (VPNs, Hyper-V/WSL, Docker, VMs). They are listed last.
var virtualHints = []string{
	"vethernet", "virtual", "vmware", "vbox", "wsl", "hyper-v", "docker",
	"tailscale", "zerotier", "bluetooth", "loopback", "utun", "tun", "tap", "br-", "veth",
}

// LANAddrs returns this machine's IPv4 addresses, the most likely reachable
// one (the interface holding the default route, on a private network) first.
func LANAddrs() []Addr {
	primary := outboundIP()

	type scored struct {
		Addr
		score int
	}
	var list []scored
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip := ipnet.IP.To4()
			if ip == nil || ip.IsLinkLocalUnicast() {
				continue
			}
			s := scored{Addr: Addr{IP: ip.String(), Iface: ifc.Name}}
			if ip.String() == primary {
				s.score += 100
			}
			switch {
			case ip[0] == 192 && ip[1] == 168:
				s.score += 30
			case ip[0] == 10:
				s.score += 20
			case ip.IsPrivate():
				s.score += 10
			}
			name := strings.ToLower(ifc.Name)
			for _, h := range virtualHints {
				if strings.Contains(name, h) {
					s.score -= 50
					break
				}
			}
			list = append(list, s)
		}
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].score > list[j].score })

	out := make([]Addr, 0, len(list))
	for _, s := range list {
		out = append(out, s.Addr)
	}
	return out
}

// outboundIP returns the local address used for the default route. Dialing UDP
// sends no packets; it only asks the OS to pick a route.
func outboundIP() string {
	conn, err := net.Dial("udp4", "192.0.2.1:9") // TEST-NET-1, never actually contacted
	if err != nil {
		return ""
	}
	defer conn.Close()
	if a, ok := conn.LocalAddr().(*net.UDPAddr); ok {
		return a.IP.String()
	}
	return ""
}
