// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package relay

import (
	"bytes"
	"net"
	"testing"
	"time"
)

func TestCutJoined(t *testing.T) {
	b := []byte("aaabbbcc")
	var got []string
	for len(b) > 0 {
		var p []byte
		p, b = cutJoined(b, 3)
		if cap(p) != len(p) {
			t.Fatal("a datagram reaches into the next")
		}
		got = append(got, string(p))
	}
	if len(got) != 3 || got[0] != "aaa" || got[1] != "bbb" || got[2] != "cc" {
		t.Fatal(got)
	}
}

// Whatever the kernel joins, each datagram comes out as it was sent, from whom it
// was sent, empty ones too.
func TestReceiverKeepsDatagrams(t *testing.T) {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	setUDPBuffers(c)
	to := c.LocalAddr().(*net.UDPAddr)
	r := newUDPReceiver(c, nil)
	for i := range 2 {
		s, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		var bufs [][]byte
		var addrs []*net.UDPAddr
		for j := range 40 {
			n := 1300
			if j%8 == 7 {
				n = 1000 + j // a shorter one ends a run
			}
			bufs, addrs = append(bufs, bytes.Repeat([]byte{byte(i*100 + j)}, n)), append(addrs, to)
		}
		if w := newBatchWriter(s); w != nil {
			err = w.write(bufs, addrs, true)
		} else {
			for _, b := range bufs {
				_, err = s.WriteToUDP(b, to)
			}
		}
		if err != nil {
			t.Fatal(err)
		}
		_, _ = s.WriteToUDP(nil, to)
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		joined := 0
		for j, want := range append(bufs, nil) {
			got, from, err := r.next()
			if err != nil {
				t.Fatal(j, err)
			}
			if len(r.rest) > 0 {
				joined++
			}
			if !bytes.Equal(got, want) || from.Port != s.LocalAddr().(*net.UDPAddr).Port {
				t.Fatalf("datagram %d: %d bytes from %v", j, len(got), from)
			}
		}
		t.Logf("joined by the kernel: %t, %d of %d datagrams came with another", r.joined, joined, len(bufs))
		if r.joined && joined == 0 {
			t.Error("the kernel takes the option and joined nothing")
		}
	}
}
