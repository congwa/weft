// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package netbind

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"testing"
	"testing/synctest"
	"time"
)

func addrs(s ...string) (out []netip.Addr) {
	for _, v := range s {
		out = append(out, netip.MustParseAddr(v))
	}
	return
}

func TestPickSkipsFakeIP(t *testing.T) {
	if ip := pick(real(addrs("198.18.0.5", "fc00::5", "2001:db8::1", "8.8.8.8"))); ip.String() != "8.8.8.8" {
		t.Error(ip)
	}
	if ip := pick(real(addrs("198.18.0.5", "2001:db8::1"))); ip.String() != "2001:db8::1" {
		t.Error(ip)
	}
	r := ResolverFunc(func(context.Context, string) ([]netip.Addr, error) { return addrs("198.19.255.5"), nil })
	if _, err := r.Endpoint(t.Context(), "h.example:1"); !errors.Is(err, errOnlyFake) {
		t.Error(err)
	}
}

// TestRaceIgnoresBadServers 一个 DNS 不通、一个返回假 IP，都不应拖慢或影响结果。
func TestRaceIgnoresBadServers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		ips, err := race(t.Context(), []string{"dead", "fake", "error", "good"}, func(ctx context.Context, s string) ([]netip.Addr, error) {
			switch s {
			case "dead":
				<-ctx.Done()
				return nil, ctx.Err()
			case "fake":
				return addrs("198.18.0.1"), nil
			case "error":
				return nil, errors.New("不存在")
			}
			time.Sleep(30 * time.Millisecond)
			return addrs("8.8.8.8"), nil
		})
		if err != nil || len(ips) != 1 || time.Since(start) != 30*time.Millisecond {
			t.Fatal(ips, err, time.Since(start))
		}
	})
}

func TestMoved(t *testing.T) {
	var ips []netip.Addr
	var fail error
	r := ResolverFunc(func(context.Context, string) ([]netip.Addr, error) { return ips, fail })
	old := netip.MustParseAddr("8.8.8.8")
	for _, tc := range []struct {
		entry string
		ips   []netip.Addr
		err   error
		want  bool
	}{
		{"h.example:1", addrs("1.1.1.1", "8.8.8.8"), nil, false},
		{"h.example:1", addrs("1.1.1.1"), nil, true},
		{"h.example:1", nil, errors.New("超时"), false},
		{"8.8.8.8:1", addrs("1.1.1.1"), nil, false},
		{"9.9.9.9:1", nil, nil, true},
	} {
		if ips, fail = tc.ips, tc.err; r.Moved(t.Context(), tc.entry, old) != tc.want {
			t.Errorf("%+v", tc)
		}
	}
}

func TestEndpoint(t *testing.T) {
	r := NewResolver([]string{"127.0.0.1:1"}, nil)
	for range 50 {
		u, err := r.Endpoint(t.Context(), "[2001:db8::1]:100-103")
		if err != nil || u.Port < 100 || u.Port > 103 {
			t.Fatal(u, err)
		}
	}
}

func TestUnknownInterface(t *testing.T) {
	if _, err := New("no-such-interface", slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("应报错")
	}
	b, err := New("auto", slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Control("udp4", "127.0.0.1:1", nil); err != nil {
		t.Fatal("回环目标不应绑定", err)
	}
}
