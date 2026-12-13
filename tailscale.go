package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tsnet"
)

const (
	tailscaleStateDir = "/var/lib/gameplane-tailscale"

	// tailnetUpTimeout bounds one attempt to join the tailnet.
	tailnetUpTimeout = 2 * time.Minute

	// tailnetStatusPoll is how often a serving node's status is re-checked;
	// tailnetStatusTimeout bounds each of those checks.
	tailnetStatusPoll    = 2 * time.Second
	tailnetStatusTimeout = 2 * time.Second
)

// tailnetNode is the slice of tsnet.Server serveTailnetObserved needs, so tests can
// substitute a fake tailnet.
type tailnetNode interface {
	Up(context.Context) (*ipnstate.Status, error)
	Status(context.Context) (*ipnstate.Status, error)
	Listen(string, string) (net.Listener, error)
	ListenPacket(string, string) (net.PacketConn, error)
}

// embeddedTailnet adapts *tsnet.Server to tailnetNode and verifies, after the
// node comes up, that it kept the hostname the operator advertises.
type embeddedTailnet struct{ *tsnet.Server }

// Up joins the tailnet and fails if the node did not get the advertised hostname.
func (s embeddedTailnet) Up(ctx context.Context) (*ipnstate.Status, error) {
	status, err := s.Server.Up(ctx)
	if err != nil {
		return nil, fmt.Errorf("tsnet up: %w", err)
	}
	return checkTailnetHostname(status, s.Hostname)
}

// Status returns the node's current status (without peers) and fails if the
// hostname differs from the advertised one.
func (s embeddedTailnet) Status(ctx context.Context) (*ipnstate.Status, error) {
	client, err := s.LocalClient()
	if err != nil {
		return nil, fmt.Errorf("tsnet local client: %w", err)
	}
	status, err := client.StatusWithoutPeers(ctx)
	if err != nil {
		return nil, fmt.Errorf("tsnet status: %w", err)
	}
	return checkTailnetHostname(status, s.Hostname)
}

// checkTailnetHostname returns status when its first DNS label equals hostname.
// A different name means the tailnet renamed the node (a conflict or no
// MagicDNS), so the address the operator advertises would not reach it.
func checkTailnetHostname(status *ipnstate.Status, hostname string) (*ipnstate.Status, error) {
	if status == nil || status.Self == nil {
		return nil, errors.New("tailnet identity unavailable")
	}
	name, _, _ := strings.Cut(status.Self.DNSName, ".")
	if name != hostname {
		return nil, errors.New("tailnet hostname differs from advertised endpoint; enable MagicDNS and remove conflicting device names")
	}
	return status, nil
}

// tailscaleServer builds the embedded tsnet server for one attempt and returns
// it with the parsed advertise tags. Daemon and login output is discarded.
func tailscaleServer(cfg Config, authKey string) (*tsnet.Server, []string, error) {
	tags, err := parseTailscaleTags(cfg.TailscaleTags)
	if err != nil {
		return nil, nil, fmt.Errorf("tailscale tags: %w", err)
	}
	if cfg.TailscaleHostname == "" || authKey == "" {
		return nil, nil, errors.New("tailscale hostname and authKey are required")
	}
	return &tsnet.Server{
		Hostname:      cfg.TailscaleHostname,
		AuthKey:       authKey,
		AdvertiseTags: tags,
		Dir:           tailscaleStateDir,
		// Neither verbose daemon logs nor interactive login URLs belong in pod
		// logs. Readiness and sanitized retry messages expose failure instead.
		Logf:     func(string, ...any) {},
		UserLogf: func(string, ...any) {},
	}, tags, nil
}

// runTailscale serves the Tailscale forwarders until ctx ends, rejoining the
// tailnet with exponential backoff after every failed or finished attempt. The
// health server stays up across attempts so readiness reflects the outage.
func runTailscale(ctx context.Context, cfg Config, authKey string) error {
	ports, err := tailscaleForwardPlan(cfg)
	if err != nil {
		return err
	}
	var ready atomic.Bool
	healthHistory := &relayHealth{forwarding: &forwardTelemetry{limits: cfg.ForwardLimits}}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", relayHealthAddr)
	if err != nil {
		return fmt.Errorf("tailscale health listener: %w", err)
	}
	health := newRelayHealthServer(healthHistory)
	healthDone := make(chan error, 1)
	go func() { healthDone <- health.Serve(listener) }()
	defer func() { _ = health.Close() }()
	backoff := &exponentialBackoff{}
	for ctx.Err() == nil {
		server, tags, err := tailscaleServer(cfg, authKey)
		if err != nil {
			return err
		}
		err = serveTailnetWithHealth(ctx, embeddedTailnet{server}, tags, ports, &ready, tailnetStatusPoll, healthHistory, backoff)
		ready.Store(false)
		_ = server.Close()
		if ctx.Err() != nil {
			return nil
		}
		// Up errors may embed registration responses. Keep credentials and
		// login URLs out of logs; the operator exposes a pending condition.
		if err != nil {
			log.Print("Tailscale forwarding unavailable; check credentials, requested tagOwners, device approval, unique hostname, MagicDNS and tailnet connectivity")
		}
		if err := waitTailnetRetry(ctx, healthDone, backoff.next()); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
	}
	return nil
}

// waitTailnetRetry sleeps for delay between attempts. It returns early with
// ctx's error on shutdown, or with the health server's error if it stopped.
func waitTailnetRetry(ctx context.Context, healthDone <-chan error, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-healthDone:
		return fmt.Errorf("tailscale health server: %w", err)
	case <-timer.C:
		return nil
	}
}

// serveTailnetWithHealth preserves a known outage while a replacement joins
// and after an attempt exits, until serving forwards provide fresh evidence.
func serveTailnetWithHealth(ctx context.Context, node tailnetNode, tags []string, ports []forwardPort, ready *atomic.Bool, poll time.Duration, history *relayHealth, backoff *exponentialBackoff) error {
	history.markUnavailable()
	defer history.markUnavailable()
	return serveTailnetObserved(ctx, node, tags, ports, ready, poll, history.forwarding, tailnetRetryObserver(history, backoff, time.Now))
}

// tailnetRetryObserver returns the callback that feeds each tailnet health
// sample into history, using now for the timestamp.
func tailnetRetryObserver(history *relayHealth, backoff *exponentialBackoff, now func() time.Time) func(bool) {
	return func(healthy bool) {
		history.observe(now(), tailnetHealthObservation(healthy), backoff)
	}
}

// tailnetHealthObservation maps a tailnet health sample to a relayObservation.
func tailnetHealthObservation(healthy bool) relayObservation {
	if healthy {
		return relayObservation{Connection: connConnected, Forwards: true, Assigned: true}
	}
	// Unlike Playit's cached assignment, tsnet provides an observed failure.
	// Keep it known so an outage raises the unavailable alert.
	return relayObservation{Connection: connUnavailable}
}

// tailnetReady reports whether status shows a running, online node with at
// least one Tailscale IP that carries every requested tag.
func tailnetReady(status *ipnstate.Status, tags []string) bool {
	if status == nil || status.BackendState != "Running" || status.Self == nil || !status.Self.Online || len(status.TailscaleIPs) == 0 {
		return false
	}
	for _, tag := range tags {
		if status.Self.Tags == nil || !slices.Contains(status.Self.Tags.AsSlice(), tag) {
			return false
		}
	}
	return true
}

// serveTailnetObserved joins the tailnet, opens a listener per forwarded port
// and serves until ctx ends or a listener fails. It re-checks the node every
// poll and reports health through ready and observe (nil observe is allowed).
// It returns an error when the node's addresses change, so the caller can
// recreate the listeners.
func serveTailnetObserved(ctx context.Context, node tailnetNode, tags []string, ports []forwardPort, ready *atomic.Bool, poll time.Duration, telemetry *forwardTelemetry, observe func(bool)) error {
	ready.Store(false)
	defer ready.Store(false)
	if observe != nil {
		defer observe(false)
	}
	upCtx, cancel := context.WithTimeout(ctx, tailnetUpTimeout)
	status, err := node.Up(upCtx)
	cancel()
	if err != nil {
		return fmt.Errorf("join tailnet: %w", err)
	}
	if !tailnetReady(status, tags) {
		return errors.New("tailnet is not online with the requested tags")
	}
	ips := append([]netip.Addr(nil), status.TailscaleIPs...)
	if telemetry == nil {
		telemetry = &forwardTelemetry{limits: defaultForwardLimits}
	}
	f := newForwarder(ctx, telemetry)
	defer f.Close()
	for _, port := range ports {
		if port.network == "tcp" {
			listener, err := node.Listen("tcp", ":"+port.port)
			if err != nil {
				return fmt.Errorf("TCP listener %s: %w", port.port, err)
			}
			f.serveTCP(listener, port.target)
		} else {
			// tsnet requires an explicit IP for UDP. Bind both families so
			// MagicDNS choosing IPv6 cannot bypass the advertised datapath.
			for _, ip := range ips {
				listener, err := node.ListenPacket("udp", net.JoinHostPort(ip.String(), port.port))
				if err != nil {
					return fmt.Errorf("UDP listener %s: %w", port.port, err)
				}
				f.serveUDP(listener, port.target)
			}
		}
	}
	ready.Store(true)
	if observe != nil {
		observe(true)
	}
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-f.failed:
			return err
		case <-ticker.C:
			statusCtx, cancel := context.WithTimeout(ctx, tailnetStatusTimeout)
			status, err := node.Status(statusCtx)
			cancel()
			healthy := err == nil && tailnetReady(status, tags)
			ready.Store(healthy)
			if observe != nil {
				observe(healthy)
			}
			if err == nil && status != nil && !slices.Equal(status.TailscaleIPs, ips) {
				return errors.New("tailnet addresses changed; recreating forwarding listeners")
			}
		}
	}
}

// tailscaleTagNameChar reports whether b may appear in a tag name after the
// "tag:" prefix: ASCII letters, digits and '-', per tailcfg.CheckTag.
func tailscaleTagNameChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-'
}

// parseTailscaleTags turns the raw TAILSCALE_TAGS value (a comma-separated
// list that may carry whitespace around each entry and empty entries from
// a leading, trailing or doubled comma) into fully qualified tags. Each
// entry is trimmed, empty entries are dropped, and a bare name gets the
// "tag:" prefix, as `tailscale up` itself does for a name with no colon.
// Duplicate tags are skipped, preserving order of first appearance.
// Every resulting tag must pass the same rule as tailscale's
// tailcfg.CheckTag: "tag:" followed by an ASCII letter, then only ASCII
// letters, digits or '-'. The first tag that fails is returned as an error
// and no tags are returned, so a bad value can never reach tsnet registration.
// It returns (nil, nil) when no
// non-empty entry remains.
func parseTailscaleTags(tagsStr string) ([]string, error) {
	var tags []string
	seen := make(map[string]bool)
	for _, tag := range strings.Split(tagsStr, ",") {
		tag = strings.TrimSpace(tag)
		if tag == "" {
			continue
		}
		if !strings.Contains(tag, ":") {
			tag = "tag:" + tag
		}
		name, ok := strings.CutPrefix(tag, "tag:")
		if !ok || name == "" {
			return nil, fmt.Errorf("invalid tag %q: must be \"tag:\" followed by a name", tag)
		}
		if (name[0] < 'a' || name[0] > 'z') && (name[0] < 'A' || name[0] > 'Z') {
			return nil, fmt.Errorf("invalid tag %q: the name must start with a letter", tag)
		}
		for i := 0; i < len(name); i++ {
			if !tailscaleTagNameChar(name[i]) {
				return nil, fmt.Errorf("invalid tag %q: the name may only contain letters, digits or '-'", tag)
			}
		}
		if seen[tag] {
			continue
		}
		seen[tag] = true
		tags = append(tags, tag)
	}
	return tags, nil
}
