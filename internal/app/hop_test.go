// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package app

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/congwa/weft/core"
	"github.com/congwa/weft/internal/testnet"
	"github.com/congwa/weft/transport"
	"github.com/congwa/weft/udpframe"
)

// change 直接改动节点，绕过配置文件对间隔下限的限制。
func (w *world) change(f func(name string, hop *string, alwaysOn *bool, entries *[]string)) {
	nodes := append(w.client.cfg.Nodes[:0:0], w.client.cfg.Nodes...)
	for i := range nodes {
		f(nodes[i].Name, &nodes[i].Hop, &nodes[i].AlwaysOn, &nodes[i].Entries)
	}
	w.client.manager.Reload(nodes)
}

// TestHopIsSeamless 频繁更换端口与会话时，下载不中断、数据报不多丢、出口 UDP 端口不变。
func TestHopIsSeamless(t *testing.T) {
	w := newWorld(t, testnet.Conditions{Delay: 30 * time.Millisecond, Rate: 20e6})
	exitAddr := net.UDPAddrFromAddrPort(netip.MustParseAddrPort(w.carry.Addr()))
	listen := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- transport.RunRelay(ctx, transport.RelayConfig{
			Listen: listen, ChainPassword: "chain-0001", Next: []*net.UDPAddr{exitAddr}, Hop: 2 * time.Second,
		})
	}()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	_, echo := udpServer(t)
	for _, c := range []struct {
		name, node, entry, client string
		link                      *testnet.Link
	}{
		{"直连", "direct", w.direct.Addr(), "2s", w.direct},
		{"承载", "chain", w.carry.Addr(), "2s", w.carry},
		{"中转的上行段", "chain", listen, "off", w.carry},
	} {
		t.Run(c.name, func(t *testing.T) {
			w.change(func(name string, hop *string, _ *bool, entries *[]string) {
				if name == c.node {
					*hop, *entries = c.client, []string{c.entry}
				}
			})
			before := c.link.Flows()
			u := associate(t, w, c.node)
			_, port := roundTrip(t, u, echo, []byte("x"))
			stop, sent := make(chan struct{}), make(chan int, 1)
			go func() {
				i := 0
				for ; ; i++ {
					select {
					case <-stop:
						sent <- i
						return
					case <-time.After(5 * time.Millisecond):
						u.send(echo, binary.BigEndian.AppendUint32(nil, uint32(i)))
					}
				}
			}()
			got := make(chan int, 1)
			go func() {
				seen := map[uint32]bool{}
				for {
					_, b, err := u.recv(time.Second)
					if err != nil {
						got <- len(seen)
						return
					}
					seen[binary.BigEndian.Uint32(b)] = true
				}
			}()
			start := time.Now()
			stall := slowDownload(t, w, c.node, 15<<20, func() {})
			rate := float64(15<<20*8) / time.Since(start).Seconds() / 1e6
			close(stop)
			total, back := <-sent, <-got
			flows := c.link.Flows() - before
			t.Logf("下载 %.1f Mbit/s，最长停顿 %v；数据报往返 %d/%d；用过 %d 个源端口", rate, stall.Round(time.Millisecond), back, total, flows)
			if flows < 12 {
				t.Error("没有更换端口")
			}
			if stall > time.Second {
				t.Error("下载有明显停顿")
			}
			if back < total*99/100 {
				t.Error("更换时丢失了数据报")
			}
			if _, after := roundTrip(t, u, echo, []byte("x")); after != port {
				t.Error("出口 UDP 端口发生变化", port, after)
			}
		})
	}
}

// TestAlwaysOnConnectsWithoutUse 常驻节点无须请求即建立会话，第一个连接不再等待握手。
func TestAlwaysOnConnectsWithoutUse(t *testing.T) {
	w := newWorld(t, testnet.Conditions{Delay: 100 * time.Millisecond})
	addr := tcpServer(t, "127.0.0.1:0", func(c *net.TCPConn) { _, _ = c.Write([]byte("hi")) })
	first := func(node string) time.Duration {
		start := time.Now()
		c, err := w.dialer(node).Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if _, err := c.Read(make([]byte, 2)); err != nil {
			t.Fatal(err)
		}
		return time.Since(start)
	}
	for _, node := range []string{"direct", "chain"} {
		cold := first(node)
		w.change(func(name string, _ *string, alwaysOn *bool, _ *[]string) { *alwaysOn = name == node })
		n, _ := w.client.manager.Node(node)
		for deadline := time.Now().Add(10 * time.Second); n.Status().State != core.Ready; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("没有自动连接", n.Status())
			}
		}
		warm := first(node)
		t.Logf("%s：首次使用 %v，常驻 %v", node, cold.Round(time.Millisecond), warm.Round(time.Millisecond))
		if warm > cold-100*time.Millisecond {
			t.Error("常驻没有省去握手")
		}
	}
}

// TestRebind 绑定位置变化后（例如内核中途开启 TUN），会话换用新套接字，已有的流不中断。
func TestRebind(t *testing.T) {
	for _, carried := range []bool{false, true} {
		t.Run(fmt.Sprintf("carried=%t", carried), func(t *testing.T) {
			w := newWorld(t, testnet.Conditions{Delay: 10 * time.Millisecond, Rate: 40e6})
			var place atomic.Int32
			link, chain := w.direct, ""
			if carried {
				link, chain = w.carry, "chain-0001"
			}
			s, err := transport.Connect(t.Context(), transport.ClientConfig{
				Password: "bob-00001", ChainPassword: chain, Paths: 1,
				Entries: []*net.UDPAddr{net.UDPAddrFromAddrPort(netip.MustParseAddrPort(link.Addr()))},
				Binding: func(netip.Addr) string { return fmt.Sprint(place.Load()) },
			}, udpframe.NewMux(udpframe.RandomAddr("bob")))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			const size = 16 << 20
			c, err := s.DialTCP(source(t, size))
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			_ = c.SetReadDeadline(time.Now().Add(30 * time.Second))
			_, _ = io.CopyN(io.Discard, c, 1<<20)
			time.Sleep(time.Second)
			before := link.Flows()
			_, _ = io.CopyN(io.Discard, c, 1<<20)
			if n := link.Flows(); n != before {
				t.Fatalf("绑定没有变化，却更换了套接字: %d -> %d", before, n)
			}
			place.Add(1)
			if _, err := io.CopyN(io.Discard, c, size-2<<20); err != nil {
				t.Fatal("流中断:", err)
			}
			if link.Flows() == before {
				t.Fatal("没有更换套接字")
			}
		})
	}
}
