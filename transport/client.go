// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package transport

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/AFK-in-RL/tsubasa/relay"

	"github.com/congwa/weft/udpframe"
)

// ErrNoStreams 表示出口没有提供流服务。
var ErrNoStreams = errors.New("transport: 会话不可用，或出口不支持流")

// ClientConfig 是建立一次会话所需的全部内容。
type ClientConfig struct {
	Password      string
	ChainPassword string // 非空时使用承载方式
	Entries       []*net.UDPAddr
	Paths         int
	Hop           time.Duration // 约每隔多久换一组源端口并重新握手；0 表示不换
	Look          Look
	Control       Control
	// Binding 说明 Control 会把发往该地址的套接字绑定到哪里。它变化时（例如内核中途开启 TUN），
	// 会话换用新的套接字，已有的流与关联不受影响。为空时不检查。
	Binding func(netip.Addr) string
	Logf    Logf
}

// Session 是到出口的一次会话。tsubasa 在其内部自行处理重连、换路和换端口。
type Session struct {
	inner   *relay.Client
	chain   *relay.Client // 承载方式下的外层；直连时为 nil
	port    *relay.CarryPort
	entries []*net.UDPAddr
	cancel  context.CancelFunc
	once    sync.Once
	rebinds sync.WaitGroup
}

// Path 是一条路径的状态。
type Path struct {
	Active bool          `json:"active"`
	Dead   bool          `json:"dead"`
	RTT    time.Duration `json:"rtt"`
	Loss   float64       `json:"loss"`    // 本端发出方向
	LossIn float64       `json:"loss_in"` // 本端接收方向
}

// Stats 是会话的当前状态。
type Stats struct {
	Entry     string `json:"entry"` // 正在使用的入口
	BytesUp   uint64 `json:"bytes_up"`
	BytesDown uint64 `json:"bytes_down"`
	Paths     []Path `json:"paths"`
}

// muxIO 把 udpframe.Mux 接到 tsubasa 的包接口上。
type muxIO struct{ *udpframe.Mux }

func (m muxIO) ReadPacket() ([]byte, error) {
	if pkt, ok := m.Next(); ok {
		return pkt, nil
	}
	return nil, relay.ErrNoPacket
}
func (m muxIO) WritePacket(pkt []byte) error { m.Deliver(pkt); return nil }
func (m muxIO) Close() error                 { return nil } // Mux 属于节点，不随会话关闭
func (m muxIO) WakeRead()                    { m.Wake() }

// Connect 建立会话，直到握手完成或 ctx 结束。会话的寿命与 ctx 无关，由 Close 结束。
func Connect(ctx context.Context, c ClientConfig, mux *udpframe.Mux) (*Session, error) {
	if len(c.Entries) == 0 {
		return nil, errors.New("transport: 没有可用入口")
	}
	wire := base(c.Look, c.Logf)
	wire.Paths = c.Paths
	wire.Hop = c.Hop // 承载方式下只对外层生效，端到端会话不受影响
	wire.Control = c.Control
	wire.Calibrate = true
	wire.Calib.DiscoverMTU = true

	run, cancel := context.WithCancel(context.Background())
	entries := cloneAddrs(c.Entries)
	if c.Binding != nil {
		// tsubasa 没有公开「立即更换会话」的方法，但切换到另一个服务器就会更换。
		// 每个入口登记两份，切换到自己的另一份即可；地址相同，因此流得以保留。
		entries = append(entries, cloneAddrs(c.Entries)...)
	}
	s := &Session{cancel: cancel, entries: entries}
	inner := wire
	inner.PSK = derive(c.Password)
	inner.Inner = []netip.Prefix{netip.PrefixFrom(mux.Addr(), 128)}
	if c.ChainPassword != "" {
		hop := wire
		hop.PSK = derive(c.ChainPassword)
		inner.MaxWire, _ = relay.CarriedSizes(wireMTU)
		s.port = relay.NewCarryPort()
		s.chain = relay.NewPacketClient(s.port, entries, hop, keepalive)
		s.inner = relay.NewCarriedClient(muxIO{mux}, s.port, inner, keepalive)
	} else {
		s.inner = relay.NewPacketClient(muxIO{mux}, entries, inner, keepalive)
	}

	stop := context.AfterFunc(ctx, cancel)
	err := s.start(run)
	if !stop() && err == nil {
		err = ctx.Err() // ctx 恰在握手完成时结束
	}
	if err == nil && c.Binding != nil {
		s.rebinds.Go(func() { s.rebind(run, c.Binding) })
	}
	if err != nil {
		s.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	return s, nil
}

// rebind 在绑定位置变化后更换套接字。
func (s *Session) rebind(ctx context.Context, binding func(netip.Addr) string) {
	outer := s.outer()
	where := func() string { return binding(s.entries[outer.ActiveServer()].AddrPort().Addr().Unmap()) }
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for was := where(); ; {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now, entry := where(), outer.ActiveServer()
		if now != was && outer.SwitchTo((entry+len(s.entries)/2)%len(s.entries)) == nil {
			was = now // 失败时保留旧值，下一次再试
		}
	}
}

// outer 是直接使用套接字的一层。
func (s *Session) outer() *relay.Client {
	if s.chain != nil {
		return s.chain
	}
	return s.inner
}

func (s *Session) start(ctx context.Context) error {
	if s.chain != nil {
		if err := s.chain.Start(ctx); err != nil {
			return err
		}
	}
	return s.inner.Start(ctx)
}

// Close 结束会话并等待其全部协程退出，之后同一个 Mux 才能交给新会话。
func (s *Session) Close() {
	s.once.Do(func() {
		s.cancel()
		if s.port != nil {
			_ = s.port.Close()
		}
	})
	s.rebinds.Wait()
	s.inner.Wait()
	if s.chain != nil {
		s.chain.Wait()
	}
}

// Ready 表示会话可以立即打开流。
func (s *Session) Ready() bool { return s.inner.StreamsAvailable() }

// Alive 表示至少有一条路径仍在应答。
func (s *Session) Alive() bool {
	if !s.Ready() || allDead(s.inner) {
		return false
	}
	return s.chain == nil || !allDead(s.chain)
}

func allDead(c *relay.Client) bool {
	paths := c.Paths()
	for _, p := range paths {
		if !p.Dead {
			return false
		}
	}
	return len(paths) > 0
}

// DialTCP 打开一个到 addr 的流。它立即返回；目标不可达时首次读取返回错误。
func (s *Session) DialTCP(addr string) (net.Conn, error) {
	conn, err := s.inner.OpenStream(addr)
	if err != nil {
		return nil, errors.Join(ErrNoStreams, err)
	}
	return conn, nil
}

// Stats 返回当前状态。
func (s *Session) Stats() Stats {
	outer := s.outer()
	in := s.inner.Stats()
	st := Stats{Entry: s.entries[outer.ActiveServer()].String(), BytesUp: in.BytesUp, BytesDown: in.BytesDown}
	for _, p := range outer.Paths() {
		rtt := p.SRTT
		if rtt == 0 {
			rtt = p.MinRTT
		}
		st.Paths = append(st.Paths, Path{Active: p.Active, Dead: p.Dead, RTT: rtt, Loss: p.Loss, LossIn: p.LossIn})
	}
	return st
}
