// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package testnet 在用户态模拟一条 UDP 链路：带宽、时延、抖动、丢包、断路。仅供测试使用。
package testnet

import (
	"container/heap"
	"math/rand/v2"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// Conditions 是单个方向的链路条件。
type Conditions struct {
	Delay  time.Duration // 单程
	Jitter time.Duration // 附加的随机时延，会造成乱序
	Loss   float64       // 0 到 1
	Rate   float64       // 比特每秒；0 表示不限
	Queue  time.Duration // 瓶颈队列的长度；0 表示 100 毫秒
}

// Link 把发到 Addr 的 UDP 转发到目标，并对两个方向施加相同条件。
type Link struct {
	front  *net.UDPConn
	target *net.UDPAddr
	cond   atomic.Pointer[Conditions]
	down   atomic.Bool
	up     *pipe
	back   *pipe

	mu     sync.Mutex
	flows  map[string]*net.UDPConn
	closed bool
	wg     sync.WaitGroup
}

// New 在 listen 上建立到 target 的链路。
func New(listen, target string, c Conditions) (*Link, error) {
	la, err := net.ResolveUDPAddr("udp", listen)
	if err != nil {
		return nil, err
	}
	ta, err := net.ResolveUDPAddr("udp", target)
	if err != nil {
		return nil, err
	}
	front, err := net.ListenUDP("udp", la)
	if err != nil {
		return nil, err
	}
	_ = front.SetReadBuffer(4 << 20)
	_ = front.SetWriteBuffer(4 << 20)
	l := &Link{front: front, target: ta, flows: make(map[string]*net.UDPConn)}
	l.cond.Store(&c)
	l.up, l.back = newPipe(l), newPipe(l)
	l.wg.Go(l.run)
	return l, nil
}

// Addr 是链路入口。
func (l *Link) Addr() string { return l.front.LocalAddr().String() }

// Set 更换链路条件。
func (l *Link) Set(c Conditions) { l.cond.Store(&c) }

// Down 切断或恢复链路。
func (l *Link) Down(v bool) { l.down.Store(v) }

// Flows 是至今出现过的源端口数量。
func (l *Link) Flows() int { l.mu.Lock(); defer l.mu.Unlock(); return len(l.flows) }

// Close 关闭链路。
func (l *Link) Close() {
	l.mu.Lock()
	l.closed = true
	for _, c := range l.flows {
		_ = c.Close()
	}
	l.mu.Unlock()
	_ = l.front.Close()
	l.up.close()
	l.back.close()
	l.wg.Wait()
}

func (l *Link) run() {
	buf := make([]byte, 65535)
	for {
		n, from, err := l.front.ReadFromUDP(buf)
		if err != nil {
			return
		}
		out := l.flow(from)
		if out == nil {
			return
		}
		p := append([]byte(nil), buf[:n]...)
		l.up.send(n, func() { _, _ = out.Write(p) })
	}
}

func (l *Link) flow(from *net.UDPAddr) *net.UDPConn {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	key := from.String()
	if c := l.flows[key]; c != nil {
		return c
	}
	c, err := net.DialUDP("udp", nil, l.target)
	if err != nil {
		return nil
	}
	_ = c.SetReadBuffer(4 << 20)
	_ = c.SetWriteBuffer(4 << 20)
	l.flows[key] = c
	l.wg.Go(func() {
		buf := make([]byte, 65535)
		for {
			n, err := c.Read(buf)
			if err != nil {
				l.mu.Lock()
				closed := l.closed
				l.mu.Unlock()
				if closed {
					return
				}
				time.Sleep(time.Millisecond) // 目标尚未监听
				continue
			}
			p := append([]byte(nil), buf[:n]...)
			l.back.send(n, func() { _, _ = l.front.WriteToUDP(p, from) })
		}
	})
	return c
}

type item struct {
	at  time.Time
	seq uint64
	f   func()
}

type items []item

func (h items) Len() int { return len(h) }
func (h items) Less(i, j int) bool {
	if h[i].at.Equal(h[j].at) {
		return h[i].seq < h[j].seq
	}
	return h[i].at.Before(h[j].at)
}
func (h items) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *items) Push(x any)   { *h = append(*h, x.(item)) }
func (h *items) Pop() any {
	o := *h
	x := o[len(o)-1]
	o[len(o)-1] = item{}
	*h = o[:len(o)-1]
	return x
}

// pipe 是一个方向：先过瓶颈队列，再过传播时延。
type pipe struct {
	l    *Link
	mu   sync.Mutex
	free time.Time // 瓶颈空闲的时刻
	q    items
	seq  uint64
	wake chan struct{}
	done chan struct{}
	once sync.Once
}

func newPipe(l *Link) *pipe {
	p := &pipe{l: l, wake: make(chan struct{}, 1), done: make(chan struct{})}
	l.wg.Go(p.run)
	return p
}

func (p *pipe) close() { p.once.Do(func() { close(p.done) }) }

func (p *pipe) send(size int, f func()) {
	c := p.l.cond.Load()
	if p.l.down.Load() || rand.Float64() < c.Loss {
		return
	}
	now := time.Now()
	p.mu.Lock()
	at := now
	if c.Rate > 0 {
		queue := c.Queue
		if queue == 0 {
			queue = 100 * time.Millisecond
		}
		if p.free.Before(now) {
			p.free = now
		}
		if p.free.Sub(now) > queue {
			p.mu.Unlock()
			return // 队列已满
		}
		p.free = p.free.Add(time.Duration(float64(size+28) * 8 / c.Rate * float64(time.Second)))
		at = p.free
	}
	at = at.Add(c.Delay)
	if c.Jitter > 0 {
		at = at.Add(rand.N(c.Jitter))
	}
	p.seq++
	heap.Push(&p.q, item{at, p.seq, f})
	first := p.q[0].seq == p.seq
	p.mu.Unlock()
	if first {
		select {
		case p.wake <- struct{}{}:
		default:
		}
	}
}

func (p *pipe) run() {
	t := time.NewTimer(time.Hour)
	defer t.Stop()
	for {
		p.mu.Lock()
		wait := time.Hour
		for len(p.q) > 0 {
			if d := time.Until(p.q[0].at); d > 0 {
				wait = d
				break
			}
			it := heap.Pop(&p.q).(item)
			p.mu.Unlock()
			it.f()
			p.mu.Lock()
		}
		p.mu.Unlock()
		t.Reset(wait)
		select {
		case <-t.C:
		case <-p.wake:
		case <-p.done:
			return
		}
	}
}
