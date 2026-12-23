// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func file(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "client.yaml")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const node = `{ name: a, user: u, password: "password1", entries: ["h.example:1-8"] }`

func TestClientDefaultsAndToken(t *testing.T) {
	p := file(t, "nodes: ["+node+"]")
	c, err := LoadClient(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != DefaultListen || c.Nodes[0].Paths != DefaultPaths || c.Interface != "auto" || len(c.BootstrapDNS) != 2 || c.BootstrapDNS[0] != "223.5.5.5:53" {
		t.Fatalf("%+v", c)
	}
	again, err := LoadClient(p)
	if err != nil || again.Token != c.Token || len(c.Token) < 32 {
		t.Fatal("令牌应保持不变", err)
	}
	if fi, _ := os.Stat(TokenPath(p)); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatal(fi.Mode())
	}
}

func TestClientErrors(t *testing.T) {
	for want, body := range map[string]string{
		"回环":             "listen: 0.0.0.0:1\nnodes: [" + node + "]",
		"field typo":     "typo: 1\nnodes: [" + node + "]",
		"nodes 不能为空":     "listen: 127.0.0.1:1",
		"重复":             "nodes: [" + node + "," + node + "]",
		"多个入口":           `nodes: [{ name: a, user: u, password: "password1", entries: ["h:1", "i:1"] }]`,
		"冒充出口":           `nodes: [{ name: a, user: u, password: "password1", chain_password: "password1", entries: ["h:1"] }]`,
		"至少需要":           `nodes: [{ name: a, user: u, password: "short", entries: ["h:1"] }]`,
		"端口无效":           `nodes: [{ name: a, user: u, password: "password1", entries: ["h:9-1"] }]`,
		"端口范围超过":         `nodes: [{ name: a, user: u, password: "password1", entries: ["h:1-1000"] }]`,
		"缺少主机":           `nodes: [{ name: a, user: u, password: "password1", entries: [":1"] }]`,
		"look_name":      `nodes: [{ name: a, user: u, password: "password1", entries: ["h:1"], look: quic }]`,
		"没有设置 look":      `nodes: [{ name: a, user: u, password: "password1", entries: ["h:1"], look_name: x }]`,
		"配置为空":           "",
		"1 分钟":           `nodes: [{ name: a, user: u, password: "password1", entries: ["h:1"], hop: 10s }]`,
		"hop \"often\"":  `nodes: [{ name: a, user: u, password: "password1", entries: ["h:1"], hop: often }]`,
		"只能包含一个":         "nodes: [" + node + "]\n---\nnodes: []",
		"bootstrap_dns ": "bootstrap_dns: [dns.example]\nnodes: [" + node + "]",
	} {
		if _, err := LoadClient(file(t, body)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("期望包含 %q，得到 %v", want, err)
		}
	}
}

func TestHop(t *testing.T) {
	for value, want := range map[string]time.Duration{
		"": 20 * time.Minute, ", hop: 1h30m": 90 * time.Minute, ", hop: off": 0, ", hop: 0": 0, ", hop: 1m": time.Minute,
	} {
		c, err := LoadClient(file(t, `nodes: [{ name: a, user: u, password: "password1", entries: ["h:1"]`+value+` }]`))
		if err != nil || c.Nodes[0].HopEvery() != want {
			t.Errorf("%q: %v %v", value, c.Nodes, err)
		}
		r, err := LoadRelay(file(t, strings.ReplaceAll("listen: \":1\", chain_password: password1, next: [\"h:1\"]"+value, ", ", "\n")))
		if err != nil || r.HopEvery() != want {
			t.Errorf("中转 %q: %v %v", value, r.Hop, err)
		}
	}
	a, b := Node{Hop: "60m"}, Node{Hop: "1h"}
	if !a.Equal(b) || a.Equal(Node{Hop: "off"}) || a.Equal(Node{Hop: "1h", AlwaysOn: true}) {
		t.Fatal("节点比较有误")
	}
}

func TestPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip()
	}
	p := file(t, "nodes: ["+node+"]")
	_ = os.Chmod(p, 0o644)
	if _, err := LoadClient(p); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatal(err)
	}
}

func TestServerErrors(t *testing.T) {
	const users = "users: [{ name: a, password: password1 }]\n"
	for want, body := range map[string]string{
		"同时填写":               "listen: \":1\"\ncarry_listen: \":2\"\n" + users,
		"不能与 chain_password": "listen: \":1\"\ncarry_listen: \":2\"\nchain_password: password1\n" + users,
		"密码相同":               "listen: \":1\"\nusers: [{ name: a, password: password1 }, { name: b, password: password1 }]",
		"用户名":                "listen: \":1\"\nusers: [{ name: a, password: password1 }, { name: a, password: password2 }]",
		"allow_private":      "listen: \":1\"\nallow_private: [x]\n" + users,
		"须为 IP 或留空":          "listen: \"example.com:1\"\n" + users,
	} {
		if _, err := LoadServer(file(t, body)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("期望包含 %q，得到 %v", want, err)
		}
	}
	s, err := LoadServer(file(t, "listen: \":1\"\nallow_private: [10.1.2.3/8, 192.168.1.1]\n"+users))
	if err != nil {
		t.Fatal(err)
	}
	if p := s.AllowedPrefixes(); p[0].String() != "10.0.0.0/8" || p[1].String() != "192.168.1.1/32" {
		t.Fatal(p)
	}
}

func TestExamples(t *testing.T) {
	for _, name := range []string{"client", "server", "relay"} {
		b, err := os.ReadFile("../../examples/" + name + ".yaml")
		if err != nil {
			t.Fatal(err)
		}
		if err := loadAs(name, file(t, string(b))); err == nil || !strings.Contains(err.Error(), "示例") {
			t.Errorf("%s: 照抄示例密码应被拒绝，得到 %v", name, err)
		}
		p := file(t, strings.ReplaceAll(string(b), "change-me", "my-secret"))
		if kind, err := Kind(p); err != nil || kind != name {
			t.Errorf("%s: %q %v", name, kind, err)
		}
		if err := loadAs(name, p); err != nil {
			t.Error(err)
		}
	}
}

func loadAs(kind, p string) (err error) {
	switch kind {
	case "client":
		_, err = LoadClient(p)
	case "server":
		_, err = LoadServer(p)
	case "relay":
		_, err = LoadRelay(p)
	}
	return err
}
