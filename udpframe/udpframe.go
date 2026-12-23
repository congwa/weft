// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package udpframe 定义 UDP 在包通道内的封装格式，以及两端共用的内部地址规则。
//
// 每个包是一个完整的 IPv6 包，下一头部为 253（RFC 3692 实验用途）。使用 IPv6 头是因为
// tsubasa 按内部 IP 区分客户端并校验归属。格式见 docs/udpframe.md。
package udpframe

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"net/netip"

	"github.com/congwa/weft/address"
)

const (
	// Version 是封装格式版本。
	Version = 1

	ipHeader  = 40
	headerLen = ipHeader + 6
	protocol  = 253
	maxPacket = 65535
)

// Type 是包类型。
type Type uint8

const (
	// Data 携带一个 UDP 数据报。
	Data Type = 1
	// Close 表示关联已关闭，对端应释放资源。
	Close Type = 2
)

var (
	// ErrInvalid 表示不是本格式的包。
	ErrInvalid = errors.New("udpframe: 无效的包")
	// ErrTooLarge 表示数据报装不进一个包。
	ErrTooLarge = errors.New("udpframe: 数据报过大")
)

// ServerAddr 是出口的固定内部地址，不属于任何用户前缀（见 UserPrefix）。
var ServerAddr = netip.MustParseAddr("fd77:6566:7400::1")

var serverPrefix = netip.PrefixFrom(ServerAddr, 64).Masked()

// UserPrefix 返回用户的内部地址前缀。两端各自由用户名算出，无须分配。
func UserPrefix(user string) netip.Prefix {
	h := sha256.Sum256([]byte("weft user prefix v1\x00" + user))
	var a [16]byte
	a[0] = 0xfd
	copy(a[1:8], h[:7])
	p := netip.PrefixFrom(netip.AddrFrom16(a), 64)
	if p == serverPrefix { // 概率可忽略，仍须保证不与出口地址重叠
		a[7] ^= 1
		p = netip.PrefixFrom(netip.AddrFrom16(a), 64)
	}
	return p
}

// RandomAddr 在用户前缀内随机取一个设备地址。
func RandomAddr(user string) netip.Addr {
	a := UserPrefix(user).Addr().As16()
	_, _ = rand.Read(a[8:]) // Go 保证成功，失败时直接终止进程
	a[15] |= 1              // 避开全零的子网任播地址
	return netip.AddrFrom16(a)
}

// Frame 是解码后的包。Payload 指向输入的缓冲区。
type Frame struct {
	Src, Dst netip.Addr // 内部地址
	Type     Type
	ID       uint32          // 关联 ID
	Peer     address.Address // 客户端发出时是目标，出口发回时是来源
	Payload  []byte
}

// Encode 编码一个包。Close 类型忽略 Peer 与 Payload。
func Encode(f Frame) ([]byte, error) {
	if !f.Src.Is6() || !f.Dst.Is6() {
		return nil, ErrInvalid
	}
	size := headerLen
	if f.Type == Data {
		size += 1 + 1 + 255 + 2 + len(f.Payload)
	}
	b := make([]byte, headerLen, size)
	b[0] = 6 << 4
	b[6], b[7] = protocol, 64
	src, dst := f.Src.As16(), f.Dst.As16()
	copy(b[8:24], src[:])
	copy(b[24:40], dst[:])
	b[40], b[41] = Version, byte(f.Type)
	binary.BigEndian.PutUint32(b[42:], f.ID)
	switch f.Type {
	case Data:
		var err error
		if b, err = f.Peer.Append(b); err != nil {
			return nil, err
		}
		b = append(b, f.Payload...)
	case Close:
	default:
		return nil, ErrInvalid
	}
	if len(b) > maxPacket {
		return nil, ErrTooLarge
	}
	binary.BigEndian.PutUint16(b[4:], uint16(len(b)-ipHeader))
	return b, nil
}

// Decode 解码一个包。
func Decode(b []byte) (Frame, error) {
	if len(b) < headerLen || b[0]>>4 != 6 || b[6] != protocol || b[40] != Version ||
		int(binary.BigEndian.Uint16(b[4:])) != len(b)-ipHeader {
		return Frame{}, ErrInvalid
	}
	f := Frame{
		Src:  netip.AddrFrom16([16]byte(b[8:24])),
		Dst:  netip.AddrFrom16([16]byte(b[24:40])),
		Type: Type(b[41]),
		ID:   binary.BigEndian.Uint32(b[42:]),
	}
	switch f.Type {
	case Close:
		return f, nil
	case Data:
		peer, n, err := address.Parse(b[headerLen:])
		if err != nil {
			return Frame{}, err
		}
		f.Peer, f.Payload = peer, b[headerLen+n:]
		return f, nil
	}
	return Frame{}, ErrInvalid
}
