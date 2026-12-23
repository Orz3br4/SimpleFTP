package firewall

import (
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var ruleKeys = []string{
	`SYSTEM\CurrentControlSet\Services\SharedAccess\Parameters\FirewallPolicy\FirewallRules`,
	`SOFTWARE\Policies\Microsoft\WindowsFirewall\FirewallRules`, // set by the organisation
}

// Check reports whether other devices can connect to exe on port over the
// kinds of network in use now, and names the kinds the answer is about.
func Check(exe string, port int) (Status, string) {
	inUse, ok := activeProfiles()
	if !ok {
		return Unknown, ""
	}
	if inUse == 0 { // no network, or the firewall is off
		return Allowed, ""
	}
	expand := func(s string) string {
		if e, err := registry.ExpandString(s); err == nil {
			return e
		}
		return s
	}
	var rules []rule
	for i, path := range ruleKeys {
		k, err := registry.OpenKey(registry.LOCAL_MACHINE, path, registry.QUERY_VALUE)
		if err != nil {
			if i == 0 {
				return Unknown, ""
			}
			continue // no such policy
		}
		names, _ := k.ReadValueNames(0)
		for _, n := range names {
			if v, _, err := k.GetStringValue(n); err == nil {
				if r, ok := parseRule(v, exe, port, expand); ok {
					rules = append(rules, r)
				}
			}
		}
		k.Close()
	}
	st, p := decide(rules, inUse)
	return st, profileNames(p)
}

var (
	ole32            = windows.NewLazySystemDLL("ole32.dll")
	coCreateInstance = ole32.NewProc("CoCreateInstance")

	clsidFwPolicy2 = windows.GUID{Data1: 0xE2B3C97F, Data2: 0x6AE1, Data3: 0x41AC, Data4: [8]byte{0x81, 0x7A, 0xF6, 0xF9, 0x21, 0x66, 0xD7, 0xDD}}
	iidFwPolicy2   = windows.GUID{Data1: 0x98325047, Data2: 0xC671, Data3: 0x4174, Data4: [8]byte{0x8D, 0x81, 0xDE, 0xFC, 0xD3, 0xF0, 0x31, 0x86}}
)

// fwPolicy2 is the COM interface INetFwPolicy2. The first seven methods are
// those of IUnknown and IDispatch; only the start of the table is declared.
type fwPolicy2 struct {
	vtbl *struct {
		_                      [2]uintptr
		release                uintptr
		_                      [4]uintptr
		getCurrentProfileTypes uintptr
		getFirewallEnabled     uintptr
	}
}

// activeProfiles returns the types of the connected networks for which the
// firewall is on.
func activeProfiles() (profiles int, ok bool) {
	runtime.LockOSThread() // COM is set up per thread
	defer runtime.UnlockOSThread()
	// S_FALSE (already set up) also counts and needs its CoUninitialize.
	if err := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED); err == nil || err == syscall.Errno(1) {
		defer windows.CoUninitialize()
	}
	var p *fwPolicy2
	const inprocServer = 1
	if hr, _, _ := coCreateInstance.Call(uintptr(unsafe.Pointer(&clsidFwPolicy2)), 0, inprocServer,
		uintptr(unsafe.Pointer(&iidFwPolicy2)), uintptr(unsafe.Pointer(&p))); int32(hr) < 0 || p == nil {
		return 0, false
	}
	defer syscall.SyscallN(p.vtbl.release, uintptr(unsafe.Pointer(p)))
	var types int32
	if hr, _, _ := syscall.SyscallN(p.vtbl.getCurrentProfileTypes, uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&types))); int32(hr) < 0 {
		return 0, false
	}
	for _, t := range []int32{domain, private, public} {
		if types&t == 0 {
			continue
		}
		var on int16 // VARIANT_BOOL
		if hr, _, _ := syscall.SyscallN(p.vtbl.getFirewallEnabled, uintptr(unsafe.Pointer(p)), uintptr(t), uintptr(unsafe.Pointer(&on))); int32(hr) < 0 {
			return 0, false
		}
		if on != 0 {
			profiles |= int(t)
		}
	}
	return profiles, true
}
