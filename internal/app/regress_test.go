// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package app

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/congwa/weft/internal/testnet"
	"github.com/congwa/weft/netbind"
)

// TestUDPBurstContents 突发收发，读取方落后于接收方，验证排队的数据报没有被后来的覆盖。
func TestUDPBurstContents(t *testing.T) {
	w := newWorld(t, testnet.Conditions{Delay: 10 * time.Millisecond, Jitter: 5 * time.Millisecond, Loss: 0.05})
	_, echo := udpServer(t)
	eachNode(t, func(t *testing.T, node string) {
		n, _ := w.client.manager.Node(node)
		a, err := n.OpenAssociation(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer a.Close()
		got := 0
		for round := range 10 {
			for i := range 200 {
				b := binary.BigEndian.AppendUint32(nil, uint32(round*1000+i))
				_ = a.WriteTo(append(b, bytes.Repeat([]byte{byte(i)}, 100+i*5)...), echo)
			}
			time.Sleep(150 * time.Millisecond) // 回包此时都在队列里
			buf := make([]byte, 4096)
			for range 200 {
				done := time.AfterFunc(300*time.Millisecond, func() { _ = a.WriteTo([]byte("end"), echo) })
				size, _, err := a.ReadFrom(buf)
				done.Stop()
				if err != nil {
					t.Fatal(err)
				}
				if bytes.HasPrefix(buf[:size], []byte("end")) {
					break
				}
				i := int(binary.BigEndian.Uint32(buf)) % 1000
				if body := buf[4:bytes.LastIndexByte(buf[:size], '|')]; !bytes.Equal(body, bytes.Repeat([]byte{byte(i)}, 100+i*5)) {
					t.Fatalf("第 %d 个数据报内容被破坏", i)
				}
				got++
			}
		}
		t.Logf("核对了 %d 个", got)
		if got < 1500 {
			t.Fatal("收到的太少")
		}
	})
}

// TestAbortReachesTarget 本地连接被中止时，目标应看到重置，否则截断的上传会像是完整的。
func TestAbortReachesTarget(t *testing.T) {
	w := newWorld(t, testnet.Conditions{Delay: 5 * time.Millisecond})
	result := make(chan error, 1)
	addr := tcpServer(t, "127.0.0.1:0", func(c *net.TCPConn) {
		_, err := io.Copy(io.Discard, c)
		result <- err
	})
	eachNode(t, func(t *testing.T, node string) {
		c, err := w.dialer(node).Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = c.Write(random(100 << 10))
		time.Sleep(200 * time.Millisecond)
		_ = c.(interface{ SetLinger(int) error }).SetLinger(0)
		_ = c.Close()
		select {
		case err := <-result:
			if err == nil {
				t.Fatal("目标看到的是正常结束")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("目标没有得到通知")
		}
	})
}

// TestReloadEndsAssociation 节点改动后，内核手里的旧关联必须结束，内核才会重新建立。
func TestReloadEndsAssociation(t *testing.T) {
	w := newWorld(t, testnet.Conditions{})
	_, echo := udpServer(t)
	used, unused := associate(t, w, "direct"), associate(t, w, "direct")
	kept := associate(t, w, "chain")
	roundTrip(t, used, echo, []byte("x"))
	write(t, w.client.path, strings.Replace(w.clientConfig(""), "name: direct, user: alice", "name: direct, paths: 2, user: alice", 1))
	if _, err := w.client.Reload(); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]*udpClient{"已使用": used, "未使用": unused} {
		_ = c.ctl.SetReadDeadline(time.Now().Add(3 * time.Second))
		if _, err := c.ctl.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("%s 的关联没有结束: %v", name, err)
		}
	}
	roundTrip(t, kept, echo, []byte("x"))
}

// TestLossDoesNotDelayFollowing 一个丢失的数据报不能扣住后面的数据报。
func TestLossDoesNotDelayFollowing(t *testing.T) {
	w := newWorld(t, testnet.Conditions{Delay: 10 * time.Millisecond, Loss: 0.1})
	_, echo := udpServer(t)
	c := associate(t, w, "direct")
	roundTrip(t, c, echo, []byte("warm"))
	const total = 3000
	sent := make([]time.Time, total)
	go func() {
		for i := range total {
			sent[i] = time.Now()
			c.send(echo, binary.BigEndian.AppendUint32(nil, uint32(i)))
			time.Sleep(2 * time.Millisecond)
		}
	}()
	var delay []time.Duration
	for {
		_, b, err := c.recv(time.Second)
		if err != nil {
			break
		}
		if i := binary.BigEndian.Uint32(b); i < total {
			delay = append(delay, time.Since(sent[i]))
		}
	}
	slices.Sort(delay)
	n := len(delay)
	t.Logf("收到 %d，往返时延 p50 %v  p90 %v  p95 %v  p99 %v", n, delay[n/2], delay[n*9/10], delay[n*95/100], delay[n*99/100])
	late := 0
	for _, d := range delay {
		if d > 28*time.Millisecond { // 链路往返 20 毫秒
			late++
		}
	}
	share := float64(late) / float64(n)
	t.Logf("迟到 %.1f%%", 100*share)
	// 约 19% 的往返会丢失并需要修复；乱序缓冲用默认值时，被连带扣住后约为 40%。
	if n < total*97/100 || share > 0.25 {
		t.Fatal("丢失的数据报拖慢了后面的数据报")
	}
}

// TestRelayFollowsMovedExit 出口换地址后，中转改用新地址，已有连接不断开。
func TestRelayFollowsMovedExit(t *testing.T) {
	w := newWorld(t, testnet.Conditions{Delay: 10 * time.Millisecond, Rate: 50e6})
	_, port, _ := net.SplitHostPort(w.carry.Addr())
	var ip atomic.Pointer[netip.Addr]
	set := func(s string) { a := netip.MustParseAddr(s); ip.Store(&a) }
	set("127.0.0.1") // 经过模拟链路；之后改为 ::1，直达出口
	r := netbind.ResolverFunc(func(context.Context, string) ([]netip.Addr, error) { return []netip.Addr{*ip.Load()}, nil })
	listen := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	path := write(t, filepath.Join(w.dir, "relay2.yaml"), fmt.Sprintf(
		"listen: %q\nchain_password: chain-0001\nnext: [\"exit.example:%s\"]\n", listen, port))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runRelay(ctx, path, r, 200*time.Millisecond, logger(t, "relay2")) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	write(t, w.client.path, strings.Replace(w.clientConfig(""),
		fmt.Sprintf("[%q, %q]", w.carry.Addr(), w.relayed.Addr()), fmt.Sprintf("[%q]", listen), 1))
	if _, err := w.client.Reload(); err != nil {
		t.Fatal(err)
	}
	stall := slowDownload(t, w, "chain", 15<<20, func() { w.carry.Down(true); set("::1") })
	t.Logf("最长停顿 %v", stall.Round(time.Millisecond))
	if stall > 15*time.Second {
		t.Fatal("恢复太慢")
	}
}

// TestIdleStreamSurvives 空闲的连接（例如 SSH）不能被断开。tsubasa 的空闲上限是 2 分钟，由 WEFT_LONG=1 启用。
func TestIdleStreamSurvives(t *testing.T) {
	if os.Getenv("WEFT_LONG") == "" {
		t.Skip("未设置 WEFT_LONG")
	}
	w := newWorld(t, testnet.Conditions{Delay: 5 * time.Millisecond})
	addr := tcpServer(t, "127.0.0.1:0", func(c *net.TCPConn) { _, _ = io.Copy(c, c) })
	var conns []net.Conn
	for _, node := range []string{"direct", "chain"} {
		c, err := w.dialer(node).Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		conns = append(conns, c)
	}
	for _, wait := range []time.Duration{0, 150 * time.Second} {
		time.Sleep(wait)
		for i, c := range conns {
			_ = c.SetDeadline(time.Now().Add(5 * time.Second))
			_, _ = c.Write([]byte("ping"))
			if _, err := io.ReadFull(c, make([]byte, 4)); err != nil {
				t.Errorf("空闲 %v 后，第 %d 个连接: %v", wait, i, err)
			}
		}
	}
}
