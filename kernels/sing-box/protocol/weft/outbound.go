// SPDX-License-Identifier: GPL-3.0-or-later

package weft

import (
	"context"
	"log/slog"
	"net"
	"net/netip"

	"github.com/congwa/weft/core/config"
	"github.com/congwa/weft/kernel"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/adapter/outbound"
	"github.com/sagernet/sing-box/common/dialer"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/buf"
	"github.com/sagernet/sing/common/bufio"
	E "github.com/sagernet/sing/common/exceptions"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/service"
)

const typeWeft = "weft"

// Options 是 weft 出站的配置。
type Options struct {
	option.DialerOptions
	User          string   `json:"user"`
	Password      string   `json:"password"`
	ChainPassword string   `json:"chain_password,omitempty"`
	Entries       []string `json:"entries"`
	Paths         int      `json:"paths,omitempty"`
	Hop           string   `json:"hop,omitempty"`
	AlwaysOn      bool     `json:"always_on,omitempty"`
	Look          string   `json:"look,omitempty"`
	LookName      string   `json:"look_name,omitempty"`
}

func RegisterOutbound(registry *outbound.Registry) {
	outbound.Register[Options](registry, typeWeft, NewOutbound)
}

type Outbound struct {
	outbound.Adapter
	logger log.ContextLogger
	node   *kernel.Node
}

func NewOutbound(ctx context.Context, _ adapter.Router, logger log.ContextLogger, tag string, options Options) (adapter.Outbound, error) {
	control, err := dialer.NewWeftControl(ctx, options.DialerOptions)
	if err != nil {
		return nil, err
	}
	resolve, err := newResolve(ctx, options)
	if err != nil {
		return nil, err
	}
	node, err := kernel.New(kernel.Options{
		Node: config.Node{
			Name: tag, User: options.User, Password: options.Password, ChainPassword: options.ChainPassword,
			Entries: options.Entries, Paths: options.Paths, Hop: options.Hop, AlwaysOn: options.AlwaysOn,
			Look: options.Look, LookName: options.LookName,
		},
		Resolve: resolve,
		Control: control,
		Log: kernel.Logger(func(level slog.Level, line string) {
			switch {
			case level >= slog.LevelWarn:
				logger.Warn(line)
			case level >= slog.LevelInfo:
				logger.Info(line)
			default:
				logger.Debug(line)
			}
		}),
	})
	if err != nil {
		return nil, err
	}
	return &Outbound{
		Adapter: outbound.NewAdapterWithDialerOptions(typeWeft, tag, []string{N.NetworkTCP, N.NetworkUDP}, options.DialerOptions),
		logger:  logger,
		node:    node,
	}, nil
}

// newResolve 只在有域名入口时要求 DNS 设置，与其他出站一致。
func newResolve(ctx context.Context, options Options) (func(context.Context, string) ([]netip.Addr, error), error) {
	domain := false
	for _, entry := range options.Entries {
		if e, err := config.ParseEndpoint(entry); err == nil {
			_, err = netip.ParseAddr(e.Host)
			domain = domain || err != nil
		}
	}
	if !domain {
		return func(context.Context, string) ([]netip.Addr, error) { return nil, E.New("no domain entry") }, nil
	}
	query, err := dialer.NewDNSQueryOptions(ctx, options.DomainResolver, true)
	if err != nil {
		return nil, err
	}
	router := service.FromContext[adapter.DNSRouter](ctx)
	return func(ctx context.Context, host string) ([]netip.Addr, error) { return router.Lookup(ctx, host, query) }, nil
}

// Start 在 DNS 与网卡就绪后让常驻节点开始连接。sing-box check 不会走到这里。
func (h *Outbound) Start(stage adapter.StartStage, _ *adapter.Scope) error {
	if stage == adapter.StartStateStarted {
		h.node.Start()
	}
	return nil
}

func (h *Outbound) Close() error { return h.node.Close() }

func (h *Outbound) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	ctx, metadata := adapter.ExtendContext(ctx)
	metadata.Outbound = h.Tag()
	metadata.Destination = destination
	switch N.NetworkName(network) {
	case N.NetworkTCP:
		h.logger.InfoContext(ctx, "outbound connection to ", destination)
		return h.node.DialTCP(ctx, destination.AddrString(), destination.Port)
	case N.NetworkUDP:
		pc, err := h.ListenPacket(ctx, destination)
		if err != nil {
			return nil, err
		}
		return bufio.NewBindPacketConn(pc, destination), nil
	default:
		return nil, E.Extend(N.ErrUnknownNetwork, network)
	}
}

func (h *Outbound) ListenPacket(ctx context.Context, destination M.Socksaddr) (net.PacketConn, error) {
	ctx, metadata := adapter.ExtendContext(ctx)
	metadata.Outbound = h.Tag()
	metadata.Destination = destination
	h.logger.InfoContext(ctx, "outbound packet connection to ", destination)
	pc, err := h.node.ListenPacket(ctx)
	if err != nil {
		return nil, err
	}
	return packetConn{pc}, nil
}

// packetConn 直接传递 sing 的地址，域名因此能交给出口解析。
type packetConn struct{ *kernel.PacketConn }

var _ N.NetPacketConn = packetConn{}

func (c packetConn) ReadPacket(buffer *buf.Buffer) (M.Socksaddr, error) {
	_, from, err := buffer.ReadPacketFrom(c.PacketConn)
	if err != nil {
		return M.Socksaddr{}, err
	}
	return M.SocksaddrFromNet(from).Unwrap(), nil
}

func (c packetConn) WritePacket(buffer *buf.Buffer, destination M.Socksaddr) error {
	defer buffer.Release()
	_, err := c.WriteTo(buffer.Bytes(), destination)
	return err
}
