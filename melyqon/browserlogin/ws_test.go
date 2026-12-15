package browserlogin

import (
	"bufio"
	"bytes"
	"crypto/sha1" //nolint:gosec
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

func TestWebSocketRoundTripLargeFrame(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	big := bytes.Repeat([]byte("x"), 70000) // forces the 64-bit length form

	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		br := bufio.NewReader(c)
		req, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		sum := sha1.Sum([]byte(req.Header.Get("Sec-WebSocket-Key") + wsGUID)) //nolint:gosec
		_, _ = io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: "+
			base64.StdEncoding.EncodeToString(sum[:])+"\r\n\r\n")
		// read one masked client frame (short)
		var h [2]byte
		_, _ = io.ReadFull(br, h[:])
		n := int(h[1] & 0x7F)
		mask := make([]byte, 4)
		_, _ = io.ReadFull(br, mask)
		p := make([]byte, n)
		_, _ = io.ReadFull(br, p)
		for i := range p {
			p[i] ^= mask[i%4]
		}
		if string(p) != "ping?" {
			return
		}
		// reply with an unmasked, fragmented message: 70000 bytes + "!"
		hdr := []byte{0x01, 127, 0, 0, 0, 0, 0, 0x01, 0x11, 0x70} // text, not FIN, 70000
		_, _ = c.Write(append(hdr, big...))
		_, _ = c.Write([]byte{0x80, 1, '!'}) // continuation FIN
	}()

	w, err := dialWS("ws://"+ln.Addr().String()+"/devtools/browser/x", 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Close() }()
	if err := w.WriteText([]byte("ping?")); err != nil {
		t.Fatal(err)
	}
	got, err := w.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 70001 || got[70000] != '!' {
		t.Fatalf("bad message length %d", len(got))
	}
}

func TestRefuseNonLoopback(t *testing.T) {
	if _, err := dialWS("ws://example.com:9222/x", time.Second); err == nil {
		t.Fatal("non-loopback accepted")
	}
}
