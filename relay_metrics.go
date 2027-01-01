package main

import (
	"fmt"
	"net/http"
	"time"
)

// relayGauge is one boolean gauge in the metrics exposition, written as 0 or 1.
type relayGauge struct {
	name, help string
	value      bool
}

// Fixed metric names and a closed state enum make the small exposition bounded.
// Scraping never polls a provider. Unknown connection is not encoded as down.
func relayMetrics(h *relayHealth) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		if h.forwarding != nil {
			h.forwarding.writeMetrics(w)
		}
		h.refused.writeMetrics(w)
		now := time.Now()
		snapshot := h.snapshot(now)
		checked := snapshot.checked
		known := snapshot.Connection == connConnected || snapshot.Connection == connUnavailable
		gauges := []relayGauge{
			{"gameplane_tunnel_forward_metrics_supported", "Whether the supervisor observes data-plane forwarding.", h.forwarding != nil},
			{"gameplane_tunnel_connection_supported", "Whether the provider can report live connection health.", !h.connectionUnsupported},
			{"gameplane_tunnel_ready", "Whether the relay and all configured forwards are confirmed ready.", snapshot.Ready},
			{"gameplane_tunnel_connection_known", "Whether current provider or supervisor evidence confirms the connection state.", known},
			{"gameplane_tunnel_forwards_registered", "Whether every configured forward is confirmed registered.", snapshot.Forwards},
			{"gameplane_tunnel_endpoint_assigned", "Whether the configured endpoint is assigned.", snapshot.Assigned},
		}
		if known {
			gauges = append(gauges, relayGauge{"gameplane_tunnel_connected", "Whether the relay is connected; absent when unknown.", snapshot.Connection == connConnected})
		}
		for _, g := range gauges {
			n := 0
			if g.value {
				n = 1
			}
			_, _ = fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s gauge\n%s %d\n", g.name, g.help, g.name, g.name, n)
		}
		if !checked.IsZero() && now.Sub(checked) < healthStaleAfter {
			_, _ = fmt.Fprintf(w, "# HELP gameplane_tunnel_observation_timestamp_seconds Unix time of the latest fresh provider observation.\n# TYPE gameplane_tunnel_observation_timestamp_seconds gauge\ngameplane_tunnel_observation_timestamp_seconds %.3f\n", float64(checked.UnixNano())/1e9)
		}
	})
}
