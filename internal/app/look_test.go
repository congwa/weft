// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package app

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/net/proxy"

	"github.com/congwa/weft/internal/testnet"
	"github.com/congwa/weft/runtime"
)

// TestLook 使用 QUIC 外观时，握手的第一个包是 QUIC Initial，TCP 与 UDP 都能使用；
// 不带正确密码的探测得不到应答。
func TestLook(t *testing.T) {
	w := newWorld(t, testnet.Conditions{})
	port := freePort(t)
	l, err := testnet.New(fmt.Sprintf("127.0.0.1:%d", port), fmt.Sprintf("[::1]:%d", port), testnet.Conditions{Delay: 5 * time.Millisecond, Loss: 0.02})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	s, err := NewServer(write(t, filepath.Join(w.dir, "look.yaml"), fmt.Sprintf(
		"listen: \"[::1]:%d\"\nlook: quic\nallow_private: [127.0.0.0/8, \"::1\"]\n%s", port, serverUsers)), logger(t, "look"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	defer func() { cancel(); <-done }()

	silent, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	node := func(name string, entry net.Addr) string {
		return fmt.Sprintf("  - { name: %s, user: alice, password: alice-0001, look: quic, look_name: www.example.com, entries: [\"%v\"] }\n", name, entry)
	}
	entry, _ := net.ResolveUDPAddr("udp", l.Addr())
	write(t, w.client.path, w.clientConfig(node("quic", entry)+node("silent", silent.LocalAddr())))
	if _, err := w.client.Reload(); err != nil {
		t.Fatal(err)
	}
	tcp := tcpServer(t, "127.0.0.1:0", digest)
	_, echo := udpServer(t)

	go func() { _, _ = w.dialer("silent").Dial("tcp", tcp) }()
	b := make([]byte, 2048)
	_ = silent.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err := silent.Read(b)
	if err != nil || n < 1200 || b[0]&0xf0 != 0xc0 || binary.BigEndian.Uint32(b[1:]) != 1 {
		t.Fatalf("第一个包不是 QUIC v1 Initial: %d 字节，% x %v", n, b[:5], err)
	}

	stranger, err := net.Dial("udp", l.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer stranger.Close()
	for range 5 {
		_, _ = stranger.Write(random(1200))
		_, _ = stranger.Write([]byte("hello"))
	}
	_ = stranger.SetReadDeadline(time.Now().Add(time.Second))
	if n, err := stranger.Read(b); err == nil {
		t.Errorf("陌生来源得到了 %d 字节的应答", n)
	}

	upload(t, w.dialer("quic"), tcp, random(5<<20))
	roundTrip(t, associate(t, w, "quic"), echo, random(3000))
	if os.Getenv("WEFT_NATIVE_KERNELS") != "" {
		eachNative(t, func(t *testing.T, bin string, ad runtime.Adapter) {
			addr := startKernelWith(t, w, bin, ad, "quic", native, nil)
			d, _ := proxy.SOCKS5("tcp", addr, nil, proxy.Direct)
			upload(t, d, tcp, random(5<<20))
			roundTrip(t, kernelAssociate(t, addr), echo, random(3000))
		})
	}
}
