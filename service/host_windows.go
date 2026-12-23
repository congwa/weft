// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package service

import (
	"context"
	"io"
	"os"

	"golang.org/x/sys/windows/svc"
)

// Output 返回日志的去处。Windows 服务没有标准错误，写到配置文件旁的 .log 文件。
func Output(config string) (io.Writer, error) {
	if is, err := svc.IsWindowsService(); err != nil || !is {
		return os.Stderr, nil
	}
	return os.OpenFile(config+".log", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
}

// Warning 在 Windows 上没有内容。
func Warning(Spec) string { return "" }

// Host 在由服务管理器启动时响应停止请求；否则直接运行 f。
func Host(ctx context.Context, role string, f func(context.Context) error) error {
	if is, err := svc.IsWindowsService(); err != nil || !is {
		return f(ctx)
	}
	h := &handler{ctx: ctx, f: f}
	if err := svc.Run(serviceName(role), h); err != nil {
		return err
	}
	return h.err
}

type handler struct {
	ctx context.Context
	f   func(context.Context) error
	err error
}

func (h *handler) Execute(_ []string, req <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	ctx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- h.f(ctx) }()
	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case h.err = <-done:
			status <- svc.Status{State: svc.StopPending}
			if h.err != nil {
				return true, 1
			}
			return false, 0
		case r := <-req:
			switch r.Cmd {
			case svc.Interrogate:
				status <- r.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending}
				cancel()
			}
		}
	}
}
