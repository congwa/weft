// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"net"
	"net/netip"
	"sync"
)

// weft: datagrams read many at a time. Where the kernel joins a flow's datagrams
// on their way in (UDP generic receive offload, Linux 5.0), one system call and one
// trip up the stack bring a run of them; elsewhere a read brings one, as it did.

// receiver is what a server's receive loop reads. A datagram next returns is good
// until the next call.
type receiver interface {
	next() (pkt []byte, addr *net.UDPAddr, err error)
}

func newReceiver(w packetWire) receiver {
	switch w := w.(type) {
	case *net.UDPConn:
		return newUDPReceiver(w, nil)
	case *portSock:
		return newUDPReceiver(w.c, func(a *net.UDPAddr) { w.set.note(a, w.i, false) })
	}
	return &plainReceiver{w: w, buf: make([]byte, maxDatagram)}
}

type plainReceiver struct {
	w   packetWire
	buf []byte
}

func (r *plainReceiver) next() ([]byte, *net.UDPAddr, error) {
	n, addr, err := r.w.ReadFromUDP(r.buf)
	return r.buf[:n], addr, err
}

type udpReceiver struct {
	c        *net.UDPConn
	joined   bool // the kernel joins datagrams, and says beside each read what it joined
	buf, oob []byte
	rest     []byte // what is left of the last read
	size     int    // of each datagram in it but the last, which may be shorter
	from     netip.AddrPort
	addr     *net.UDPAddr // from, as the callers take it: made anew only when it changes
	note     func(*net.UDPAddr)
}

func newUDPReceiver(c *net.UDPConn, note func(*net.UDPAddr)) *udpReceiver {
	r := &udpReceiver{c: c, buf: make([]byte, maxDatagram), note: note}
	if r.joined = joinDatagrams(c); r.joined {
		r.oob = make([]byte, joinedSpace)
	}
	return r
}

func (r *udpReceiver) next() ([]byte, *net.UDPAddr, error) {
	if len(r.rest) == 0 {
		var n int
		var from netip.AddrPort
		var err error
		size := 0
		if r.joined {
			var oobn int
			n, oobn, _, from, err = r.c.ReadMsgUDPAddrPort(r.buf, r.oob)
			size = joinedSize(r.oob[:oobn])
		} else {
			n, from, err = r.c.ReadFromUDPAddrPort(r.buf)
		}
		if err != nil {
			return nil, nil, err
		}
		if r.addr == nil || from != r.from {
			r.from, r.addr = from, net.UDPAddrFromAddrPort(from)
		}
		if r.note != nil {
			r.note(r.addr)
		}
		if size <= 0 || size > n {
			size = n
		}
		r.rest, r.size = r.buf[:n], size
	}
	var pkt []byte
	pkt, r.rest = cutJoined(r.rest, r.size)
	return pkt, r.addr, nil
}

// cutJoined takes the first datagram of size off b; the last is what is left.
func cutJoined(b []byte, size int) (pkt, rest []byte) {
	n := min(size, len(b))
	return b[:n:n], b[n:]
}

// joinedConn is a client's socket that hands out joined datagrams one a Read.
type joinedConn struct {
	*net.UDPConn
	mu sync.Mutex
	r  *udpReceiver
}

// coalesced is c, reading datagrams joined where the kernel joins them.
func coalesced(c *net.UDPConn) wireConn {
	r := newUDPReceiver(c, nil)
	if !r.joined {
		return c
	}
	return &joinedConn{UDPConn: c, r: r}
}

func (c *joinedConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	pkt, _, err := c.r.next()
	return copy(p, pkt), err
}
