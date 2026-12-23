// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package runtime 定义内核适配器。适配器只生成和校验配置片段，不接触流量，
// 也不链接任何内核代码。片段有两种：内置了 weft 的内核直接使用节点；官方内核经标准 SOCKS5 使用 weft client。
package runtime

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/congwa/weft/core/config"
)

// Options 是生成片段时的选项。
type Options struct {
	Process     string // weft 的进程名，用于直连规则
	ProxiesOnly bool   // 只输出节点
	Native      bool   // 节点用于内置了 weft 的内核，不经过本机 SOCKS5
}

// Adapter 是一个内核的适配器。
type Adapter interface {
	// Name 是命令行中使用的内核名称。
	Name() string
	// Render 生成该内核的配置片段。
	Render(c config.Client, o Options) ([]byte, error)
	// Check 用官方二进制校验由片段组成的完整配置。
	Check(ctx context.Context, binary string, c config.Client, o Options) error
}

// ProcessName 返回当前程序的进程名，用于直连规则。取自实际文件名，改名后规则仍然有效。
func ProcessName() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", err
	}
	if path, err = filepath.EvalSymlinks(path); err != nil {
		return "", err
	}
	name := filepath.Base(path)
	if strings.ContainsAny(name, ",\n") {
		return "", fmt.Errorf("程序文件名 %q 含有逗号或换行，无法用于内核规则", name)
	}
	return name, nil
}

// Listen 拆分客户端监听地址。
func Listen(c config.Client) (host string, port uint16, err error) {
	ap, err := netip.ParseAddrPort(c.Listen)
	if err != nil {
		return "", 0, err
	}
	return ap.Addr().String(), ap.Port(), nil
}

// RunCheck 在临时目录中写入 content，并执行 args 生成的检查命令。
func RunCheck(ctx context.Context, binary, file string, content []byte, args func(dir, path string) []string) error {
	dir, err := os.MkdirTemp("", "weft-check-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := dir + string(os.PathSeparator) + file
	if err := os.WriteFile(path, content, 0o600); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, binary, args(dir, path)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s 拒绝了生成的配置: %w\n%s", binary, err, strings.TrimSpace(string(out)))
	}
	return nil
}
