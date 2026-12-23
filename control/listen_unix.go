// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !windows

package control

import (
	"net"
	"os"
	"path/filepath"
)

// listenPrivate 先在仅本人可进入的临时目录中建立套接字并收紧权限，再移到目标位置，
// 避免出现其他用户可以连接的瞬间。
func listenPrivate(path string) (net.Listener, error) {
	dir, err := os.MkdirTemp(filepath.Dir(path), ".w")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	tmp := filepath.Join(dir, "s")
	if len(tmp) > maxSocketPath {
		return listenThenChmod(path)
	}
	ln, err := net.Listen("unix", tmp)
	if err != nil {
		return nil, err
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	if err = os.Chmod(tmp, 0o600); err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = ln.Close()
		return nil, err
	}
	return &unlinking{ln, path}, nil
}

func listenThenChmod(path string) (net.Listener, error) {
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}
	return ln, nil
}

type unlinking struct {
	net.Listener
	path string
}

func (u *unlinking) Close() error {
	_ = os.Remove(u.path)
	return u.Listener.Close()
}
