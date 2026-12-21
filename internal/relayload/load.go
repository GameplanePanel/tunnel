// Package relayload measures an open-loop UDP or TCP echo workload.
package relayload

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// Profile is offered independently to each endpoint.
type Profile struct {
	// Network is "udp" (the default when empty) or "tcp". Over TCP each
	// client holds one connection and every message is Bytes long, so a
	// reply missing at the end of the drain shows a stalled stream.
	Network string `json:",omitempty"`
	Clients int
	Hz      int
	Bytes   int
	Seconds int
}

// Result reports actual sends and unique replies within the one-second drain.
// Percentiles are milliseconds; empty samples encode as null.
type Result struct {
	Endpoint                                     string
	Profile                                      Profile
	Scheduled, Sent, Received                    int
	LateTicks                                    int
	SentPerSecond, LossPercent                   float64
	RTTP95ms, RTTP99ms, JitterP95ms, JitterP99ms *float64
}

// Profile bounds enforced by validate.
const (
	minClients   = 1
	maxClients   = 512
	minHz        = 1
	maxHz        = 1000
	minBytes     = 16
	maxBytes     = 1400
	minSeconds   = 1
	maxSeconds   = 300
	maxSampleCap = 2_000_000
)

// validate rejects profiles outside the supported bounds, including those that
// would record more than maxSampleCap samples in total.
func (p Profile) validate() error {
	if p.Network != "" && p.Network != "udp" && p.Network != "tcp" {
		return errors.New("network must be udp or tcp")
	}
	if p.Clients < minClients || p.Clients > maxClients || p.Hz < minHz || p.Hz > maxHz || p.Bytes < minBytes || p.Bytes > maxBytes || p.Seconds < minSeconds || p.Seconds > maxSeconds || p.Clients*p.Hz*p.Seconds > maxSampleCap {
		return errors.New("need 1-512 clients, 1-1000 Hz, 16-1400 bytes, 1-300 seconds, at most 2 million samples")
	}
	return nil
}

// clientResult is one client's outcome: packets sent, ticks skipped as late,
// and the per-sequence round-trip times (zero for no reply).
type clientResult struct {
	sent, late int
	rtt        []time.Duration
}

// network returns the profile's transport, defaulting to UDP.
func (p Profile) network() string {
	if p.Network == "" {
		return "udp"
	}
	return p.Network
}

// Measure allocates a connected UDP socket or TCP connection per client,
// spaces sends across each tick and receives concurrently. Missed ticks are counted and skipped
// so a saturated load generator cannot fake the requested rate with bursts.
func Measure(ctx context.Context, endpoint string, p Profile) (Result, error) {
	result := Result{Endpoint: endpoint, Profile: p}
	if err := p.validate(); err != nil {
		return result, err
	}
	network := p.network()
	var target net.Addr
	var err error
	if network == "tcp" {
		target, err = net.ResolveTCPAddr(network, endpoint)
	} else {
		target, err = net.ResolveUDPAddr(network, endpoint)
	}
	if err != nil {
		return result, fmt.Errorf("resolve target: %w", err)
	}
	conns := make([]net.Conn, 0, p.Clients)
	defer func() {
		for _, c := range conns {
			_ = c.Close()
		}
	}()
	dialer := net.Dialer{Timeout: 10 * time.Second}
	for range p.Clients {
		conn, err := dialer.DialContext(ctx, network, target.String())
		if err != nil {
			return result, fmt.Errorf("open client: %w", err)
		}
		if tcp, ok := conn.(*net.TCPConn); ok {
			_ = tcp.SetNoDelay(true)
		}
		conns = append(conns, conn)
	}
	ids := make([]byte, 8*p.Clients)
	if _, err := rand.Read(ids); err != nil {
		return result, fmt.Errorf("generate run ID: %w", err)
	}
	start := time.Now().Add(100 * time.Millisecond)
	clients := make([]clientResult, p.Clients)
	var workers sync.WaitGroup
	for i, conn := range conns {
		workers.Go(func() { clients[i] = drive(ctx, conn, p, start, [8]byte(ids[8*i:8*i+8]), i) })
	}
	workers.Wait()
	if err := ctx.Err(); err != nil {
		return result, err
	}
	result.Scheduled = p.Clients * p.Hz * p.Seconds
	var rtts, jitter []float64
	for _, c := range clients {
		result.Sent += c.sent
		result.LateTicks += c.late
		var prev time.Duration
		for _, rtt := range c.rtt {
			if rtt > 0 {
				rtts = append(rtts, float64(rtt)/float64(time.Millisecond))
				if prev > 0 {
					jitter = append(jitter, math.Abs(float64(rtt-prev))/float64(time.Millisecond))
				}
			}
			prev = rtt
		}
	}
	result.Received = len(rtts)
	if result.Sent == 0 {
		return result, errors.New("no packets sent")
	}
	result.SentPerSecond = float64(result.Sent) / float64(p.Seconds)
	result.LossPercent = 100 * float64(result.Sent-result.Received) / float64(result.Sent)
	result.RTTP95ms, result.RTTP99ms = percentiles(rtts)
	result.JitterP95ms, result.JitterP99ms = percentiles(jitter)
	return result, nil
}

// percentiles returns the nearest-rank 95th and 99th percentiles of samples,
// sorting them in place, or nil, nil when samples is empty.
func percentiles(samples []float64) (*float64, *float64) {
	if len(samples) == 0 {
		return nil, nil
	}
	slices.Sort(samples)
	return &samples[(95*len(samples)+99)/100-1], &samples[(99*len(samples)+99)/100-1]
}

// drive sends one client's paced packets on c (a connected UDP socket or a
// TCP stream of fixed-size messages) from start until the profile is
// exhausted or ctx ends, while a reader goroutine records matching replies.
func drive(ctx context.Context, c net.Conn, p Profile, start time.Time, id [8]byte, client int) clientResult {
	n := p.Hz * p.Seconds
	result := clientResult{rtt: make([]time.Duration, n)}
	period := time.Second / time.Duration(p.Hz)
	offset := time.Duration(client) * period / time.Duration(p.Clients)
	_ = c.SetDeadline(start.Add(time.Duration(p.Seconds)*time.Second + time.Second))
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	sentAt := make([]atomic.Int64, n)
	done := make(chan struct{})
	_, stream := c.(*net.TCPConn)
	go func() {
		defer close(done)
		buf := make([]byte, p.Bytes+1)
		for {
			var size int
			var err error
			if stream {
				// Deadline, close and a broken stream all end the reader:
				// a stream cannot resynchronise after a partial message.
				if size, err = io.ReadFull(c, buf[:p.Bytes]); err != nil {
					return
				}
			} else {
				size, err = c.Read(buf)
			}
			if err != nil {
				var timeout net.Error
				if (errors.As(err, &timeout) && timeout.Timeout()) || ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
					return
				}
				// Connected UDP receives asynchronous ICMP errors. Remaining
				// samples can still succeed if the path recovers.
				continue
			}
			if size != p.Bytes || [8]byte(buf[:8]) != id {
				continue
			}
			seq := binary.BigEndian.Uint32(buf[8:12])
			if int64(seq) >= int64(n) || result.rtt[seq] != 0 {
				continue
			}
			sent := time.Duration(sentAt[seq].Load())
			elapsed := time.Since(start)
			if sent > 0 && sent < elapsed {
				result.rtt[seq] = elapsed - sent
			}
		}
	}()
	packet := make([]byte, p.Bytes)
	copy(packet, id[:])
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for seq := uint32(0); int64(seq) < int64(n); seq++ {
		due := start.Add(offset + time.Duration(seq)*period)
		timer.Reset(time.Until(due))
		select {
		case <-ctx.Done():
			<-done
			return result
		case <-timer.C:
		}
		now := time.Now()
		if now.Sub(due) >= period {
			result.late++
			continue
		}
		binary.BigEndian.PutUint32(packet[8:12], seq)
		sentAt[seq].Store(int64(now.Sub(start)))
		if _, err := c.Write(packet); err == nil {
			result.sent++
		}
	}
	<-done
	return result
}
