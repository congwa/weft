// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/proxy"
	"gopkg.in/yaml.v3"

	"github.com/congwa/weft/core/config"
	"github.com/congwa/weft/internal/testnet"
	"github.com/congwa/weft/runtime"
	"github.com/congwa/weft/runtime/mihomo"
	"github.com/congwa/weft/runtime/singbox"
)

// kernels 从环境变量取得内核程序的路径，用系统的路径分隔符分隔。
func kernels(t testing.TB, name string) map[string]runtime.Adapter {
	env := os.Getenv(name)
	if env == "" {
		t.Skip("未设置 " + name)
	}
	out := map[string]runtime.Adapter{}
	for _, bin := range filepath.SplitList(env) {
		if strings.Contains(filepath.Base(bin), "sing-box") {
			out[bin] = singbox.Adapter{}
		} else {
			out[bin] = mihomo.Adapter{}
		}
	}
	return out
}

// startKernel 用适配器生成的片段启动内核，全部流量走 node，返回其本机代理端口。
func startKernel(t testing.TB, w *world, bin string, a runtime.Adapter, node string) string {
	return startKernelWith(t, w, bin, a, node, runtime.Options{Process: "weft"}, nil)
}

// startKernelWith 另可指定片段选项，并在启动前修改完整配置。
func startKernelWith(t testing.TB, w *world, bin string, a runtime.Adapter, node string, opt runtime.Options, edit func(m map[string]any)) string {
	t.Helper()
	cfg, err := config.LoadClient(filepath.Join(w.dir, "client.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Listen = w.client.Addr().String()
	if err := a.Check(t.Context(), bin, cfg, opt); err != nil {
		t.Fatal(err)
	}
	b, err := a.Render(cfg, opt)
	if err != nil {
		t.Fatal(err)
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().(*net.TCPAddr)
	ln.Close()
	dir := t.TempDir()
	var args []string
	m := map[string]any{}
	if a.Name() == "mihomo" {
		_ = yaml.Unmarshal(b, &m)
		m["mixed-port"], m["bind-address"], m["mode"], m["log-level"] = addr.Port, "127.0.0.1", "rule", "warning"
		rules, _ := m["rules"].([]any)
		m["rules"] = append(rules, "MATCH,"+node)
		if edit != nil {
			edit(m)
		}
		b, _ = yaml.Marshal(m)
		args = []string{"-d", dir, "-f", write(t, filepath.Join(dir, "config.yaml"), string(b))}
	} else {
		_ = json.Unmarshal(b, &m)
		m["log"] = map[string]any{"level": "warn"}
		m["inbounds"] = []any{map[string]any{"type": "mixed", "tag": "in", "listen": "127.0.0.1", "listen_port": addr.Port}}
		if m["route"] == nil {
			m["route"] = map[string]any{}
		}
		m["route"].(map[string]any)["final"] = node
		if edit != nil {
			edit(m)
		}
		b, _ = json.Marshal(m)
		args = []string{"run", "-D", dir, "-c", write(t, filepath.Join(dir, "config.json"), string(b))}
	}
	var log bytes.Buffer
	cmd := exec.Command(bin, args...)
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("%s\n%s", bin, log.String())
		}
	})
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if c, err := net.Dial("tcp", addr.String()); err == nil {
			c.Close()
			return addr.String()
		}
		if time.Now().After(end) {
			t.Fatal("内核没有启动")
		}
	}
}

// kernelAssociate 经内核的 SOCKS5 入站建立 UDP 关联（内核入站无认证）。
func kernelAssociate(t testing.TB, addr string) *udpClient {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = c.Write([]byte{5, 1, 0})
	b := make([]byte, 2+10)
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.Read(b[:2]); err != nil {
		t.Fatal(err)
	}
	_, _ = c.Write([]byte{5, 3, 0, 1, 0, 0, 0, 0, 0, 0})
	n, err := c.Read(b)
	if err != nil || n < 10 || b[1] != 0 {
		t.Fatal(b[:n], err)
	}
	port := int(b[8])<<8 | int(b[9])
	u, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close(); u.Close() })
	return &udpClient{c, u}
}

func TestOfficialKernels(t *testing.T) {
	bins := kernels(t, "WEFT_KERNELS")
	w := newWorld(t, testnet.Conditions{Delay: 10 * time.Millisecond, Loss: 0.02})
	tcp := tcpServer(t, "127.0.0.1:0", digest)
	_, port, _ := net.SplitHostPort(tcp)
	_, a := udpServer(t)
	_, b := udpServer(t)
	for bin, ad := range bins {
		for _, node := range []string{"direct", "chain"} {
			t.Run(fmt.Sprintf("%s/%s", filepath.Base(filepath.Dir(bin)), node), func(t *testing.T) {
				addr := startKernel(t, w, bin, ad, node)
				d, _ := proxy.SOCKS5("tcp", addr, nil, proxy.Direct)
				before := traffic(w, node)
				upload(t, d, tcp, random(3<<20))
				upload(t, d, "localhost:"+port, random(1000))
				if traffic(w, node)-before < 3<<20 {
					t.Fatal("流量没有经过 weft")
				}
				u := kernelAssociate(t, addr)
				_, p1 := roundTrip(t, u, a, []byte("hello"))
				_, p2 := roundTrip(t, u, b, random(1200))
				if p1 != p2 {
					t.Errorf("经内核后，不同目标看到的出口端口不同: %s %s", p1, p2)
				}
			})
		}
	}
}

func traffic(w *world, node string) uint64 {
	n, _ := w.client.manager.Node(node)
	if st := n.Status().Stats; st != nil {
		return st.BytesUp
	}
	return 0
}
