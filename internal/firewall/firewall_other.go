//go:build !windows

package firewall

// Check only knows Windows Firewall.
func Check(exe string, port int) (Status, string) { return Unknown, "" }
