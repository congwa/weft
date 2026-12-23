// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package service

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func unit(role string) string { return "weft-" + role + ".service" }

func unitPath(role string) (string, error) {
	if os.Getuid() == 0 {
		return "/etc/systemd/system/" + unit(role), nil
	}
	dir, err := os.UserConfigDir()
	return filepath.Join(dir, "systemd", "user", unit(role)), err
}

func systemctl(args ...string) error {
	if os.Getuid() != 0 {
		args = append([]string{"--user"}, args...)
	}
	return run("systemctl", args...)
}

// quote 按 systemd 的规则转义一个参数。
func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`, `$`, `$$`).Replace(s) + `"`
}

// Render 返回 systemd 单元。以 root 安装时仍以配置文件所有者的身份运行。
func Render(s Spec) string {
	user := ""
	if os.Getuid() == 0 {
		if u := owner(s.Config); u != "" {
			user = "User=" + u + "\n"
		}
	}
	reload := "ExecReload=/bin/kill -HUP $MAINPID\n"
	if s.Role == "relay" {
		reload = "" // 中转不支持热重载
	}
	target := "default.target"
	if os.Getuid() == 0 {
		target = "multi-user.target"
	}
	return fmt.Sprintf(`[Unit]
Description=weft %s
After=network-online.target
Wants=network-online.target

[Service]
%sExecStart=%s %s -c %s
%sRestart=always
RestartSec=2
LimitNOFILE=1048576
NoNewPrivileges=true

[Install]
WantedBy=%s
`, s.Role, user, quote(s.Binary), s.Role, quote(s.Config), reload, target)
}

// Install 安装并启动服务。root 安装为系统服务，普通用户安装为用户服务。
func Install(s Spec) (string, error) {
	path, err := unitPath(s.Role)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(Render(s)), 0o644); err != nil {
		return "", err
	}
	if err := systemctl("daemon-reload"); err != nil {
		return "", err
	}
	if err := systemctl("enable", unit(s.Role)); err != nil {
		return "", err
	}
	return path, systemctl("restart", unit(s.Role))
}

// Uninstall 停止并移除服务。
func Uninstall(role string) error {
	path, err := unitPath(role)
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); err != nil {
		return err
	}
	if err := systemctl("disable", "--now", unit(role)); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	return systemctl("daemon-reload")
}
