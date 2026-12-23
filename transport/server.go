// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package transport

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/AFK-in-RL/tsubasa/relay"

	"github.com/congwa/weft/udpframe"
)

// User 是出口的一个用户。
type User struct{ Name, Password string }

// Device 是包通道在出口的另一端：客户端的包写入它，回包从它读出。
type Device interface {
	Read([]byte) (int, error)
	Write([]byte) (int, error)
	SetReadDeadline(time.Time) error
}

// ServerConfig 是出口的传输配置。
type ServerConfig struct {
	Listen        string
	CarryListen   string // 与 ChainPassword 同时为空或同时非空
	ChainPassword string
	Users         []User
	Look          Look
	Device        Device
	Dial          func(ctx context.Context, network, addr string) (net.Conn, error)
	Logf          Logf
}

// Server 是出口的传输服务。
type Server struct {
	run   func(context.Context) error
	users *relay.Users
	close []func() error
}

// NewServer 打开监听端口，尚未开始服务。
func NewServer(c ServerConfig) (*Server, error) {
	cfg := base(c.Look, c.Logf)
	cfg.Streams = true
	cfg.Dial = c.Dial
	cfg.Peers = peers(c.Users)
	cfg.Users = relay.NewUsers()
	s := &Server{users: cfg.Users}
	udp, err := relay.ListenPorts(c.Listen, false)
	if err != nil {
		return nil, fmt.Errorf("监听 %s: %w", c.Listen, err)
	}
	s.close = append(s.close, udp.Close)
	if c.CarryListen != "" {
		last, err := relay.ListenPorts(c.CarryListen, false)
		if err != nil {
			s.Close()
			return nil, fmt.Errorf("监听 %s: %w", c.CarryListen, err)
		}
		s.close = append(s.close, last.Close)
		cfg.Carried = &relay.Carried{Conn: last, PSK: derive(c.ChainPassword)}
	}
	if err := cfg.Validate(); err != nil {
		s.Close()
		return nil, err
	}
	s.run = func(ctx context.Context) error {
		return relay.RunDualTunServer(ctx, udp, newNoListener(), c.Device, cfg)
	}
	return s, nil
}

// Run 提供服务，直到 ctx 结束。
func (s *Server) Run(ctx context.Context) error {
	defer s.Close()
	if err := s.run(ctx); err != nil && !(ctx.Err() != nil && errors.Is(err, ctx.Err())) {
		return err
	}
	return nil
}

// Reload 热更新用户；未变化的用户保留会话。
func (s *Server) Reload(users []User) (added, changed, removed []string, err error) {
	r, err := s.users.Reload(peers(users))
	return r.Added, r.Changed, r.Removed, err
}

// UserStats 是一个用户的统计。
type UserStats struct {
	Name     string `json:"name"`
	Sessions int    `json:"sessions"`
	Flows    int    `json:"flows"`
	Up       uint64 `json:"bytes_up"`
	Down     uint64 `json:"bytes_down"`
}

// Stats 返回每个用户的统计。
func (s *Server) Stats() []UserStats {
	var out []UserStats
	for _, u := range s.users.Users() {
		out = append(out, UserStats{u.Name, u.Sessions, u.Flows, u.FromClient, u.ToClient})
	}
	return out
}

// Close 关闭监听端口。
func (s *Server) Close() {
	for _, f := range s.close {
		_ = f()
	}
}

func peers(users []User) []relay.Peer {
	out := make([]relay.Peer, len(users))
	var wg sync.WaitGroup
	for i, u := range users {
		wg.Go(func() {
			out[i] = relay.Peer{Name: u.Name, PSK: derive(u.Password), AllowedIPs: []netip.Prefix{udpframe.UserPrefix(u.Name)}}
		})
		if i%4 == 3 {
			wg.Wait() // 每次派生占用 64 MiB，限制并发
		}
	}
	wg.Wait()
	return out
}

// noListener 从不接受连接。RunDualTunServer 要求一个 TCP 监听器，而它的 TCP 回退不支持流，weft 不使用。
type noListener struct {
	done chan struct{}
	once sync.Once
}

func newNoListener() *noListener { return &noListener{done: make(chan struct{})} }

func (l *noListener) Accept() (net.Conn, error) { <-l.done; return nil, net.ErrClosed }
func (l *noListener) Close() error              { l.once.Do(func() { close(l.done) }); return nil }
func (l *noListener) Addr() net.Addr            { return &net.TCPAddr{} }

// RelayConfig 是中转配置。
type RelayConfig struct {
	Listen        string
	ChainPassword string
	Next          []*net.UDPAddr
	Hop           time.Duration // 到出口一段的更换间隔；0 表示不换
	Look          Look
	Logf          Logf
}

// RunRelay 运行中转，直到 ctx 结束。中转只持有链路密钥，看不到用户流量。
func RunRelay(ctx context.Context, c RelayConfig) error {
	cfg := base(c.Look, c.Logf)
	cfg.PSK = derive(c.ChainPassword)
	if err := cfg.Validate(); err != nil {
		return err
	}
	conn, err := relay.ListenPorts(c.Listen, false)
	if err != nil {
		return fmt.Errorf("监听 %s: %w", c.Listen, err)
	}
	defer conn.Close()
	up := cfg
	up.Calibrate = true
	up.Calib.DiscoverMTU = true
	up.Paths = 4
	up.Hop = c.Hop
	if err := relay.NewMiddleTo(conn, cloneAddrs(c.Next), cfg, up).Run(ctx); err != nil && ctx.Err() == nil {
		return err
	}
	return nil
}
