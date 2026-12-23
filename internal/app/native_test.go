// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package app

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/proxy"
	"gopkg.in/yaml.v3"

	"github.com/congwa/weft/address"
	"github.com/congwa/weft/internal/testnet"
	"github.com/congwa/weft/runtime"
)

var native = runtime.Options{Native: true}

// eachNative 对每个内置内核执行 f。内核直接连接出口，不经过 w.client。
func eachNative(t *testing.T, f func(t *testing.T, bin string, a runtime.Adapter)) {
	for bin, a := range kernels(t, "WEFT_NATIVE_KERNELS") {
		t.Run(a.Name(), func(t *testing.T) { f(t, bin, a) })
	}
}

func TestNativeKernels(t *testing.T) {
	eachNative(t, func(t *testing.T, bin string, ad runtime.Adapter) {
		for _, node := range []string{"direct", "chain"} {
			t.Run(node, func(t *testing.T) {
				w := newWorld(t, testnet.Conditions{Delay: 10 * time.Millisecond, Loss: 0.02})
				tcp := tcpServer(t, "127.0.0.1:0", digest)
				_, port, _ := net.SplitHostPort(tcp)
				_, a := udpServer(t)
				_, b := udpServer(t)
				addr := startKernelWith(t, w, bin, ad, node, native, nil)
				d, _ := proxy.SOCKS5("tcp", addr, nil, proxy.Direct)
				upload(t, d, tcp, random(3<<20))
				upload(t, d, "localhost:"+port, random(1000))
				u := kernelAssociate(t, addr)
				_, p1 := roundTrip(t, u, a, []byte("hello"))
				if _, p2 := roundTrip(t, u, b, random(1200)); p1 != p2 {
					t.Errorf("不同目标看到的出口端口不同: %s %s", p1, p2)
				}
				roundTrip(t, u, a, random(8000))
				name, _ := address.New("localhost", a.Port)
				roundTrip(t, u, name, []byte("name"))
				var out uint16
				_, _ = fmt.Sscan(p1, &out)
				stranger, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
				defer stranger.Close()
				_, _ = stranger.WriteToUDPAddrPort([]byte("hi"), netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), out))
				if _, got, err := u.recv(5 * time.Second); err != nil || string(got) != "hi" {
					t.Errorf("没有收到第三方发来的包: %q %v", got, err)
				}
				if used := w.direct.Flows() + w.carry.Flows() + w.relayed.Flows(); used == 0 {
					t.Error("流量没有经过 weft")
				}
				if st := w.client.manager.Status(); st[0].Stats != nil || st[1].Stats != nil {
					t.Error("流量经过了独立客户端")
				}
			})
		}
	})
}

// TestNativeAbort 应用中止连接时，目标应看到重置，而不是正常结束。
func TestNativeAbort(t *testing.T) {
	eachNative(t, func(t *testing.T, bin string, ad runtime.Adapter) {
		w := newWorld(t, testnet.Conditions{Delay: 5 * time.Millisecond})
		result := make(chan error, 1)
		target := tcpServer(t, "127.0.0.1:0", func(c *net.TCPConn) {
			_, err := io.Copy(io.Discard, c)
			result <- err
		})
		d, _ := proxy.SOCKS5("tcp", startKernelWith(t, w, bin, ad, "direct", native, nil), nil, proxy.Direct)
		c, err := d.Dial("tcp", target)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = c.Write(random(100 << 10))
		time.Sleep(300 * time.Millisecond)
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

// download 经 d 下载 size 字节并核对内容，进行到四分之一时调用 during。
func download(t *testing.T, d proxy.Dialer, size int, during func()) {
	t.Helper()
	data := random(size)
	target := tcpServer(t, "127.0.0.1:0", func(c *net.TCPConn) { _, _ = c.Write(data) })
	c, err := d.Dial("tcp", target)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(time.Minute))
	h := sha256.New()
	if _, err := io.CopyN(h, c, int64(size/4)); err != nil {
		t.Fatal(err)
	}
	during()
	if _, err := io.CopyN(h, c, int64(size-size/4)); err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(data); !bytes.Equal(h.Sum(nil), sum[:]) {
		t.Fatal("内容不一致")
	}
}

func TestNativeFailover(t *testing.T) {
	eachNative(t, func(t *testing.T, bin string, ad runtime.Adapter) {
		w := newWorld(t, testnet.Conditions{Delay: 20 * time.Millisecond, Rate: 40e6})
		d, _ := proxy.SOCKS5("tcp", startKernelWith(t, w, bin, ad, "chain", native, nil), nil, proxy.Direct)
		download(t, d, 12<<20, func() { w.carry.Down(true); w.relayed.Down(false) })
		if w.relayed.Flows() == 0 {
			t.Error("没有切换到另一个入口")
		}
	})
}

// TestNativeReload mihomo 重载配置时，未改动的节点沿用会话；改动的节点使用新配置，已有连接都不中断。
func TestNativeReload(t *testing.T) {
	eachNative(t, func(t *testing.T, bin string, ad runtime.Adapter) {
		if ad.Name() != "mihomo" {
			t.Skip("sing-box 重载时会重建整个实例，所有协议的连接都会中断")
		}
		w := newWorld(t, testnet.Conditions{Delay: 20 * time.Millisecond, Rate: 40e6})
		ln, _ := net.Listen("tcp", "127.0.0.1:0")
		api := ln.Addr().String()
		ln.Close()
		var full map[string]any
		d, _ := proxy.SOCKS5("tcp", startKernelWith(t, w, bin, ad, "direct", native, func(m map[string]any) {
			m["external-controller"] = api
			full = m
		}), nil, proxy.Direct)
		reload := func() {
			y, _ := yaml.Marshal(full)
			body, _ := json.Marshal(map[string]string{"payload": string(y)})
			req, _ := http.NewRequest("PUT", "http://"+api+"/configs?force=true", bytes.NewReader(body))
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusNoContent {
				t.Fatal(resp.Status, string(b))
			}
		}
		same := func() (flows int) {
			download(t, d, 10<<20, func() {
				time.Sleep(time.Second) // 等全部路径建立
				flows = w.direct.Flows()
				reload()
				reload()
			})
			download(t, d, 1<<20, func() {})
			return w.direct.Flows() - flows
		}
		if n := same(); n != 0 {
			t.Errorf("配置没有变化，却新建了 %d 条路径", n)
		}
		full["proxies"].([]any)[0].(map[string]any)["paths"] = 2
		if n := same(); n == 0 {
			t.Error("改动后的节点没有使用新会话")
		}
	})
}

// TestNativeBinding 内核配置的网卡绑定必须作用于 weft 的套接字，否则开启 TUN 时会形成回环。
func TestNativeBinding(t *testing.T) {
	ip, other := lan(t)
	eachNative(t, func(t *testing.T, bin string, ad runtime.Adapter) {
		w := newWorld(t, testnet.Conditions{})
		_, number, _ := net.SplitHostPort(w.server.cfg.Listen)
		port, _ := net.LookupPort("udp", number)
		l, err := testnet.New(net.JoinHostPort(ip, fmt.Sprint(port)), fmt.Sprintf("[::1]:%d", port), testnet.Conditions{})
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		target := tcpServer(t, "127.0.0.1:0", digest)
		try := func(iface string) bool {
			addr := startKernelWith(t, w, bin, ad, "direct", native, func(m map[string]any) {
				key, list, place, name := "proxies", "entries", m, "interface-name"
				if ad.Name() != "mihomo" {
					key, place, name = "outbounds", m["route"].(map[string]any), "default_interface"
				}
				m[key].([]any)[0].(map[string]any)[list] = []any{l.Addr()}
				if iface != "" {
					place[name] = iface
				}
			})
			d, _ := proxy.SOCKS5("tcp", addr, nil, proxy.Direct)
			c, err := d.Dial("tcp", target)
			if err != nil {
				return false
			}
			defer c.Close()
			_ = c.SetDeadline(time.Now().Add(7 * time.Second))
			_, _ = c.Write([]byte("x"))
			_ = c.(interface{ CloseWrite() error }).CloseWrite()
			_, err = io.ReadFull(c, make([]byte, 32))
			return err == nil
		}
		if !try("") {
			t.Fatal("不绑定网卡时应能连接")
		}
		if try(other) {
			t.Fatalf("绑定到 %s 后仍能连接，说明绑定没有生效", other)
		}
	})
}

// lan 返回本机一个局域网地址，以及一个到不了该地址的网卡。
func lan(t *testing.T) (ip, other string) {
	if os.Getenv("WEFT_NATIVE_KERNELS") == "" {
		t.Skip("未设置 WEFT_NATIVE_KERNELS")
	}
	ifaces, _ := net.Interfaces()
	for _, i := range ifaces {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := i.Addrs()
		found := false
		for _, a := range addrs {
			if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Is4() && p.Addr().IsPrivate() && ip == "" {
				ip, found = p.Addr().String(), true
			}
		}
		if !found && other == "" && !strings.HasPrefix(i.Name, "utun") {
			other = i.Name
		}
	}
	if ip == "" || other == "" {
		t.Skip("本机没有可用于验证的局域网地址或第二块网卡")
	}
	return ip, other
}
