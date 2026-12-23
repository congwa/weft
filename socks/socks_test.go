// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package socks

import (
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/congwa/weft/core"
)

type noNodes struct{}

func (noNodes) Node(string) (*core.Node, bool) { return nil, false }

// FuzzHandle 把任意字节当作客户端输入：不得崩溃，也不得在输入结束后滞留。
func FuzzHandle(f *testing.F) {
	f.Add([]byte("\x05\x01\x02\x01\x01a\x05token\x05\x01\x00\x03\x01a\x00\x50"))
	s := New(noNodes{}, "token", slog.New(slog.DiscardHandler))
	f.Fuzz(func(t *testing.T, b []byte) {
		client, server := net.Pipe()
		done := make(chan struct{})
		go func() { defer close(done); defer server.Close(); s.handle(t.Context(), server) }()
		go func() { _, _ = io.Copy(io.Discard, client) }()
		_, _ = client.Write(b)
		client.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("输入结束后仍未退出")
		}
	})
}
