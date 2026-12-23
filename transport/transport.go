// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package transport 是对 tsubasa 公开接口的唯一封装；其他包不得引用 tsubasa。
package transport

import (
	"log"
	"net"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/AFK-in-RL/tsubasa/crypto"
	"github.com/AFK-in-RL/tsubasa/relay"
	"github.com/AFK-in-RL/tsubasa/version"
)

const (
	wireMTU   = 1452             // 线上 UDP 负载上限，避免 IP 分片
	keepalive = 15 * time.Second // 与 tsubasa 客户端默认值一致
	idle      = 2 * time.Minute  // 服务端回收静默会话的时间
)

// Logf 接收 tsubasa 的运行日志；problem 表示需要用户处理。
type Logf func(problem bool, line string)

// Control 在每个对外套接字连接之前执行，用于绑定物理网卡。
type Control func(network, address string, c syscall.RawConn) error

// Look 是流量外观；Kind 为空时使用默认混淆。
type Look struct {
	Kind string // "" 或 "quic"
	Name string // 客户端：握手中请求的服务器名
	Site string // 服务端：陌生访问被转到的真实站点
}

// Version 返回 tsubasa 的版本与线协议代际说明。
func Version() string {
	release := ""
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, m := range info.Deps {
			if m.Path == "github.com/AFK-in-RL/tsubasa" {
				release = "，模块 " + m.Version
			}
		}
	}
	return version.String("tsubasa") + release
}

// base 是两端一致的设置。FEC、HARQ 和混淆没有开关，避免两端不一致。
func base(look Look, logf Logf) relay.Config {
	cfg := relay.Config{
		MaxWire: wireMTU,
		Idle:    idle,
		FEC:     relay.FECConfig{Enabled: true, HARQ: true},
		Obfs:    look.Kind == "",
		Look:    look.Kind,
		// 有多条路径时 tsubasa 总会按序交付，默认为一个丢失的包扣住后面的包 40 毫秒。
		// 这里只承载 UDP，不需要顺序，取它允许的最小值；迟到的包仍会交付。
		ReorderHold: time.Millisecond,
	}
	if look.Kind != "" {
		cfg.LookName, cfg.LookTarget = look.Name, look.Site
	}
	if logf != nil {
		cfg.Logger = log.New(logWriter{logf}, "", 0)
	}
	return cfg
}

type logWriter struct{ f Logf }

func (w logWriter) Write(b []byte) (int, error) {
	line := strings.TrimSpace(string(b))
	switch {
	case strings.Contains(line, "no protocol version in common"):
		w.f(true, "两端版本不兼容，请把两端升级到同一版本："+line)
	case strings.Contains(line, "stale handshake timestamp"):
		w.f(true, "握手时间戳过期，请检查两端系统时间（误差须小于 2 分钟）："+line)
	default:
		w.f(false, line)
	}
	return len(b), nil
}

var keys sync.Map // 密码 -> PSK；派生一次需要 64 MiB 内存，重连与热重载时复用

func derive(password string) []byte {
	if k, ok := keys.Load(password); ok {
		return k.([]byte)
	}
	k, _ := keys.LoadOrStore(password, crypto.DerivePSK(password))
	return k.([]byte)
}

func cloneAddrs(in []*net.UDPAddr) []*net.UDPAddr {
	out := make([]*net.UDPAddr, len(in))
	for i, a := range in {
		c := *a
		out[i] = &c
	}
	return out
}
