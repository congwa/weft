// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package exit 是出口的目标侧：代客户端连接 TCP 目标，并为 UDP 关联提供用户态全锥形 NAT。
package exit

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"syscall"
	"time"
)

// Policy 决定客户端可以访问哪些目标地址。检查总在域名解析之后进行，
// 因此指向内网的域名同样会被拒绝。
type Policy struct {
	Allow []netip.Prefix // 从默认拒绝的网段中放行
	// Own 判断一个地址是否属于出口自身。经由自身的公网地址连接等同于访问回环，
	// 会绕过外部防火墙，因此默认拒绝。nil 表示不判断。
	Own func(netip.Addr) bool
	// Refused 在拒绝一个目标时调用，用于记录日志。
	Refused func(error)
}

// OwnAddrs 返回判断本机地址的函数；地址列表每 10 秒刷新一次。
func OwnAddrs() func(netip.Addr) bool {
	var mu sync.Mutex
	var own map[netip.Addr]bool
	var at time.Time
	return func(ip netip.Addr) bool {
		mu.Lock()
		defer mu.Unlock()
		if own == nil || time.Since(at) > 10*time.Second {
			if list, err := net.InterfaceAddrs(); err == nil {
				own = make(map[netip.Addr]bool, len(list))
				for _, a := range list {
					if p, err := netip.ParsePrefix(a.String()); err == nil {
						own[p.Addr().Unmap().WithZone("")] = true
					}
				}
			}
			at = time.Now()
		}
		return own[ip]
	}
}

func prefixes(s ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(s))
	for i, v := range s {
		out[i] = netip.MustParsePrefix(v)
	}
	return out
}

// denied 是默认拒绝的网段：都属于出口服务器自身或其内部网络，不是互联网目标。
var denied = prefixes(
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
	"172.16.0.0/12", "192.0.0.0/24", "192.168.0.0/16", "198.18.0.0/15", "224.0.0.0/3",
	"64:ff9b:1::/48", "::ffff:0:0:0/96", // 只在本地使用的 IPv4 转换前缀
	"::/128", "::1/128", "fc00::/7", "fe80::/10", "fec0::/10", "ff00::/8",
)

var (
	nat64  = netip.MustParsePrefix("64:ff9b::/96")
	sixTo4 = netip.MustParsePrefix("2002::/16")
	compat = netip.MustParsePrefix("::/96")
)

// Check 返回 ip 不可访问的原因；可访问时返回 nil。
func (p Policy) Check(ip netip.Addr) error {
	ip = ip.Unmap().WithZone("")
	if !ip.IsValid() {
		return fmt.Errorf("exit: 目标地址无效")
	}
	if contains(p.Allow, ip) {
		return nil
	}
	if contains(denied, ip) {
		return fmt.Errorf("exit: 拒绝访问内部地址 %v", ip)
	}
	if p.Own != nil && p.Own(ip) {
		return fmt.Errorf("exit: 拒绝访问出口自身的地址 %v；需要时把它加入 allow_private", ip)
	}
	// 内嵌 IPv4 的过渡地址按其中的 IPv4 判断，否则可以借它绕过限制。
	if v := ip.As16(); ip.Is6() {
		var inner netip.Addr
		switch {
		case nat64.Contains(ip), compat.Contains(ip):
			inner = netip.AddrFrom4([4]byte(v[12:16]))
		case sixTo4.Contains(ip):
			inner = netip.AddrFrom4([4]byte(v[2:6]))
		default:
			return nil
		}
		return p.Check(inner)
	}
	return nil
}

// admit 与 Check 相同，并报告被拒绝的目标。
func (p Policy) admit(ip netip.Addr) error {
	err := p.Check(ip)
	if err != nil && p.Refused != nil {
		p.Refused(err)
	}
	return err
}

func contains(list []netip.Prefix, ip netip.Addr) bool {
	for _, p := range list {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

func (p Policy) control(_, addr string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(addr)
	if err != nil {
		return err
	}
	return p.admit(ap.Addr())
}

// Dial 连接目标。域名在这里解析，得到的每个地址在连接前都要通过检查。
func (p Policy) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	d := net.Dialer{Timeout: 10 * time.Second, Control: p.control}
	return d.DialContext(ctx, network, addr)
}
