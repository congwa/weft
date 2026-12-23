// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package mihomo 为 mihomo 生成配置片段。
package mihomo

import (
	"bytes"
	"context"
	"fmt"
	"slices"

	"gopkg.in/yaml.v3"

	"github.com/congwa/weft/core/config"
	"github.com/congwa/weft/runtime"
)

// Adapter 是 mihomo 适配器。
type Adapter struct{}

var _ runtime.Adapter = Adapter{}

// reserved 是 mihomo 内置的出站与策略组，节点不能与它们同名。
var reserved = []string{"DIRECT", "REJECT", "REJECT-DROP", "COMPATIBLE", "PASS", "GLOBAL"}

type proxy struct {
	Name     string `yaml:"name"`
	Type     string `yaml:"type"`
	Server   string `yaml:"server"`
	Port     uint16 `yaml:"port"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
	UDP      bool   `yaml:"udp"`
}

// native 是内置内核中的节点，字段见 kernels/mihomo/adapter/outbound/weft.go。
type native struct {
	Name          string   `yaml:"name"`
	Type          string   `yaml:"type"`
	User          string   `yaml:"user"`
	Password      string   `yaml:"password"`
	ChainPassword string   `yaml:"chain-password,omitempty"`
	Entries       []string `yaml:"entries,flow"`
	Paths         int      `yaml:"paths,omitempty"`
	Hop           string   `yaml:"hop,omitempty"`
	AlwaysOn      bool     `yaml:"always-on,omitempty"`
	Look          string   `yaml:"look,omitempty"`
	LookName      string   `yaml:"look-name,omitempty"`
}

type fragment struct {
	Mode    string   `yaml:"mode,omitempty"`
	Proxies []any    `yaml:"proxies"`
	Rules   []string `yaml:"rules,omitempty"`
}

// Name 实现 runtime.Adapter。
func (Adapter) Name() string { return "mihomo" }

func build(c config.Client, o runtime.Options) (fragment, error) {
	host, port, err := runtime.Listen(c)
	if err != nil {
		return fragment{}, err
	}
	var f fragment
	for _, n := range c.Nodes {
		if slices.Contains(reserved, n.Name) {
			return f, fmt.Errorf("节点名不能是 mihomo 的保留名称 %q", n.Name)
		}
		if o.Native {
			f.Proxies = append(f.Proxies, native{n.Name, "weft", n.User, n.Password, n.ChainPassword, n.Entries, n.Paths, n.Hop, n.AlwaysOn, n.Look, n.LookName})
			continue
		}
		f.Proxies = append(f.Proxies, proxy{n.Name, "socks5", host, port, n.Name, c.Token, true})
	}
	if !o.ProxiesOnly && !o.Native {
		f.Rules = []string{"PROCESS-NAME," + o.Process + ",DIRECT"}
	}
	return f, nil
}

func encode(f fragment) ([]byte, error) {
	var b bytes.Buffer
	e := yaml.NewEncoder(&b)
	e.SetIndent(2)
	if err := e.Encode(f); err != nil {
		return nil, err
	}
	return b.Bytes(), e.Close()
}

// Render 实现 runtime.Adapter。ProxiesOnly 的输出可直接用作 proxy-providers 的本地文件。
func (Adapter) Render(c config.Client, o runtime.Options) ([]byte, error) {
	f, err := build(c, o)
	if err != nil {
		return nil, err
	}
	return encode(f)
}

// Check 实现 runtime.Adapter。
func (Adapter) Check(ctx context.Context, binary string, c config.Client, o runtime.Options) error {
	f, err := build(c, o)
	if err != nil {
		return err
	}
	f.Mode = "rule"
	f.Rules = append(f.Rules, "MATCH,DIRECT")
	b, err := encode(f)
	if err != nil {
		return err
	}
	return runtime.RunCheck(ctx, binary, "config.yaml", b, func(dir, path string) []string {
		return []string{"-t", "-d", dir, "-f", path}
	})
}
