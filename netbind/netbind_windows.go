// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package netbind

import (
	"encoding/binary"
	"net"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	ifTypeEthernet = 6
	ifTypeWiFi     = 71
	ifTypeWWAN     = 243
	ifTypeWWAN2    = 244

	ipUnicastIF   = 31
	ipv6UnicastIF = 31
)

// physical 返回有默认网关、接口跃点数最低的以太网、Wi-Fi 或移动网卡。
// Wintun 的类型是 53（虚拟），不在其列。
func physical(six bool) (*net.Interface, error) {
	family := uint32(windows.AF_INET)
	if six {
		family = windows.AF_INET6
	}
	size := uint32(15 << 10)
	var buf []byte
	for range 4 {
		buf = make([]byte, size)
		err := windows.GetAdaptersAddresses(family, windows.GAA_FLAG_INCLUDE_GATEWAYS, 0,
			(*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])), &size)
		if err == nil {
			break
		}
		if err != windows.ERROR_BUFFER_OVERFLOW {
			return nil, err
		}
		buf = nil
	}
	if buf == nil {
		return nil, windows.ERROR_BUFFER_OVERFLOW
	}
	best, bestMetric := 0, uint32(0)
	for a := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])); a != nil; a = a.Next {
		switch a.IfType {
		case ifTypeEthernet, ifTypeWiFi, ifTypeWWAN, ifTypeWWAN2:
		default:
			continue
		}
		if a.OperStatus != windows.IfOperStatusUp || a.FirstGatewayAddress == nil {
			continue
		}
		index, metric := int(a.IfIndex), a.Ipv4Metric
		if six {
			index, metric = int(a.Ipv6IfIndex), a.Ipv6Metric
		}
		if index != 0 && (best == 0 || metric < bestMetric) {
			best, bestMetric = index, metric
		}
	}
	if best == 0 {
		return nil, errNoInterface
	}
	return net.InterfaceByIndex(best)
}

func bind(fd uintptr, ifc *net.Interface, six bool) error {
	if six {
		return windows.SetsockoptInt(windows.Handle(fd), windows.IPPROTO_IPV6, ipv6UnicastIF, ifc.Index)
	}
	// IPv4 的接口序号须为网络字节序。
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(ifc.Index))
	return windows.SetsockoptInt(windows.Handle(fd), windows.IPPROTO_IP, ipUnicastIF, int(binary.NativeEndian.Uint32(b[:])))
}
