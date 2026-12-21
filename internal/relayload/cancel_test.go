package relayload

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

func TestMeasureCancelledMidRun(t *testing.T) {
	t.Parallel()
	conn, err := (&net.ListenConfig{}).ListenPacket(t.Context(), "udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	echoDone := make(chan struct{})
	go func() {
		defer close(echoDone)
		buf := make([]byte, 2048)
		for {
			n, peer, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = conn.WriteTo(buf[:n], peer)
		}
	}()
	t.Cleanup(func() {
		_ = conn.Close()
		<-echoDone
	})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	timer := time.AfterFunc(200*time.Millisecond, cancel)
	t.Cleanup(func() { timer.Stop() })

	began := time.Now()
	_, err = Measure(ctx, conn.LocalAddr().String(), Profile{Clients: 2, Hz: 50, Bytes: 64, Seconds: 5})
	elapsed := time.Since(began)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if elapsed >= 3*time.Second {
		t.Fatalf("Measure returned after %v, want well before the 5s profile", elapsed)
	}
}
