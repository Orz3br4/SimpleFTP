// Package firewall checks whether Windows Firewall lets other devices reach
// this program. It never changes anything.
package firewall

import (
	"strconv"
	"strings"
)

// Status is the result of Check.
type Status int

const (
	Unknown Status = iota // not Windows, or it could not be read
	Allowed
	NoRule  // nothing allows the program: Windows asks, or drops connections
	Blocked // a rule blocks the program
)

// Network types, as in the Windows API NET_FW_PROFILE_TYPE2.
const (
	domain  = 1
	private = 2
	public  = 4
)

func profileNames(p int) string {
	var out []string
	for _, x := range []struct {
		bit  int
		name string
	}{{domain, "網域"}, {private, "私人"}, {public, "公用"}} {
		if p&x.bit != 0 {
			out = append(out, x.name)
		}
	}
	return strings.Join(out, "、")
}

type rule struct {
	block    bool
	profiles int
}

// parseRule reads a rule as Windows stores it in the registry, for example
//
//	v2.10|Action=Allow|Active=TRUE|Dir=In|Protocol=6|Profile=Public|App=C:\x.exe|Name=x|
//
// ok is false unless it applies to TCP connections coming in to exe on port.
func parseRule(s, exe string, port int, expand func(string) string) (r rule, ok bool) {
	var app, ports string
	active, in, tcp := false, false, true
	for _, f := range strings.Split(s, "|") {
		k, v, _ := strings.Cut(f, "=")
		switch k {
		case "Action":
			r.block = strings.EqualFold(v, "Block")
			if !r.block && !strings.EqualFold(v, "Allow") {
				return rule{}, false
			}
		case "Active":
			active = strings.EqualFold(v, "TRUE")
		case "Dir":
			in = strings.EqualFold(v, "In")
		case "Protocol":
			tcp = v == "6"
		case "Profile":
			switch strings.ToLower(v) {
			case "domain":
				r.profiles |= domain
			case "private":
				r.profiles |= private
			case "public":
				r.profiles |= public
			}
		case "App":
			app = expand(v)
		case "LPort", "LPort2_10":
			ports += "," + v
		case "RA4", "RA42":
			if !strings.EqualFold(v, "LocalSubnet") {
				return rule{}, false // only for certain senders: tells us little
			}
		case "LA4", "IF", "IFType", "Svc", "RPort", "RUser", "RMauth", "LUser", "AppPkgId", "Security", "Security2", "Platform", "Platform2":
			return rule{}, false // has conditions this check does not evaluate
		}
	}
	if !active || !in || !tcp {
		return rule{}, false
	}
	if app == "" && ports == "" || app != "" && !strings.EqualFold(app, exe) || ports != "" && !hasPort(ports, port) {
		return rule{}, false
	}
	if r.profiles == 0 {
		r.profiles = domain | private | public
	}
	return r, true
}

func hasPort(list string, port int) bool {
	for _, p := range strings.Split(list, ",") {
		lo, hi, isRange := strings.Cut(p, "-")
		a, err := strconv.Atoi(lo)
		if err != nil {
			continue
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(hi); err != nil {
				continue
			}
		}
		if port >= a && port <= b {
			return true
		}
	}
	return false
}

// decide combines the rules for the network types in use. The result is about
// the returned types only. Block rules win over allow rules, as in Windows.
func decide(rules []rule, inUse int) (Status, int) {
	allow, block := 0, 0
	for _, r := range rules {
		if r.block {
			block |= r.profiles
		} else {
			allow |= r.profiles
		}
	}
	if b := inUse & block; b != 0 {
		return Blocked, b
	}
	if n := inUse &^ allow; n != 0 {
		return NoRule, n
	}
	return Allowed, inUse
}
