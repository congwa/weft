// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package connect 把配置中的节点变成到出口的会话，供独立客户端与内置于内核的用法共用。
package connect

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/congwa/weft/core"
	"github.com/congwa/weft/core/config"
	"github.com/congwa/weft/netbind"
	"github.com/congwa/weft/transport"
	"github.com/congwa/weft/udpframe"
)

// Options 是建立会话所需的外部能力。
type Options struct {
	Resolver *netbind.Resolver
	Control  transport.Control
	Binding  func(netip.Addr) string // 见 transport.ClientConfig.Binding
	Log      *slog.Logger
}

// LogTo 把 tsubasa 的日志转给 log。
func LogTo(log *slog.Logger) transport.Logf {
	return func(problem bool, line string) {
		if problem {
			log.Warn(line)
		} else {
			log.Debug(line)
		}
	}
}

// New 返回节点使用的连接器。
func New(o Options) core.Connector {
	type failure struct {
		text string
		at   time.Time
	}
	var failures sync.Map // 节点名 -> 上次记录的失败；常驻节点会一直重试，同样的错误 10 分钟记一次
	return func(ctx context.Context, n config.Node, mux *udpframe.Mux) (core.Session, error) {
		log := o.Log.With("node", n.Name)
		failed := func(err error) (core.Session, error) {
			last, _ := failures.Load(n.Name)
			if f, ok := last.(failure); !errors.Is(err, context.Canceled) && (!ok || f.text != err.Error() || time.Since(f.at) > 10*time.Minute) {
				failures.Store(n.Name, failure{err.Error(), time.Now()})
				log.Warn("建立会话失败", "error", err)
			}
			return nil, err
		}
		entries, err := ResolveAll(ctx, o.Resolver, n.Entries)
		if err != nil {
			return failed(err)
		}
		s, err := transport.Connect(ctx, transport.ClientConfig{
			Password: n.Password, ChainPassword: n.ChainPassword, Entries: entries, Paths: n.Paths, Hop: n.HopEvery(),
			Look: transport.Look{Kind: n.Look, Name: n.LookName}, Control: o.Control, Binding: o.Binding, Logf: LogTo(log),
		}, mux)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				err = errors.New("入口没有应答：请检查服务器是否运行、UDP 端口是否放行、密码与两端版本是否一致、两端时钟是否相差超过 120 秒")
			}
			return failed(err)
		}
		failures.Delete(n.Name)
		log.Info("会话已建立", "entries", entries)
		return s, nil
	}
}

// ResolveAll 解析全部入口；只要有一个成功就继续。
func ResolveAll(ctx context.Context, r *netbind.Resolver, entries []string) ([]*net.UDPAddr, error) {
	addrs, errs := make([]*net.UDPAddr, len(entries)), make([]error, len(entries))
	var wg sync.WaitGroup
	for i, e := range entries {
		wg.Go(func() { addrs[i], errs[i] = r.Endpoint(ctx, e) })
	}
	wg.Wait()
	addrs = slices.DeleteFunc(addrs, func(a *net.UDPAddr) bool { return a == nil })
	if len(addrs) == 0 {
		return nil, errors.Join(errs...)
	}
	return addrs, nil
}
