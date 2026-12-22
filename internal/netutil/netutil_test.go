package netutil

import "testing"

func TestRank(t *testing.T) {
	wifi := Addr{"10.0.0.113", "Wi-Fi", KindWiFi}
	wired := Addr{"203.0.113.41", "Ethernet", KindWired}
	home := Addr{"192.168.1.5", "Ethernet 2", KindWired}
	hotspot := Addr{"172.20.10.3", "Wi-Fi", KindWiFi}
	wsl := Addr{"172.18.80.1", "vEthernet (WSL)", KindVirtual}
	vpn := Addr{"10.8.0.2", "tun0", KindVirtual}

	for name, c := range map[string]struct {
		in      []Addr
		primary string
		want    string
	}{
		"Wi-Fi beats a wired default route":   {[]Addr{wsl, wired, wifi}, wired.IP, wifi.IP},
		"phone hotspot beats wired":           {[]Addr{home, hotspot}, home.IP, hotspot.IP},
		"default route decides without Wi-Fi": {[]Addr{home, wired, wsl}, wired.IP, wired.IP},
		"VPN default route does not win":      {[]Addr{vpn, home}, vpn.IP, home.IP},
	} {
		rank(c.in, c.primary)
		if c.in[0].IP != c.want {
			t.Errorf("%s: got %v", name, c.in)
		}
	}
}

func TestClassify(t *testing.T) {
	for _, c := range []struct {
		name string
		os   Kind
		want Kind
	}{
		{"辦公室無線", KindWiFi, KindWiFi},
		{"vEthernet (Default Switch)", KindWired, KindVirtual},
		{"Ethernet", KindWired, KindWired},
		{"wlp3s0", KindOther, KindWiFi},
		{"enp2s0", KindOther, KindWired},
		{"en0", KindOther, KindOther},
	} {
		if got := classify(c.name, c.os); got != c.want {
			t.Errorf("classify(%q, %q) = %q, want %q", c.name, c.os, got, c.want)
		}
	}
}
