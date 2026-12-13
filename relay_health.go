package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"
)

const (
	healthPollInterval = 2 * time.Second
	healthStaleAfter   = 10 * time.Second
	healthyResetAfter  = time.Minute

	// healthQueryTimeout bounds one provider health query.
	healthQueryTimeout = 2 * time.Second

	// relayHealthAddr is the health and metrics listen address every
	// provider serves on (Pod TCP 8091).
	relayHealthAddr = ":8091"
)

// Connection states a relayObservation may carry; a closed set so the health
// endpoint and metrics never expose provider text.
const (
	connConnected   = "connected"
	connUnknown     = "unknown"
	connUnavailable = "unavailable"
)

// Only closed-set, non-sensitive state reaches the health endpoint. Never put
// provider response text, credentials, login links or target addresses here.
type relayObservation struct {
	Connection string `json:"connection"`
	Forwards   bool   `json:"forwardsRegistered"`
	Assigned   bool   `json:"endpointAssigned"`
}

func (o relayObservation) ready() bool {
	return o.Connection == connConnected && o.Forwards && o.Assigned
}

type relaySnapshot struct {
	relayObservation
	Ready   bool `json:"ready"`
	checked time.Time
}

type relayHealth struct {
	// Immutable provider capability, independent of fresh observation state.
	connectionUnsupported bool
	forwarding            *forwardTelemetry
	mu                    sync.Mutex
	supervisorUnavailable bool
	observation           relayObservation
	checked, healthySince time.Time
}

func (h *relayHealth) clear() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.supervisorUnavailable = false
	h.observation = relayObservation{Connection: connUnknown}
	h.checked, h.healthySince = time.Time{}, time.Time{}
}

// markUnavailable records that no forwarding attempt is serving. Unlike a
// provider observation, this local fact remains true throughout retry/backoff.
func (h *relayHealth) markUnavailable() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.supervisorUnavailable = true
	h.observation = relayObservation{Connection: connUnavailable}
	h.checked, h.healthySince = time.Time{}, time.Time{}
}

func (h *relayHealth) observe(now time.Time, observation relayObservation, backoff *exponentialBackoff) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.observeLocked(now, observation, backoff)
}

func (h *relayHealth) observeLocked(now time.Time, observation relayObservation, backoff *exponentialBackoff) {
	h.supervisorUnavailable = false
	if !observation.ready() {
		h.healthySince = time.Time{}
	} else {
		if h.healthySince.IsZero() || now.Sub(h.checked) >= healthStaleAfter {
			h.healthySince = now
		}
		if backoff != nil && now.Sub(h.healthySince) >= healthyResetAfter {
			backoff.reset()
		}
	}
	h.observation, h.checked = observation, now
}

func (h *relayHealth) snapshot(now time.Time) relaySnapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.supervisorUnavailable {
		return relaySnapshot{relayObservation: relayObservation{Connection: connUnavailable}}
	}
	if h.checked.IsZero() || now.Sub(h.checked) >= healthStaleAfter {
		return relaySnapshot{relayObservation: relayObservation{Connection: connUnknown}}
	}
	return relaySnapshot{relayObservation: h.observation, Ready: h.observation.ready(), checked: h.checked}
}

func relayHealthHandler(h *relayHealth) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/metrics", relayMetrics(h))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !h.snapshot(time.Now()).Ready {
			http.Error(w, "relay connection or forwards not confirmed", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/status", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(h.snapshot(time.Now()))
	})
	return mux
}

// newRelayHealthServer builds the health and metrics server every provider
// serves on Pod TCP 8091.
func newRelayHealthServer(h *relayHealth) *http.Server {
	return &http.Server{Handler: relayHealthHandler(h), ReadHeaderTimeout: 2 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 10 * time.Second}
}

func startRelayHealth(ctx context.Context, h *relayHealth) (func(), error) {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", relayHealthAddr)
	if err != nil {
		return nil, fmt.Errorf("relay health listener: %w", err)
	}
	server := newRelayHealthServer(h)
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(listener) }()
	return func() { _ = server.Close(); <-done }, nil
}

func relayHealthCheck(cfg Config, credential string) relayCheck {
	if cfg.TunnelType == providerFrp {
		// No environment proxy or redirects: the admin credential is restricted
		// to this process's loopback frpc endpoint.
		client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: healthQueryTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		return func(ctx context.Context) relayObservation {
			return checkFrpHealth(ctx, client, frpHealthURL, cfg, credential)
		}
	}
	if cfg.TunnelType == providerPlayit {
		ports, err := parseBackingPorts(cfg.BackingServicePorts)
		return func(ctx context.Context) relayObservation {
			if err != nil {
				return relayObservation{Connection: connUnknown}
			}
			state, err := queryPlayitState(ctx, playitSocketPath)
			if err != nil {
				return relayObservation{Connection: connUnknown}
			}
			return playitHealthObservation(state, ports)
		}
	}
	return nil // Tailscale's embedded server supplies its own readiness.
}
