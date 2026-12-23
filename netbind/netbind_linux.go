// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package netbind

import (
	"bufio"
	"net"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// physical 返回主路由表中跃点数最低的默认路由所在网卡。mihomo 和 sing-box 的
// 自动路由写在独立的路由表里，不影响主表；仍排除 TUN 与 WireGuard 设备。
func physical(six bool) (*net.Interface, error) {
	path, parse := "/proc/net/route", parseRoute4
	if six {
		path, parse = "/proc/net/ipv6_route", parseRoute6
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	best, bestMetric := "", uint64(0)
	for sc := bufio.NewScanner(f); sc.Scan(); {
		name, metric, ok := parse(strings.Fields(sc.Text()))
		if ok && !virtual(name) && (best == "" || metric < bestMetric) {
			best, bestMetric = name, metric
		}
	}
	if best == "" {
		return nil, errNoInterface
	}
	return net.InterfaceByName(best)
}

// 列：Iface Destination Gateway Flags RefCnt Use Metric Mask ...
func parseRoute4(f []string) (string, uint64, bool) {
	if len(f) < 8 || f[1] != "00000000" || f[7] != "00000000" || !usable(f[3]) {
		return "", 0, false
	}
	metric, err := strconv.ParseUint(f[6], 10, 32)
	return f[0], metric, err == nil
}

// 列：目的 前缀长度 源 前缀长度 下一跳 Metric RefCnt Use Flags Iface
func parseRoute6(f []string) (string, uint64, bool) {
	if len(f) < 10 || f[0] != strings.Repeat("0", 32) || f[1] != "00" || f[9] == "lo" || !usable(f[8]) {
		return "", 0, false
	}
	metric, err := strconv.ParseUint(f[5], 16, 32)
	return f[9], metric, err == nil
}

func usable(flags string) bool {
	v, err := strconv.ParseUint(flags, 16, 32)
	return err == nil && v&unix.RTF_UP != 0 && v&unix.RTF_REJECT == 0
}

func virtual(name string) bool {
	dir := "/sys/class/net/" + name
	if _, err := os.Stat(dir + "/tun_flags"); err == nil {
		return true
	}
	kind, _ := os.ReadFile(dir + "/type")
	return strings.TrimSpace(string(kind)) == "65534" // ARPHRD_NONE，例如 WireGuard
}

func bind(fd uintptr, ifc *net.Interface, _ bool) error {
	return unix.BindToDevice(int(fd), ifc.Name)
}
