// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	mrand "math/rand/v2"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/proxy"

	"github.com/congwa/weft/address"
	"github.com/congwa/weft/control"
	"github.com/congwa/weft/core/config"
	"github.com/congwa/weft/exit"
	"github.com/congwa/weft/internal/testnet"
	"github.com/congwa/weft/transport"
	"github.com/congwa/weft/udpframe"
)

const token = "test-token-0001"

func logger(t testing.TB, name string) *slog.Logger {
	if os.Getenv("WEFT_TEST_LOG") == "" {
		return slog.New(slog.DiscardHandler)
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug})).With("role", name)
}

// freePort 返回在 127.0.0.1 与 ::1 上都空闲的 UDP 端口。出口会把自己的端口号告诉客户端，
// 因此模拟链路与出口使用相同端口、不同回环地址，客户端才不会绕过链路。
func freePort(t testing.TB) int {
	t.Helper()
	for range 50 {
		a, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		port := a.LocalAddr().(*net.UDPAddr).Port
		b, err := net.ListenUDP("udp6", &net.UDPAddr{IP: net.IPv6loopback, Port: port})
		a.Close()
		if err == nil {
			b.Close()
			return port
		}
	}
	t.Fatal("找不到空闲端口")
	return 0
}

type world struct {
	t       testing.TB
	dir     string
	direct  *testnet.Link // 直连入口
	carry   *testnet.Link // 出口的承载端口
	relayed *testnet.Link // 中转入口
	client  *Client
	server  *Server
}

func write(t testing.TB, path, body string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const serverUsers = `users:
  - { name: alice, password: "alice-0001" }
  - { name: bob, password: "bob-00001" }
`

// newWorld 启动出口、中转和客户端，三段链路使用相同条件。
func newWorld(t testing.TB, c testnet.Conditions) *world {
	t.Helper()
	base := "/tmp" // 控制套接字的路径长度有限
	if runtime.GOOS == "windows" {
		base = ""
	}
	dir, err := os.MkdirTemp(base, "weft")
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, dir: dir}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	t.Cleanup(func() {
		cancel()
		wg.Wait()
		os.RemoveAll(dir)
	})
	link := func(port int) *testnet.Link {
		l, err := testnet.New(fmt.Sprintf("127.0.0.1:%d", port), fmt.Sprintf("[::1]:%d", port), c)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(l.Close)
		return l
	}
	d, k, r := freePort(t), freePort(t), freePort(t)
	w.direct, w.carry, w.relayed = link(d), link(k), link(r)
	server := write(t, filepath.Join(dir, "server.yaml"), fmt.Sprintf(
		"listen: \"[::1]:%d\"\ncarry_listen: \"[::1]:%d\"\nchain_password: chain-0001\nallow_private: [127.0.0.0/8, \"::1\"]\n%s", d, k, serverUsers))
	relay := write(t, filepath.Join(dir, "relay.yaml"), fmt.Sprintf(
		"listen: \"[::1]:%d\"\nchain_password: chain-0001\nnext: [\"[::1]:%d\"]\n", r, k))
	client := write(t, filepath.Join(dir, "client.yaml"), w.clientConfig(""))
	if w.server, err = NewServer(server, logger(t, "server")); err != nil {
		t.Fatal(err)
	}
	if w.client, err = NewClient(client, logger(t, "client")); err != nil {
		t.Fatal(err)
	}
	wg.Go(func() {
		if err := w.server.Run(ctx); err != nil {
			t.Error("出口:", err)
		}
	})
	wg.Go(func() {
		if err := RunRelay(ctx, relay, logger(t, "relay")); err != nil {
			t.Error("中转:", err)
		}
	})
	wg.Go(func() {
		if err := w.client.Run(ctx); err != nil {
			t.Error("客户端:", err)
		}
	})
	return w
}

func (w *world) clientConfig(extra string) string {
	return fmt.Sprintf(`listen: 127.0.0.1:0
token: %s
nodes:
  - { name: direct, user: alice, password: alice-0001, entries: ["%s"] }
  - { name: chain, user: alice, password: alice-0001, chain_password: chain-0001, entries: ["%s", "%s"] }
  - { name: broken, user: alice, password: wrong-0001, entries: ["%s"] }
%s`, token, w.direct.Addr(), w.carry.Addr(), w.relayed.Addr(), w.direct.Addr(), extra)
}

func (w *world) dialer(node string) proxy.Dialer {
	d, err := proxy.SOCKS5("tcp", w.client.Addr().String(), &proxy.Auth{User: node, Password: token}, proxy.Direct)
	if err != nil {
		w.t.Fatal(err)
	}
	return d
}

// tcpServer 对每个连接执行 f。
func tcpServer(t testing.TB, addr string, f func(*net.TCPConn)) string {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); f(c.(*net.TCPConn)) }()
		}
	}()
	return ln.Addr().String()
}

// digest 读到对端半关闭后，才回复所收内容的长度与哈希，因此同时验证半关闭。
func digest(c *net.TCPConn) {
	h := sha256.New()
	n, err := io.Copy(h, c)
	if err != nil {
		return
	}
	_ = binary.Write(c, binary.BigEndian, n)
	_, _ = c.Write(h.Sum(nil))
}

func random(n int) []byte { b := make([]byte, n); _, _ = rand.Read(b); return b }

func upload(t testing.TB, d proxy.Dialer, addr string, data []byte) {
	t.Helper()
	c, err := d.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(60 * time.Second))
	if _, err := c.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := c.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(c)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	want := append(binary.BigEndian.AppendUint64(nil, uint64(len(data))), sum[:]...)
	if !bytes.Equal(got, want) {
		t.Fatalf("内容不一致: 收到 %d 字节的回复", len(got))
	}
}

func eachNode(t *testing.T, f func(t *testing.T, node string)) {
	for _, node := range []string{"direct", "chain"} {
		t.Run(node, func(t *testing.T) { f(t, node) })
	}
}

func TestTCP(t *testing.T) {
	w := newWorld(t, testnet.Conditions{Delay: 10 * time.Millisecond, Jitter: 3 * time.Millisecond, Loss: 0.05})
	v4 := tcpServer(t, "127.0.0.1:0", digest)
	v6 := tcpServer(t, "[::1]:0", digest)
	_, port, _ := net.SplitHostPort(v4)
	eachNode(t, func(t *testing.T, node string) {
		d := w.dialer(node)
		upload(t, d, v4, random(5<<20))
		upload(t, d, v6, random(100<<10))
		upload(t, d, "localhost:"+port, random(10))
		upload(t, d, v4, nil)
		var wg sync.WaitGroup
		for range 50 {
			wg.Go(func() { upload(t, d, v4, random(20<<10)) })
		}
		wg.Wait()
	})
}

func TestUnreachableTargetIsReset(t *testing.T) {
	w := newWorld(t, testnet.Conditions{})
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	closed := ln.Addr().String()
	ln.Close()
	for _, addr := range []string{closed, "192.168.255.1:80", "no-such-host.invalid:80"} {
		c, err := w.dialer("direct").Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		_ = c.SetDeadline(time.Now().Add(15 * time.Second))
		if _, err := c.Read(make([]byte, 1)); err == nil || errors.Is(err, io.EOF) || errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("%s: 期望连接重置，得到 %v", addr, err)
		}
		c.Close()
	}
}

func rawSOCKS(t testing.TB, w *world, user, password string, request ...byte) []byte {
	t.Helper()
	c, err := net.Dial("tcp", w.client.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	b := append([]byte{5, 1, 2, 1, byte(len(user))}, user...)
	b = append(append(b, byte(len(password))), password...)
	_, _ = c.Write(append(b, request...))
	got, _ := io.ReadAll(io.LimitReader(c, 2+2+10))
	return got
}

func TestSOCKSRefusals(t *testing.T) {
	w := newWorld(t, testnet.Conditions{})
	connect := []byte{5, 1, 0, 1, 127, 0, 0, 1, 0, 1}
	if got := rawSOCKS(t, w, "direct", "bad-token", connect...); !bytes.Equal(got, []byte{5, 2, 1, 1}) {
		t.Error("错误令牌:", got)
	}
	if got := rawSOCKS(t, w, "nobody", token, connect...); !bytes.Equal(got, []byte{5, 2, 1, 1}) {
		t.Error("不存在的节点:", got)
	}
	bind := append([]byte{5, 2}, connect[2:]...)
	if got := rawSOCKS(t, w, "direct", token, bind...); len(got) < 6 || got[5] != 7 {
		t.Error("BIND:", got)
	}
	start := time.Now()
	if got := rawSOCKS(t, w, "broken", token, connect...); len(got) < 6 || got[5] != 4 {
		t.Error("密码错误的节点:", got)
	}
	if d := time.Since(start); d < 4*time.Second || d > 7*time.Second {
		t.Error("不可用的节点应等待约 5 秒:", d)
	}
	c, _ := net.Dial("tcp", w.client.Addr().String())
	defer c.Close()
	_, _ = c.Write([]byte{5, 1, 0}) // 只提供“无认证”
	if got, _ := io.ReadAll(c); !bytes.Equal(got, []byte{5, 0xff}) {
		t.Error("无认证:", got)
	}
}

// udpClient 是最小的 SOCKS5 UDP 客户端。
type udpClient struct {
	ctl net.Conn
	u   *net.UDPConn
}

func associate(t testing.TB, w *world, node string) *udpClient {
	t.Helper()
	c, err := net.Dial("tcp", w.client.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	b := append([]byte{5, 1, 2, 1, byte(len(node))}, node...)
	b = append(append(b, byte(len(token))), token...)
	_, _ = c.Write(append(b, 5, 3, 0, 1, 0, 0, 0, 0, 0, 0))
	got := make([]byte, 14)
	_ = c.SetReadDeadline(time.Now().Add(20 * time.Second))
	if _, err := io.ReadFull(c, got); err != nil || got[5] != 0 {
		t.Fatal(got, err)
	}
	relay, _, _ := address.Parse(got[7:])
	u, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(relay.AddrPort()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(); u.Close() })
	return &udpClient{c, u}
}

func (c *udpClient) send(dst address.Address, b []byte) {
	p, _ := dst.Append([]byte{0, 0, 0})
	_, _ = c.u.Write(append(p, b...))
}

func (c *udpClient) recv(wait time.Duration) (address.Address, []byte, error) {
	buf := make([]byte, 65535)
	_ = c.u.SetReadDeadline(time.Now().Add(wait))
	n, err := c.u.Read(buf)
	if err != nil {
		return address.Address{}, nil, err
	}
	src, used, err := address.Parse(buf[3:n])
	return src, buf[3+used : n], err
}

// udpServer 把数据报原样送回，并把来源地址附在末尾。
func udpServer(t testing.TB) (*net.UDPConn, address.Address) {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadBuffer(4 << 20)
	t.Cleanup(func() { c.Close() })
	go func() {
		buf := make([]byte, 65535)
		for {
			n, from, err := c.ReadFromUDPAddrPort(buf)
			if err != nil {
				return
			}
			_, _ = c.WriteToUDPAddrPort(fmt.Appendf(buf[:n:n], "|%d", from.Port()), from)
		}
	}()
	return c, address.FromAddrPort(c.LocalAddr().(*net.UDPAddr).AddrPort())
}

func roundTrip(t testing.TB, c *udpClient, dst address.Address, b []byte) (src address.Address, port string) {
	t.Helper()
	for range 20 { // 链路会丢包，UDP 应用自行重试
		c.send(dst, b)
		src, got, err := c.recv(500 * time.Millisecond)
		if err != nil {
			continue
		}
		i := bytes.LastIndexByte(got, '|')
		if i < 0 || !bytes.Equal(got[:i], b) {
			t.Fatalf("内容不一致: 收到 %d 字节", len(got))
		}
		return src, string(got[i+1:])
	}
	t.Fatal("没有回包")
	return
}

func TestUDP(t *testing.T) {
	w := newWorld(t, testnet.Conditions{Delay: 5 * time.Millisecond})
	a, addrA := udpServer(t)
	_, addrB := udpServer(t)
	eachNode(t, func(t *testing.T, node string) {
		c := associate(t, w, node)
		src, portA := roundTrip(t, c, addrA, []byte("hello"))
		if src != addrA {
			t.Fatal(src)
		}
		if _, portB := roundTrip(t, c, addrB, []byte("hello")); portB != portA {
			t.Fatal("不同目标看到的出口端口不同", portA, portB)
		}
		roundTrip(t, c, addrA, random(8000))
		roundTrip(t, c, addrA, nil)
		name, _ := address.New("localhost", addrA.Port)
		if _, p := roundTrip(t, c, name, []byte("name")); p != portA {
			t.Fatal("域名目标使用了不同的出口端口")
		}
		// 第三方主动发来的包也应收到。
		var p uint16
		_, _ = fmt.Sscan(portA, &p)
		stranger, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		defer stranger.Close()
		_, _ = stranger.WriteToUDPAddrPort([]byte("hi"), netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), p))
		if from, got, err := c.recv(5 * time.Second); err != nil || string(got) != "hi" || from.Port != uint16(stranger.LocalAddr().(*net.UDPAddr).Port) {
			t.Fatal(from, got, err)
		}
		c.ctl.Close()
		for end := time.Now().Add(5 * time.Second); w.server.nat.Len() > 0; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("控制连接断开后，出口没有释放端口")
			}
		}
	})
	_ = a
}

func TestUDPDeliveryUnderLoss(t *testing.T) {
	w := newWorld(t, testnet.Conditions{Delay: 20 * time.Millisecond, Loss: 0.1})
	_, addr := udpServer(t)
	eachNode(t, func(t *testing.T, node string) {
		c := associate(t, w, node)
		run := func(total int) int {
			seen := map[uint32]bool{}
			done := make(chan struct{})
			go func() {
				defer close(done)
				for len(seen) < total {
					_, b, err := c.recv(2 * time.Second)
					if err != nil {
						return
					}
					seen[binary.BigEndian.Uint32(b)] = true
				}
			}()
			for i := range total {
				c.send(addr, binary.BigEndian.AppendUint32(nil, uint32(i)))
				time.Sleep(2 * time.Millisecond)
			}
			<-done
			return len(seen)
		}
		run(1500) // 让丢包估计稳定
		if got := run(2000); got < 1960 {
			t.Fatalf("往返到达率 %.1f%%，未经修复时约为 81%%", float64(got)/20)
		} else {
			t.Logf("往返到达率 %.2f%%", float64(got)/20)
		}
	})
}

// slowDownload 下载 data，期间在 at 处调用 f。
func slowDownload(t testing.TB, w *world, node string, size int, during func()) time.Duration {
	t.Helper()
	data := random(size)
	addr := tcpServer(t, "127.0.0.1:0", func(c *net.TCPConn) { _, _ = c.Write(data) })
	c, err := w.dialer(node).Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(3 * time.Minute))
	h := sha256.New()
	var worst time.Duration
	last, total, fired := time.Now(), 0, false
	buf := make([]byte, 64<<10)
	for total < size {
		n, err := c.Read(buf)
		if err != nil {
			t.Fatalf("在 %d/%d 处中断: %v", total, size, err)
		}
		h.Write(buf[:n])
		total += n
		worst, last = max(worst, time.Since(last)), time.Now()
		if !fired && total > size/4 {
			fired = true
			during()
		}
	}
	if sum := sha256.Sum256(data); !bytes.Equal(h.Sum(nil), sum[:]) {
		t.Fatal("内容不一致")
	}
	return worst
}

func TestEntryFailoverKeepsStream(t *testing.T) {
	w := newWorld(t, testnet.Conditions{Delay: 25 * time.Millisecond, Rate: 50e6})
	stall := slowDownload(t, w, "chain", 20<<20, func() { w.carry.Down(true) })
	t.Logf("切换入口时最长停顿 %v", stall.Round(time.Millisecond))
	if stall > 5*time.Second {
		t.Fatal("停顿超过 5 秒")
	}
	n, _ := w.client.manager.Node("chain")
	if st := n.Status().Stats; st == nil || st.Entry != w.relayed.Addr() {
		t.Fatalf("没有切换到中转入口: %+v", st)
	}
}

func TestOutageKeepsStream(t *testing.T) {
	w := newWorld(t, testnet.Conditions{Delay: 25 * time.Millisecond, Rate: 50e6})
	slowDownload(t, w, "direct", 10<<20, func() {
		w.direct.Down(true)
		time.AfterFunc(30*time.Second, func() { w.direct.Down(false) })
	})
}

// TestFlapping 反复断开链路。完整的 1000 次由 WEFT_LONG=1 启用。
func TestFlapping(t *testing.T) {
	flaps := 100
	if os.Getenv("WEFT_LONG") != "" {
		flaps = 1000
	}
	w := newWorld(t, testnet.Conditions{Delay: 5 * time.Millisecond, Rate: 20e6})
	_, udp := udpServer(t)
	c := associate(t, w, "direct")
	_, before := roundTrip(t, c, udp, []byte("x"))
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for range flaps {
			w.direct.Down(true)
			time.Sleep(time.Duration(5+mrand.IntN(60)) * time.Millisecond)
			w.direct.Down(false)
			time.Sleep(time.Duration(5+mrand.IntN(60)) * time.Millisecond)
		}
		close(stop)
	}()
	rounds := 0
	for run := true; run; rounds++ {
		slowDownload(t, w, "direct", 1<<20, func() {})
		select {
		case <-stop:
			run = false
		default:
		}
	}
	<-done
	if _, after := roundTrip(t, c, udp, []byte("x")); after != before {
		t.Fatal("出口 UDP 端口发生变化", before, after)
	}
	t.Logf("断开 %d 次，期间完成 %d 次下载", flaps, rounds)
}

func TestReload(t *testing.T) {
	w := newWorld(t, testnet.Conditions{Delay: 10 * time.Millisecond, Rate: 50e6})
	path := filepath.Join(w.dir, "client.yaml")
	sock, err := control.Path(path)
	if err != nil {
		t.Fatal(err)
	}
	slowDownload(t, w, "direct", 5<<20, func() {
		body := strings.Replace(w.clientConfig(""), "name: broken", "name: renamed", 1)
		write(t, path, body)
		out, err := control.Call(t.Context(), sock, "POST", "reload")
		if err != nil || !strings.Contains(string(out), `"Added":["renamed"]`) || !strings.Contains(string(out), `"Removed":["broken"]`) {
			t.Errorf("%s %v", out, err)
		}
	})
	write(t, path, strings.Replace(w.clientConfig(""), token, token+"x", 1))
	if _, err := control.Call(t.Context(), sock, "POST", "reload"); err == nil || !strings.Contains(err.Error(), "重启") {
		t.Fatal(err)
	}
	// 出口移除用户后，该用户立即无法使用；其他用户不受影响。
	server := filepath.Join(w.dir, "server.yaml")
	b, _ := os.ReadFile(server)
	write(t, server, strings.Replace(string(b), "  - { name: alice, password: \"alice-0001\" }\n", "", 1))
	if _, err := w.server.Reload(); err != nil {
		t.Fatal(err)
	}
	c, err := w.dialer("direct").Dial("tcp", tcpServer(t, "127.0.0.1:0", digest))
	if err == nil {
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		_ = c.(*net.TCPConn).CloseWrite()
		if n, _ := io.Copy(io.Discard, c); n > 0 {
			t.Fatal("已移除的用户仍可使用")
		}
		c.Close()
	}
}

// recorder 记录到达出口设备的包。
type recorder struct {
	*exit.NAT
	got chan udpframe.Frame
}

func (r recorder) Write(b []byte) (int, error) {
	if f, err := udpframe.Decode(append([]byte(nil), b...)); err == nil {
		r.got <- f
	}
	return len(b), nil
}

func TestCannotUseAnotherUsersAddress(t *testing.T) {
	r := recorder{exit.NewNAT(exit.Policy{}, nil), make(chan udpframe.Frame, 100)}
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	srv, err := transport.NewServer(transport.ServerConfig{
		Listen: addr, Users: []transport.User{{Name: "alice", Password: "alice-0001"}, {Name: "bob", Password: "bob-00001"}}, Device: r,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx) }()
	defer func() { cancel(); <-done }()
	ap := net.UDPAddrFromAddrPort(netip.MustParseAddrPort(addr))
	for _, claimed := range []string{"bob", "alice"} {
		mux := udpframe.NewMux(udpframe.RandomAddr(claimed))
		s, err := transport.Connect(t.Context(), transport.ClientConfig{Password: "alice-0001", Entries: []*net.UDPAddr{ap}, Paths: 1}, mux)
		if err != nil {
			t.Fatal(err)
		}
		a, _ := mux.Open()
		for range 10 {
			_ = a.WriteTo([]byte("x"), address.FromAddrPort(netip.MustParseAddrPort("8.8.8.8:53")))
			time.Sleep(20 * time.Millisecond)
		}
		select {
		case f := <-r.got:
			if claimed == "bob" {
				t.Fatalf("alice 冒用了 bob 的地址: %+v", f)
			}
		case <-time.After(time.Second):
			if claimed == "alice" {
				t.Fatal("本人的地址也被拒绝")
			}
		}
		s.Close()
	}
}

func TestNoGoroutineLeak(t *testing.T) {
	before := runtime.NumGoroutine()
	t.Run("run", func(t *testing.T) {
		w := newWorld(t, testnet.Conditions{})
		addr := tcpServer(t, "127.0.0.1:0", digest)
		_, udp := udpServer(t)
		eachNode(t, func(t *testing.T, node string) {
			upload(t, w.dialer(node), addr, random(1<<20))
			roundTrip(t, associate(t, w, node), udp, []byte("x"))
		})
	})
	for end := time.Now().Add(10 * time.Second); runtime.NumGoroutine() > before+2; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			buf := make([]byte, 1<<20)
			t.Fatalf("开始 %d，结束 %d\n%s", before, runtime.NumGoroutine(), buf[:runtime.Stack(buf, true)])
		}
	}
}

func TestConfigEntryLimit(t *testing.T) {
	if _, err := config.ParseEndpoint("h:1-65"); err == nil {
		t.Fatal("端口范围应受限")
	}
}

// TestShutdownWithHalfClosedConnection 防止回归：客户端已半关闭、远端沉默时，退出曾经永久阻塞。
func TestShutdownWithHalfClosedConnection(t *testing.T) {
	start := time.Now()
	t.Run("run", func(t *testing.T) {
		w := newWorld(t, testnet.Conditions{})
		got := make(chan struct{})
		addr := tcpServer(t, "127.0.0.1:0", func(c *net.TCPConn) {
			_, _ = io.Copy(io.Discard, c)
			close(got)
			time.Sleep(time.Minute)
		})
		c, err := w.dialer("direct").Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		_ = c.(interface{ CloseWrite() error }).CloseWrite()
		<-got
		start = time.Now()
	})
	if d := time.Since(start); d > 10*time.Second {
		t.Fatal("退出耗时", d)
	}
}
