// SPDX-License-Identifier: GPL-3.0-or-later

package dialer

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"syscall"
)

// WeftControl 按与其他出站相同的规则绑定套接字，用于自行创建套接字的协议。
func WeftControl(options ...Option) func(network, address string, c syscall.RawConn) error {
	return func(network, address string, c syscall.RawConn) error {
		if DefaultSocketHook != nil {
			return DefaultSocketHook(network, address, c)
		}
		to, err := netip.ParseAddrPort(address)
		if err != nil {
			return err
		}
		name, mark := weftPlace(to.Addr().Unmap(), options)
		var d net.Dialer
		if name != "" {
			if err := bindIfaceToDialer(name, &d, network, to.Addr().Unmap()); err != nil {
				return err
			}
		}
		if mark != 0 {
			bindMarkToDialer(mark, &d, network, to.Addr().Unmap())
		}
		switch {
		case d.ControlContext != nil:
			return d.ControlContext(context.Background(), network, address, c)
		case d.Control != nil:
			return d.Control(network, address, c)
		}
		return nil
	}
}

// WeftBinding 描述 WeftControl 会把发往 to 的套接字绑定到哪里。开关 TUN 或换网卡后它会变化。
func WeftBinding(options ...Option) func(to netip.Addr) string {
	return func(to netip.Addr) string {
		if DefaultSocketHook != nil {
			return "hook"
		}
		name, mark := weftPlace(to, options)
		return fmt.Sprintf("%s/%d", name, mark)
	}
}

func weftPlace(to netip.Addr, options []Option) (name string, mark int) {
	opt := applyOptions(options...)
	if name = opt.interfaceName; name == "" {
		name = DefaultInterface.Load()
	}
	if name == "" {
		if finder := DefaultInterfaceFinder.Load(); finder != nil {
			name = finder.FindInterfaceName(to)
		}
	}
	if mark = opt.routingMark; mark == 0 {
		mark = int(DefaultRoutingMark.Load())
	}
	return name, mark
}
