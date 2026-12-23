// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package udpframe

import (
	"bytes"
	"encoding/hex"
	"errors"
	"net"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/congwa/weft/address"
)

func target(s string) address.Address { return address.FromAddrPort(netip.MustParseAddrPort(s)) }

func TestVector(t *testing.T) { // 与 docs/udpframe.md 中的测试向量一致
	b, err := Encode(Frame{Src: netip.MustParseAddr("fd00::2"), Dst: ServerAddr, Type: Data, ID: 7, Peer: target("1.2.3.4:53"), Payload: []byte("hi")})
	if err != nil {
		t.Fatal(err)
	}
	const want = "60000000000ffd40" + "fd000000000000000000000000000002" + "fd776566740000000000000000000001" +
		"0101" + "00000007" + "01010203040035" + "6869"
	if got := hex.EncodeToString(b); got != want {
		t.Fatalf("\n得到 %s\n期望 %s", got, want)
	}
}

func TestUserPrefix(t *testing.T) {
	a, b := UserPrefix("alice"), UserPrefix("bob")
	if a == b || a.Bits() != 64 || a.Addr().As16()[0] != 0xfd || a.Contains(ServerAddr) {
		t.Fatal(a, b)
	}
	x, y := RandomAddr("alice"), RandomAddr("alice")
	if x == y || !a.Contains(x) || b.Contains(x) {
		t.Fatal(x, y)
	}
}

func TestTooLarge(t *testing.T) {
	_, err := Encode(Frame{Src: ServerAddr, Dst: ServerAddr, Type: Data, Peer: target("1.2.3.4:53"), Payload: make([]byte, 65535)})
	if !errors.Is(err, ErrTooLarge) {
		t.Fatal(err)
	}
}

func TestMux(t *testing.T) {
	m := NewMux(RandomAddr("alice"))
	a, _ := m.Open()
	b, _ := m.Open()
	if err := a.WriteTo([]byte("ping"), target("9.9.9.9:53")); err != nil {
		t.Fatal(err)
	}
	pkt, ok := m.Next()
	f, err := Decode(pkt)
	if !ok || err != nil || f.Src != m.Addr() || string(f.Payload) != "ping" {
		t.Fatal(f, err)
	}
	reply, _ := Encode(Frame{Src: ServerAddr, Dst: m.Addr(), Type: Data, ID: f.ID, Peer: target("8.8.8.8:1"), Payload: []byte("pong")})
	m.Deliver(reply)
	buf := make([]byte, 100)
	n, src, err := a.ReadFrom(buf)
	if err != nil || string(buf[:n]) != "pong" || src != target("8.8.8.8:1") {
		t.Fatal(n, src, err)
	}
	select {
	case <-b.in:
		t.Fatal("回包送到了错误的关联")
	default:
	}
	_ = a.Close()
	if pkt, _ = m.Next(); pkt == nil {
		t.Fatal("没有发出关闭通知")
	}
	if f, _ = Decode(pkt); f.Type != Close {
		t.Fatal(f)
	}
	if err := a.WriteTo(nil, target("9.9.9.9:53")); !errors.Is(err, net.ErrClosed) {
		t.Fatal(err)
	}
	m.Close()
	if _, err := m.Open(); err == nil {
		t.Fatal("关闭后仍可打开关联")
	}
}

func TestMuxWakeAndOverflow(t *testing.T) {
	m := NewMux(RandomAddr("a"))
	m.Wake()
	start := time.Now()
	if _, ok := m.Next(); ok || time.Since(start) > readWait/2 {
		t.Fatal("Wake 没有生效")
	}
	a, _ := m.Open()
	for i := range sendQueue + 10 {
		_ = a.WriteTo([]byte{byte(i), byte(i >> 8)}, target("9.9.9.9:53"))
	}
	pkt, _ := m.Next()
	if f, _ := Decode(pkt); !bytes.Equal(f.Payload, []byte{10, 0}) {
		t.Fatalf("应丢弃最旧的包，队首是 %v", f.Payload)
	}
}

// TestStaleDatagramsAreDropped 积压期间过时的数据报不再发送，关闭通知仍须送达。
func TestStaleDatagramsAreDropped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := NewMux(RandomAddr("a"))
		a, _ := m.Open()
		b, _ := m.Open()
		_ = a.WriteTo([]byte("old"), target("9.9.9.9:53"))
		_ = b.Close()
		time.Sleep(maxAge + time.Second)
		_ = a.WriteTo([]byte("new"), target("9.9.9.9:53"))
		first, _ := m.Next()
		second, _ := m.Next()
		f1, _ := Decode(first)
		f2, _ := Decode(second)
		if f1.Type != Close || string(f2.Payload) != "new" {
			t.Fatalf("%+v %+v", f1, f2)
		}
		if _, ok := m.Next(); ok {
			t.Fatal("过时的数据报仍被发送")
		}
	})
}

func FuzzDecode(f *testing.F) {
	b, _ := Encode(Frame{Src: RandomAddr("a"), Dst: ServerAddr, Type: Data, ID: 1, Peer: target("1.2.3.4:5"), Payload: []byte("x")})
	f.Add(b)
	f.Fuzz(func(t *testing.T, b []byte) {
		fr, err := Decode(b)
		if err != nil {
			return
		}
		again, err := Encode(fr)
		if err != nil {
			t.Fatal(err)
		}
		got, err := Decode(again)
		if err != nil || got.ID != fr.ID || got.Peer != fr.Peer || !bytes.Equal(got.Payload, fr.Payload) {
			t.Fatalf("重新编码后不一致: %+v %+v %v", fr, got, err)
		}
	})
}
