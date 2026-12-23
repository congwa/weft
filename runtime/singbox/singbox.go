// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package singbox 为 sing-box 生成配置片段。
package singbox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/congwa/weft/core/config"
	"github.com/congwa/weft/runtime"
)

// directTag 是片段自带的直连出站，带前缀以免与用户已有的标签重名。
const directTag = "weft-direct"

// Adapter 是 sing-box 适配器。
type Adapter struct{}

var _ runtime.Adapter = Adapter{}

type outbound struct {
	Type       string `json:"type"`
	Tag        string `json:"tag"`
	Server     string `json:"server,omitempty"`
	ServerPort uint16 `json:"server_port,omitempty"`
	Version    string `json:"version,omitempty"`
	Username   string `json:"username,omitempty"`
	Password   string `json:"password,omitempty"`
}

// native 是内置内核中的节点，字段见 kernels/sing-box/protocol/weft/outbound.go。
type native struct {
	Type          string   `json:"type"`
	Tag           string   `json:"tag"`
	User          string   `json:"user"`
	Password      string   `json:"password"`
	ChainPassword string   `json:"chain_password,omitempty"`
	Entries       []string `json:"entries"`
	Paths         int      `json:"paths,omitempty"`
	Hop           string   `json:"hop,omitempty"`
	AlwaysOn      bool     `json:"always_on,omitempty"`
	Look          string   `json:"look,omitempty"`
	LookName      string   `json:"look_name,omitempty"`
}

type rule struct {
	ProcessName []string `json:"process_name"`
	Action      string   `json:"action"`
	Outbound    string   `json:"outbound"`
}

type route struct {
	Rules []rule `json:"rules"`
	Final string `json:"final,omitempty"`
	DNS   string `json:"default_domain_resolver,omitempty"`
}

type fragment struct {
	DNS       any    `json:"dns,omitempty"`
	Outbounds []any  `json:"outbounds"`
	Route     *route `json:"route,omitempty"`
}

// Name 实现 runtime.Adapter。
func (Adapter) Name() string { return "sing-box" }

func build(c config.Client, o runtime.Options) (fragment, error) {
	host, port, err := runtime.Listen(c)
	if err != nil {
		return fragment{}, err
	}
	var f fragment
	for _, n := range c.Nodes {
		if o.Native {
			f.Outbounds = append(f.Outbounds, native{"weft", n.Name, n.User, n.Password, n.ChainPassword, n.Entries, n.Paths, n.Hop, n.AlwaysOn, n.Look, n.LookName})
			continue
		}
		if n.Name == directTag {
			return f, fmt.Errorf("节点名不能是 %q", directTag)
		}
		f.Outbounds = append(f.Outbounds, outbound{"socks", n.Name, host, port, "5", n.Name, c.Token})
	}
	if !o.ProxiesOnly && !o.Native {
		f.Outbounds = append(f.Outbounds, outbound{Type: "direct", Tag: directTag})
		f.Route = &route{Rules: []rule{{[]string{o.Process}, "route", directTag}}}
	}
	return f, nil
}

func encode(f fragment) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	err := e.Encode(f)
	return b.Bytes(), err
}

// Render 实现 runtime.Adapter。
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
	if f.Route == nil {
		f.Route = &route{Rules: []rule{}}
	}
	f.Route.Final = c.Nodes[0].Name
	if o.Native { // 入口是域名时需要解析器，正式使用时由用户的配置提供
		f.DNS, f.Route.DNS = map[string]any{"servers": []any{map[string]any{"type": "local", "tag": "local"}}}, "local"
	}
	b, err := encode(f)
	if err != nil {
		return err
	}
	return runtime.RunCheck(ctx, binary, "config.json", b, func(dir, path string) []string {
		return []string{"check", "-D", dir, "-c", path}
	})
}
