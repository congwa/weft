// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package kernel

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/congwa/weft/core/config"
)

func options(share string) Options {
	return Options{
		Node:    config.Node{Name: "n", User: "u", Password: "password-1", Entries: []string{"127.0.0.1:1"}},
		Resolve: func(context.Context, string) ([]netip.Addr, error) { return nil, errors.New("不应解析") },
		Share:   share,
	}
}

func TestShare(t *testing.T) {
	open := func(o Options) *Node {
		n, err := New(o)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = n.Close() })
		return n
	}
	a, b := open(options("x")), open(options("x"))
	if a.s != b.s {
		t.Error("相同的节点应共用会话")
	}
	changed := options("x")
	changed.Node.Paths = 2
	for name, o := range map[string]Options{"不同绑定": options("y"), "不同配置": changed} {
		if open(o).s == a.s {
			t.Error(name, "不应共用会话")
		}
	}
	if open(options("")).s == open(options("")).s {
		t.Error("Share 为空时不应共用会话")
	}
	_ = a.Close()
	_ = a.Close() // 重复关闭不影响仍在使用的 b
	if _, err := b.node(); err != nil {
		t.Error(err)
	}
	if _, err := a.DialTCP(t.Context(), "example.com", 1); err == nil {
		t.Error("关闭后仍可使用")
	}
	_ = b.Close()
	if _, err := b.node(); !errors.Is(err, net.ErrClosed) {
		t.Error(err)
	}
	if open(options("x")).s == b.s {
		t.Error("全部关闭后应重新建立")
	}
}

func TestInvalid(t *testing.T) {
	o := options("")
	o.Node.Password = "short"
	if _, err := New(o); err == nil {
		t.Error("应拒绝无效配置")
	}
}

func TestLogger(t *testing.T) {
	var got string
	var level slog.Level
	log := Logger(func(l slog.Level, line string) { level, got = l, line })
	log.With("node", "n").Warn("失败", "error", "x y", "at", time.Second)
	if level != slog.LevelWarn || got != `[weft] msg=失败 node=n error="x y" at=1s` {
		t.Error(level, got)
	}
}
