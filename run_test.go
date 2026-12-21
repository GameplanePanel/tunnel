package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// -----------------------------------------------------------------------
// run/supervision tests
// -----------------------------------------------------------------------

func TestRunContextCancellation(t *testing.T) {
	tmpdir := t.TempDir()
	withCredentialsDir(t, tmpdir)
	if err := os.WriteFile(filepath.Join(tmpdir, "token"), []byte("test-token"), 0o600); err != nil {
		t.Fatalf("write test credential: %v", err)
	}

	cfg := Config{
		GameServerName:      "test",
		GameServerNamespace: "games",
		TunnelType:          "frp",
		FrpServerAddr:       "localhost",
		FrpServerPort:       7000,
		BackingServiceDNS:   "test.games.svc",
		BackingServicePort:  "game:25565:30000:tcp",
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Cancel immediately

	// With a cancelled context, run should return nil (clean shutdown) even
	// though it never gets far enough to actually exec anything: the loop's
	// first ctx.Done() check fires before buildCommand is ever called.
	cfg.GameServerUID = "fixture-uid"
	err := run(ctx, cfg)
	if err != nil {
		t.Errorf("run with cancelled context = %v, want nil", err)
	}
}

// TestRunTransientFailureBacksOffThenCancels drives run() past its initial
// setup and into the supervision loop for real: buildCommand's relay binary
// (/usr/local/bin/frpc) does not exist on the machine running this test (no
// relay binaries are installed outside the shipped container image), so
// runCommand's cmd.Start() deterministically fails with "no such file or
// directory" -- a real, safe, side-effect-free exec attempt, not a mock.
// That's treated as a transient failure (isUnrecoverable matches only child
// exit codes 126/127 and fs.ErrPermission, and this is neither), so run()
// computes a backoff delay (1s) and sleeps; the short context timeout here
// fires well before that delay elapses, exercising waitRelayRetry's
// ctx.Done() case.
func TestRunTransientFailureBacksOffThenCancels(t *testing.T) {
	tmpdir := t.TempDir()
	withCredentialsDir(t, tmpdir)
	if err := os.WriteFile(filepath.Join(tmpdir, "token"), []byte("test-token"), 0o600); err != nil {
		t.Fatalf("write test credential: %v", err)
	}

	cfg := Config{
		GameServerName:      "test",
		GameServerNamespace: "games",
		TunnelType:          "frp",
		FrpServerAddr:       "localhost",
		FrpServerPort:       7000,
		BackingServiceDNS:   "test.games.svc",
		BackingServicePort:  "game:25565:30000:tcp",
	}

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	cfg.GameServerUID = "fixture-uid"
	err := run(ctx, cfg)
	if err != nil {
		t.Errorf("run() = %v, want nil (clean shutdown once the context times out)", err)
	}
}

func TestRunRenderConfigFailure(t *testing.T) {
	tmpdir := t.TempDir()
	withCredentialsDir(t, tmpdir)
	if err := os.WriteFile(filepath.Join(tmpdir, "token"), []byte("test-token"), 0o600); err != nil {
		t.Fatalf("write test credential: %v", err)
	}

	cfg := Config{
		GameServerName:      "test",
		GameServerNamespace: "games",
		TunnelType:          "frp",
		FrpServerAddr:       "localhost",
		FrpServerPort:       7000,
		BackingServiceDNS:   "test.games.svc",
		// Not a "name:port" pair, so renderFrpConfig fails before run() ever
		// reaches the supervision loop.
		BackingServicePort: "not-a-valid-mapping",
	}

	cfg.GameServerUID = "fixture-uid"
	err := run(context.Background(), cfg)
	if err == nil || !strings.Contains(err.Error(), "render config") {
		t.Errorf("run() error = %v, want a render-config error", err)
	}
}

func TestRunReadCredentialsFailure(t *testing.T) {
	withCredentialsDir(t, t.TempDir()) // empty dir; no credential file present

	cfg := Config{
		GameServerName:      "test",
		GameServerNamespace: "games",
		TunnelType:          "tailscale",
		TailscaleHostname:   "my-game",
		BackingServiceDNS:   "test.games.svc",
		BackingServicePorts: "game:25565",
	}

	cfg.GameServerUID = "fixture-uid"
	err := run(context.Background(), cfg)
	if err == nil || !strings.Contains(err.Error(), "read credentials") {
		t.Errorf("run() error = %v, want a read-credentials error", err)
	}
}

func TestRunPlayitConfigDispatch(t *testing.T) {
	tmpdir := t.TempDir()
	withCredentialsDir(t, tmpdir)
	if err := os.WriteFile(filepath.Join(tmpdir, "secretKey"), []byte("test-secret"), 0o600); err != nil {
		t.Fatalf("write test credential: %v", err)
	}

	cfg := Config{
		GameServerName:      "test",
		GameServerNamespace: "games",
		TunnelType:          "playit",
		PlayitTunnelName:    "my-tunnel",
		BackingServiceDNS:   "test.games.svc",
		BackingServicePorts: "game:25565",
	}

	// Cancel up front: run() should still walk readCredentials -> renderConfig
	// for the playit branch before observing the cancellation, and return
	// cleanly.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	cfg.GameServerUID = "fixture-uid"
	err := run(ctx, cfg)
	if err != nil {
		t.Errorf("run() for playit with cancelled context = %v, want nil", err)
	}
}
