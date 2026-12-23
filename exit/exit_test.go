// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package exit

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/congwa/weft/address"
	"github.com/congwa/weft/udpframe"
)

var loopback = Policy{Allow: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}

func TestPolicy(t *testing.T) {
	p := Policy{Allow: []netip.Prefix{netip.MustParsePrefix("10.1.0.0/16")}}
	for ip, ok := range map[string]bool{
		"8.8.8.8": true, "2606:4700::1111": true, "10.1.2.3": true, "::ffff:8.8.8.8": true, "64:ff9b::808:808": true,
		"10.2.0.1": false, "127.0.0.1": false, "::1": false, "169.254.169.254": false, "100.100.100.200": false,
		"192.168.1.1": false, "172.16.0.1": false, "0.0.0.0": false, "::": false, "224.0.0.1": false, "255.255.255.255": false,
		"fe80::1": false, "fd00:ec2::254": false, "ff02::1": false, "192.0.0.192": false,
		"64:ff9b:1::a01:1": false, "::ffff:0:127.0.0.1": false,
		"::ffff:127.0.0.1": false, "::7f00:1": false, "64:ff9b::7f00:1": false, "2002:7f00:1::": false, "2002:a00:1::": false,
	} {
		if err := p.Check(netip.MustParseAddr(ip)); (err == nil) != ok {
			t.Errorf("%s: %v", ip, err)
		}
	}
}

func TestDialRefusesNameToPrivate(t *testing.T) { // localhost 解析到回环地址
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	if _, err := (Policy{}).Dial(t.Context(), "tcp", "localhost:"+port); err == nil || !strings.Contains(err.Error(), "拒绝访问内部地址") {
		t.Fatal(err)
	}
	c, err := loopback.Dial(t.Context(), "tcp4", "localhost:"+port)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
}

type fakeResolver struct {
	ips   []netip.Addr
	calls atomic.Int32
}

func (r *fakeResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	r.calls.Add(1)
	if r.ips == nil {
		return nil, errors.New("不存在")
	}
	return r.ips, nil
}

func peer(t *testing.T) *net.UDPConn {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	return c
}

func addrOf(c *net.UDPConn) address.Address {
	return address.FromAddrPort(c.LocalAddr().(*net.UDPAddr).AddrPort())
}

func send(t *testing.T, n *NAT, src netip.Addr, id uint32, dst address.Address, b string) {
	t.Helper()
	pkt, err := udpframe.Encode(udpframe.Frame{Src: src, Dst: udpframe.ServerAddr, Type: udpframe.Data, ID: id, Peer: dst, Payload: []byte(b)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := n.Write(pkt); err != nil {
		t.Fatal(err)
	}
}

func recv(t *testing.T, n *NAT) udpframe.Frame {
	t.Helper()
	buf := make([]byte, 65535)
	_ = n.SetReadDeadline(time.Now().Add(5 * time.Second))
	size, err := n.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	f, err := udpframe.Decode(buf[:size])
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func read(t *testing.T, c *net.UDPConn) (string, netip.AddrPort) {
	t.Helper()
	buf := make([]byte, 65535)
	n, from, err := c.ReadFromUDPAddrPort(buf)
	if err != nil {
		t.Fatal(err)
	}
	return string(buf[:n]), from
}

func TestFullCone(t *testing.T) {
	n := NewNAT(loopback, nil)
	defer n.Close()
	a, b, stranger := peer(t), peer(t), peer(t)
	src := udpframe.RandomAddr("u")
	send(t, n, src, 1, addrOf(a), "to-a")
	send(t, n, src, 1, addrOf(b), "to-b")
	got, fromA := read(t, a)
	_, fromB := read(t, b)
	if got != "to-a" || fromA != fromB {
		t.Fatalf("同一关联的出口端口不同: %v %v", fromA, fromB)
	}
	send(t, n, src, 2, addrOf(a), "other")
	if _, from := read(t, a); from == fromA {
		t.Fatal("不同关联共用了出口端口")
	}
	if _, err := stranger.WriteToUDPAddrPort([]byte("hello"), fromA); err != nil {
		t.Fatal(err)
	}
	f := recv(t, n)
	if f.Dst != src || f.ID != 1 || f.Peer != addrOf(stranger) || string(f.Payload) != "hello" {
		t.Fatalf("%+v", f)
	}
}

func TestDomainResolvedOnceAndQueued(t *testing.T) {
	r := &fakeResolver{ips: []netip.Addr{netip.MustParseAddr("10.0.0.1"), netip.MustParseAddr("127.0.0.1")}}
	n := NewNAT(loopback, r)
	defer n.Close()
	p := peer(t)
	dst, _ := address.New("game.example", addrOf(p).Port)
	src := udpframe.RandomAddr("u")
	for _, m := range []string{"1", "2", "3"} {
		send(t, n, src, 1, dst, m)
	}
	seen := map[string]bool{}
	for range 3 {
		m, _ := read(t, p)
		seen[m] = true
	}
	if len(seen) != 3 || r.calls.Load() != 1 {
		t.Fatal(seen, r.calls.Load())
	}
}

func TestDomainToPrivateIsRefused(t *testing.T) {
	n := NewNAT(Policy{}, &fakeResolver{ips: []netip.Addr{netip.MustParseAddr("127.0.0.1")}})
	defer n.Close()
	p := peer(t)
	dst, _ := address.New("evil.example", addrOf(p).Port)
	send(t, n, udpframe.RandomAddr("u"), 1, dst, "x")
	send(t, n, udpframe.RandomAddr("u"), 1, addrOf(p), "x")
	_ = p.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	if _, _, err := p.ReadFrom(make([]byte, 10)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal("内部地址收到了数据", err)
	}
}

func TestLimitCloseAndIdle(t *testing.T) {
	n := NewNAT(loopback, nil)
	defer n.Close()
	n.perUser, n.idle = 3, 400*time.Millisecond
	p := peer(t)
	src, other := udpframe.RandomAddr("u"), udpframe.RandomAddr("v")
	send(t, n, other, 1, addrOf(p), "x")
	for id := range uint32(5) {
		send(t, n, src, id, addrOf(p), "x")
		time.Sleep(time.Millisecond)
	}
	if n.Len() != 4 {
		t.Fatal("每个用户的上限没有生效", n.Len())
	}
	if n.assocs[assocKey{src, 0}] != nil || n.assocs[assocKey{src, 4}] == nil {
		t.Fatal("应淘汰最久未使用的关联")
	}
	pkt, _ := udpframe.Encode(udpframe.Frame{Src: src, Dst: udpframe.ServerAddr, Type: udpframe.Close, ID: 4})
	_, _ = n.Write(pkt)
	if n.Len() != 3 {
		t.Fatal("Close 没有释放关联")
	}
	for end := time.Now().Add(3 * time.Second); n.Len() > 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("空闲关联没有释放", n.Len())
		}
	}
	if len(n.users) != 0 {
		t.Fatal("用户计数没有归零")
	}
}

// TestOwnAddress 出口自身的公网地址等同于回环，默认拒绝，可以放行。
func TestOwnAddress(t *testing.T) {
	list, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	own := OwnAddrs()
	for _, a := range list {
		if ip := netip.MustParsePrefix(a.String()).Addr(); !own(ip.Unmap().WithZone("")) {
			t.Error(ip, "没有被识别为本机地址")
		}
	}
	public := netip.MustParseAddr("8.8.4.4")
	if own(public) {
		t.Error(public)
	}
	refused := 0
	p := Policy{Own: func(ip netip.Addr) bool { return ip == public }, Refused: func(error) { refused++ }}
	if _, err := p.Dial(t.Context(), "tcp", "8.8.4.4:22"); err == nil || !strings.Contains(err.Error(), "allow_private") || refused != 1 {
		t.Error(err, refused)
	}
	if p.Check(netip.MustParseAddr("64:ff9b::808:404")) == nil {
		t.Error("可以借 NAT64 前缀绕过")
	}
	p.Allow = []netip.Prefix{netip.MustParsePrefix("8.8.4.4/32")}
	if err := p.Check(public); err != nil {
		t.Error(err)
	}
}

type blockedResolver struct{ started atomic.Int32 }

func (r *blockedResolver) LookupNetIP(ctx context.Context, _, _ string) ([]netip.Addr, error) {
	r.started.Add(1)
	<-ctx.Done()
	return nil, ctx.Err()
}

// TestResolveLimit 大量不同域名不能让出口无限制地创建协程。
func TestResolveLimit(t *testing.T) {
	r := &blockedResolver{}
	n := NewNAT(Policy{}, r)
	defer n.Close()
	src := udpframe.RandomAddr("u")
	for i := range 5000 {
		dst, _ := address.New(fmt.Sprintf("h%d.example", i), 53)
		send(t, n, src, 1, dst, "x")
	}
	time.Sleep(100 * time.Millisecond)
	if got := r.started.Load(); got != resolvesMax {
		t.Fatalf("同时进行 %d 个解析", got)
	}
	for end := time.Now().Add(resolveWait + 3*time.Second); len(n.resolves) > 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("解析名额没有归还")
		}
	}
}

func FuzzWrite(f *testing.F) {
	f.Add([]byte{0x60})
	n := NewNAT(Policy{}, &fakeResolver{})
	f.Fuzz(func(t *testing.T, b []byte) {
		if fr, err := udpframe.Decode(b); err == nil && !fr.Peer.IsDomain() && (Policy{}).Check(fr.Peer.IP) == nil {
			return // 不向真实的公网地址发包
		}
		_, _ = n.Write(b)
	})
}
