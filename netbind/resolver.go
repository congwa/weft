// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package netbind

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/netip"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/congwa/weft/core/config"
)

// fake 是 mihomo 与 sing-box 默认的假 IP 网段。
var fake = []netip.Prefix{netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("fc00::/18")}

// Resolver 解析服务器入口。
type Resolver struct {
	lookup func(ctx context.Context, host string) ([]netip.Addr, error)
}

// lookupTimeout 须短于新请求的等待时间，一个不通的域名才不会拖住其他入口。
const lookupTimeout = 4 * time.Second

// NewResolver 同时查询全部给定的 DNS 服务器，采用最先得到的有效结果，
// 因此其中一个不通不会造成延迟；control 用于绑定网卡。
func NewResolver(servers []string, control func(string, string, syscall.RawConn) error) *Resolver {
	d := net.Dialer{Timeout: 2 * time.Second, Control: control}
	each := make([]*net.Resolver, len(servers))
	for i, server := range servers {
		each[i] = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return d.DialContext(ctx, network, server)
		}}
	}
	return &Resolver{func(ctx context.Context, host string) ([]netip.Addr, error) {
		return race(ctx, each, func(ctx context.Context, r *net.Resolver) ([]netip.Addr, error) {
			return r.LookupNetIP(ctx, "ip", host)
		})
	}}
}

// race 对每个来源同时执行 f，返回最先得到的真实地址；全部失败时合并错误。
func race[T any](ctx context.Context, from []T, f func(context.Context, T) ([]netip.Addr, error)) ([]netip.Addr, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		ips []netip.Addr
		err error
	}
	results := make(chan result, len(from))
	for _, v := range from {
		go func() {
			ips, err := f(ctx, v)
			results <- result{real(ips), err}
		}()
	}
	var errs []error
	for range from {
		r := <-results
		if len(r.ips) > 0 {
			return r.ips, nil
		}
		if r.err == nil {
			r.err = errOnlyFake
		}
		errs = append(errs, r.err)
	}
	return nil, errors.Join(errs...)
}

var errOnlyFake = errors.New("只得到假 IP；请检查 bootstrap_dns 是否被内核接管")

// SystemResolver 使用系统 DNS，供没有 TUN 的中转机使用。
func SystemResolver() *Resolver {
	return &Resolver{func(ctx context.Context, host string) ([]netip.Addr, error) {
		return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	}}
}

// ResolverFunc 用 lookup 代替 DNS 查询。
func ResolverFunc(lookup func(ctx context.Context, host string) ([]netip.Addr, error)) *Resolver {
	return &Resolver{lookup}
}

func (r *Resolver) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	ips, err := r.lookup(ctx, strings.TrimSuffix(host, ".")+".") // 结尾的点阻止追加搜索域
	if err == nil {
		if ips = real(ips); len(ips) == 0 {
			err = errOnlyFake
		}
	}
	if err != nil {
		return nil, fmt.Errorf("解析 %s: %w", host, err)
	}
	return ips, nil
}

// Moved 表示 entry 不指向（或不再指向）addr。解析失败时返回 false：不能因为 DNS 故障放弃可用的地址。
func (r *Resolver) Moved(ctx context.Context, entry string, addr netip.Addr) bool {
	e, err := config.ParseEndpoint(entry)
	if err != nil {
		return false
	}
	if ip, err := netip.ParseAddr(e.Host); err == nil {
		return ip.Unmap() != addr.Unmap()
	}
	ips, err := r.resolve(ctx, e.Host)
	return err == nil && !slices.Contains(ips, addr.Unmap())
}

// Endpoint 把一个入口解析为地址，优先 IPv4；端口范围内随机取一个。
func (r *Resolver) Endpoint(ctx context.Context, entry string) (*net.UDPAddr, error) {
	e, err := config.ParseEndpoint(entry)
	if err != nil {
		return nil, err
	}
	port := e.First + uint16(rand.IntN(int(e.Last-e.First)+1))
	if ip, err := netip.ParseAddr(e.Host); err == nil {
		return net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip.Unmap(), port)), nil
	}
	ips, err := r.resolve(ctx, e.Host)
	if err != nil {
		return nil, err
	}
	return net.UDPAddrFromAddrPort(netip.AddrPortFrom(pick(ips), port)), nil
}

// real 去掉假 IP，并把映射地址还原为 IPv4。
func real(ips []netip.Addr) []netip.Addr {
	var out []netip.Addr
	for _, ip := range ips {
		ip = ip.Unmap()
		if !slices.ContainsFunc(fake, func(p netip.Prefix) bool { return p.Contains(ip) }) {
			out = append(out, ip)
		}
	}
	return out
}

// pick 随机取一个地址，优先 IPv4；ips 不能为空。
func pick(ips []netip.Addr) netip.Addr {
	if four := slices.DeleteFunc(slices.Clone(ips), func(ip netip.Addr) bool { return !ip.Is4() }); len(four) > 0 {
		ips = four
	}
	return ips[rand.IntN(len(ips))]
}
