// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package service

import (
	"fmt"
	"time"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

func serviceName(role string) string { return "weft-" + role }

// Install 安装并启动服务，需要管理员权限。
func Install(s Spec) (string, error) {
	m, err := mgr.Connect()
	if err != nil {
		return "", fmt.Errorf("连接服务管理器（需要管理员权限）: %w", err)
	}
	defer m.Disconnect()
	name := serviceName(s.Role)
	if old, err := m.OpenService(name); err == nil {
		old.Close()
		return "", fmt.Errorf("服务 %s 已存在，请先卸载", name)
	}
	h, err := m.CreateService(name, s.Binary, mgr.Config{
		DisplayName: "weft " + s.Role, StartType: mgr.StartAutomatic, DelayedAutoStart: true,
	}, s.Role, "-c", s.Config)
	if err != nil {
		return "", err
	}
	defer h.Close()
	_ = h.SetRecoveryActions([]mgr.RecoveryAction{{Type: mgr.ServiceRestart, Delay: 2 * time.Second}}, 86400)
	return name, h.Start()
}

// Uninstall 停止并移除服务。
func Uninstall(role string) error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("连接服务管理器（需要管理员权限）: %w", err)
	}
	defer m.Disconnect()
	h, err := m.OpenService(serviceName(role))
	if err != nil {
		return err
	}
	defer h.Close()
	if st, err := h.Control(svc.Stop); err == nil {
		for end := time.Now().Add(10 * time.Second); st.State != svc.Stopped && time.Now().Before(end); {
			time.Sleep(200 * time.Millisecond)
			if st, err = h.Query(); err != nil {
				break
			}
		}
	}
	return h.Delete()
}
