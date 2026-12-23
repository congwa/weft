// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package address

import (
	"net/netip"
	"strings"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	for _, tc := range []struct{ host, want string }{
		{"1.2.3.4", "1.2.3.4:443"},
		{"2001:db8::1", "[2001:db8::1]:443"},
		{"::ffff:1.2.3.4", "1.2.3.4:443"},
		{"example.com", "example.com:443"},
		{strings.Repeat("a", 255), strings.Repeat("a", 255) + ":443"},
	} {
		a, err := New(tc.host, 443)
		if err != nil {
			t.Fatal(err)
		}
		b, err := a.Append(nil)
		if err != nil {
			t.Fatal(err)
		}
		got, n, err := Parse(append(b, "tail"...))
		if err != nil || n != len(b) || got != a || got.String() != tc.want {
			t.Errorf("%s: 得到 %v n=%d err=%v", tc.host, got, n, err)
		}
		for i := range b {
			if _, _, err := Parse(b[:i]); err == nil {
				t.Errorf("%s: 截断到 %d 字节仍被接受", tc.host, i)
			}
		}
	}
}

func TestInvalidHost(t *testing.T) {
	for _, h := range []string{"", "a b", "a:1", "a/b", "a\n", strings.Repeat("a", 256)} {
		if _, err := New(h, 1); err == nil {
			t.Errorf("%q 应被拒绝", h)
		}
	}
}

func TestDomainLiteralBecomesIP(t *testing.T) {
	a, _, err := Parse([]byte("\x03\x071.2.3.4\x00\x50"))
	if err != nil || a.IP != netip.MustParseAddr("1.2.3.4") {
		t.Fatal(a, err)
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte{1, 1, 2, 3, 4, 0, 80})
	f.Add([]byte("\x03\x01a\x00\x50"))
	f.Fuzz(func(t *testing.T, b []byte) {
		a, n, err := Parse(b)
		if err != nil {
			return
		}
		if n > len(b) {
			t.Fatal("占用长度超过输入")
		}
		again, err := a.Append(nil)
		if err != nil {
			t.Fatal(err)
		}
		if got, _, err := Parse(again); err != nil || got != a {
			t.Fatalf("重新编码后不一致: %v %v %v", a, got, err)
		}
	})
}
