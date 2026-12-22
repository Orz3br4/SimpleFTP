//go:build !windows

package netutil

import (
	"net"
	"os"
	"path/filepath"
)

// osKinds recognises Wi-Fi on Linux, where wireless interfaces have a
// "wireless" or "phy80211" entry in sysfs. Elsewhere (macOS) it finds nothing
// and the caller falls back to names and the default route.
func osKinds() map[int]Kind {
	kinds := map[int]Kind{}
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		for _, f := range []string{"wireless", "phy80211"} {
			if _, err := os.Stat(filepath.Join("/sys/class/net", ifc.Name, f)); err == nil {
				kinds[ifc.Index] = KindWiFi
			}
		}
	}
	return kinds
}
