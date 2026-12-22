// Package netutil finds the addresses other LAN devices can reach this machine at.
package netutil

import (
	"net"
	"sort"
	"strings"
)

// Kind says what sort of network an address belongs to.
type Kind string

const (
	KindOther   Kind = ""
	KindWiFi    Kind = "wifi"
	KindWired   Kind = "wired"
	KindVirtual Kind = "virtual"
)

// Addr is a local IPv4 address and the network interface it belongs to.
type Addr struct {
	IP    string
	Iface string
	Kind  Kind
}

// Label describes the network to the user.
func (a Addr) Label() string {
	switch a.Kind {
	case KindWiFi:
		return "Wi-Fi"
	case KindWired:
		return "有線網路"
	case KindVirtual:
		return "虛擬網卡：" + a.Iface
	}
	return a.Iface
}

// Names of interfaces that are usually virtual and not reachable from other
// devices (VPNs, Hyper-V/WSL, Docker, VMs). They are listed last.
var virtualHints = []string{
	"vethernet", "virtual", "vmware", "vbox", "wsl", "hyper-v", "docker",
	"tailscale", "zerotier", "bluetooth", "loopback", "utun", "tun", "tap", "br-", "veth",
}

// Fallbacks for when the OS does not tell the interface type.
var (
	wifiPrefixes  = []string{"wi-fi", "wifi", "wlan", "wlp", "wlx"}
	wiredPrefixes = []string{"ethernet", "eth", "enp", "eno", "ens", "enx", "乙太網路"}
)

// classify works out the kind of an interface from its name and, where known,
// the type the OS reports. A virtual name wins: Hyper-V's switches, for one,
// report themselves as plain Ethernet.
func classify(name string, osKind Kind) Kind {
	name = strings.ToLower(name)
	for _, h := range virtualHints {
		if strings.Contains(name, h) {
			return KindVirtual
		}
	}
	if osKind != KindOther {
		return osKind
	}
	for _, p := range wifiPrefixes {
		if strings.HasPrefix(name, p) {
			return KindWiFi
		}
	}
	for _, p := range wiredPrefixes {
		if strings.HasPrefix(name, p) {
			return KindWired
		}
	}
	return KindOther
}

// LANAddrs returns this machine's IPv4 addresses, the one phones are most
// likely to reach first.
func LANAddrs() []Addr {
	kinds := osKinds()
	var list []Addr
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
			list = append(list, Addr{IP: ip.String(), Iface: ifc.Name, Kind: classify(ifc.Name, kinds[ifc.Index])})
		}
	}
	rank(list, outboundIP())
	return list
}

// rank sorts addresses best first. Phones can only join Wi-Fi, so Wi-Fi beats
// even the interface holding the default route (primary): a computer that is
// also plugged into a cable routes through the cable, which may be a separate
// network. When both are the same LAN, either address works.
func rank(list []Addr, primary string) {
	score := func(a Addr) int {
		s := 0
		switch a.Kind {
		case KindWiFi:
			s += 200
		case KindVirtual:
			s -= 200
		}
		if a.IP == primary {
			s += 100
		}
		if ip := net.ParseIP(a.IP).To4(); ip != nil {
			switch {
			case ip[0] == 192 && ip[1] == 168:
				s += 30
			case ip[0] == 10:
				s += 20
			case ip.IsPrivate():
				s += 10
			}
		}
		return s
	}
	sort.SliceStable(list, func(i, j int) bool { return score(list[i]) > score(list[j]) })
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
