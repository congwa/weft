// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package service

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
)

func label(role string) string { return "io.github.congwa.weft." + role }

func plistPath(role string) (string, error) {
	if os.Getuid() == 0 {
		return "/Library/LaunchDaemons/" + label(role) + ".plist", nil
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, "Library", "LaunchAgents", label(role)+".plist"), err
}

func domain() string {
	if os.Getuid() == 0 {
		return "system"
	}
	return fmt.Sprintf("gui/%d", os.Getuid())
}

func escape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// Render 返回 launchd 配置。以 root 安装时仍以配置文件所有者的身份运行。
func Render(s Spec) string {
	user := ""
	if os.Getuid() == 0 {
		if u := owner(s.Config); u != "" {
			user = "\n  <key>UserName</key><string>" + escape(u) + "</string>"
		}
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>%s
  <key>ProgramArguments</key>
  <array><string>%s</string><string>%s</string><string>-c</string><string>%s</string></array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ProcessType</key><string>Interactive</string>
  <key>StandardErrorPath</key><string>%s</string>
</dict>
</plist>
`, label(s.Role), user, escape(s.Binary), escape(s.Role), escape(s.Config), escape(s.Config+".log"))
}

// Install 安装并启动服务。普通用户安装为登录项，root 安装为系统服务。
func Install(s Spec) (string, error) {
	path, err := plistPath(s.Role)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(Render(s)), 0o644); err != nil {
		return "", err
	}
	_ = run("launchctl", "bootout", domain()+"/"+label(s.Role)) // 重复安装时先停旧的
	return path, run("launchctl", "bootstrap", domain(), path)
}

// Uninstall 停止并移除服务。
func Uninstall(role string) error {
	path, err := plistPath(role)
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); err != nil {
		return err
	}
	_ = run("launchctl", "bootout", domain()+"/"+label(role))
	return os.Remove(path)
}
