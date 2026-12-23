// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package control 是本机控制接口：通过仅本人可访问的 Unix 套接字查询状态和重载配置。
// 它不开放网络端口。
package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

const maxSocketPath = 100 // macOS 的上限是 104 字节

// Path 由配置文件路径得到控制套接字的路径。
func Path(configPath string) (string, error) {
	abs, err := filepath.Abs(configPath)
	if err != nil {
		return "", err
	}
	if p := abs + ".sock"; len(p) <= maxSocketPath {
		return p, nil
	}
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(abs))
	return filepath.Join(dir, "weft", hex.EncodeToString(sum[:8])+".sock"), nil
}

// Handler 是控制接口的两个操作。
type Handler struct {
	Status func() any
	Reload func() (any, error)
}

// Serve 在 path 上提供服务，直到 ctx 结束。
func Serve(ctx context.Context, path string, h Handler) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
		_ = c.Close()
		return fmt.Errorf("另一个 weft 正在使用配置对应的控制套接字 %s", path)
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return fmt.Errorf("%s 已存在且不是套接字", path)
		}
		_ = os.Remove(path) // 上次异常退出留下的套接字
	}
	ln, err := listenPrivate(path)
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) { write(w, h.Status(), nil) })
	mux.HandleFunc("POST /reload", func(w http.ResponseWriter, _ *http.Request) {
		v, err := h.Reload()
		write(w, v, err)
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	stop := context.AfterFunc(ctx, func() { _ = srv.Close() })
	defer stop()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func write(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		v = map[string]string{"error": err.Error()}
	}
	_ = json.NewEncoder(w).Encode(v)
}

// Call 向正在运行的 weft 发送请求，返回 JSON 结果。
func Call(ctx context.Context, path, method, op string) ([]byte, error) {
	c := http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "unix", path)
	}}}
	req, err := http.NewRequestWithContext(ctx, method, "http://weft/"+op, nil)
	if err != nil {
		return nil, err
	}
	res, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("无法连接正在运行的 weft（配置文件是否相同？）: %w", err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		var e struct{ Error string }
		_ = json.Unmarshal(b, &e)
		return nil, errors.New(e.Error)
	}
	return b, nil
}
