// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package core

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/congwa/weft/address"
	"github.com/congwa/weft/core/config"
	"github.com/congwa/weft/transport"
	"github.com/congwa/weft/udpframe"
)

type fakeSession struct {
	dead   atomic.Bool
	closed atomic.Bool
}

func (s *fakeSession) DialTCP(string) (net.Conn, error) {
	a, b := net.Pipe()
	go func() { _, _ = b.Read(make([]byte, 1)); b.Close() }()
	return a, nil
}
func (s *fakeSession) Alive() bool            { return !s.dead.Load() }
func (s *fakeSession) Stats() transport.Stats { return transport.Stats{} }
func (s *fakeSession) Close()                 { s.closed.Store(true) }

type fakeNet struct {
	calls atomic.Int32
	fail  atomic.Bool
	last  atomic.Pointer[fakeSession]
}

func (f *fakeNet) connect(context.Context, config.Node, *udpframe.Mux) (Session, error) {
	f.calls.Add(1)
	if f.fail.Load() {
		return nil, errors.New("失败")
	}
	s := &fakeSession{}
	f.last.Store(s)
	return s, nil
}

var dst, _ = address.New("example.com", 80)

func TestOnDemandAndIdleClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeNet{}
		n := newNode(config.Node{Name: "a"}, f.connect, DefaultTiming)
		time.Sleep(time.Hour)
		if f.calls.Load() != 0 || n.Status().State != Idle {
			t.Fatal("未使用的节点不应建立会话")
		}
		c, err := n.DialTCP(t.Context(), dst)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
		if n.Status().State != Ready || n.Status().Connections != 1 {
			t.Fatal("有连接时不应释放会话", n.Status())
		}
		c.Close()
		time.Sleep(DefaultTiming.IdleClose - time.Second)
		if n.Status().State != Ready {
			t.Fatal("释放过早")
		}
		time.Sleep(2 * time.Second)
		if n.Status().State != Idle || !f.last.Load().closed.Load() || f.calls.Load() != 1 {
			t.Fatal("空闲会话没有释放", n.Status())
		}
		if _, err := n.DialTCP(t.Context(), dst); err != nil || f.calls.Load() != 2 {
			t.Fatal("释放后应能重新建立", err)
		}
		n.Close()
	})
}

func TestUnavailableWaitsThenFailsAndBacksOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeNet{}
		f.fail.Store(true)
		n := newNode(config.Node{}, f.connect, DefaultTiming)
		start := time.Now()
		_, err := n.DialTCP(t.Context(), dst)
		if !errors.Is(err, ErrUnavailable) || time.Since(start) != DefaultTiming.Wait {
			t.Fatal(err, time.Since(start))
		}
		// 大量并发请求不能让退避失效：两次尝试至少间隔 BackoffMin。
		before := f.calls.Load()
		for range 100 {
			go func() { _, _ = n.DialTCP(t.Context(), dst) }()
			time.Sleep(100 * time.Millisecond)
		}
		if got := f.calls.Load() - before; got > 11 {
			t.Fatalf("10 秒内尝试了 %d 次", got)
		}
		f.fail.Store(false)
		if _, err := n.DialTCP(t.Context(), dst); err != nil {
			t.Fatal("恢复后仍不可用", err)
		}
		n.Close()
	})
}

func TestStopsRetryingWithoutDemand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeNet{}
		f.fail.Store(true)
		n := newNode(config.Node{}, f.connect, DefaultTiming)
		_, _ = n.DialTCP(t.Context(), dst)
		time.Sleep(3 * time.Minute)
		calls := f.calls.Load()
		time.Sleep(time.Hour)
		if f.calls.Load() != calls || n.Status().State != Idle {
			t.Fatal("没有请求时仍在重试")
		}
		n.Close()
	})
}

func TestAlwaysOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeNet{}
		n := newNode(config.Node{Name: "a", AlwaysOn: true}, f.connect, DefaultTiming)
		synctest.Wait()
		if n.Status().State != Ready {
			t.Fatal("常驻节点应立即连接", n.Status())
		}
		time.Sleep(24 * time.Hour)
		if n.Status().State != Ready || f.calls.Load() != 1 {
			t.Fatal("常驻节点不应释放会话", n.Status(), f.calls.Load())
		}
		// 没有任何请求时，断线后也要一直重试，恢复后自动可用。
		f.fail.Store(true)
		f.last.Load().dead.Store(true)
		time.Sleep(3 * time.Hour)
		if calls := f.calls.Load(); calls < 300 || calls > 800 {
			t.Fatalf("3 小时内重试了 %d 次", calls)
		}
		f.fail.Store(false)
		time.Sleep(DefaultTiming.BackoffMax + time.Second)
		if n.Status().State != Ready {
			t.Fatal("网络恢复后没有自动连接", n.Status())
		}
		n.Close()
		if n.Status().State != Closed || !f.last.Load().closed.Load() {
			t.Fatal("关闭后会话仍在")
		}
	})
}

func TestDegradedThenReplaced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeNet{}
		n := newNode(config.Node{}, f.connect, DefaultTiming)
		c, _ := n.DialTCP(t.Context(), dst)
		first := f.last.Load()
		first.dead.Store(true)
		time.Sleep(time.Second)
		if n.Status().State != Degraded {
			t.Fatal(n.Status())
		}
		if _, err := n.DialTCP(t.Context(), dst); !errors.Is(err, ErrUnavailable) {
			t.Fatal("降级时新请求应失败", err)
		}
		first.dead.Store(false)
		time.Sleep(time.Second)
		if n.Status().State != Ready || n.Status().Connections != 1 {
			t.Fatal("恢复后应保留原有连接", n.Status())
		}
		first.dead.Store(true)
		time.Sleep(DefaultTiming.DegradedStop + 2*time.Second)
		if !first.closed.Load() || f.calls.Load() != 2 || n.Status().State != Ready || n.Status().Connections != 0 {
			t.Fatal("失联过久应更换会话", n.Status(), f.calls.Load())
		}
		if _, err := c.Read(make([]byte, 1)); err == nil {
			t.Fatal("旧会话上的连接应已关闭")
		}
		n.Close()
	})
}

func TestAssociationSurvivesReplacement(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeNet{}
		n := newNode(config.Node{User: "u"}, f.connect, DefaultTiming)
		a, err := n.OpenAssociation(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		f.last.Load().dead.Store(true)
		time.Sleep(DefaultTiming.DegradedStop + 2*time.Second)
		if err := a.WriteTo([]byte("x"), dst); err != nil || n.Status().Associations != 1 {
			t.Fatal(err, n.Status())
		}
		n.Close()
		if err := a.WriteTo([]byte("x"), dst); !errors.Is(err, net.ErrClosed) {
			t.Fatal(err)
		}
	})
}

func TestReloadKeepsUnchanged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeNet{}
		m := NewManager(f.connect, DefaultTiming)
		a, b, c := config.Node{Name: "a"}, config.Node{Name: "b"}, config.Node{Name: "c"}
		m.Reload([]config.Node{a, b, c})
		na, _ := m.Node("a")
		nb, _ := m.Node("b")
		ca, _ := na.DialTCP(t.Context(), dst)
		_, _ = nb.DialTCP(t.Context(), dst)
		_ = ca
		b.Paths = 2
		r := m.Reload([]config.Node{b, a, {Name: "d"}})
		if len(r.Kept) != 1 || r.Changed[0] != "b" || r.Removed[0] != "c" || r.Added[0] != "d" {
			t.Fatalf("%+v", r)
		}
		if again, _ := m.Node("a"); again != na || na.Status().Connections != 1 {
			t.Fatal("未改动的节点被重建")
		}
		if _, err := nb.DialTCP(t.Context(), dst); !errors.Is(err, net.ErrClosed) {
			t.Fatal("旧节点应已关闭", err)
		}
		if s := m.Status(); len(s) != 3 || s[0].Name != "b" || s[2].Name != "d" {
			t.Fatal("状态应按配置顺序", s)
		}
		m.Close()
	})
}
