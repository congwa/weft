// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package netbind

import (
	"strings"
	"testing"
)

func TestParseRoutes(t *testing.T) {
	if n, m, ok := parseRoute4(strings.Fields("eth0 00000000 0101A8C0 0003 0 0 100 00000000 0 0 0")); !ok || n != "eth0" || m != 100 {
		t.Error(n, m, ok)
	}
	if _, _, ok := parseRoute4(strings.Fields("eth0 0001A8C0 00000000 0001 0 0 100 00FFFFFF 0 0 0")); ok {
		t.Error("非默认路由被接受")
	}
	zero := strings.Repeat("0", 32)
	if n, m, ok := parseRoute6(strings.Fields(zero + " 00 " + zero + " 00 fe80000000000000000000000000001 00000400 1 0 00000003 eth0")); !ok || n != "eth0" || m != 1024 {
		t.Error(n, m, ok)
	}
	if _, _, ok := parseRoute6(strings.Fields(zero + " 00 " + zero + " 00 " + zero + " ffffffff 1 0 00200200 lo")); ok {
		t.Error("不可达路由被接受")
	}
}
