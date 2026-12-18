package relayload

import (
	"io"
	"net"
	"strings"
	"testing"
)

func TestProfileValidateNetwork(t *testing.T) {
	t.Parallel()
	for _, network := range []string{"", "udp", "tcp"} {
		if err := (Profile{Network: network, Clients: 1, Hz: 1, Bytes: 16, Seconds: 1}).validate(); err != nil {
			t.Fatalf("network %q rejected: %v", network, err)
		}
	}
	err := (Profile{Network: "sctp", Clients: 1, Hz: 1, Bytes: 16, Seconds: 1}).validate()
	if err == nil || !strings.Contains(err.Error(), "udp or tcp") {
		t.Fatalf("sctp accepted or wrong error: %v", err)
	}
}

func TestMeasureTCPEcho(t *testing.T) {
	t.Parallel()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}()
		}
	}()
	p := Profile{Network: "tcp", Clients: 2, Hz: 16, Bytes: 64, Seconds: 1}
	result, err := Measure(t.Context(), ln.Addr().String(), p)
	if err != nil {
		t.Fatal(err)
	}
	if result.Scheduled != 32 || result.Sent != 32 || result.Received != 32 || result.LossPercent != 0 || result.RTTP99ms == nil {
		t.Fatalf("unexpected tcp result: %+v", result)
	}
}

func TestMeasureTCPUnresolvable(t *testing.T) {
	t.Parallel()
	_, err := Measure(t.Context(), "127.0.0.1", Profile{Network: "tcp", Clients: 1, Hz: 1, Bytes: 16, Seconds: 1})
	if err == nil || !strings.HasPrefix(err.Error(), "resolve target: ") {
		t.Fatalf("error = %v", err)
	}
}

func TestMeasureTCPRefused(t *testing.T) {
	t.Parallel()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := ln.Addr().String()
	_ = ln.Close()
	_, err = Measure(t.Context(), address, Profile{Network: "tcp", Clients: 1, Hz: 1, Bytes: 16, Seconds: 1})
	if err == nil || !strings.HasPrefix(err.Error(), "open client: ") {
		t.Fatalf("error = %v", err)
	}
}
