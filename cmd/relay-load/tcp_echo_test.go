package main

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/GameplanePanel/gameplane/tunnel/internal/relayload"
)

func TestRunTCPEchoMeasures(t *testing.T) {
	t.Parallel()
	probe, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := probe.Addr().String()
	_ = probe.Close()
	p := relayload.Profile{Network: "tcp", Clients: 2, Hz: 16, Bytes: 64, Seconds: 1}
	var result relayload.Result
	err = runTCPEcho(t.Context(), address, p.Bytes, func(ctx context.Context) error {
		var err error
		result, err = relayload.Measure(ctx, address, p)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Received != 32 || result.LossPercent != 0 {
		t.Fatalf("unexpected tcp echo result: %+v", result)
	}
}

func TestRunTCPEchoStopsOnCancel(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- runTCPEcho(ctx, "127.0.0.1:0", 64, func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		})
	}()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("runTCPEcho = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runTCPEcho did not return after cancel")
	}
}

func TestRunTCPEchoErrors(t *testing.T) {
	t.Parallel()
	next := func(context.Context) error { return nil }
	if err := runTCPEcho(t.Context(), "127.0.0.1", 64, next); err == nil {
		t.Fatal("accepted an address without a port")
	}
	if err := runTCPEcho(t.Context(), "127.0.0.1:0", 8, next); err == nil {
		t.Fatal("accepted an 8-byte message size")
	}
}
