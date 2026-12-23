// SPDX-License-Identifier: GPL-3.0-or-later

package outbound

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"time"

	"github.com/congwa/weft/core/config"
	"github.com/congwa/weft/kernel"

	"github.com/metacubex/mihomo/common/structure"
	"github.com/metacubex/mihomo/component/dialer"
	"github.com/metacubex/mihomo/component/resolver"
	C "github.com/metacubex/mihomo/constant"
	"github.com/metacubex/mihomo/log"
)

type Weft struct {
	*Base
	node *kernel.Node
}

type WeftOption struct {
	BasicOption
	Name          string   `proxy:"name"`
	User          string   `proxy:"user"`
	Password      string   `proxy:"password"`
	ChainPassword string   `proxy:"chain-password,omitempty"`
	Entries       []string `proxy:"entries"`
	Paths         int      `proxy:"paths,omitempty"`
	Hop           string   `proxy:"hop,omitempty"`
	AlwaysOn      bool     `proxy:"always-on,omitempty"`
	Look          string   `proxy:"look,omitempty"`
	LookName      string   `proxy:"look-name,omitempty"`
}

// ParseWeft 由 adapter.ParseProxy 调用。
func ParseWeft(decoder *structure.Decoder, mapping map[string]any, basic BasicOption) (ProxyAdapter, error) {
	option := &WeftOption{BasicOption: basic}
	if err := decoder.Decode(mapping, option); err != nil {
		return nil, err
	}
	return NewWeft(*option)
}

func NewWeft(option WeftOption) (*Weft, error) {
	if option.DialerProxy != "" {
		return nil, errors.New("weft 不支持 dialer-proxy；经过中转请使用 weft relay 与 chain-password")
	}
	var addr string
	if len(option.Entries) > 0 {
		addr = option.Entries[0]
	}
	w := &Weft{Base: NewBase(BaseOption{
		Name: option.Name, Addr: addr, Type: C.Weft, ProviderName: option.ProviderName, UDP: true,
		Interface: option.Interface, RoutingMark: option.RoutingMark, Prefer: option.IPVersion,
	})}
	opts := []dialer.Option{dialer.WithInterface(option.Interface), dialer.WithRoutingMark(option.RoutingMark)}
	node, err := kernel.New(kernel.Options{
		Node: config.Node{
			Name: option.Name, User: option.User, Password: option.Password, ChainPassword: option.ChainPassword,
			Entries: option.Entries, Paths: option.Paths, Hop: option.Hop, AlwaysOn: option.AlwaysOn,
			Look: option.Look, LookName: option.LookName,
		},
		Resolve: weftResolve(option.IPVersion),
		Control: dialer.WeftControl(opts...),
		Binding: dialer.WeftBinding(opts...),
		Log:     kernel.Logger(weftLog),
		// 以上都只取决于这几项；它们相同的节点在重载配置后沿用原来的会话。
		Share: fmt.Sprintf("%s/%d/%d", option.Interface, option.RoutingMark, option.IPVersion),
	})
	if err != nil {
		return nil, err
	}
	w.node = node
	if option.AlwaysOn {
		// 解析配置时 DNS 与 TUN 尚未就绪，而且 mihomo -t 也会走到这里。
		time.AfterFunc(2*time.Second, node.Start)
	}
	return w, nil
}

func weftResolve(prefer C.DNSPrefer) func(context.Context, string) ([]netip.Addr, error) {
	return func(ctx context.Context, host string) ([]netip.Addr, error) {
		r := resolver.ProxyServerHostResolver
		switch prefer {
		case C.IPv4Only:
			return resolver.LookupIPv4WithResolver(ctx, host, r)
		case C.IPv6Only:
			return resolver.LookupIPv6WithResolver(ctx, host, r)
		}
		ips, err := resolver.LookupIPWithResolver(ctx, host, r)
		if _, six := resolver.SortationAddr(ips); prefer == C.IPv6Prefer && len(six) > 0 {
			return six, nil
		}
		return ips, err
	}
}

func weftLog(level slog.Level, line string) {
	switch {
	case level >= slog.LevelWarn:
		log.Warnln("%s", line)
	case level >= slog.LevelInfo:
		log.Infoln("%s", line)
	default:
		log.Debugln("%s", line)
	}
}

// DialContext implements C.ProxyAdapter
func (w *Weft) DialContext(ctx context.Context, metadata *C.Metadata) (C.Conn, error) {
	c, err := w.node.DialTCP(ctx, metadata.String(), metadata.DstPort)
	if err != nil {
		return nil, err
	}
	return NewConn(c, w), nil
}

// ListenPacketContext implements C.ProxyAdapter
func (w *Weft) ListenPacketContext(ctx context.Context, metadata *C.Metadata) (C.PacketConn, error) {
	if err := w.ResolveUDP(ctx, metadata); err != nil {
		return nil, err
	}
	pc, err := w.node.ListenPacket(ctx)
	if err != nil {
		return nil, err
	}
	return NewPacketConn(pc, w), nil
}

// Close implements C.ProxyAdapter。mihomo 在垃圾回收的终结器中调用它，因此不能阻塞。
func (w *Weft) Close() error {
	go func() { _ = w.node.Close() }()
	return nil
}
