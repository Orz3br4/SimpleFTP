package tlsutil

import (
	"net"
	"slices"
	"strings"
	"testing"
)

func TestLoadOrCreate(t *testing.T) {
	dir := t.TempDir()
	c1, created, err := LoadOrCreate(dir, []string{"192.168.1.10"})
	if err != nil || !created {
		t.Fatalf("first: created=%v err=%v", created, err)
	}
	if !slices.ContainsFunc(c1.Leaf.IPAddresses, net.ParseIP("192.168.1.10").Equal) {
		t.Fatalf("SAN missing LAN IP: %v", c1.Leaf.IPAddresses)
	}

	// Same IPs: the stored certificate is reused.
	c2, created, err := LoadOrCreate(dir, []string{"192.168.1.10"})
	if err != nil || created || Fingerprint(c1) != Fingerprint(c2) {
		t.Fatalf("reuse: created=%v err=%v", created, err)
	}

	// New IP (e.g. joined another Wi-Fi): regenerated.
	c3, created, err := LoadOrCreate(dir, []string{"10.0.0.5"})
	if err != nil || !created || Fingerprint(c3) == Fingerprint(c1) {
		t.Fatalf("regen: created=%v err=%v", created, err)
	}

	fp := Fingerprint(c3)
	if len(fp) != 32*3-1 || strings.Count(fp, ":") != 31 {
		t.Fatalf("fingerprint format %q", fp)
	}
}
