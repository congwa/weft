// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package netbind

import (
	"net"
	"strings"

	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

// physical 返回默认路由所在的物理网卡。有 VPN 时主默认路由可能指向 utun，
// 而物理网卡的默认路由带 IFSCOPE 标志，因此后者作为备选。
func physical(six bool) (*net.Interface, error) {
	family := unix.AF_INET
	if six {
		family = unix.AF_INET6
	}
	rib, err := route.FetchRIB(family, route.RIBTypeRoute, 0)
	if err != nil {
		return nil, err
	}
	msgs, err := route.ParseRIB(route.RIBTypeRoute, rib)
	if err != nil {
		return nil, err
	}
	var scoped *net.Interface
	for _, m := range msgs {
		r, ok := m.(*route.RouteMessage)
		if !ok || r.Flags&unix.RTF_UP == 0 || r.Flags&unix.RTF_GATEWAY == 0 || !isDefault(r.Addrs) {
			continue
		}
		ifc, err := net.InterfaceByIndex(r.Index)
		if err != nil || virtual(ifc) {
			continue
		}
		if r.Flags&unix.RTF_IFSCOPE == 0 {
			return ifc, nil
		}
		if scoped == nil {
			scoped = ifc
		}
	}
	if scoped == nil {
		return nil, errNoInterface
	}
	return scoped, nil
}

func isDefault(addrs []route.Addr) bool {
	if len(addrs) <= unix.RTAX_NETMASK {
		return false
	}
	switch d := addrs[unix.RTAX_DST].(type) {
	case *route.Inet4Addr:
		m, ok := addrs[unix.RTAX_NETMASK].(*route.Inet4Addr)
		return d.IP == [4]byte{} && (!ok || m.IP == [4]byte{})
	case *route.Inet6Addr:
		m, ok := addrs[unix.RTAX_NETMASK].(*route.Inet6Addr)
		return d.IP == [16]byte{} && (!ok || m.IP == [16]byte{})
	}
	return false
}

func virtual(ifc *net.Interface) bool {
	for _, p := range []string{"utun", "tun", "tap", "ipsec", "gif", "stf"} {
		if strings.HasPrefix(ifc.Name, p) {
			return true
		}
	}
	return ifc.Flags&net.FlagUp == 0
}

func bind(fd uintptr, ifc *net.Interface, six bool) error {
	if six {
		return unix.SetsockoptInt(int(fd), unix.IPPROTO_IPV6, unix.IPV6_BOUND_IF, ifc.Index)
	}
	return unix.SetsockoptInt(int(fd), unix.IPPROTO_IP, unix.IP_BOUND_IF, ifc.Index)
}
