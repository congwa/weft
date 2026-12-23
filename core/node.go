// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package core 管理节点：按需建立会话、退避、降级判定、空闲释放和热重载。
// 它不知道 SOCKS5、mihomo 和 sing-box 的存在。
package core

import (
	"context"
	"errors"
	"math/rand/v2"
	"net"
	"sync"
	"time"

	"github.com/congwa/weft/address"
	"github.com/congwa/weft/core/config"
	"github.com/congwa/weft/transport"
	"github.com/congwa/weft/udpframe"
)

// State 是节点状态。
type State string

const (
	Idle       State = "idle"       // 没有会话，等待第一次使用
	Connecting State = "connecting" // 正在解析入口或握手
	Ready      State = "ready"      // 可用
	Degraded   State = "degraded"   // 会话还在，但全部路径没有应答
	Backoff    State = "backoff"    // 建立失败，等待重试
	Closed     State = "closed"     // 节点已从配置中移除
)

// resetByClient 是流的重置原因：本地连接中止。对端只用它写日志。
const resetByClient = 3

// ErrUnavailable 表示节点在等待时间内没有就绪。
var ErrUnavailable = errors.New("core: 节点不可用")

// Session 是节点使用的会话；由 transport 实现，测试中可替换。
type Session interface {
	DialTCP(addr string) (net.Conn, error)
	Alive() bool
	Stats() transport.Stats
	Close()
}

// Connector 为节点建立一次会话。
type Connector func(ctx context.Context, n config.Node, mux *udpframe.Mux) (Session, error)

// Timing 是节点的全部时间参数。
type Timing struct {
	Wait         time.Duration // 新请求等待会话就绪的上限
	Connect      time.Duration // 一次建立会话的上限
	BackoffMin   time.Duration
	BackoffMax   time.Duration
	Demand       time.Duration // 最近一次请求之后，继续重试多久
	IdleClose    time.Duration // 没有流和关联多久后释放会话
	DegradedStop time.Duration // 持续无应答多久后放弃会话并重新解析入口
	Poll         time.Duration
}

// DefaultTiming 是正式使用的参数。DegradedStop 等于服务端保留流的时间：
// 在那之后已有的流已经失效，重新解析入口不会有损失。
var DefaultTiming = Timing{
	Wait: 5 * time.Second, Connect: 15 * time.Second,
	BackoffMin: time.Second, BackoffMax: 30 * time.Second, Demand: time.Minute,
	IdleClose: 5 * time.Minute, DegradedStop: 2 * time.Minute, Poll: 250 * time.Millisecond,
}

// Status 是节点的状态快照。
type Status struct {
	Name         string           `json:"name"`
	State        State            `json:"state"`
	Connections  int              `json:"connections"`
	Associations int              `json:"associations"`
	Error        string           `json:"error,omitempty"` // 最近一次建立失败的原因
	Entries      []string         `json:"entries"`
	Stats        *transport.Stats `json:"stats,omitempty"`
}

// Node 是一个出口。
type Node struct {
	cfg     config.Node
	connect Connector
	timing  Timing
	mux     *udpframe.Mux
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	kick    chan struct{} // 有新请求：立即结束退避

	mu      sync.Mutex
	state   State
	changed chan struct{} // 状态变化时关闭并更换
	sess    Session
	running bool
	lastUse time.Time
	lastErr error
	conns   map[*conn]struct{}
	assocs  int
}

func newNode(cfg config.Node, connect Connector, t Timing) *Node {
	ctx, cancel := context.WithCancel(context.Background())
	n := &Node{
		cfg: cfg, connect: connect, timing: t,
		mux: udpframe.NewMux(udpframe.RandomAddr(cfg.User)),
		ctx: ctx, cancel: cancel, kick: make(chan struct{}, 1),
		state: Idle, changed: make(chan struct{}), conns: make(map[*conn]struct{}),
	}
	if cfg.AlwaysOn {
		n.demand()
	}
	return n
}

func (n *Node) setLocked(s State) {
	if n.state == s || n.state == Closed {
		return
	}
	n.state = s
	close(n.changed)
	n.changed = make(chan struct{})
}

func (n *Node) set(s State) {
	n.mu.Lock()
	n.setLocked(s)
	n.mu.Unlock()
}

// demand 登记一次使用，必要时启动会话维护协程。
func (n *Node) demand() {
	n.mu.Lock()
	n.lastUse = time.Now()
	if !n.running && n.state != Closed {
		n.running = true
		n.setLocked(Connecting)
		n.wg.Add(1)
		go n.maintain()
	}
	n.mu.Unlock()
}

// acquire 等待会话就绪，最多 Timing.Wait。
func (n *Node) acquire(ctx context.Context) (Session, error) {
	n.demand()
	select {
	case n.kick <- struct{}{}:
	default:
	}
	t := time.NewTimer(n.timing.Wait)
	defer t.Stop()
	for {
		n.mu.Lock()
		state, sess, changed := n.state, n.sess, n.changed
		n.mu.Unlock()
		switch state {
		case Ready:
			return sess, nil
		case Closed:
			return nil, net.ErrClosed
		case Idle:
			n.demand() // 恰好赶上空闲释放
		}
		select {
		case <-changed:
		case <-t.C:
			return nil, ErrUnavailable
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// DialTCP 打开一个到 dst 的连接。它不等待目标应答；目标不可达时首次读取返回错误。
func (n *Node) DialTCP(ctx context.Context, dst address.Address) (net.Conn, error) {
	for {
		sess, err := n.acquire(ctx)
		if err != nil {
			return nil, err
		}
		raw, err := sess.DialTCP(dst.String())
		if err != nil {
			n.mu.Lock()
			replaced := n.sess != sess
			n.mu.Unlock()
			if replaced {
				continue // 会话恰在此时被更换，用新会话重试
			}
			return nil, err
		}
		c := &conn{Conn: raw, n: n}
		n.mu.Lock()
		if n.state == Closed || n.sess != sess {
			n.mu.Unlock()
			_ = raw.Close()
			continue
		}
		n.conns[c] = struct{}{}
		n.mu.Unlock()
		return c, nil
	}
}

// OpenAssociation 打开一个 UDP 关联。会话重建时关联保持有效。
func (n *Node) OpenAssociation(ctx context.Context) (*Association, error) {
	if _, err := n.acquire(ctx); err != nil {
		return nil, err
	}
	a, err := n.mux.Open()
	if err != nil {
		return nil, err
	}
	n.mu.Lock()
	n.assocs++
	n.mu.Unlock()
	return &Association{Assoc: a, n: n}, nil
}

func (n *Node) maintain() {
	defer n.wg.Done()
	delay := n.timing.BackoffMin
	for {
		n.set(Connecting)
		ctx, cancel := context.WithTimeout(n.ctx, n.timing.Connect)
		select { // 清掉触发本次连接的请求，只让之后的新请求打断退避
		case <-n.kick:
		default:
		}
		sess, err := n.connect(ctx, n.cfg, n.mux)
		cancel()
		if err == nil {
			delay = n.timing.BackoffMin
			n.mu.Lock()
			n.sess, n.lastErr = sess, nil
			n.setLocked(Ready)
			n.mu.Unlock()
			n.watch(sess)
		}
		n.mu.Lock()
		n.sess = nil
		if err != nil {
			n.lastErr = err
		}
		wanted := n.ctx.Err() == nil && (n.cfg.AlwaysOn || time.Since(n.lastUse) < n.timing.Demand || n.assocs > 0)
		if !wanted {
			n.running = false
			n.setLocked(Idle)
			n.mu.Unlock()
			return
		}
		if err == nil {
			n.mu.Unlock()
			continue
		}
		n.setLocked(Backoff)
		n.mu.Unlock()
		n.backoff(delay)
		delay = min(delay*2, n.timing.BackoffMax)
	}
}

// backoff 等待约 delay。新请求可以提前结束等待，但两次尝试至少间隔 BackoffMin，
// 否则内核的大量并发请求会让退避失效。
func (n *Node) backoff(delay time.Duration) {
	start := time.Now()
	t := time.NewTimer(delay/2 + rand.N(delay/2+1))
	defer t.Stop()
	select {
	case <-t.C:
		return
	case <-n.ctx.Done():
		return
	case <-n.kick:
	}
	if rest := n.timing.BackoffMin - time.Since(start); rest > 0 {
		t.Reset(rest)
		select {
		case <-t.C:
		case <-n.ctx.Done():
		}
	}
}

// watch 看护一个会话，直到它空闲过久、失联过久或节点关闭；返回时会话已关闭。
func (n *Node) watch(sess Session) {
	tick := time.NewTicker(n.timing.Poll)
	defer tick.Stop()
	var deadSince time.Time
	for stop := false; !stop; {
		select {
		case <-n.ctx.Done():
			stop = true
		case now := <-tick.C:
			alive := sess.Alive()
			n.mu.Lock()
			if alive {
				deadSince = time.Time{}
				n.setLocked(Ready)
			} else {
				if deadSince.IsZero() {
					deadSince = now
				}
				n.setLocked(Degraded)
				stop = now.Sub(deadSince) >= n.timing.DegradedStop
			}
			if n.cfg.AlwaysOn || len(n.conns) > 0 || n.assocs > 0 {
				n.lastUse = now
			} else if now.Sub(n.lastUse) >= n.timing.IdleClose {
				stop = true
			}
			n.mu.Unlock()
		}
	}
	n.mu.Lock()
	n.sess = nil
	n.setLocked(Connecting)
	open := make([]*conn, 0, len(n.conns))
	for c := range n.conns {
		open = append(open, c)
	}
	n.mu.Unlock()
	for _, c := range open {
		_ = c.Close()
	}
	sess.Close()
}

// Status 返回状态快照。
func (n *Node) Status() Status {
	n.mu.Lock()
	s := Status{Name: n.cfg.Name, State: n.state, Connections: len(n.conns), Associations: n.assocs, Entries: n.cfg.Entries}
	if n.lastErr != nil {
		s.Error = n.lastErr.Error()
	}
	sess := n.sess
	n.mu.Unlock()
	if sess != nil {
		st := sess.Stats()
		s.Stats = &st
	}
	return s
}

// Close 关闭节点及其全部连接，并等待协程退出。
func (n *Node) Close() error {
	n.mu.Lock()
	n.setLocked(Closed)
	n.mu.Unlock()
	n.cancel()
	n.mux.Close()
	n.wg.Wait()
	return nil
}

// conn 在关闭时从节点注销，并保留半关闭能力。
type conn struct {
	net.Conn
	n    *Node
	once sync.Once
}

func (c *conn) CloseWrite() error {
	if h, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return h.CloseWrite()
	}
	return c.Close()
}

// Abort 中止连接，使目标看到重置而不是正常结束。
func (c *conn) Abort() {
	if r, ok := c.Conn.(interface{ Reset(byte) }); ok {
		r.Reset(resetByClient)
	}
	_ = c.Close()
}

func (c *conn) Close() error {
	err := net.ErrClosed
	c.once.Do(func() {
		c.n.mu.Lock()
		delete(c.n.conns, c)
		c.n.lastUse = time.Now()
		c.n.mu.Unlock()
		err = c.Conn.Close()
	})
	return err
}

// Association 是节点上的一个 UDP 关联。
type Association struct {
	*udpframe.Assoc
	n    *Node
	once sync.Once
}

// WriteTo 发送一个数据报；没有会话时会触发重新连接。
func (a *Association) WriteTo(b []byte, dst address.Address) error {
	a.n.demand()
	return a.Assoc.WriteTo(b, dst)
}

// Close 关闭关联。
func (a *Association) Close() error {
	a.once.Do(func() {
		_ = a.Assoc.Close()
		a.n.mu.Lock()
		a.n.assocs--
		a.n.lastUse = time.Now()
		a.n.mu.Unlock()
	})
	return nil
}
