// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package socks 是面向内核的 SOCKS5 服务（RFC 1928、RFC 1929）。
// 用户名选择节点，密码是本机令牌；一个端口服务全部节点。
package socks

import (
	"context"
	"crypto/subtle"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/congwa/weft/address"
	"github.com/congwa/weft/core"
)

const (
	version5       = 5
	methodPassword = 2
	methodNone     = 0xff

	cmdConnect   = 1
	cmdAssociate = 3

	replyOK          = 0
	replyFailure     = 1
	replyHostUnreach = 4
	replyCommand     = 7
	replyAddress     = 8

	handshakeTimeout = 10 * time.Second
	copyBuffer       = 64 << 10
	udpBuffer        = 1 << 20
)

// Nodes 按名称查找节点。
type Nodes interface {
	Node(name string) (*core.Node, bool)
}

// Server 是 SOCKS5 服务。
type Server struct {
	nodes Nodes
	token []byte
	log   *slog.Logger

	mu     sync.Mutex
	conns  map[net.Conn]struct{}
	closed bool
	wg     sync.WaitGroup
}

// New 建立服务。token 是客户端必须提供的密码。
func New(nodes Nodes, token string, log *slog.Logger) *Server {
	return &Server{nodes: nodes, token: []byte(token), log: log, conns: make(map[net.Conn]struct{})}
}

// Serve 在 ln 上提供服务，直到 ctx 结束；返回前关闭全部连接。
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	stop := context.AfterFunc(ctx, func() {
		_ = ln.Close()
		s.closeAll()
	})
	defer stop()
	defer s.wg.Wait()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && !errors.Is(err, net.ErrClosed) {
				s.log.Warn("接受连接失败", "error", err) // 例如文件描述符用尽，稍后可恢复
				time.Sleep(50 * time.Millisecond)
				continue
			}
			s.closeAll()
			return err
		}
		if !s.track(c) {
			_ = c.Close()
			continue
		}
		s.wg.Go(func() {
			defer s.untrack(c)
			s.handle(ctx, c)
		})
	}
}

func (s *Server) track(c net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.conns[c] = struct{}{}
	return true
}

func (s *Server) untrack(c net.Conn) {
	s.mu.Lock()
	delete(s.conns, c)
	s.mu.Unlock()
	_ = c.Close()
}

func (s *Server) closeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for c := range s.conns {
		_ = c.Close()
	}
}

func (s *Server) handle(ctx context.Context, c net.Conn) {
	_ = c.SetDeadline(time.Now().Add(handshakeTimeout))
	name, err := s.authenticate(c)
	if err != nil {
		s.log.Debug("SOCKS5 握手失败", "error", err)
		return
	}
	var head [3]byte
	if _, err := io.ReadFull(c, head[:]); err != nil || head[0] != version5 {
		return
	}
	dst, err := readAddress(c)
	if err != nil {
		_ = reply(c, replyAddress, netip.AddrPort{})
		return
	}
	_ = c.SetDeadline(time.Time{})
	node, ok := s.nodes.Node(name)
	if !ok { // 认证之后节点被热重载移除
		_ = reply(c, replyFailure, netip.AddrPort{})
		return
	}
	switch head[1] {
	case cmdConnect:
		s.connect(ctx, c, node, name, dst)
	case cmdAssociate:
		s.associate(ctx, c, node, name)
	default:
		_ = reply(c, replyCommand, netip.AddrPort{})
	}
}

// authenticate 只接受用户名密码方式，返回节点名。
func (s *Server) authenticate(c net.Conn) (string, error) {
	var b [256]byte
	if _, err := io.ReadFull(c, b[:2]); err != nil {
		return "", err
	}
	if b[0] != version5 {
		return "", errors.New("不是 SOCKS5")
	}
	methods := b[:b[1]]
	if _, err := io.ReadFull(c, methods); err != nil {
		return "", err
	}
	offered := false
	for _, m := range methods {
		offered = offered || m == methodPassword
	}
	if !offered {
		_, _ = c.Write([]byte{version5, methodNone})
		return "", errors.New("客户端没有提供用户名密码")
	}
	if _, err := c.Write([]byte{version5, methodPassword}); err != nil {
		return "", err
	}
	if _, err := io.ReadFull(c, b[:2]); err != nil {
		return "", err
	}
	if b[0] != 1 {
		return "", errors.New("用户名密码子协议版本无效")
	}
	user := make([]byte, b[1])
	if _, err := io.ReadFull(c, user); err != nil {
		return "", err
	}
	if _, err := io.ReadFull(c, b[:1]); err != nil {
		return "", err
	}
	password := make([]byte, b[0])
	if _, err := io.ReadFull(c, password); err != nil {
		return "", err
	}
	name := string(user)
	if subtle.ConstantTimeCompare(password, s.token) != 1 {
		_, _ = c.Write([]byte{1, 1})
		s.log.Warn("本机令牌不正确，已拒绝连接；请重新导出内核配置", "node", name)
		return "", errors.New("令牌不正确")
	}
	if _, ok := s.nodes.Node(name); !ok {
		_, _ = c.Write([]byte{1, 1})
		s.log.Warn("节点不存在；请重新导出内核配置", "node", name)
		return "", errors.New("节点不存在")
	}
	_, err := c.Write([]byte{1, 0})
	return name, err
}

func readAddress(r io.Reader) (address.Address, error) {
	var b [1 + 1 + 255 + 2]byte
	if _, err := io.ReadFull(r, b[:2]); err != nil {
		return address.Address{}, err
	}
	var n int
	switch b[0] {
	case 1:
		n = 1 + 4 + 2
	case 3:
		n = 2 + int(b[1]) + 2
	case 4:
		n = 1 + 16 + 2
	default:
		return address.Address{}, address.ErrType
	}
	if _, err := io.ReadFull(r, b[2:n]); err != nil {
		return address.Address{}, err
	}
	a, _, err := address.Parse(b[:n])
	return a, err
}

func reply(w io.Writer, code byte, bound netip.AddrPort) error {
	if !bound.IsValid() {
		bound = netip.AddrPortFrom(netip.IPv4Unspecified(), 0)
	}
	b, err := address.FromAddrPort(bound).Append([]byte{version5, code, 0})
	if err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}

func (s *Server) connect(ctx context.Context, c net.Conn, node *core.Node, name string, dst address.Address) {
	up, err := node.DialTCP(ctx, dst)
	if err != nil {
		s.log.Debug("打开连接失败", "node", name, "target", dst, "error", err)
		_ = reply(c, replyHostUnreach, netip.AddrPort{})
		return
	}
	defer up.Close()
	if err := reply(c, replyOK, netip.AddrPort{}); err != nil {
		return
	}
	splice(c, up)
}

var buffers = sync.Pool{New: func() any { b := make([]byte, copyBuffer); return &b }}

// abort 中止到目标的连接。只关闭的话，目标会把被截断的数据当作正常结束。
func abort(remote net.Conn) {
	if a, ok := remote.(interface{ Abort() }); ok {
		a.Abort()
		return
	}
	_ = remote.Close()
}

// splice 双向转发。一侧结束发送时只半关闭另一侧；一侧出错时让另一侧看到连接重置。
func splice(local, remote net.Conn) {
	var wg sync.WaitGroup
	wg.Go(func() {
		if pipe(remote, local) != nil {
			abort(remote)
			_ = local.Close()
		}
	})
	if pipe(local, remote) != nil {
		if t, ok := local.(*net.TCPConn); ok {
			_ = t.SetLinger(0)
		}
		_ = local.Close()
		abort(remote)
	}
	wg.Wait()
}

// onlyWriter 与 onlyReader 屏蔽 ReadFrom / WriteTo，确保使用池中的缓冲区。
type onlyWriter struct{ io.Writer }
type onlyReader struct{ io.Reader }

func pipe(dst, src net.Conn) error {
	b := buffers.Get().(*[]byte)
	defer buffers.Put(b)
	if _, err := io.CopyBuffer(onlyWriter{dst}, onlyReader{src}, *b); err != nil {
		return err
	}
	if h, ok := dst.(interface{ CloseWrite() error }); ok {
		return h.CloseWrite()
	}
	return dst.Close()
}

// associate 处理 UDP。每个关联使用独立的回环端口，控制连接断开即释放。
func (s *Server) associate(ctx context.Context, c net.Conn, node *core.Node, name string) {
	local, ok := c.LocalAddr().(*net.TCPAddr)
	if !ok {
		_ = reply(c, replyFailure, netip.AddrPort{})
		return
	}
	a, err := node.OpenAssociation(ctx)
	if err != nil {
		s.log.Debug("打开 UDP 关联失败", "node", name, "error", err)
		_ = reply(c, replyHostUnreach, netip.AddrPort{})
		return
	}
	defer a.Close()
	u, err := net.ListenUDP("udp", &net.UDPAddr{IP: local.IP})
	if err != nil {
		_ = reply(c, replyFailure, netip.AddrPort{})
		return
	}
	defer u.Close()
	_ = u.SetReadBuffer(udpBuffer)
	_ = u.SetWriteBuffer(udpBuffer)
	if err := reply(c, replyOK, u.LocalAddr().(*net.UDPAddr).AddrPort()); err != nil {
		return
	}

	client := make(chan netip.AddrPort, 1) // 首个来源地址，之后只与它通信
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() { sendLoop(u, a, client) })
	wg.Go(func() { receiveLoop(u, a, client, done) })
	wg.Go(func() {
		select {
		case <-a.Done(): // 节点被改动或移除：断开控制连接，让内核重新建立关联
			_ = c.Close()
		case <-done:
		}
	})
	_, _ = io.Copy(io.Discard, c)
	close(done)
	_ = u.Close()
	_ = a.Close()
	wg.Wait()
}

// sendLoop 把内核发来的数据报送入关联。
func sendLoop(u *net.UDPConn, a *core.Association, client chan<- netip.AddrPort) {
	var peer netip.AddrPort
	buf := make([]byte, 65535)
	for {
		n, from, err := u.ReadFromUDPAddrPort(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(time.Millisecond) // Windows 会把 ICMP 不可达报告为读取错误
			continue
		}
		if !peer.IsValid() {
			if !from.Addr().Unmap().IsLoopback() {
				continue
			}
			peer = from
			client <- from
		}
		if from != peer || n < 4 || buf[0] != 0 || buf[1] != 0 || buf[2] != 0 { // 不支持分片
			continue
		}
		dst, used, err := address.Parse(buf[3:n])
		if err != nil {
			continue
		}
		if a.WriteTo(buf[3+used:n], dst) == net.ErrClosed {
			return
		}
	}
}

// receiveLoop 把关联收到的数据报交还内核。
func receiveLoop(u *net.UDPConn, a *core.Association, client <-chan netip.AddrPort, done <-chan struct{}) {
	var peer netip.AddrPort
	select {
	case peer = <-client:
	case <-done:
		return
	}
	buf := make([]byte, 65535)
	out := make([]byte, 0, 2048)
	for {
		n, src, err := a.ReadFrom(buf)
		if err != nil {
			return
		}
		if out, err = src.Append(append(out[:0], 0, 0, 0)); err != nil {
			continue
		}
		out = append(out, buf[:n]...)
		if _, err := u.WriteToUDPAddrPort(out, peer); errors.Is(err, net.ErrClosed) {
			return
		}
	}
}
