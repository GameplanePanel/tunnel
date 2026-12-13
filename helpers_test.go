package main

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"tailscale.com/ipn/ipnstate"
	"tailscale.com/types/views"
)

// fixedAddr is a net.Addr whose text is chosen by the test.
type fixedAddr string

func (a fixedAddr) Network() string { return "test" }
func (a fixedAddr) String() string  { return string(a) }

func TestPeerAddr(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		addr net.Addr
		want netip.Addr
		ok   bool
	}{
		{"nil", nil, netip.Addr{}, false},
		{"tcp v4", &net.TCPAddr{IP: net.IPv4(100, 64, 0, 7), Port: 443}, netip.MustParseAddr("100.64.0.7"), true},
		{"udp v6", &net.UDPAddr{IP: net.ParseIP("fd7a:115c:a1e0::7"), Port: 9}, netip.MustParseAddr("fd7a:115c:a1e0::7"), true},
		{"v4-mapped v6 is unmapped", fixedAddr("[::ffff:10.0.0.1]:5"), netip.MustParseAddr("10.0.0.1"), true},
		{"no port", fixedAddr("10.0.0.1"), netip.Addr{}, false},
		{"hostname", fixedAddr("example.test:80"), netip.Addr{}, false},
		{"empty", fixedAddr(""), netip.Addr{}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := peerAddr(tc.addr)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("peerAddr(%v) = %v, %v; want %v, %v", tc.addr, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestTailnetReadyConditions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		mutate func(s *ipnstate.Status)
		tags   []string
		want   bool
	}{
		{"online with tag", func(*ipnstate.Status) {}, []string{"tag:game"}, true},
		{"online without requested tags", func(*ipnstate.Status) {}, nil, true},
		{"missing requested tag", func(*ipnstate.Status) {}, []string{"tag:game", "tag:other"}, false},
		{"not running", func(s *ipnstate.Status) { s.BackendState = "NeedsLogin" }, nil, false},
		{"self offline", func(s *ipnstate.Status) { s.Self.Online = false }, nil, false},
		{"no addresses", func(s *ipnstate.Status) { s.TailscaleIPs = nil }, nil, false},
		{"no self", func(s *ipnstate.Status) { s.Self = nil }, nil, false},
		{"no tags on self, none requested", func(s *ipnstate.Status) { s.Self.Tags = nil }, nil, true},
		{"no tags on self, tag requested", func(s *ipnstate.Status) { s.Self.Tags = nil }, []string{"tag:game"}, false},
		{"empty tags on self, tag requested", func(s *ipnstate.Status) {
			empty := views.SliceOf([]string{})
			s.Self.Tags = &empty
		}, []string{"tag:game"}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			status := onlineTailnet()
			tc.mutate(status)
			if got := tailnetReady(status, tc.tags); got != tc.want {
				t.Fatalf("tailnetReady = %v, want %v", got, tc.want)
			}
		})
	}
	if tailnetReady(nil, nil) {
		t.Fatal("nil status reported ready")
	}
}

func TestCheckTailnetHostnameEdgeCases(t *testing.T) {
	t.Parallel()
	if _, err := checkTailnetHostname(nil, "game"); err == nil || err.Error() != "tailnet identity unavailable" {
		t.Fatalf("nil status error = %v", err)
	}
	noSelf := onlineTailnet()
	noSelf.Self = nil
	if _, err := checkTailnetHostname(noSelf, "game"); err == nil || err.Error() != "tailnet identity unavailable" {
		t.Fatalf("missing self error = %v", err)
	}
	bare := onlineTailnet()
	bare.Self.DNSName = "game"
	if got, err := checkTailnetHostname(bare, "game"); err != nil || got != bare {
		t.Fatalf("undotted name = %v, %v", got, err)
	}
	other := onlineTailnet()
	other.Self.DNSName = "other.tailnet.ts.net."
	_, err := checkTailnetHostname(other, "game")
	if err == nil || !strings.Contains(err.Error(), "tailnet hostname differs from advertised endpoint") {
		t.Fatalf("mismatch error = %v", err)
	}
}

func TestTailnetHealthObservationMapping(t *testing.T) {
	t.Parallel()
	if got, want := tailnetHealthObservation(true), (relayObservation{Connection: connConnected, Forwards: true, Assigned: true}); got != want {
		t.Fatalf("healthy = %+v, want %+v", got, want)
	}
	if got, want := tailnetHealthObservation(false), (relayObservation{Connection: connUnavailable}); got != want {
		t.Fatalf("unhealthy = %+v, want %+v", got, want)
	}
}

func TestForwardLatencyBucketBoundaries(t *testing.T) {
	t.Parallel()
	tests := []struct {
		delay time.Duration
		bin   int
	}{
		{-time.Millisecond, 0},
		{0, 0},
		{100 * time.Microsecond, 0},
		{100*time.Microsecond + 1, 1},
		{500 * time.Microsecond, 1},
		{500*time.Microsecond + 1, 2},
		{time.Millisecond, 2},
		{time.Millisecond + 1, 3},
		{5 * time.Millisecond, 3},
		{5*time.Millisecond + 1, 4},
		{10 * time.Millisecond, 4},
		{10*time.Millisecond + 1, 5},
		{50 * time.Millisecond, 5},
		{50*time.Millisecond + 1, 6},
		{100 * time.Millisecond, 6},
		{100*time.Millisecond + 1, 7},
		{time.Hour, 7},
	}
	for _, tc := range tests {
		t.Run(tc.delay.String(), func(t *testing.T) {
			t.Parallel()
			var h forwardLatency
			h.observe(tc.delay)
			for i := range h.bins {
				want := uint64(0)
				if i == tc.bin {
					want = 1
				}
				if got := h.bins[i].Load(); got != want {
					t.Fatalf("delay %v: bin %d = %d, want %d", tc.delay, i, got, want)
				}
			}
			if got := h.nanos.Load(); got != int64(tc.delay) {
				t.Fatalf("delay %v: nanos = %d", tc.delay, got)
			}
		})
	}
}

func TestForwardTelemetryWriteMetricsExactText(t *testing.T) {
	t.Parallel()
	var m forwardTelemetry
	m.tcp.active.Store(2)
	m.tcp.rejected.Add(3)
	m.udp.active.Store(1)
	m.udp.rejected.Add(4)
	m.queueDrops.Add(5)
	m.toBackend.observe(50 * time.Microsecond)
	m.toBackend.observe(2 * time.Millisecond)
	m.toClient.observe(200 * time.Millisecond)

	const want = `# TYPE gameplane_tunnel_active_flows gauge
gameplane_tunnel_active_flows{protocol="tcp"} 2
gameplane_tunnel_active_flows{protocol="udp"} 1
# TYPE gameplane_tunnel_flow_rejections_total counter
gameplane_tunnel_flow_rejections_total{protocol="tcp"} 3
gameplane_tunnel_flow_rejections_total{protocol="udp"} 4
# TYPE gameplane_tunnel_udp_queue_drops_total counter
gameplane_tunnel_udp_queue_drops_total 5
# TYPE gameplane_tunnel_udp_forward_duration_seconds histogram
gameplane_tunnel_udp_forward_duration_seconds_bucket{direction="to_backend",le="0.0001"} 1
gameplane_tunnel_udp_forward_duration_seconds_bucket{direction="to_backend",le="0.0005"} 1
gameplane_tunnel_udp_forward_duration_seconds_bucket{direction="to_backend",le="0.001"} 1
gameplane_tunnel_udp_forward_duration_seconds_bucket{direction="to_backend",le="0.005"} 2
gameplane_tunnel_udp_forward_duration_seconds_bucket{direction="to_backend",le="0.01"} 2
gameplane_tunnel_udp_forward_duration_seconds_bucket{direction="to_backend",le="0.05"} 2
gameplane_tunnel_udp_forward_duration_seconds_bucket{direction="to_backend",le="0.1"} 2
gameplane_tunnel_udp_forward_duration_seconds_bucket{direction="to_backend",le="+Inf"} 2
gameplane_tunnel_udp_forward_duration_seconds_count{direction="to_backend"} 2
gameplane_tunnel_udp_forward_duration_seconds_sum{direction="to_backend"} 0.00205
gameplane_tunnel_udp_forward_duration_seconds_bucket{direction="to_client",le="0.0001"} 0
gameplane_tunnel_udp_forward_duration_seconds_bucket{direction="to_client",le="0.0005"} 0
gameplane_tunnel_udp_forward_duration_seconds_bucket{direction="to_client",le="0.001"} 0
gameplane_tunnel_udp_forward_duration_seconds_bucket{direction="to_client",le="0.005"} 0
gameplane_tunnel_udp_forward_duration_seconds_bucket{direction="to_client",le="0.01"} 0
gameplane_tunnel_udp_forward_duration_seconds_bucket{direction="to_client",le="0.05"} 0
gameplane_tunnel_udp_forward_duration_seconds_bucket{direction="to_client",le="0.1"} 0
gameplane_tunnel_udp_forward_duration_seconds_bucket{direction="to_client",le="+Inf"} 1
gameplane_tunnel_udp_forward_duration_seconds_count{direction="to_client"} 1
gameplane_tunnel_udp_forward_duration_seconds_sum{direction="to_client"} 0.2
# TYPE gameplane_tunnel_udp_forwarded_packets_total counter
gameplane_tunnel_udp_forwarded_packets_total{direction="to_backend"} 2
gameplane_tunnel_udp_forwarded_packets_total{direction="to_client"} 1
`
	var out strings.Builder
	m.writeMetrics(&out)
	if got := out.String(); got != want {
		t.Fatalf("metrics text mismatch\n got:\n%s\nwant:\n%s", got, want)
	}
}

func TestParsePortBounds(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in   string
		want int32
		ok   bool
	}{
		{"1", 1, true},
		{"80", 80, true},
		{"25565", 25565, true},
		{"65535", 65535, true},
		{"0", 0, false},
		{"65536", 0, false},
		{"-1", 0, false},
		{"", 0, false},
		{"abc", 0, false},
		{" 80", 0, false},
		{"80 ", 0, false},
		{"99999999999", 0, false},
		{"99999999999999999999", 0, false},
	}
	for _, tc := range tests {
		got, ok := parsePort(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("parsePort(%q) = %d, %v; want %d, %v", tc.in, got, ok, tc.want, tc.ok)
		}
		wide, err := parseValidPort(tc.in)
		if (err == nil) != tc.ok || int32(wide) != tc.want {
			t.Errorf("parseValidPort(%q) = %d, %v; want %d ok=%v", tc.in, wide, err, tc.want, tc.ok)
		}
	}
}

func TestParsePortErrorKinds(t *testing.T) {
	t.Parallel()
	var numErr *strconv.NumError
	if _, err := parseValidPort("abc"); !errors.As(err, &numErr) {
		t.Fatalf("syntax error = %v, want *strconv.NumError", err)
	}
	if _, err := parseValidPort("0"); err == nil || err.Error() != "port 0 out of range 1-65535" {
		t.Fatalf("range error = %v", err)
	}
	if _, err := parseValidPort("70000"); err == nil || err.Error() != "port 70000 out of range 1-65535" {
		t.Fatalf("range error = %v", err)
	}
	if got, err := parsePortNumber(" 8080 "); err != nil || got != 8080 {
		t.Fatalf("parsePortNumber trimmed = %d, %v", got, err)
	}
	_, err := parsePortNumber(" abc")
	if err == nil || err.Error() != `parse port " abc": strconv.Atoi: parsing "abc": invalid syntax` {
		t.Fatalf("parsePortNumber syntax error = %v", err)
	}
	if !errors.As(err, &numErr) {
		t.Fatalf("parsePortNumber error does not wrap *strconv.NumError: %v", err)
	}
	if _, err := parsePortNumber("65536"); err == nil || err.Error() != "port 65536 out of range 1-65535" {
		t.Fatalf("parsePortNumber range error = %v", err)
	}
}

func TestDestinationPortForms(t *testing.T) {
	t.Parallel()
	tests := []struct {
		dest string
		want int32
		ok   bool
	}{
		{"10.0.0.1:25565", 25565, true},
		{"game.default.svc:7777", 7777, true},
		{"[fd7a::1]:80", 80, true},
		{"10.0.0.1 (http: 80, https: 443)", 0, false},
		{"no-port", 0, false},
		{"host:", 0, false},
		{"host:0", 0, false},
		{"host:65536", 0, false},
		{"host:65535", 65535, true},
		{"", 0, false},
	}
	for _, tc := range tests {
		got, ok := destinationPort(tc.dest)
		if got != tc.want || ok != tc.ok {
			t.Errorf("destinationPort(%q) = %d, %v; want %d, %v", tc.dest, got, ok, tc.want, tc.ok)
		}
	}
}

func TestValidFrpIdentityBounds(t *testing.T) {
	t.Parallel()
	tests := []struct {
		uid  string
		want bool
	}{
		{"a", true},
		{"a-B-9", true},
		{strings.Repeat("a", 128), true},
		{strings.Repeat("a", 129), false},
		{"", false},
		{"a_b", false},
		{"a.b", false},
		{"a b", false},
		{"café", false},
		{"a\n", false},
	}
	for _, tc := range tests {
		if got := validFrpIdentity(tc.uid); got != tc.want {
			t.Errorf("validFrpIdentity(%q) = %v, want %v", tc.uid, got, tc.want)
		}
	}
}

func TestSplitFrpMapping(t *testing.T) {
	t.Parallel()
	got, ok := splitFrpMapping("  game : 25565 : 30000 : TCP ")
	want := frpMapping{name: "game", protocol: "tcp", localPort: " 25565 ", remotePort: " 30000 "}
	if !ok || got != want {
		t.Fatalf("splitFrpMapping = %+v, %v; want %+v", got, ok, want)
	}
	for _, bad := range []string{"", "game", "game:1:2", "game:1:2:tcp:extra"} {
		if _, ok := splitFrpMapping(bad); ok {
			t.Errorf("splitFrpMapping(%q) accepted", bad)
		}
	}
}

func TestWaitRelayRetryTimerPath(t *testing.T) {
	t.Parallel()
	if !waitRelayRetry(t.Context(), time.Millisecond) {
		t.Fatal("waitRelayRetry returned false after the delay elapsed")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if waitRelayRetry(ctx, time.Hour) {
		t.Fatal("waitRelayRetry returned true on a cancelled context")
	}
}

func TestWaitTailnetRetryPaths(t *testing.T) {
	t.Parallel()
	t.Run("timer", func(t *testing.T) {
		t.Parallel()
		if err := waitTailnetRetry(t.Context(), make(chan error), time.Millisecond); err != nil {
			t.Fatalf("timer path error = %v", err)
		}
	})
	t.Run("cancel", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := waitTailnetRetry(ctx, make(chan error), time.Hour); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel path error = %v", err)
		}
	})
	t.Run("health server stopped", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("boom")
		done := make(chan error, 1)
		done <- boom
		err := waitTailnetRetry(t.Context(), done, time.Hour)
		if !errors.Is(err, boom) || err.Error() != "tailscale health server: boom" {
			t.Fatalf("health path error = %v", err)
		}
	})
}
