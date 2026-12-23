// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package config 解析并校验三种配置：客户端、出口、中转。
// 默认值只在这里设置；未知字段直接报错。
package config

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/congwa/weft/udpframe"
)

const (
	// DefaultListen 是客户端的默认监听地址。
	DefaultListen = "127.0.0.1:17890"
	// DefaultPaths 是每个节点的默认路径数。
	DefaultPaths = 4
	// DefaultHop 是更换端口与会话的默认间隔。
	DefaultHop = "20m"

	maxPaths    = 16 // tsubasa 的上限
	maxUsers    = 64 // tsubasa 的上限
	maxPortSpan = 64 // tsubasa 单个监听范围的上限
	minPassword = 8
	minHop      = time.Minute // 更频繁的握手本身就是一种特征
)

// Client 是客户端配置。
type Client struct {
	Listen       string   `yaml:"listen"`
	Token        string   `yaml:"token"`
	Interface    string   `yaml:"interface"`
	BootstrapDNS []string `yaml:"bootstrap_dns"`
	Nodes        []Node   `yaml:"nodes"`
}

// Node 是一个出口及其接入方式。
type Node struct {
	Name          string   `yaml:"name"`
	User          string   `yaml:"user"`
	Password      string   `yaml:"password"`
	ChainPassword string   `yaml:"chain_password"`
	Entries       []string `yaml:"entries"`
	Paths         int      `yaml:"paths"`
	Hop           string   `yaml:"hop"`       // 如 20m；off 表示不更换
	AlwaysOn      bool     `yaml:"always_on"` // 启动即连接，空闲时不释放
	Look          string   `yaml:"look"`
	LookName      string   `yaml:"look_name"`
}

// Equal 表示两个节点配置完全相同，热重载时据此决定是否保留会话。
func (n Node) Equal(o Node) bool {
	return n.Name == o.Name && n.User == o.User && n.Password == o.Password &&
		n.ChainPassword == o.ChainPassword && slices.Equal(n.Entries, o.Entries) &&
		n.Paths == o.Paths && n.HopEvery() == o.HopEvery() && n.AlwaysOn == o.AlwaysOn && n.Look == o.Look && n.LookName == o.LookName
}

// Carried 表示会话由入口承载（经过中转或有多个入口）。
func (n Node) Carried() bool { return n.ChainPassword != "" }

// HopEvery 返回已校验的更换间隔；0 表示不更换。
func (n Node) HopEvery() time.Duration { d, _ := parseHop(n.Hop); return d }

// User 是出口的一个用户。
type User struct {
	Name     string `yaml:"name"`
	Password string `yaml:"password"`
}

// Server 是出口配置。
type Server struct {
	Listen        string   `yaml:"listen"`
	CarryListen   string   `yaml:"carry_listen"`
	ChainPassword string   `yaml:"chain_password"`
	Users         []User   `yaml:"users"`
	AllowPrivate  []string `yaml:"allow_private"`
	Look          string   `yaml:"look"`
	LookSite      string   `yaml:"look_site"`
}

// AllowedPrefixes 返回已校验的放行网段。
func (s Server) AllowedPrefixes() []netip.Prefix {
	out := make([]netip.Prefix, 0, len(s.AllowPrivate))
	for _, v := range s.AllowPrivate {
		if p, err := parsePrefix(v); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// Relay 是中转配置。
type Relay struct {
	Listen        string   `yaml:"listen"`
	ChainPassword string   `yaml:"chain_password"`
	Next          []string `yaml:"next"`
	Hop           string   `yaml:"hop"` // 中转到出口一段
	Look          string   `yaml:"look"`
	LookName      string   `yaml:"look_name"`
	LookSite      string   `yaml:"look_site"`
}

// HopEvery 返回已校验的更换间隔；0 表示不更换。
func (r Relay) HopEvery() time.Duration { d, _ := parseHop(r.Hop); return d }

// LoadClient 读取客户端配置。未填写 token 时使用配置文件旁的令牌文件，不存在则生成。
func LoadClient(path string) (Client, error) {
	var c Client
	if err := load(path, &c); err != nil {
		return c, err
	}
	if c.Token == "" {
		token, err := loadToken(TokenPath(path))
		if err != nil {
			return c, err
		}
		c.Token = token
	}
	return c, c.normalize()
}

// LoadServer 读取出口配置。
func LoadServer(path string) (Server, error) {
	var s Server
	if err := load(path, &s); err != nil {
		return s, err
	}
	return s, s.normalize()
}

// LoadRelay 读取中转配置。
func LoadRelay(path string) (Relay, error) {
	var r Relay
	if err := load(path, &r); err != nil {
		return r, err
	}
	return r, r.normalize()
}

// Kind 判断配置文件属于哪一种，供 weft check 使用。
func Kind(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var keys map[string]yaml.Node
	if err := yaml.Unmarshal(b, &keys); err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	for key, kind := range map[string]string{"nodes": "client", "users": "server", "next": "relay"} {
		if _, ok := keys[key]; ok {
			return kind, nil
		}
	}
	return "", fmt.Errorf("%s: 无法识别配置类型：应包含 nodes、users 或 next 之一", path)
}

// TokenPath 是与配置文件配套的令牌文件路径。
func TokenPath(configPath string) string {
	return strings.TrimSuffix(configPath, filepath.Ext(configPath)) + ".token"
}

func load(path string, v any) error {
	if err := checkPrivate(path); err != nil {
		return err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := decode(b, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func decode(b []byte, v any) error {
	d := yaml.NewDecoder(bytes.NewReader(b))
	d.KnownFields(true)
	if err := d.Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("配置为空")
		}
		return err
	}
	if err := d.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return errors.New("配置文件只能包含一个 YAML 文档")
	}
	return nil
}

// checkPrivate 要求含密码的文件只有本人可读写。Windows 的权限模型不同，不在此检查。
func checkPrivate(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s 含有密码，但其他用户可以访问（权限 %04o）；请执行 chmod 600", path, fi.Mode().Perm())
	}
	return nil
}

func loadToken(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err == nil {
		if err := checkPrivate(path); err != nil {
			return "", err
		}
		if t := strings.TrimSpace(string(b)); t != "" {
			return t, nil
		}
		return "", fmt.Errorf("令牌文件 %s 为空；删除它即可重新生成", path)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	var raw [24]byte
	_, _ = rand.Read(raw[:])
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", fmt.Errorf("生成令牌文件: %w", err)
	}
	if _, err = f.WriteString(token + "\n"); err != nil {
		_ = f.Close()
		return "", err
	}
	return token, f.Close()
}

func (c *Client) normalize() error {
	if c.Listen == "" {
		c.Listen = DefaultListen
	}
	ap, err := netip.ParseAddrPort(c.Listen)
	if err != nil {
		return fmt.Errorf("listen %q 不是有效的 IP:端口", c.Listen)
	}
	if !ap.Addr().IsLoopback() {
		return fmt.Errorf("listen %q 不是回环地址；令牌以明文传输，不能暴露到网络", c.Listen)
	}
	if len(c.Token) < minPassword || len(c.Token) > 255 {
		return fmt.Errorf("token 长度须在 %d 到 255 之间", minPassword)
	}
	if c.Interface == "" {
		c.Interface = "auto"
	}
	if len(c.BootstrapDNS) == 0 {
		c.BootstrapDNS = []string{"223.5.5.5", "1.1.1.1"}
	}
	for i, s := range c.BootstrapDNS {
		if ip, err := netip.ParseAddr(s); err == nil {
			c.BootstrapDNS[i] = netip.AddrPortFrom(ip, 53).String()
		} else if _, err := netip.ParseAddrPort(s); err != nil {
			return fmt.Errorf("bootstrap_dns %q 须为 IP 或 IP:端口", s)
		}
	}
	if len(c.Nodes) == 0 {
		return errors.New("nodes 不能为空")
	}
	seen := map[string]bool{}
	for i := range c.Nodes {
		n := &c.Nodes[i]
		if err := n.Normalize(); err != nil {
			return fmt.Errorf("节点 %q: %w", n.Name, err)
		}
		if seen[n.Name] {
			return fmt.Errorf("节点名 %q 重复", n.Name)
		}
		seen[n.Name] = true
	}
	return nil
}

// Normalize 填入默认值并校验。
func (n *Node) Normalize() error {
	if len(n.Name) == 0 || len(n.Name) > 255 {
		return errors.New("name 长度须在 1 到 255 字节之间（用作 SOCKS5 用户名）")
	}
	if strings.ContainsFunc(n.Name, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return errors.New("name 不能含控制字符")
	}
	if err := checkUser(n.User, n.Password); err != nil {
		return err
	}
	if len(n.Entries) == 0 {
		return errors.New("entries 不能为空")
	}
	for _, e := range n.Entries {
		if _, err := ParseEndpoint(e); err != nil {
			return err
		}
	}
	if n.Carried() {
		if err := checkChain(n.ChainPassword); err != nil {
			return err
		}
		if n.ChainPassword == n.Password {
			return errors.New("chain_password 不能与 password 相同，否则中转机可以冒充出口")
		}
	} else if len(n.Entries) > 1 {
		return errors.New("多个入口须填写 chain_password，否则切换入口会断开已有连接")
	}
	if n.Paths == 0 {
		n.Paths = DefaultPaths
	}
	if n.Paths < 1 || n.Paths > maxPaths {
		return fmt.Errorf("paths 须在 1 到 %d 之间", maxPaths)
	}
	if err := checkHop(&n.Hop); err != nil {
		return err
	}
	return checkLook(n.Look, "look_name", n.LookName, true)
}

func (s *Server) normalize() error {
	if s.Listen == "" {
		return errors.New("listen 不能为空")
	}
	if _, err := ParseListen(s.Listen); err != nil {
		return err
	}
	if len(s.Users) == 0 || len(s.Users) > maxUsers {
		return fmt.Errorf("users 数量须在 1 到 %d 之间", maxUsers)
	}
	if (s.CarryListen == "") != (s.ChainPassword == "") {
		return errors.New("carry_listen 与 chain_password 须同时填写")
	}
	if s.CarryListen != "" {
		if _, err := ParseListen(s.CarryListen); err != nil {
			return err
		}
		if err := checkChain(s.ChainPassword); err != nil {
			return err
		}
	}
	names, passwords, prefixes := map[string]bool{}, map[string]string{}, map[netip.Prefix]string{}
	for _, u := range s.Users {
		if err := checkUser(u.Name, u.Password); err != nil {
			return fmt.Errorf("用户 %q: %w", u.Name, err)
		}
		if names[u.Name] {
			return fmt.Errorf("用户名 %q 重复", u.Name)
		}
		if other, ok := passwords[u.Password]; ok {
			return fmt.Errorf("用户 %q 与 %q 的密码相同，无法区分身份", other, u.Name)
		}
		if u.Password == s.ChainPassword {
			return fmt.Errorf("用户 %q 的密码不能与 chain_password 相同", u.Name)
		}
		p := udpframe.UserPrefix(u.Name)
		if other, ok := prefixes[p]; ok {
			return fmt.Errorf("用户 %q 与 %q 的内部地址冲突，请更换其中一个用户名", other, u.Name)
		}
		names[u.Name], passwords[u.Password], prefixes[p] = true, u.Name, u.Name
	}
	for _, v := range s.AllowPrivate {
		if _, err := parsePrefix(v); err != nil {
			return fmt.Errorf("allow_private %q 须为 IP 或网段", v)
		}
	}
	return checkLook(s.Look, "look_site", s.LookSite, false)
}

func (r *Relay) normalize() error {
	if r.Listen == "" {
		return errors.New("listen 不能为空")
	}
	if _, err := ParseListen(r.Listen); err != nil {
		return err
	}
	if err := checkChain(r.ChainPassword); err != nil {
		return err
	}
	if len(r.Next) == 0 {
		return errors.New("next 不能为空")
	}
	for _, e := range r.Next {
		if _, err := ParseEndpoint(e); err != nil {
			return err
		}
	}
	if err := checkHop(&r.Hop); err != nil {
		return err
	}
	if err := checkLook(r.Look, "look_site", r.LookSite, false); err != nil {
		return err
	}
	return checkLook(r.Look, "look_name", r.LookName, true)
}

// examplePassword 是 examples/ 中密码的前缀。它是公开的，照抄会让任何人都能使用出口。
const examplePassword = "change-me"

func checkUser(name, password string) error {
	if len(name) == 0 || len(name) > 255 {
		return errors.New("用户名长度须在 1 到 255 字节之间")
	}
	if len(password) < minPassword {
		return fmt.Errorf("password 至少需要 %d 个字符", minPassword)
	}
	if strings.HasPrefix(password, examplePassword) {
		return errors.New("password 仍是示例中的值，请改为自己的密码")
	}
	return nil
}

func checkChain(password string) error {
	if len(password) < minPassword {
		return fmt.Errorf("chain_password 至少需要 %d 个字符", minPassword)
	}
	if strings.HasPrefix(password, examplePassword) {
		return errors.New("chain_password 仍是示例中的值，请改为自己的密码")
	}
	return nil
}

func parseHop(s string) (time.Duration, error) {
	switch s {
	case "", "off", "0":
		return 0, nil
	}
	return time.ParseDuration(s)
}

// checkHop 填入默认值并校验。
func checkHop(s *string) error {
	if *s == "" {
		*s = DefaultHop
	}
	d, err := parseHop(*s)
	if err != nil || d != 0 && d < minHop {
		return fmt.Errorf("hop %q 须为不小于 1 分钟的时长（如 20m），或 off", *s)
	}
	return nil
}

func checkLook(look, field, value string, required bool) error {
	switch look {
	case "":
		if value != "" {
			return fmt.Errorf("填写了 %s，但没有设置 look", field)
		}
	case "quic":
		if required && value == "" {
			return fmt.Errorf("look: quic 需要同时填写 %s", field)
		}
	default:
		return fmt.Errorf("look %q 无效，只支持 quic", look)
	}
	return nil
}

func parsePrefix(s string) (netip.Prefix, error) {
	if ip, err := netip.ParseAddr(s); err == nil {
		return netip.PrefixFrom(ip.Unmap(), ip.Unmap().BitLen()), nil
	}
	p, err := netip.ParsePrefix(s)
	return p.Masked(), err
}

// Endpoint 是一个远端：主机加端口或端口范围。
type Endpoint struct {
	Host        string
	First, Last uint16
}

// ParseEndpoint 解析「主机:端口」或「主机:起始-结束」。
func ParseEndpoint(s string) (Endpoint, error) {
	e, err := parseHostPorts(s)
	if err != nil {
		return e, err
	}
	if e.Host == "" {
		return e, fmt.Errorf("地址 %q 缺少主机", s)
	}
	return e, nil
}

// ParseListen 解析监听地址，主机可以留空。
func ParseListen(s string) (Endpoint, error) {
	e, err := parseHostPorts(s)
	if err != nil {
		return e, err
	}
	if e.Host != "" {
		if _, err := netip.ParseAddr(e.Host); err != nil {
			return e, fmt.Errorf("监听地址 %q 的主机须为 IP 或留空", s)
		}
	}
	return e, nil
}

func parseHostPorts(s string) (Endpoint, error) {
	host, ports, err := net.SplitHostPort(s)
	if err != nil {
		return Endpoint{}, fmt.Errorf("地址 %q 须为「主机:端口」或「主机:起始-结束」", s)
	}
	first, last, ranged := strings.Cut(ports, "-")
	if !ranged {
		last = first
	}
	a, errA := strconv.ParseUint(first, 10, 16)
	b, errB := strconv.ParseUint(last, 10, 16)
	if errA != nil || errB != nil || a == 0 || b < a {
		return Endpoint{}, fmt.Errorf("地址 %q 的端口无效", s)
	}
	if b-a >= maxPortSpan {
		return Endpoint{}, fmt.Errorf("地址 %q 的端口范围超过 %d 个", s, maxPortSpan)
	}
	return Endpoint{Host: host, First: uint16(a), Last: uint16(b)}, nil
}
