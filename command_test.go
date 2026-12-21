package main

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// -----------------------------------------------------------------------
// buildCommand tests
// -----------------------------------------------------------------------

func TestBuildCommandFrp(t *testing.T) {
	cfg := Config{TunnelType: "frp"}
	cmd := buildCommand(context.Background(), cfg)
	if cmd == nil {
		t.Fatal("buildCommand() returned nil")
	}
	if cmd.Path != "/usr/local/bin/frpc" {
		t.Errorf("Path = %q, want %q", cmd.Path, "/usr/local/bin/frpc")
	}
	// frpc's real config flag, confirmed against fatedier/frp's
	// cmd/frpc/sub/root.go, is "-c"/"--config".
	wantArgs := []string{"/usr/local/bin/frpc", "-c", frpConfigPath}
	if !equalArgs(cmd.Args, wantArgs) {
		t.Errorf("Args = %v, want %v", cmd.Args, wantArgs)
	}
}

func TestBuildCommandPlayit(t *testing.T) {
	cfg := Config{TunnelType: "playit"}
	cmd := buildCommand(context.Background(), cfg)
	if cmd == nil {
		t.Fatal("buildCommand() returned nil")
	}
	// playitd (not playit-cli) takes --secret-path, --socket-path and
	// --platform-docker, confirmed against playit-cloud/playit-agent's
	// playitd.rs (v1.0.10) and its official Dockerfile/entrypoint.sh.
	// --socket-path points the IPC socket the address reporter polls at a
	// path the non-root image can create (F-174).
	wantArgs := []string{"/usr/local/bin/playitd", "--secret-path", playitAuthPath, "--socket-path", playitSocketPath, "--platform-docker"}
	if !equalArgs(cmd.Args, wantArgs) {
		t.Errorf("Args = %v, want %v", cmd.Args, wantArgs)
	}
}

func TestBuildCommandUnknownType(t *testing.T) {
	cfg := Config{TunnelType: "bogus"}
	cmd := buildCommand(context.Background(), cfg)
	if cmd != nil {
		t.Errorf("buildCommand() for unknown type = %v, want nil", cmd)
	}
}

func equalArgs(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// -----------------------------------------------------------------------
// runCommand tests
//
// These use real, standard Linux utilities (true/false/sleep) rather than
// the provider relay binaries: runCommand itself is provider-agnostic, and
// exercising it directly with well-known, always-present system binaries
// lets these assert real process-exit and cancellation behavior without
// touching any gosec-relevant exec call in main.go (this file is exempt
// from gosec per .golangci.yml, and none of these paths are variable
// binaries the production code would ever pass through).
// -----------------------------------------------------------------------

func TestRunCommandSuccess(t *testing.T) {
	cmd := exec.CommandContext(context.Background(), "true")
	if err := runCommand(context.Background(), cmd); err != nil {
		t.Errorf("runCommand() = %v, want nil", err)
	}
}

func TestRunCommandNonZeroExit(t *testing.T) {
	cmd := exec.CommandContext(context.Background(), "false")
	err := runCommand(context.Background(), cmd)
	if err == nil {
		t.Error("runCommand() = nil, want a non-zero-exit error")
	}
}

func TestRunCommandStartError(t *testing.T) {
	cmd := exec.CommandContext(context.Background(), "/nonexistent/binary/gameplane-tunnel-test")
	err := runCommand(context.Background(), cmd)
	if err == nil || !strings.Contains(err.Error(), "start relay") {
		t.Errorf("runCommand() error = %v, want a start-relay error", err)
	}
}

func TestRunCommandContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, "sleep", "5")

	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()

	start := time.Now()
	err := runCommand(ctx, cmd)
	elapsed := time.Since(start)

	if !errors.Is(err, context.Canceled) {
		t.Errorf("runCommand() error = %v, want context.Canceled", err)
	}
	// cmd.Cancel sends SIGTERM (see runCommand), which "sleep" honors
	// immediately, so this should return well before the 5s sleep would
	// have finished on its own and well before the 10s WaitDelay fallback.
	if elapsed > 4*time.Second {
		t.Errorf("runCommand() took %v after cancellation, want well under the sleep's 5s duration", elapsed)
	}
}
