// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package kernel 让 mihomo 与 sing-box 在进程内直接使用 weft 的核心，不经过 SOCKS5。
// 它不引用任何内核的代码；内核一侧的适配器在 kernels/ 目录中。
package kernel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/congwa/weft/address"
	"github.com/congwa/weft/core"
	"github.com/congwa/weft/core/config"
	"github.com/congwa/weft/internal/connect"
	"github.com/congwa/weft/netbind"
)

// Options 是一个节点，以及内核提供给它的能力。
type Options struct {
	Node config.Node
	// Resolve 用内核的 DNS 解析入口域名，必须返回真实地址。
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	// Control 按内核的规则绑定对外套接字，使流量不会被内核自己的 TUN 抓回。
	Control func(network, address string, c syscall.RawConn) error
	// Binding 说明 Control 会把发往该地址的套接字绑定到哪里；绑定位置在运行中可能变化时提供。
	Binding func(netip.Addr) string
	// Log 接收日志；可用 Logger 构造。
	Log *slog.Logger
	// Share 非空时，配置与 Share 都相同的节点共用一个会话。内核重载配置时会先建新节点再关旧节点，
	// 共用后会话不中断。
	Share string
}

// Node 是内核中的一个 weft 节点。
type Node struct {
	s     *shared
	close sync.Once
}

type shared struct {
	key  string
	refs int
	open func() *core.Node // 首次使用时才建立，内核只检查配置时不会联网
	m    *core.Manager
}

var (
	mu    sync.Mutex // 保护 nodes 与 shared.refs
	nodes = map[string]*shared{}
)

// New 校验配置并建立节点。它不联网；常驻节点在 Start 之后连接，其他节点在首次使用时连接。
func New(o Options) (*Node, error) {
	if err := o.Node.Normalize(); err != nil {
		return nil, fmt.Errorf("weft 节点 %q: %w", o.Node.Name, err)
	}
	if o.Resolve == nil {
		return nil, errors.New("weft: 缺少 Resolve")
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	mu.Lock()
	defer mu.Unlock()
	key := fmt.Sprintf("%s\x00%q", o.Share, fmt.Sprintf("%#v", o.Node))
	if s := nodes[key]; s != nil && o.Share != "" {
		s.refs++
		return &Node{s: s}, nil
	}
	m := core.NewManager(connect.New(connect.Options{
		Resolver: netbind.ResolverFunc(func(ctx context.Context, host string) ([]netip.Addr, error) {
			return o.Resolve(ctx, strings.TrimSuffix(host, "."))
		}),
		Control: o.Control, Binding: o.Binding, Log: o.Log,
	}), core.DefaultTiming)
	s := &shared{key: key, refs: 1, m: m, open: sync.OnceValue(func() *core.Node {
		m.Reload([]config.Node{o.Node})
		n, _ := m.Node(o.Node.Name)
		return n
	})}
	if o.Share != "" {
		nodes[key] = s
	}
	return &Node{s: s}, nil
}

// Start 让常驻节点开始连接；对其他节点没有作用。应在内核的 DNS 与网卡就绪后调用。
func (n *Node) Start() { n.node() }

func (n *Node) node() (*core.Node, error) {
	mu.Lock()
	defer mu.Unlock()
	if n.s.refs == 0 {
		return nil, net.ErrClosed
	}
	return n.s.open(), nil
}

// Close 关闭节点。仍有相同的节点在使用时，会话保留。
func (n *Node) Close() error {
	n.close.Do(func() {
		mu.Lock()
		n.s.refs--
		last := n.s.refs == 0
		if last && nodes[n.s.key] == n.s {
			delete(nodes, n.s.key)
		}
		mu.Unlock()
		if last {
			n.s.m.Close()
		}
	})
	return nil
}

// DialTCP 打开一个到 host:port 的连接；host 可以是域名，由出口解析。
// 它不等待目标应答；目标不可达时首次读取返回错误。
func (n *Node) DialTCP(ctx context.Context, host string, port uint16) (net.Conn, error) {
	node, err := n.node()
	if err != nil {
		return nil, err
	}
	dst, err := address.New(host, port)
	if err != nil {
		return nil, err
	}
	c, err := node.DialTCP(ctx, dst)
	if err != nil {
		return nil, err
	}
	return &conn{Conn: c}, nil
}

// conn 区分正常结束与中止。内核在出错时直接调用 Close；若照常关闭，
// 目标会以为传输已正常结束，把截断的数据当作完整的。
type conn struct {
	net.Conn
	sent, received atomic.Bool // 本端已正常写完；对端已正常写完
}

func (c *conn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if err == io.EOF {
		c.received.Store(true)
	}
	return n, err
}

func (c *conn) CloseWrite() error {
	c.sent.Store(true)
	return c.Conn.(interface{ CloseWrite() error }).CloseWrite()
}

func (c *conn) Close() error {
	if !c.sent.Load() && !c.received.Load() {
		c.Conn.(interface{ Abort() }).Abort()
		return nil
	}
	return c.Conn.Close()
}

// ListenPacket 打开一个 UDP 关联，可以向任意目标发送，也可以接收任意来源的回包。
func (n *Node) ListenPacket(ctx context.Context) (*PacketConn, error) {
	node, err := n.node()
	if err != nil {
		return nil, err
	}
	a, err := node.OpenAssociation(ctx)
	if err != nil {
		return nil, err
	}
	return &PacketConn{a}, nil
}

// PacketConn 是一个 UDP 关联，实现 net.PacketConn。
type PacketConn struct{ a *core.Association }

var _ net.PacketConn = (*PacketConn)(nil)

// ReadFrom 实现 net.PacketConn；来源总是 *net.UDPAddr。
func (p *PacketConn) ReadFrom(b []byte) (int, net.Addr, error) {
	n, src, err := p.a.ReadFrom(b)
	if err != nil {
		return 0, nil, err
	}
	return n, net.UDPAddrFromAddrPort(src.AddrPort()), nil
}

// WriteTo 实现 net.PacketConn；addr 也可以是域名形式的地址。
func (p *PacketConn) WriteTo(b []byte, addr net.Addr) (int, error) {
	if u, ok := addr.(*net.UDPAddr); ok {
		ap := u.AddrPort()
		return p.write(b, address.FromAddrPort(netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())))
	}
	host, port, err := net.SplitHostPort(addr.String())
	if err != nil {
		return 0, err
	}
	number, err := net.LookupPort("udp", port)
	if err != nil {
		return 0, err
	}
	dst, err := address.New(host, uint16(number))
	if err != nil {
		return 0, err
	}
	return p.write(b, dst)
}

func (p *PacketConn) write(b []byte, dst address.Address) (int, error) {
	if err := p.a.WriteTo(b, dst); err != nil {
		return 0, err
	}
	return len(b), nil
}

// Close 实现 net.PacketConn。
func (p *PacketConn) Close() error { return p.a.Close() }

// LocalAddr 实现 net.PacketConn。出口上的地址未知，返回未指定地址。
func (p *PacketConn) LocalAddr() net.Addr { return &net.UDPAddr{IP: net.IPv4zero} }

// SetReadDeadline 实现 net.PacketConn。
func (p *PacketConn) SetReadDeadline(t time.Time) error { return p.a.SetReadDeadline(t) }

// SetWriteDeadline 实现 net.PacketConn。写入从不阻塞，因此没有作用。
func (p *PacketConn) SetWriteDeadline(time.Time) error { return nil }

// SetDeadline 实现 net.PacketConn。
func (p *PacketConn) SetDeadline(t time.Time) error { return p.a.SetReadDeadline(t) }

// Logger 把日志按级别交给 f，每条一行。
func Logger(f func(level slog.Level, line string)) *slog.Logger {
	w := &lines{f: f}
	return slog.New(&handler{slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug, ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		if len(groups) == 0 && (a.Key == slog.TimeKey || a.Key == slog.LevelKey) {
			return slog.Attr{}
		}
		return a
	}}), w})
}

type lines struct {
	mu    sync.Mutex
	level slog.Level
	f     func(slog.Level, string)
}

func (l *lines) Write(b []byte) (int, error) {
	l.f(l.level, "[weft] "+strings.TrimSpace(string(b)))
	return len(b), nil
}

type handler struct {
	slog.Handler
	w *lines
}

func (h *handler) Handle(ctx context.Context, r slog.Record) error {
	h.w.mu.Lock()
	defer h.w.mu.Unlock()
	h.w.level = r.Level
	return h.Handler.Handle(ctx, r)
}

func (h *handler) WithAttrs(a []slog.Attr) slog.Handler { return &handler{h.Handler.WithAttrs(a), h.w} }
func (h *handler) WithGroup(g string) slog.Handler      { return &handler{h.Handler.WithGroup(g), h.w} }
