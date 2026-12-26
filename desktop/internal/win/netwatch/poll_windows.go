//go:build windows

package netwatch

import (
	"net"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// Poll inspects Windows network adapters and the icssvc Mobile Hotspot service.
func Poll() Snapshot {
	icssvcRunning := isServiceRunning("icssvc")
	adapters := listAdapters()
	return Evaluate(icssvcRunning, adapters)
}

func isServiceRunning(name string) bool {
	m, err := mgr.Connect()
	if err != nil {
		return false
	}
	defer func() {
		// Ignore SCM disconnect errors after reading service state.
		_ = m.Disconnect()
	}()
	s, err := m.OpenService(name)
	if err != nil {
		return false
	}
	defer func() {
		// Ignore service handle close errors after reading service state.
		_ = s.Close()
	}()
	st, err := s.Query()
	if err != nil {
		return false
	}
	return st.State == svc.Running
}

func listAdapters() []AdapterInfo {
	const flags = windows.GAA_FLAG_SKIP_ANYCAST | windows.GAA_FLAG_SKIP_MULTICAST | windows.GAA_FLAG_SKIP_DNS_SERVER
	size := uint32(16 * 1024)
	var buf []byte
	ok := false
	for i := 0; i < 3; i++ {
		buf = make([]byte, size)
		err := windows.GetAdaptersAddresses(windows.AF_INET, flags, 0, (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])), &size)
		if err == nil {
			ok = true
			break
		}
		if err != syscall.ERROR_BUFFER_OVERFLOW {
			return nil
		}
		if size == 0 || size > 4*1024*1024 {
			return nil
		}
	}
	if !ok || len(buf) == 0 {
		return nil
	}

	var out []AdapterInfo
	for aa := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])); aa != nil; aa = aa.Next {
		info := AdapterInfo{
			Description: windows.UTF16PtrToString(aa.Description),
			Up:          aa.OperStatus == windows.IfOperStatusUp,
		}
		for ua := aa.FirstUnicastAddress; ua != nil; ua = ua.Next {
			if ua.Address.Sockaddr == nil {
				continue
			}
			sa, err := ua.Address.Sockaddr.Sockaddr()
			if err != nil {
				continue
			}
			if sa4, ok := sa.(*syscall.SockaddrInet4); ok {
				info.IPv4Addrs = append(info.IPv4Addrs, net.IP(sa4.Addr[:]).String())
			}
		}
		out = append(out, info)
	}
	return out
}
