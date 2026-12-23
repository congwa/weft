// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package crypto

import (
	"bytes"
	"crypto/hkdf"
	"crypto/sha256"
	"testing"
)

// An end that knows nothing of AES-128 and one that does still meet, under AES-256.
func TestAES128IsAgreed(t *testing.T) {
	old := Capabilities &^ CapAES128
	for _, tt := range []struct {
		client, server Caps
		want           bool
	}{{Capabilities, Capabilities, true}, {Capabilities, old, false}, {old, Capabilities, false}, {old, old, false}} {
		i, _ := NewInitiator(versionPSK)
		i.Announce(tt.client)
		r := NewResponder(versionPSK)
		r.caps = tt.server
		hello, _ := i.Hello()
		resp, srv, err := r.Accept(hello)
		if err != nil {
			t.Fatal(err)
		}
		cli, err := i.Finish(resp)
		if err != nil {
			t.Fatal(err)
		}
		if cli.Has(CapAES128) != tt.want || srv.Has(CapAES128) != tt.want {
			t.Error("AES-128 in use:", cli.Has(CapAES128), srv.Has(CapAES128), "want", tt.want)
		}
		buf := make([]byte, 100)
		for _, upgraded := range []bool{false, true} {
			if upgraded {
				if cli.Upgrade([]byte("shared"), nil) != nil || srv.Upgrade([]byte("shared"), nil) != nil {
					t.Fatal("no upgrade")
				}
			}
			got, err := srv.Open(cli.SealPathTo(buf, 0, []byte("up")))
			if err != nil || string(got) != "up" {
				t.Fatal(string(got), err)
			}
			got, err = cli.Open(srv.Seal([]byte("down")))
			if err != nil || string(got) != "down" {
				t.Fatal(string(got), err)
			}
		}
	}
}

// The short key is not a part of the long one.
func TestAES128KeysAreTheirOwn(t *testing.T) {
	prk := bytes.Repeat([]byte{7}, 32)
	long, _ := directionalKeys(prk, "x", true, 0)
	short, _ := directionalKeys(prk, "x", true, CapAES128)
	key, _ := hkdf.Expand(sha256.New, prk, "tsubasa key c2s x", 32)
	first, _ := newGCM(key[:16])
	nonce := make([]byte, nonceSize)
	a := short.send.Seal(nil, nonce, []byte("text"), nil)
	if bytes.Equal(a, long.send.Seal(nil, nonce, []byte("text"), nil)) || bytes.Equal(a, first.Seal(nil, nonce, []byte("text"), nil)) {
		t.Fatal("the AES-128 key follows from the AES-256 one")
	}
}
