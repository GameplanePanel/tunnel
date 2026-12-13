package relayload

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
)

func TestProfileValidateBounds(t *testing.T) {
	t.Parallel()
	ok := Profile{Clients: 1, Hz: 1, Bytes: 16, Seconds: 1}
	with := func(mutate func(p *Profile)) Profile {
		p := ok
		mutate(&p)
		return p
	}
	tests := []struct {
		name string
		p    Profile
		want bool
	}{
		{"minimum", ok, true},
		{"clients zero", with(func(p *Profile) { p.Clients = 0 }), false},
		{"clients max", with(func(p *Profile) { p.Clients = 512 }), true},
		{"clients over", with(func(p *Profile) { p.Clients = 513 }), false},
		{"hz zero", with(func(p *Profile) { p.Hz = 0 }), false},
		{"hz max", with(func(p *Profile) { p.Hz = 1000 }), true},
		{"hz over", with(func(p *Profile) { p.Hz = 1001 }), false},
		{"bytes under", with(func(p *Profile) { p.Bytes = 15 }), false},
		{"bytes max", with(func(p *Profile) { p.Bytes = 1400 }), true},
		{"bytes over", with(func(p *Profile) { p.Bytes = 1401 }), false},
		{"seconds zero", with(func(p *Profile) { p.Seconds = 0 }), false},
		{"seconds max", with(func(p *Profile) { p.Seconds = 300 }), true},
		{"seconds over", with(func(p *Profile) { p.Seconds = 301 }), false},
		{"negative clients", with(func(p *Profile) { p.Clients = -1 }), false},
		{"samples exactly at cap", Profile{Clients: 500, Hz: 1000, Bytes: 16, Seconds: 4}, true},
		{"samples just under cap", Profile{Clients: 512, Hz: 976, Bytes: 16, Seconds: 4}, true},
		{"samples just over cap", Profile{Clients: 512, Hz: 977, Bytes: 16, Seconds: 4}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.p.validate()
			if (err == nil) != tc.want {
				t.Fatalf("validate(%+v) = %v, want ok=%v", tc.p, err, tc.want)
			}
		})
	}
}

func TestPercentilesIndexes(t *testing.T) {
	t.Parallel()
	p95, p99 := percentiles(nil)
	if p95 != nil || p99 != nil {
		t.Fatalf("empty input = %v, %v; want nil, nil", p95, p99)
	}
	p95, p99 = percentiles([]float64{})
	if p95 != nil || p99 != nil {
		t.Fatalf("zero-length input = %v, %v; want nil, nil", p95, p99)
	}
	tests := []struct {
		n        int
		p95, p99 float64
	}{
		{1, 1, 1},
		{20, 19, 20},
		{100, 95, 99},
	}
	for _, tc := range tests {
		// Descending input proves the samples are sorted first.
		samples := make([]float64, tc.n)
		for i := range samples {
			samples[i] = float64(tc.n - i)
		}
		p95, p99 := percentiles(samples)
		if p95 == nil || p99 == nil || *p95 != tc.p95 || *p99 != tc.p99 {
			t.Fatalf("n=%d: got %v, %v; want %v, %v", tc.n, deref(p95), deref(p99), tc.p95, tc.p99)
		}
	}
}

func deref(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func TestMeasureInvalidProfile(t *testing.T) {
	t.Parallel()
	result, err := Measure(t.Context(), "127.0.0.1:9", Profile{})
	if err == nil || !strings.Contains(err.Error(), "need 1-512 clients") {
		t.Fatalf("error = %v", err)
	}
	if result.Endpoint != "127.0.0.1:9" || result.Sent != 0 {
		t.Fatalf("result = %+v", result)
	}
}

func TestMeasureUnresolvableEndpoint(t *testing.T) {
	t.Parallel()
	// No port: fails in the address parser, without any DNS lookup.
	_, err := Measure(t.Context(), "127.0.0.1", Profile{Clients: 1, Hz: 1, Bytes: 16, Seconds: 1})
	if err == nil || !strings.HasPrefix(err.Error(), "resolve target: ") {
		t.Fatalf("error = %v", err)
	}
	if errors.Unwrap(err) == nil {
		t.Fatal("resolve error is not wrapped")
	}
}

func TestMeasureCancelledContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := Measure(ctx, "127.0.0.1:9", Profile{Clients: 2, Hz: 10, Bytes: 16, Seconds: 1})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}

func TestMeasureLoopbackEcho(t *testing.T) {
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

	p := Profile{Clients: 1, Hz: 10, Bytes: 64, Seconds: 1}
	result, err := Measure(t.Context(), conn.LocalAddr().String(), p)
	if err != nil {
		t.Fatal(err)
	}
	if result.Scheduled != p.Clients*p.Hz*p.Seconds {
		t.Fatalf("Scheduled = %d, want %d", result.Scheduled, p.Clients*p.Hz*p.Seconds)
	}
	if result.Sent <= 0 || result.Received <= 0 {
		t.Fatalf("no traffic measured: %+v", result)
	}
	if result.Received > result.Sent || result.Sent+result.LateTicks > result.Scheduled {
		t.Fatalf("inconsistent counts: %+v", result)
	}
	if result.SentPerSecond != float64(result.Sent)/float64(p.Seconds) {
		t.Fatalf("SentPerSecond = %v for %d sent", result.SentPerSecond, result.Sent)
	}
	if result.LossPercent < 0 || result.LossPercent > 100 {
		t.Fatalf("LossPercent = %v", result.LossPercent)
	}
	if result.RTTP95ms == nil || result.RTTP99ms == nil || *result.RTTP95ms <= 0 || *result.RTTP99ms < *result.RTTP95ms {
		t.Fatalf("RTT percentiles = %v, %v", deref(result.RTTP95ms), deref(result.RTTP99ms))
	}
	if result.Endpoint != conn.LocalAddr().String() || result.Profile != p {
		t.Fatalf("result identity = %+v", result)
	}
}
