package main

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/GameplanePanel/gameplane/tunnel/internal/relayload"
)

func TestRunBadEchoAddress(t *testing.T) {
	t.Parallel()
	// No port: fails in the address parser, without any DNS lookup.
	err := run(t.Context(), "127.0.0.1", relayload.Profile{}, nil, io.Discard)
	if err == nil || !strings.HasPrefix(err.Error(), "listen: ") {
		t.Fatalf("error = %v, want a wrapped listen error", err)
	}
	if errors.Unwrap(err) == nil {
		t.Fatal("listen error is not wrapped")
	}
}

func TestRunEchoWithCancelledContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := run(ctx, "127.0.0.1:0", relayload.Profile{}, nil, io.Discard); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}

// startEcho runs serveEcho on a loopback socket and returns its address, a
// cancel function and a channel carrying serveEcho's result.
func startEcho(t *testing.T) (net.Addr, context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	conn, err := (&net.ListenConfig{}).ListenPacket(ctx, "udp", "127.0.0.1:0")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- serveEcho(ctx, conn) }()
	t.Cleanup(func() {
		cancel()
		_ = conn.Close()
	})
	return conn.LocalAddr(), cancel, done
}

func dialEcho(t *testing.T, addr net.Addr) *net.UDPConn {
	t.Helper()
	udpAddr, ok := addr.(*net.UDPAddr)
	if !ok {
		t.Fatalf("echo address %v is not a UDP address", addr)
	}
	client, err := net.DialUDP("udp", nil, udpAddr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func payload(size int, fill byte) []byte {
	b := make([]byte, size)
	for i := range b {
		b[i] = fill
	}
	return b
}

func TestServeEchoEchoesInRangeDatagrams(t *testing.T) {
	t.Parallel()
	addr, _, _ := startEcho(t)
	client := dialEcho(t, addr)
	buf := make([]byte, 2048)
	for _, size := range []int{16, 17, 700, 1400} {
		want := payload(size, byte(size%251))
		if _, err := client.Write(want); err != nil {
			t.Fatal(err)
		}
		if err := client.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		n, err := client.Read(buf)
		if err != nil {
			t.Fatalf("size %d: %v", size, err)
		}
		if string(buf[:n]) != string(want) {
			t.Fatalf("size %d: echoed %d bytes, content differs", size, n)
		}
	}
}

func TestServeEchoIgnoresOutOfRangeDatagrams(t *testing.T) {
	t.Parallel()
	addr, _, _ := startEcho(t)
	client := dialEcho(t, addr)
	// Too short and too long datagrams get no reply; the in-range one sent
	// last is the first and only thing echoed back.
	for _, size := range []int{15, 1, 1401, 1500} {
		if _, err := client.Write(payload(size, 0xAA)); err != nil {
			t.Fatal(err)
		}
	}
	want := payload(32, 0x55)
	if _, err := client.Write(want); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2048)
	if err := client.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	n, err := client.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	if string(buf[:n]) != string(want) {
		t.Fatalf("first reply was %d bytes of %#x, want the 32-byte in-range datagram", n, buf[0])
	}
	// Nothing else is pending.
	if err := client.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if n, err := client.Read(buf); err == nil {
		t.Fatalf("unexpected extra %d-byte reply", n)
	}
}

func TestServeEchoReturnsWhenCancelled(t *testing.T) {
	t.Parallel()
	_, cancel, done := startEcho(t)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("serveEcho = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serveEcho did not return after cancel")
	}
}
