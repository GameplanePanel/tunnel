package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os/exec"
	"sync"
	"time"
)

// relayCheck queries the provider once and returns what it observed.
type relayCheck func(context.Context) relayObservation

// Each attempt owns its monitor. Joining it before clearing state prevents a
// final in-flight response from re-marking an exited child ready.
func superviseRelay(ctx context.Context, h *relayHealth, check relayCheck, runChild func(context.Context) error, wait func(context.Context, time.Duration) bool) error {
	backoff := &exponentialBackoff{}
	for ctx.Err() == nil {
		h.clear()
		attemptCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			monitorRelay(attemptCtx, h, check, backoff)
		}()
		err := runChild(attemptCtx)
		cancel()
		h.clear()
		<-done
		select {
		case <-ctx.Done():
			return nil
		default:
		}
		log.Print("relay process exited; readiness cleared")
		if isUnrecoverable(err) {
			return fmt.Errorf("unrecoverable relay error: %w", err)
		}
		// A clean unexpected exit is also a failure. Never busy-loop on it.
		delay := backoff.next()
		log.Printf("restarting relay in %v", delay)
		if !wait(ctx, delay) {
			return nil
		}
	}
	return nil
}

// monitorRelay polls check every healthPollInterval until ctx ends and records
// each result in h. A nil check means the provider supplies its own health.
func monitorRelay(ctx context.Context, h *relayHealth, check relayCheck, backoff *exponentialBackoff) {
	if check == nil {
		return
	}
	for ctx.Err() == nil {
		queryCtx, cancel := context.WithTimeout(ctx, healthQueryTimeout)
		observation := check(queryCtx)
		cancel()
		h.mu.Lock()
		if ctx.Err() == nil {
			h.observeLocked(time.Now(), observation, backoff)
		}
		h.mu.Unlock()
		if !waitRelayRetry(ctx, healthPollInterval) {
			return
		}
	}
}

// waitRelayRetry waits for delay and reports true, or reports false if ctx
// ends first.
func waitRelayRetry(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// Exit codes a shell reports when it cannot run a command: 126 means the file
// is not executable, 127 means it was not found.
const (
	exitCodeNotExecutable = 126
	exitCodeNotFound      = 127
)

// isUnrecoverable reports whether an error is unrecoverable (bad relay binary
// or permissions) rather than transient (network failure, relay unavailable).
// It inspects the error chain, never the message text: the child exiting with
// code 126 or 127 (*exec.ExitError), or a permission error (fs.ErrPermission),
// for example from starting the relay binary. Everything else, including nil,
// is treated as transient and retried.
func isUnrecoverable(err error) bool {
	if err == nil {
		return false
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if code := exitErr.ExitCode(); code == exitCodeNotExecutable || code == exitCodeNotFound {
			return true
		}
	}
	return errors.Is(err, fs.ErrPermission)
}

const (
	// backoffCapSeconds is the longest restart delay (5 minutes).
	backoffCapSeconds = 300

	// backoffMaxRetries is where the retry counter stops growing; see next.
	backoffMaxRetries = 10
)

// exponentialBackoff tracks restart delay with capped exponential backoff.
type exponentialBackoff struct {
	mu      sync.Mutex
	retries int
}

// reset restarts the delay sequence from the shortest delay.
func (b *exponentialBackoff) reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.retries = 0
}

// next returns the next backoff duration and increments the retry counter.
func (b *exponentialBackoff) next() time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()

	// Exponential backoff: 1s, 2s, 4s, 8s, 16s, capped at 5 minutes.
	//
	// No jitter: jitter exists to spread out a thundering herd of many
	// replicas reconnecting to the same endpoint at once. This supervisor
	// runs as a single-replica Deployment per GameServer talking to its own
	// dedicated relay connection, so there's no herd here to spread out,
	// and adding one would only make restart timing less predictable to
	// operators reading logs.
	//
	// retries is capped at 10 before the shift: base already saturates at
	// the 300s cap below by retries==10 (1<<9 = 512 > 300), so counting any
	// higher never changes the returned delay. The cap matters because,
	// uncapped, a relay that stays up long enough to reach 64 lifetime
	// retries hit undefined shift behavior: on a 64-bit int, 1<<63 is
	// math.MinInt64, which is not > 300 so the cap below was skipped, and
	// time.Duration(MinInt64)*time.Second wrapped again to 0 -- sending the
	// supervisor into a busy restart loop from the 64th retry on (F-172).
	if b.retries < backoffMaxRetries {
		b.retries++
	}

	base := min(1<<uint(b.retries-1), backoffCapSeconds)
	return time.Duration(base) * time.Second
}
