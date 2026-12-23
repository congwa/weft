// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package service 把 weft 安装为系统服务：macOS 用 launchd，Linux 用 systemd，Windows 用服务管理器。
package service

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Spec 描述要安装的服务。
type Spec struct {
	Role   string // client、server 或 relay
	Binary string // 绝对路径
	Config string // 绝对路径
}

// NewSpec 以当前程序和给定配置构造 Spec。
func NewSpec(role, config string) (Spec, error) {
	bin, err := os.Executable()
	if err != nil {
		return Spec{}, err
	}
	if bin, err = filepath.EvalSymlinks(bin); err != nil {
		return Spec{}, err
	}
	abs, err := filepath.Abs(config)
	if err != nil {
		return Spec{}, err
	}
	if _, err := os.Stat(abs); err != nil {
		return Spec{}, err
	}
	return Spec{Role: role, Binary: bin, Config: abs}, nil
}

func run(name string, args ...string) error {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}
