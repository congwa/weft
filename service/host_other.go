// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !windows

package service

import (
	"context"
	"io"
	"os"
)

// Output 返回日志的去处。launchd 与 systemd 会收集标准错误。
func Output(string) (io.Writer, error) { return os.Stderr, nil }

// Host 直接运行 f；只有 Windows 需要与服务管理器交互。
func Host(ctx context.Context, _ string, f func(context.Context) error) error { return f(ctx) }
