package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
)

// runTCPEcho serves TCP echo on address while also running next, and returns
// when either stops. Messages are size bytes, matching the driver's -bytes.
func runTCPEcho(ctx context.Context, address string, size int, next func(context.Context) error) error {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", address)
	if err != nil {
		return fmt.Errorf("listen tcp: %w", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- serveTCPEcho(ctx, ln, size) }()
	err = next(ctx)
	cancel()
	if tcpErr := <-served; err == nil || errors.Is(err, context.Canceled) {
		if tcpErr != nil && !errors.Is(tcpErr, context.Canceled) {
			return tcpErr
		}
	}
	return err
}

// serveTCPEcho echoes every complete size-byte message on each accepted
// connection until ctx ends. Connections close on the first short read.
func serveTCPEcho(ctx context.Context, ln net.Listener, size int) error {
	if size < 16 || size > 1400 {
		return errors.New("tcp echo needs 16-1400 bytes per message")
	}
	var conns sync.WaitGroup
	defer conns.Wait()
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("accept tcp echo: %w", err)
		}
		if tcp, ok := conn.(*net.TCPConn); ok {
			_ = tcp.SetNoDelay(true)
		}
		conns.Go(func() {
			closeOnCancel := context.AfterFunc(ctx, func() { _ = conn.Close() })
			defer closeOnCancel()
			defer func() { _ = conn.Close() }()
			buf := make([]byte, size)
			for {
				if _, err := io.ReadFull(conn, buf); err != nil {
					return
				}
				if _, err := conn.Write(buf); err != nil {
					return
				}
			}
		})
	}
}
