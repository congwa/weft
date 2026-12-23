// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build linux

package relay

import (
	"encoding/binary"
	"net"

	"golang.org/x/sys/unix"
)

// joinedSpace holds the one control message asked for: the size of the datagrams
// joined, an int.
var joinedSpace = unix.CmsgSpace(4)

// joinDatagrams asks the kernel to join c's datagrams; false where it cannot.
func joinDatagrams(c *net.UDPConn) bool {
	rc, err := c.SyscallConn()
	if err != nil {
		return false
	}
	ok := false
	err = rc.Control(func(fd uintptr) {
		ok = unix.SetsockoptInt(int(fd), unix.IPPROTO_UDP, unix.UDP_GRO, 1) == nil
	})
	return ok && err == nil
}

// joinedSize is the size of the datagrams a read's control messages say were
// joined, or 0 for a read of one.
func joinedSize(oob []byte) int {
	for len(oob) >= unix.CmsgLen(0) {
		h, data, rest, err := unix.ParseOneSocketControlMessage(oob)
		if err != nil {
			return 0
		}
		if h.Level == unix.IPPROTO_UDP && h.Type == unix.UDP_GRO && len(data) >= 4 {
			return int(int32(binary.NativeEndian.Uint32(data)))
		}
		oob = rest
	}
	return 0
}
