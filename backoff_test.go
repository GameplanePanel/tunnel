package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"testing"
	"time"
)

// -----------------------------------------------------------------------
// exponentialBackoff tests
// -----------------------------------------------------------------------

func TestExponentialBackoff(t *testing.T) {
	b := &exponentialBackoff{}

	// First retry: 1s (base 1).
	d1 := b.next()
	if d1 < 900*time.Millisecond || d1 > 1100*time.Millisecond {
		t.Errorf("first backoff = %v, want ~1s", d1)
	}

	// Second retry: ~2s (base 2).
	d2 := b.next()
	if d2 < 1800*time.Millisecond || d2 > 2200*time.Millisecond {
		t.Errorf("second backoff = %v, want ~2s", d2)
	}

	// Backoff should be increasing.
	if d2 <= d1 {
		t.Errorf("second backoff %v should be > first %v", d2, d1)
	}
}

func TestExponentialBackoffCap(t *testing.T) {
	b := &exponentialBackoff{}

	// Advance to near the cap: 256 = 2^8, next would be 512.
	for i := 0; i < 10; i++ {
		b.next()
	}

	// Check that we're capped at 5 minutes.
	d := b.next()
	if d > 5*time.Minute+200*time.Millisecond {
		t.Errorf("backoff %v exceeds 5-minute cap", d)
	}
}

func TestExponentialBackoffNeverZeroAcrossLifetimeRetries(t *testing.T) {
	// F-172: uncapped, retry 64 overflowed the shift and returned 0s,
	// putting the supervisor into a busy restart loop. Call next() 70
	// times (past that point) and confirm every delay stays in [1s, 5m].
	b := &exponentialBackoff{}
	for i := 1; i <= 70; i++ {
		d := b.next()
		if d < time.Second {
			t.Fatalf("retry %d: backoff = %v, want >= 1s (want never 0)", i, d)
		}
		if d > 5*time.Minute {
			t.Fatalf("retry %d: backoff = %v, want <= 5m", i, d)
		}
	}
	// From retry 64 on (the old overflow point) the delay must have
	// settled at the 5-minute cap, not reset or wrapped.
	if d := b.next(); d != 5*time.Minute {
		t.Fatalf("retry 71: backoff = %v, want exactly 5m (capped)", d)
	}
}

// -----------------------------------------------------------------------
// isUnrecoverable tests
// -----------------------------------------------------------------------

func exitError(t *testing.T, code int) error {
	t.Helper()
	err := exec.CommandContext(t.Context(), "sh", "-c", fmt.Sprintf("exit %d", code)).Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("sh -c exit %d returned %v, want *exec.ExitError", code, err)
	}
	return err
}

func TestIsUnrecoverable(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"permission denied", fmt.Errorf("start relay: %w", fs.ErrPermission), true},
		{"exit 126", exitError(t, 126), true},
		{"exit 127", exitError(t, 127), true},
		{"exit 1", exitError(t, 1), false},
		{"text that only mentions permission denied", errors.New("permission denied"), false},
		{"network error", errors.New("dial: connection refused"), false},
		{"generic", errors.New("something went wrong"), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isUnrecoverable(tt.err)
			if got != tt.want {
				t.Errorf("isUnrecoverable(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}
