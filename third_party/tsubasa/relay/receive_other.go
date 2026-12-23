// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build !linux

package relay

import "net"

const joinedSpace = 0

func joinDatagrams(*net.UDPConn) bool { return false }

func joinedSize([]byte) int { return 0 }
