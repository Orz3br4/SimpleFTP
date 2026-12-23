package firewall

import "testing"

func TestRules(t *testing.T) {
	const exe = `C:\Tools\SimpleFTP\simpleftp.exe`
	const app = `App=C:\tools\simpleftp\simpleftp.exe|`
	same := func(s string) string { return s }
	for name, c := range map[string]struct {
		rules []string
		inUse int
		want  Status
	}{
		"none":              {nil, public, NoRule},
		"allowed":           {[]string{"v2.10|Action=Allow|Active=TRUE|Dir=In|Protocol=6|Profile=Public|" + app}, public, Allowed},
		"other network":     {[]string{"v2.10|Action=Allow|Active=TRUE|Dir=In|Protocol=6|Profile=Private|" + app}, public, NoRule},
		"one of two":        {[]string{"v2.10|Action=Allow|Active=TRUE|Dir=In|Protocol=6|Profile=Private|" + app}, public | private, NoRule},
		"all networks":      {[]string{"v2.10|Action=Allow|Active=TRUE|Dir=In|" + app}, public | domain, Allowed},
		"block wins":        {[]string{"v2.10|Action=Allow|Active=TRUE|Dir=In|" + app, "v2.10|Action=Block|Active=TRUE|Dir=In|Protocol=6|Profile=Public|" + app}, public, Blocked},
		"disabled block":    {[]string{"v2.10|Action=Allow|Active=TRUE|Dir=In|" + app, "v2.10|Action=Block|Active=FALSE|Dir=In|" + app}, public, Allowed},
		"UDP only":          {[]string{"v2.10|Action=Allow|Active=TRUE|Dir=In|Protocol=17|" + app}, public, NoRule},
		"outgoing":          {[]string{"v2.10|Action=Allow|Active=TRUE|Dir=Out|Protocol=6|" + app}, public, NoRule},
		"other program":     {[]string{`v2.10|Action=Allow|Active=TRUE|Dir=In|Protocol=6|App=C:\other.exe|`}, public, NoRule},
		"by port":           {[]string{"v2.10|Action=Allow|Active=TRUE|Dir=In|Protocol=6|LPort=8000|"}, public, Allowed},
		"other port":        {[]string{"v2.10|Action=Allow|Active=TRUE|Dir=In|Protocol=6|LPort=80|"}, public, NoRule},
		"port range":        {[]string{"v2.10|Action=Allow|Active=TRUE|Dir=In|Protocol=6|LPort2_10=7000-9000|"}, public, Allowed},
		"certain sender":    {[]string{"v2.10|Action=Allow|Active=TRUE|Dir=In|Protocol=6|RA4=10.0.0.1|" + app}, public, NoRule},
		"any app, any port": {[]string{"v2.10|Action=Block|Active=TRUE|Dir=In|Protocol=6|LUser=O:LSD:(A;;CC;;;S-1)|"}, public, NoRule},
	} {
		var rules []rule
		for _, s := range c.rules {
			if r, ok := parseRule(s, exe, 8000, same); ok {
				rules = append(rules, r)
			}
		}
		if got, _ := decide(rules, c.inUse); got != c.want {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}
}
