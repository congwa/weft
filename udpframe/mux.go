// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package udpframe

import (
	"crypto/rand"
	"encoding/binary"
	"net"
	"net/netip"
	"os"
	"sync"
	"time"

	"github.com/congwa/weft/address"
)

const (
	sendQueue = 1024 // 每个节点待发送的包
	recvQueue = 256  // 每个关联已到达未读取的包
	readWait  = time.Second
	// maxAge 是数据报在发送队列里的寿命。没有会话时包会积压；重新连上后再发出
	// 早已过时的数据没有意义，还会占用刚恢复的链路。
	maxAge = 3 * time.Second
)

// Mux 是客户端侧的包通道端点：把多个 UDP 关联复用到一条通道上。
// 它的生命周期与节点相同，会话重建时保持不变，因此出口上的 UDP 端口也不变。
type Mux struct {
	self netip.Addr
	out  chan queued
	wake chan struct{}

	mu     sync.Mutex
	assocs map[uint32]*Assoc
	next   uint32
	closed bool
}

type queued struct {
	pkt []byte
	at  time.Time // 零值表示不会过期（关闭通知）
}

// NewMux 建立一个使用内部地址 self 的端点。
func NewMux(self netip.Addr) *Mux {
	var seed [4]byte
	_, _ = rand.Read(seed[:])
	return &Mux{
		self:   self,
		out:    make(chan queued, sendQueue),
		wake:   make(chan struct{}, 1),
		assocs: make(map[uint32]*Assoc),
		next:   binary.BigEndian.Uint32(seed[:]),
	}
}

// Addr 是本端内部地址。
func (m *Mux) Addr() netip.Addr { return m.self }

// Next 返回下一个待发送的包；短暂等待后仍没有则 ok 为 false。
func (m *Mux) Next() (pkt []byte, ok bool) {
	var expired <-chan time.Time
	for {
		var q queued
		select {
		case q = <-m.out:
		default:
			if expired == nil {
				t := time.NewTimer(readWait)
				defer t.Stop()
				expired = t.C
			}
			select {
			case q = <-m.out:
			case <-m.wake:
				return nil, false
			case <-expired:
				return nil, false
			}
		}
		if q.at.IsZero() || time.Since(q.at) < maxAge {
			return q.pkt, true
		}
	}
}

// Wake 让正在等待的 Next 立即返回。
func (m *Mux) Wake() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// Deliver 把从通道收到的包交给对应的关联；不属于任何关联的包被丢弃。
func (m *Mux) Deliver(pkt []byte) {
	f, err := Decode(pkt)
	if err != nil || f.Dst != m.self || f.Src != ServerAddr || f.Type != Data {
		return
	}
	m.mu.Lock()
	a := m.assocs[f.ID]
	m.mu.Unlock()
	if a != nil {
		Push(a.in, f)
	}
}

// Open 建立一个新关联。
func (m *Mux) Open() (*Assoc, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, net.ErrClosed
	}
	for {
		m.next++
		if _, used := m.assocs[m.next]; !used {
			break
		}
	}
	a := &Assoc{m: m, id: m.next, in: make(chan Frame, recvQueue), done: make(chan struct{}), expired: make(chan struct{})}
	m.assocs[a.id] = a
	return a, nil
}

// Close 关闭全部关联。
func (m *Mux) Close() {
	m.mu.Lock()
	m.closed = true
	all := make([]*Assoc, 0, len(m.assocs))
	for _, a := range m.assocs {
		all = append(all, a)
	}
	m.mu.Unlock()
	for _, a := range all {
		_ = a.Close()
	}
	m.Wake()
}

// Assoc 是一个 UDP 关联：可以向任意目标发送，也可以接收任意来源的回包。
type Assoc struct {
	m    *Mux
	id   uint32
	in   chan Frame
	done chan struct{}
	once sync.Once

	mu      sync.Mutex
	timer   *time.Timer
	expired chan struct{} // 读取期限到达后关闭；重设期限时更换
}

// WriteTo 发送一个数据报。它不阻塞；通道拥塞时丢弃最旧的包。
func (a *Assoc) WriteTo(b []byte, dst address.Address) error {
	select {
	case <-a.done:
		return net.ErrClosed
	default:
	}
	pkt, err := Encode(Frame{Src: a.m.self, Dst: ServerAddr, Type: Data, ID: a.id, Peer: dst, Payload: b})
	if err != nil {
		return err
	}
	Push(a.m.out, queued{pkt, time.Now()})
	return nil
}

// SetReadDeadline 设置读取期限，对正在进行的读取同样有效；零值表示没有期限。
func (a *Assoc) SetReadDeadline(t time.Time) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.timer != nil && !a.timer.Stop() {
		<-a.expired // 定时器已触发，等它关闭通道
	}
	a.timer = nil
	select {
	case <-a.expired:
		a.expired = make(chan struct{})
	default:
	}
	if t.IsZero() {
		return nil
	}
	expired := a.expired
	if wait := time.Until(t); wait > 0 {
		a.timer = time.AfterFunc(wait, func() { close(expired) })
	} else {
		close(expired)
	}
	return nil
}

// Done 在关联关闭后关闭。
func (a *Assoc) Done() <-chan struct{} { return a.done }

// ReadFrom 读取一个数据报；b 放不下时截断，与 UDP 套接字一致。
func (a *Assoc) ReadFrom(b []byte) (int, address.Address, error) {
	a.mu.Lock()
	expired := a.expired
	a.mu.Unlock()
	select {
	case <-expired:
		return 0, address.Address{}, os.ErrDeadlineExceeded
	default:
	}
	select {
	case <-expired:
		return 0, address.Address{}, os.ErrDeadlineExceeded
	case f := <-a.in:
		return copy(b, f.Payload), f.Peer, nil
	case <-a.done:
		return 0, address.Address{}, net.ErrClosed
	}
}

// Close 关闭关联，并通知出口释放端口。通知丢失时由出口的空闲超时兜底。
func (a *Assoc) Close() error {
	a.once.Do(func() {
		close(a.done)
		a.m.mu.Lock()
		delete(a.m.assocs, a.id)
		a.m.mu.Unlock()
		if pkt, err := Encode(Frame{Src: a.m.self, Dst: ServerAddr, Type: Close, ID: a.id}); err == nil {
			Push(a.m.out, queued{pkt: pkt})
		}
	})
	return nil
}
