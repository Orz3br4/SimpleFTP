package netutil

import (
	"syscall"
	"unsafe"
)

// Interface types from ipifcons.h.
const (
	ifTypeEthernet = 6
	ifTypeWiFi     = 71
)

// osKinds asks Windows for the type of each interface, by index. Names are no
// use here: users can rename adapters and they are translated.
func osKinds() map[int]Kind {
	size := uint32(16 << 10)
	for range 3 { // the needed size can grow between calls
		buf := make([]syscall.IpAdapterInfo, size/uint32(unsafe.Sizeof(syscall.IpAdapterInfo{}))+1)
		size = uint32(len(buf)) * uint32(unsafe.Sizeof(buf[0]))
		err := syscall.GetAdaptersInfo(&buf[0], &size)
		if err == syscall.ERROR_BUFFER_OVERFLOW {
			continue
		}
		if err != nil {
			return nil
		}
		kinds := map[int]Kind{}
		for a := &buf[0]; a != nil; a = a.Next {
			switch a.Type {
			case ifTypeWiFi:
				kinds[int(a.Index)] = KindWiFi
			case ifTypeEthernet:
				kinds[int(a.Index)] = KindWired
			}
		}
		return kinds
	}
	return nil
}
