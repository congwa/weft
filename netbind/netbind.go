// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package netbind 把对外套接字绑定到物理网卡，避免内核开启 TUN 后把 weft 自己的流量抓回隧道；
// 并用同样绑定的套接字解析服务器域名，避免得到内核返回的假 IP。
package netbind

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"syscall"
	"time"
)

// cacheFor 内复用上一次选出的网卡。tsubasa 每秒检查一次本地出口，间隔必须短于它。
const cacheFor = 500 * time.Millisecond

var errNoInterface = errors.New("没有找到带默认路由的物理网卡")

// Binder 为套接字选择并绑定网卡。
type Binder struct {
	fixed string // 用户指定的网卡名；空表示自动
	log   *slog.Logger

	mu     sync.Mutex
	cached [2]choice // IPv4、IPv6
	warned string
}

type choice struct {
	ifc *net.Interface
	err error
	at  time.Time
}

// New 建立绑定器。name 为 "auto" 或空时自动选择。
func New(name string, log *slog.Logger) (*Binder, error) {
	b := &Binder{log: log}
	if name != "" && name != "auto" {
		if _, err := net.InterfaceByName(name); err != nil {
			return nil, fmt.Errorf("interface %q: %w", name, err)
		}
		b.fixed = name
	}
	return b, nil
}

// Interface 返回当前用于某个地址族的网卡。
func (b *Binder) Interface(six bool) (*net.Interface, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := &b.cached[0]
	if six {
		c = &b.cached[1]
	}
	if now := time.Now(); c.at.IsZero() || now.Sub(c.at) > cacheFor {
		c.at = now
		if b.fixed != "" {
			c.ifc, c.err = net.InterfaceByName(b.fixed)
		} else {
			c.ifc, c.err = physical(six)
		}
	}
	return c.ifc, c.err
}

// Control 可用作 net.Dialer.Control。目标是回环地址时不绑定。
// 指定了网卡却无法使用时返回错误；自动模式找不到网卡时放行并记录警告。
func (b *Binder) Control(network, address string, c syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil || ap.Addr().Unmap().IsLoopback() {
		return nil
	}
	six := !ap.Addr().Unmap().Is4()
	ifc, err := b.Interface(six)
	if err == nil {
		var opErr error
		if err = c.Control(func(fd uintptr) { opErr = bind(fd, ifc, six) }); err == nil {
			err = opErr
		}
		if err != nil {
			err = fmt.Errorf("绑定网卡 %s: %w", ifc.Name, err)
		}
	}
	if err == nil {
		return nil
	}
	if b.fixed != "" {
		return err
	}
	b.warn(err.Error())
	return nil
}

func (b *Binder) warn(msg string) {
	b.mu.Lock()
	again := b.warned == msg
	b.warned = msg
	b.mu.Unlock()
	if !again {
		b.log.Warn("无法绑定物理网卡；内核开启 TUN 时必须保留进程直连规则", "reason", msg)
	}
}
