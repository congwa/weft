// SPDX-License-Identifier: GPL-3.0-or-later

package dialer

import (
	"context"
	"net/netip"
	"syscall"

	"github.com/sagernet/sing-box/option"
	E "github.com/sagernet/sing/common/exceptions"
)

// NewWeftControl 按与其他出站相同的规则绑定套接字，用于自行创建套接字的协议。
func NewWeftControl(ctx context.Context, options option.DialerOptions) (func(network, address string, c syscall.RawConn) error, error) {
	if options.Detour != "" {
		return nil, E.New("weft does not support `detour`; use weft relay with `chain_password`")
	}
	if options.NetNs != "" || options.Inet4BindAddress != nil || options.Inet6BindAddress != nil {
		return nil, E.New("weft does not support `netns`, `inet4_bind_address` and `inet6_bind_address`; use `bind_interface`")
	}
	d, err := NewDefault(ctx, options)
	if err != nil {
		return nil, err
	}
	return func(network, address string, c syscall.RawConn) error {
		control := d.udpDialer4.Control
		if to, err := netip.ParseAddrPort(address); err == nil && !to.Addr().Unmap().Is4() {
			control = d.udpDialer6.Control
		}
		if control == nil {
			return nil
		}
		return control(network, address, c)
	}, nil
}
