// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package app

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"golang.org/x/net/proxy"

	"github.com/congwa/weft/internal/testnet"
	"github.com/congwa/weft/transport"
	"github.com/congwa/weft/udpframe"
)

// baseline 直接使用传输层，不经过 SOCKS5、节点管理和内核。
func baseline(t testing.TB, w *world) (*transport.Session, *udpframe.Mux) {
	t.Helper()
	mux := udpframe.NewMux(udpframe.RandomAddr("bob"))
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	s, err := transport.Connect(ctx, transport.ClientConfig{
		Password: "bob-00001", Paths: 4,
		Entries: []*net.UDPAddr{net.UDPAddrFromAddrPort(netip.MustParseAddrPort(w.direct.Addr()))},
	}, mux)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, mux
}

func median(v []float64) float64 { slices.Sort(v); return v[len(v)/2] }

type route struct {
	name string
	dial func(addr string) (net.Conn, error)
	rate []float64
}

func routes(t testing.TB, w *world) []*route {
	s, _ := baseline(t, w)
	out := []*route{{name: "直接调用 tsubasa", dial: s.DialTCP}}
	for _, env := range []string{"WEFT_KERNELS", "WEFT_NATIVE_KERNELS"} {
		if os.Getenv(env) == "" {
			continue
		}
		for bin, a := range kernels(t, env) {
			name, addr := "weft client + "+a.Name(), ""
			if env == "WEFT_KERNELS" {
				addr = startKernel(t, w, bin, a, "direct")
			} else {
				name, addr = "内置 "+a.Name(), startKernelWith(t, w, bin, a, "direct", native, nil)
			}
			d, _ := proxy.SOCKS5("tcp", addr, nil, proxy.Direct)
			out = append(out, &route{name: name, dial: func(addr string) (net.Conn, error) { return d.Dial("tcp", addr) }})
		}
	}
	return out
}

func measure(t testing.TB, r *route, addr string, size int64) {
	t.Helper()
	c, err := r.dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	start := time.Now()
	n, err := io.Copy(io.Discard, c)
	if err != nil || n != size {
		t.Fatal(r.name, n, err)
	}
	r.rate = append(r.rate, float64(n)*8/time.Since(start).Seconds()/1e6)
}

func source(t testing.TB, size int64) string {
	chunk := random(1 << 20)
	return tcpServer(t, "127.0.0.1:0", func(c *net.TCPConn) {
		for left := size; left > 0; left -= int64(len(chunk)) {
			if _, err := c.Write(chunk[:min(left, int64(len(chunk)))]); err != nil {
				return
			}
		}
	})
}

// TestThroughput 的丢包率由 WEFT_PERF_LOSS 给出，单位为百分比。
func TestThroughput(t *testing.T) {
	loss, err := strconv.ParseFloat(os.Getenv("WEFT_PERF_LOSS"), 64)
	if err != nil {
		t.Skip("未设置 WEFT_PERF_LOSS")
	}
	w := newWorld(t, testnet.Conditions{Delay: 60 * time.Millisecond, Rate: 100e6, Loss: loss / 100})
	const size = 40 << 20
	addr := source(t, size)
	all := routes(t, w)
	for round := range 6 { // 第一轮预热，不计入；各路线交替进行，抵消机器负载的变化
		for _, r := range all {
			measure(t, r, addr, size)
			if round == 0 {
				r.rate = nil
			}
		}
	}
	base := median(all[0].rate)
	for _, r := range all {
		m := median(r.rate)
		t.Logf("丢包 %g%% %-20s %6.1f Mbit/s（%.0f%%） %s", loss, r.name, m, 100*m/base, fmt.Sprintf("%.1f", r.rate))
		if m < 0.95*base {
			t.Errorf("%s 低于对照组的 95%%", r.name)
		}
	}
}

func TestLocalOverhead(t *testing.T) {
	if os.Getenv("WEFT_PERF_LOCAL") == "" {
		t.Skip("未设置 WEFT_PERF_LOCAL")
	}
	w := newWorld(t, testnet.Conditions{})
	_, mux := baseline(t, w)
	_, echo := udpServer(t)

	rtt := func(send func([]byte), recv func() error) (p50, p99 time.Duration) {
		var all []float64
		for i := range 3000 {
			start := time.Now()
			send(fmt.Appendf(nil, "%d", i))
			if recv() == nil {
				all = append(all, float64(time.Since(start)))
			}
			time.Sleep(time.Millisecond)
		}
		slices.Sort(all)
		return time.Duration(all[len(all)/2]), time.Duration(all[len(all)*99/100])
	}
	a, err := mux.Open()
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2000)
	b50, b99 := rtt(func(b []byte) { _ = a.WriteTo(b, echo) }, func() error { _, _, err := a.ReadFrom(buf); return err })
	t.Logf("UDP 往返  直接调用 tsubasa  p50 %v  p99 %v", b50, b99)
	for bin, ad := range kernels(t, "WEFT_KERNELS") {
		u := kernelAssociate(t, startKernel(t, w, bin, ad, "direct"))
		p50, p99 := rtt(func(b []byte) { u.send(echo, b) }, func() error { _, _, err := u.recv(time.Second); return err })
		t.Logf("UDP 往返  weft + %-9s p50 %v  p99 %v", filepath.Base(bin), p50, p99)
		if p99-b99 > 2*time.Millisecond {
			t.Errorf("p99 增加超过 2 毫秒")
		}
	}
}
