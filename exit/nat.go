// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package exit

import (
	"context"
	"net"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/congwa/weft/address"
	"github.com/congwa/weft/udpframe"
)

const (
	assocIdle    = 5 * time.Minute
	assocPerUser = 1024
	replyQueue   = 4096
	resolveTTL   = time.Minute
	resolveWait  = 5 * time.Second
	pendingMax   = 16  // 等待域名解析时，每个域名暂存的包
	namesMax     = 256 // 每个关联记住的域名
	resolvesMax  = 128 // 全部用户同时进行的域名解析
	socketBuffer = 1 << 20
)

// Resolver 解析域名。
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

type assocKey struct {
	client netip.Addr
	id     uint32
}

// NAT 是包通道在出口的设备：每个 UDP 关联对应一个出口套接字，
// 向任何目标发送都使用同一个端口，并接收任意来源的回包（全锥形）。
type NAT struct {
	policy   Policy
	resolver Resolver
	out      chan []byte
	idle     time.Duration
	perUser  int
	resolves chan struct{} // 名额；满时丢弃需要解析的包

	deadline atomic.Pointer[time.Time]

	mu     sync.Mutex
	assocs map[assocKey]*assoc
	users  map[netip.Prefix]map[assocKey]*assoc // 同一批关联，按用户分组
	closed bool
}

// NewNAT 建立设备。resolver 为 nil 时使用系统解析器。
func NewNAT(policy Policy, resolver Resolver) *NAT {
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	return &NAT{
		policy: policy, resolver: resolver,
		out: make(chan []byte, replyQueue), idle: assocIdle, perUser: assocPerUser,
		assocs: make(map[assocKey]*assoc), users: make(map[netip.Prefix]map[assocKey]*assoc),
		resolves: make(chan struct{}, resolvesMax),
	}
}

// SetReadDeadline 设置 Read 的截止时间。只有一个读取者，下一次 Read 时生效。
func (n *NAT) SetReadDeadline(t time.Time) error { n.deadline.Store(&t); return nil }

// Read 返回下一个发往客户端的包。
func (n *NAT) Read(b []byte) (int, error) {
	select {
	case p := <-n.out:
		return copy(b, p), nil
	default:
	}
	var expired <-chan time.Time
	if d := n.deadline.Load(); d != nil && !d.IsZero() {
		t := time.NewTimer(time.Until(*d))
		defer t.Stop()
		expired = t.C
	}
	select {
	case p := <-n.out:
		return copy(b, p), nil
	case <-expired:
		return 0, os.ErrDeadlineExceeded
	}
}

// Write 处理客户端发来的一个包。它不阻塞，也不因单个包出错而失败。
// 来源地址已由 tsubasa 按用户密钥校验。
func (n *NAT) Write(b []byte) (int, error) {
	f, err := udpframe.Decode(b)
	if err != nil || f.Dst != udpframe.ServerAddr {
		return len(b), nil
	}
	key := assocKey{f.Src, f.ID}
	if f.Type == udpframe.Close {
		n.mu.Lock()
		a := n.assocs[key]
		n.mu.Unlock()
		if a != nil {
			a.close()
		}
		return len(b), nil
	}
	if a := n.assoc(key); a != nil {
		a.send(f.Peer, f.Payload)
	}
	return len(b), nil
}

func userOf(a netip.Addr) netip.Prefix { return netip.PrefixFrom(a, 64).Masked() }

func (n *NAT) assoc(key assocKey) *assoc {
	n.mu.Lock()
	defer n.mu.Unlock()
	if a := n.assocs[key]; a != nil || n.closed {
		return a
	}
	user := userOf(key.client)
	if len(n.users[user]) >= n.perUser {
		n.evictLocked(user)
	}
	sock, err := net.ListenUDP("udp", nil)
	if err != nil {
		return nil // 例如文件描述符用尽：丢弃这个包，与网络丢包等效
	}
	_ = sock.SetReadBuffer(socketBuffer)
	_ = sock.SetWriteBuffer(socketBuffer)
	a := &assoc{n: n, key: key, sock: sock, names: make(map[string]*name)}
	a.touch()
	n.assocs[key] = a
	if n.users[user] == nil {
		n.users[user] = make(map[assocKey]*assoc)
	}
	n.users[user][key] = a
	go a.receive()
	return a
}

// evictLocked 关闭该用户最久未使用的关联，为新关联腾出位置。
func (n *NAT) evictLocked(user netip.Prefix) {
	var oldest *assoc
	for _, a := range n.users[user] {
		if oldest == nil || a.last.Load() < oldest.last.Load() {
			oldest = a
		}
	}
	if oldest != nil {
		n.removeLocked(oldest)
		_ = oldest.sock.Close()
	}
}

func (n *NAT) removeLocked(a *assoc) {
	if n.assocs[a.key] != a {
		return
	}
	delete(n.assocs, a.key)
	user := userOf(a.key.client)
	if delete(n.users[user], a.key); len(n.users[user]) == 0 {
		delete(n.users, user)
	}
}

// Len 返回当前关联数。
func (n *NAT) Len() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.assocs)
}

// Close 关闭全部关联。
func (n *NAT) Close() {
	n.mu.Lock()
	n.closed = true
	all := make([]*assoc, 0, len(n.assocs))
	for _, a := range n.assocs {
		all = append(all, a)
	}
	n.mu.Unlock()
	for _, a := range all {
		a.close()
	}
}

type assoc struct {
	n    *NAT
	key  assocKey
	sock *net.UDPConn
	last atomic.Int64 // 任一方向最近一次有数据的时间

	mu    sync.Mutex
	names map[string]*name
}

type name struct {
	addr    netip.Addr // 无效表示正在解析
	expires time.Time
	pending []pendingPacket
}

type pendingPacket struct {
	port uint16
	b    []byte
}

func (a *assoc) touch() { a.last.Store(time.Now().UnixNano()) }

func (a *assoc) close() {
	a.n.mu.Lock()
	a.n.removeLocked(a)
	a.n.mu.Unlock()
	_ = a.sock.Close()
}

func (a *assoc) send(dst address.Address, b []byte) {
	a.touch()
	if !dst.IsDomain() {
		a.sendIP(dst.AddrPort(), b)
		return
	}
	now := time.Now()
	a.mu.Lock()
	r := a.names[dst.Host]
	if r != nil && r.addr.IsValid() && now.Before(r.expires) {
		a.mu.Unlock()
		a.sendIP(netip.AddrPortFrom(r.addr, dst.Port), b)
		return
	}
	resolving := r != nil && !r.addr.IsValid()
	if !resolving {
		select {
		case a.n.resolves <- struct{}{}:
		default:
			a.mu.Unlock()
			return // 解析名额用尽，等效于丢包
		}
		if len(a.names) >= namesMax {
			clear(a.names)
		}
		r = &name{}
		a.names[dst.Host] = r
	}
	if len(r.pending) < pendingMax {
		r.pending = append(r.pending, pendingPacket{dst.Port, append([]byte(nil), b...)})
	}
	a.mu.Unlock()
	if !resolving {
		go a.resolve(dst.Host, r)
	}
}

func (a *assoc) resolve(host string, r *name) {
	ctx, cancel := context.WithTimeout(context.Background(), resolveWait)
	defer cancel()
	ips, err := a.n.resolver.LookupNetIP(ctx, "ip", host)
	<-a.n.resolves
	addr := a.choose(ips)
	a.mu.Lock()
	pending := r.pending
	r.pending = nil
	if err != nil || !addr.IsValid() {
		if a.names[host] == r {
			delete(a.names, host) // 下一个包重新解析
		}
		a.mu.Unlock()
		return
	}
	r.addr, r.expires = addr, time.Now().Add(resolveTTL)
	a.mu.Unlock()
	for _, p := range pending {
		a.sendIP(netip.AddrPortFrom(addr, p.port), p.b)
	}
}

// choose 选第一个允许访问的地址，优先 IPv4：不是每台出口都有可用的 IPv6。
func (a *assoc) choose(ips []netip.Addr) netip.Addr {
	var six netip.Addr
	for _, ip := range ips {
		ip = ip.Unmap()
		if a.n.policy.Check(ip) != nil {
			continue
		}
		if ip.Is4() {
			return ip
		}
		if !six.IsValid() {
			six = ip
		}
	}
	return six
}

func (a *assoc) sendIP(dst netip.AddrPort, b []byte) {
	if dst.Port() == 0 || a.n.policy.admit(dst.Addr()) != nil {
		return
	}
	_, _ = a.sock.WriteToUDPAddrPort(b, dst) // 发送失败等效于网络丢包
}

func (a *assoc) receive() {
	defer a.close()
	buf := make([]byte, 65535)
	tick := min(a.n.idle/4, 15*time.Second)
	for {
		_ = a.sock.SetReadDeadline(time.Now().Add(tick))
		size, from, err := a.sock.ReadFromUDPAddrPort(buf)
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				if time.Since(time.Unix(0, a.last.Load())) < a.n.idle {
					continue
				}
				return
			}
			if !a.live() {
				return
			}
			// Windows 会把对端的 ICMP 不可达报告为读取错误；套接字仍然可用。
			time.Sleep(time.Millisecond)
			continue
		}
		a.touch()
		pkt, err := udpframe.Encode(udpframe.Frame{
			Src: udpframe.ServerAddr, Dst: a.key.client, Type: udpframe.Data,
			ID: a.key.id, Peer: address.FromAddrPort(from), Payload: buf[:size],
		})
		if err == nil {
			udpframe.Push(a.n.out, pkt)
		}
	}
}

func (a *assoc) live() bool {
	a.n.mu.Lock()
	defer a.n.mu.Unlock()
	return a.n.assocs[a.key] == a
}
