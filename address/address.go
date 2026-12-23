// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package address 表示一个代理目标（域名或 IP 加端口），并提供 SOCKS5 地址格式的编解码。
// 域名始终保留原样，由出口解析。
package address

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
)

// Address 是一个目标。IP 有效时忽略 Host。
type Address struct {
	Host string
	IP   netip.Addr
	Port uint16
}

const (
	typeIPv4   = 1
	typeDomain = 3
	typeIPv6   = 4
)

var (
	// ErrShort 表示数据不足以包含一个完整地址。
	ErrShort = errors.New("address: 数据不完整")
	// ErrType 表示未知的地址类型。
	ErrType = errors.New("address: 未知的地址类型")
	// ErrHost 表示域名为空、过长或含有非法字符。
	ErrHost = errors.New("address: 域名无效")
)

// FromAddrPort 由 IP 和端口构造地址；IPv4 映射地址还原为 IPv4。
func FromAddrPort(ap netip.AddrPort) Address {
	return Address{IP: ap.Addr().Unmap().WithZone(""), Port: ap.Port()}
}

// New 由主机和端口构造地址；主机是 IP 字面量时按 IP 处理。
func New(host string, port uint16) (Address, error) {
	if ip, err := netip.ParseAddr(host); err == nil {
		return Address{IP: ip.Unmap().WithZone(""), Port: port}, nil
	}
	if !validHost(host) {
		return Address{}, ErrHost
	}
	return Address{Host: host, Port: port}, nil
}

// validHost 只拦截会破坏「主机:端口」拼接或日志的内容，其余交给出口的解析器判断。
func validHost(h string) bool {
	if len(h) == 0 || len(h) > 255 {
		return false
	}
	for i := 0; i < len(h); i++ {
		if c := h[i]; c <= ' ' || c == 0x7f || c == ':' || c == '/' || c == '[' || c == ']' || c == '%' {
			return false
		}
	}
	return true
}

// IsDomain 表示目标是否为域名。
func (a Address) IsDomain() bool { return !a.IP.IsValid() }

// AddrPort 返回 IP 目标的地址端口；域名目标返回无效值。
func (a Address) AddrPort() netip.AddrPort { return netip.AddrPortFrom(a.IP, a.Port) }

func (a Address) String() string {
	host := a.Host
	if a.IP.IsValid() {
		host = a.IP.String()
	}
	return net.JoinHostPort(host, strconv.Itoa(int(a.Port)))
}

// Append 把地址按 SOCKS5 格式追加到 b。
func (a Address) Append(b []byte) ([]byte, error) {
	switch {
	case a.IP.Is4() || a.IP.Is4In6():
		v := a.IP.Unmap().As4()
		b = append(append(b, typeIPv4), v[:]...)
	case a.IP.Is6():
		v := a.IP.As16()
		b = append(append(b, typeIPv6), v[:]...)
	default:
		if !validHost(a.Host) {
			return b, ErrHost
		}
		b = append(append(b, typeDomain, byte(len(a.Host))), a.Host...)
	}
	return binary.BigEndian.AppendUint16(b, a.Port), nil
}

// Parse 从 b 开头解析一个 SOCKS5 格式地址，返回地址与占用的字节数。
func Parse(b []byte) (Address, int, error) {
	if len(b) < 1 {
		return Address{}, 0, ErrShort
	}
	var n int
	switch b[0] {
	case typeIPv4:
		n = 1 + 4
	case typeIPv6:
		n = 1 + 16
	case typeDomain:
		if len(b) < 2 {
			return Address{}, 0, ErrShort
		}
		n = 2 + int(b[1])
	default:
		return Address{}, 0, fmt.Errorf("%w: %d", ErrType, b[0])
	}
	if len(b) < n+2 {
		return Address{}, 0, ErrShort
	}
	port := binary.BigEndian.Uint16(b[n:])
	if b[0] == typeDomain {
		// 有的客户端把 IP 字面量当域名发送，New 会还原。
		a, err := New(string(b[2:n]), port)
		return a, n + 2, err
	}
	ip, _ := netip.AddrFromSlice(b[1:n])
	return Address{IP: ip.Unmap(), Port: port}, n + 2, nil
}
