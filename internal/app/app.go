// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package app 把各个包组装成三种可运行的角色：客户端、出口、中转。
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/congwa/weft/control"
	"github.com/congwa/weft/core"
	"github.com/congwa/weft/core/config"
	"github.com/congwa/weft/exit"
	"github.com/congwa/weft/internal/connect"
	"github.com/congwa/weft/netbind"
	"github.com/congwa/weft/socks"
	"github.com/congwa/weft/transport"
)

// Client 是运行中的客户端。
type Client struct {
	path    string
	log     *slog.Logger
	cfg     config.Client
	mu      sync.Mutex // 保护 cfg 与热重载
	manager *core.Manager
	ln      net.Listener
	token   string // 不能热更新，因此不随 cfg 变化
}

// NewClient 载入配置并打开 SOCKS5 端口。
func NewClient(path string, log *slog.Logger) (*Client, error) {
	cfg, err := config.LoadClient(path)
	if err != nil {
		return nil, err
	}
	binder, err := netbind.New(cfg.Interface, log)
	if err != nil {
		return nil, err
	}
	resolver := netbind.NewResolver(cfg.BootstrapDNS, binder.Control)
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return nil, err
	}
	c := &Client{path: path, log: log, cfg: cfg, ln: ln, token: cfg.Token}
	c.manager = core.NewManager(connect.New(connect.Options{Resolver: resolver, Control: binder.Control, Log: log}), core.DefaultTiming)
	c.manager.Reload(cfg.Nodes)
	return c, nil
}

// Addr 是 SOCKS5 监听地址。
func (c *Client) Addr() net.Addr { return c.ln.Addr() }

// Status 返回全部节点状态。
func (c *Client) Status() any {
	return map[string]any{"role": "client", "listen": c.Addr().String(), "nodes": c.manager.Status()}
}

// Reload 重新读取配置。只有节点可以热更新，其他字段变化需要重启。
func (c *Client) Reload() (any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cfg, err := config.LoadClient(c.path)
	if err != nil {
		return nil, err
	}
	if cfg.Listen != c.cfg.Listen || cfg.Token != c.cfg.Token || cfg.Interface != c.cfg.Interface ||
		!slices.Equal(cfg.BootstrapDNS, c.cfg.BootstrapDNS) {
		return nil, errors.New("listen、token、interface、bootstrap_dns 变化后需要重启 weft；本次没有应用任何改动")
	}
	r := c.manager.Reload(cfg.Nodes)
	c.cfg = cfg
	c.log.Info("配置已重载", "added", r.Added, "changed", r.Changed, "removed", r.Removed)
	return r, nil
}

// Run 提供服务，直到 ctx 结束。
func (c *Client) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer c.manager.Close()
	defer cancel()
	// 与 SOCKS5 服务同时关闭：已被客户端半关闭的连接只在等待远端，关闭本地端不会唤醒它。
	defer context.AfterFunc(ctx, c.manager.Close)()
	serveControl(ctx, c.path, c.log, c.Status, c.Reload)
	c.log.Info("weft 客户端已启动", "listen", c.Addr())
	return socks.New(c.manager, c.token, c.log).Serve(ctx, c.ln)
}

// serveControl 在后台提供控制接口；失败只影响 status 与 reload 命令。
func serveControl(ctx context.Context, path string, log *slog.Logger, status func() any, reload func() (any, error)) {
	sock, err := control.Path(path)
	if err != nil {
		log.Warn("控制接口不可用", "error", err)
		return
	}
	go func() {
		if err := control.Serve(ctx, sock, control.Handler{Status: status, Reload: reload}); err != nil {
			log.Warn("控制接口不可用", "error", err)
		}
	}()
}

// Server 是运行中的出口。
type Server struct {
	path string
	log  *slog.Logger
	mu   sync.Mutex
	cfg  config.Server
	nat  *exit.NAT
	srv  *transport.Server
}

// NewServer 载入配置并打开监听端口。
func NewServer(path string, log *slog.Logger) (*Server, error) {
	cfg, err := config.LoadServer(path)
	if err != nil {
		return nil, err
	}
	policy := exit.Policy{Allow: cfg.AllowedPrefixes(), Own: exit.OwnAddrs(), Refused: refusals(log)}
	s := &Server{path: path, log: log, cfg: cfg, nat: exit.NewNAT(policy, nil)}
	s.srv, err = transport.NewServer(transport.ServerConfig{
		Listen: cfg.Listen, CarryListen: cfg.CarryListen, ChainPassword: cfg.ChainPassword,
		Users: users(cfg), Look: transport.Look{Kind: cfg.Look, Site: cfg.LookSite},
		Device: s.nat, Dial: policy.Dial, Logf: connect.LogTo(log),
	})
	return s, err
}

// refusals 记录被拒绝的目标，每 10 秒最多一条，避免日志被刷满。
func refusals(log *slog.Logger) func(error) {
	var last atomic.Int64
	return func(err error) {
		now, prev := time.Now().UnixNano(), last.Load()
		if now-prev > int64(10*time.Second) && last.CompareAndSwap(prev, now) {
			log.Warn("拒绝了一个目标", "reason", err)
		}
	}
}

func users(cfg config.Server) []transport.User {
	out := make([]transport.User, len(cfg.Users))
	for i, u := range cfg.Users {
		out[i] = transport.User{Name: u.Name, Password: u.Password}
	}
	return out
}

// Status 返回用户统计。
func (s *Server) Status() any {
	return map[string]any{"role": "server", "udp_associations": s.nat.Len(), "users": s.srv.Stats()}
}

// Reload 重新读取配置。只有用户可以热更新。
func (s *Server) Reload() (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := config.LoadServer(s.path)
	if err != nil {
		return nil, err
	}
	if cfg.Listen != s.cfg.Listen || cfg.CarryListen != s.cfg.CarryListen || cfg.ChainPassword != s.cfg.ChainPassword ||
		cfg.Look != s.cfg.Look || cfg.LookSite != s.cfg.LookSite || !slices.Equal(cfg.AllowPrivate, s.cfg.AllowPrivate) {
		return nil, errors.New("除 users 以外的字段变化后需要重启 weft；本次没有应用任何改动")
	}
	added, changed, removed, err := s.srv.Reload(users(cfg))
	if err != nil {
		return nil, err
	}
	s.cfg = cfg
	s.log.Info("用户已重载", "added", added, "changed", changed, "removed", removed)
	return core.ReloadReport{Added: added, Changed: changed, Removed: removed}, nil
}

// Run 提供服务，直到 ctx 结束。
func (s *Server) Run(ctx context.Context) error {
	defer s.nat.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	serveControl(ctx, s.path, s.log, s.Status, s.Reload)
	s.mu.Lock() // 启动时可能同时收到重载信号
	cfg := s.cfg
	s.mu.Unlock()
	s.log.Info("weft 出口已启动", "listen", cfg.Listen, "carry_listen", cfg.CarryListen, "users", len(cfg.Users))
	return s.srv.Run(ctx)
}

// RunRelay 运行中转，直到 ctx 结束。
func RunRelay(ctx context.Context, path string, log *slog.Logger) error {
	return runRelay(ctx, path, netbind.SystemResolver(), time.Minute, log)
}

// runRelay 每隔 every 核对一次出口的域名。出口换地址后以新地址重新开始；
// 客户端的端到端会话会自行恢复，已有连接不断开。
func runRelay(ctx context.Context, path string, r *netbind.Resolver, every time.Duration, log *slog.Logger) error {
	cfg, err := config.LoadRelay(path)
	if err != nil {
		return err
	}
	var next []*net.UDPAddr
	for ctx.Err() == nil {
		if found, err := connect.ResolveAll(ctx, r, cfg.Next); err == nil {
			next = found
		} else if next == nil {
			return fmt.Errorf("next: %w", err)
		}
		log.Info("weft 中转已启动", "listen", cfg.Listen, "next", next)
		round, cancel := context.WithCancel(ctx)
		var wg sync.WaitGroup
		wg.Go(func() {
			defer cancel()
			for !moved(round, r, cfg.Next, next, every) {
				if round.Err() != nil {
					return
				}
			}
			log.Info("出口的地址已变化，正在重新解析")
		})
		err = transport.RunRelay(round, transport.RelayConfig{
			Listen: cfg.Listen, ChainPassword: cfg.ChainPassword, Next: next, Hop: cfg.HopEvery(),
			Look: transport.Look{Kind: cfg.Look, Name: cfg.LookName, Site: cfg.LookSite}, Logf: connect.LogTo(log),
		})
		cancel()
		wg.Wait()
		if err != nil {
			return err
		}
	}
	return nil
}

// moved 等待 every，然后判断是否需要重新开始：正在使用的某个地址已不属于任何入口，
// 或者启动时解析失败的入口现在可以解析了。
func moved(ctx context.Context, r *netbind.Resolver, entries []string, using []*net.UDPAddr, every time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(every):
	}
	for _, u := range using {
		gone := true
		for _, e := range entries {
			gone = gone && r.Moved(ctx, e, u.AddrPort().Addr())
		}
		if gone {
			return true
		}
	}
	if len(using) < len(entries) {
		again, err := connect.ResolveAll(ctx, r, entries)
		return err == nil && len(again) > len(using)
	}
	return false
}
