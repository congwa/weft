// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package udpframe

import (
	"errors"
	"os"
	"testing"
	"time"
)

func TestReadDeadline(t *testing.T) {
	m := NewMux(RandomAddr("u"))
	a, err := m.Open()
	if err != nil {
		t.Fatal(err)
	}
	read := func() error { _, _, err := a.ReadFrom(make([]byte, 10)); return err }
	_ = a.SetReadDeadline(time.Now().Add(-time.Second))
	if err := read(); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal(err)
	}
	// 期限对正在进行的读取有效，并且可以重设。
	_ = a.SetReadDeadline(time.Time{})
	got := make(chan error, 1)
	go func() { got <- read() }()
	select {
	case err := <-got:
		t.Fatal("清除期限后不应返回", err)
	case <-time.After(50 * time.Millisecond):
	}
	_ = a.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
	select {
	case err := <-got:
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("正在进行的读取没有结束")
	}
	for range 1000 { // 与定时器触发竞争
		_ = a.SetReadDeadline(time.Now().Add(time.Microsecond))
	}
	_ = a.SetReadDeadline(time.Time{})
	go func() { got <- read() }()
	_ = a.Close()
	if err := <-got; errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal("期限已清除", err)
	}
}
