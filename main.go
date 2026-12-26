// Command tunnel is a relay client supervisor that runs as a pod and
// configures/starts/supervises frp and playit, or embeds a Tailscale node.
// The binary picks its behavior from the TUNNEL_TYPE env var and handles provider-specific
// config rendering, credential management, and child process supervision.
//
// Configuration and contract (see operator/internal/controller/gameserver_tunnel.go
// on the operator side, which is authoritative):
//
//   - Env: GAMESERVER_NAME, GAMESERVER_NAMESPACE, TUNNEL_TYPE (frp|tailscale|playit);
//     optional TUNNEL_PKI_DIR, the folder of the certificate that the metrics port needs.
//   - frp: FRP_SERVER_ADDR, BACKING_SERVICE_DNS, BACKING_SERVICE_PORT, GAMESERVER_UID; optional FRP_SERVER_PORT,
//     FRP_CA_CERTIFICATE.
//   - tailscale: TAILSCALE_HOSTNAME, BACKING_SERVICE_DNS, BACKING_SERVICE_PORTS;
//     optional TAILSCALE_TAGS, TAILSCALE_MAX_SESSIONS, TAILSCALE_UDP_QUEUE.
//   - playit: PLAYIT_TUNNEL_NAME, BACKING_SERVICE_DNS, BACKING_SERVICE_PORTS. Validated for the
//     operator contract but NOT passed to playitd: playitd has no local config file for port
//     forwards -- those are managed against the account tied to the secret key via the playit.gg
//     dashboard/API, not by this supervisor. BACKING_SERVICE_PORTS also names the ports the
//     address reporter (playit_reporter.go) maps playitd's assigned addresses onto before
//     patching them into the GameServer's status.tunnelEndpoints.
//   - Credentials Secret is mounted read-only at /etc/gameplane/tunnel-auth.
//   - Credential key names: frp uses "token", tailscale uses "authKey", playit uses "secretKey".
package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Version is overridden at build time via -ldflags (see Dockerfile.frp,
// Dockerfile.tailscale and Dockerfile.playit).
var Version = "dev"

const (
	tunnelAuthMountDir = "/etc/gameplane/tunnel-auth"

	// Rendered config file paths, one per provider. These are fixed
	// (rather than a random os.CreateTemp name) for two reasons: (1) each
	// pod running this supervisor hosts exactly one relay process for the
	// lifetime of the container, so there is no concurrent-writer or
	// collision risk a random name would guard against, and (2) they must
	// be compile-time string constants -- not variables -- for buildCommand
	// below to pass gosec's G204 subprocess-argument check structurally
	// (see the doc comment on buildCommand).
	frpConfigPath  = "/tmp/gameplane-tunnel-frpc.toml"
	frpCAPath      = "/tmp/gameplane-tunnel-frp-ca.pem"
	playitAuthPath = "/tmp/gameplane-tunnel-playit-auth"

	// relayWaitDelay is how long a relay child gets to exit after SIGTERM
	// before exec falls back to a hard kill.
	relayWaitDelay = 10 * time.Second
)

// TUNNEL_TYPE values, one per supported provider.
const (
	providerFrp       = "frp"
	providerTailscale = "tailscale"
	providerPlayit    = "playit"
)

// credentialsDir is the directory holding the mounted Secret's credential
// files. It defaults to the real mount point; it is a package-level
// variable, rather than a constant, solely so tests can repoint it at a
// t.TempDir() and exercise readCredentials' real success/error paths
// without depending on the container filesystem. Production code never
// changes it from tunnelAuthMountDir.
var credentialsDir = tunnelAuthMountDir

// allowedCredentialKeys is the closed set of credential file names the
// supervisor will read, keyed by TUNNEL_TYPE.
var allowedCredentialKeys = map[string]string{
	providerFrp:       "token",
	providerTailscale: "authKey",
	providerPlayit:    "secretKey",
}

// main loads the config from the environment and runs the supervisor until a
// signal or a fatal error.
func main() {
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		log.Fatalf("config: %v", err)
	}

	log.Printf("tunnel %s starting for %s/%s (provider=%s)", Version, cfg.GameServerNamespace, cfg.GameServerName, cfg.TunnelType)

	ctx, cancel := context.WithCancel(context.Background())
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		sig := <-sigCh
		log.Printf("received signal %v, shutting down", sig)
		cancel()
	}()

	if err := run(ctx, cfg); err != nil {
		log.Fatalf("tunnel exiting: %v", err)
	}
	cancel()
	signal.Stop(sigCh)
}

// run supervises the relay process until ctx is cancelled or the process
// exits with an unrecoverable error (e.g., bad credentials, missing config).
func run(ctx context.Context, cfg Config) error {
	// Read the provider's credentials from the mounted Secret.
	creds, err := readCredentials(cfg)
	if err != nil {
		return fmt.Errorf("read credentials: %w", err)
	}

	if cfg.TunnelType == providerTailscale {
		return runTailscale(ctx, cfg, creds)
	}

	// Render the provider's config file.
	configFile, err := renderConfig(cfg, creds)
	if err != nil {
		return fmt.Errorf("render config: %w", err)
	}
	defer func() { _ = os.Remove(configFile) }()
	if cfg.FrpCACertificate != "" {
		// frpc reports a refused certificate only as "session shutdown", so
		// say up front that the check is on.
		log.Printf("checking the frp server's certificate for %q; frpc logs \"session shutdown\" when it is refused", cfg.FrpServerAddr)
		defer func() { _ = os.Remove(frpCAPath) }()
	}

	// playit assigns the public address server-side; poll playitd for it
	// and report it into status.tunnelEndpoints for the lifetime of run.
	// frp and tailscale addresses are computed by the operator from spec.
	if cfg.TunnelType == providerPlayit {
		reporterCtx, stopReporter := context.WithCancel(ctx)
		waitReporter := startPlayitReporter(reporterCtx, cfg)
		defer func() {
			stopReporter()
			waitReporter()
		}()
	}

	h := &relayHealth{connectionUnsupported: cfg.TunnelType == providerPlayit}
	if ctx.Err() != nil {
		return nil
	}
	// Only frp and playit reach this point.
	closeHealth, err := startRelayHealth(ctx, h)
	if err != nil {
		return err
	}
	defer startRelayMetrics(ctx, cfg.PKIDir, h)()
	defer closeHealth()
	return superviseRelay(ctx, h, relayHealthCheck(cfg, creds), func(attemptCtx context.Context) error {
		log.Printf("starting %s relay process", cfg.TunnelType)
		return runCommand(attemptCtx, buildCommand(attemptCtx, cfg))
	}, waitRelayRetry)
}

// readCredentials reads the provider's credential from the mounted Secret directory.
func readCredentials(cfg Config) (string, error) {
	keyName, ok := allowedCredentialKeys[cfg.TunnelType]
	if !ok {
		return "", fmt.Errorf("unknown tunnel type: %q", cfg.TunnelType)
	}

	dir := filepath.Clean(credentialsDir)
	path := filepath.Join(dir, keyName)

	// Defense in depth: keyName is drawn from the closed set above, but
	// confirm the resolved path did not escape the mount directory before
	// opening it, so a variable can never be used to read an arbitrary file.
	rel, err := filepath.Rel(dir, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", fmt.Errorf("credential path %q escapes mount directory %q", path, dir)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		// Don't log the file contents; log only the path.
		return "", fmt.Errorf("read credential from %s: %w", path, err)
	}

	return strings.TrimSpace(string(data)), nil
}

// renderConfig generates the provider-specific config file and returns its path.
// The caller is responsible for cleaning it up.
func renderConfig(cfg Config, credential string) (string, error) {
	switch cfg.TunnelType {
	case providerFrp:
		return renderFrpConfig(cfg, credential)
	case providerPlayit:
		return renderPlayitConfig(credential)
	default:
		return "", fmt.Errorf("unknown tunnel type: %q", cfg.TunnelType)
	}
}

// buildCommand constructs the command to run the relay process for
// cfg.TunnelType, or nil for an unrecognized type. loadConfig already
// rejects any TunnelType outside "frp"/"tailscale"/"playit" before run()
// is ever reached in the normal main() contract, so the nil case only
// happens if a caller builds a Config by hand (see TestBuildCommandUnknownType).
//
// frpc's TOML embeds its token, and playitd's --secret-path points to a
// private credential file. buildCommand never needs the raw credential.
// Tailscale uses the embedded node path and does not call this function.
//
// The relay binary path and config-file path are both named constants
// (rather than parameters or computed variables) so every argument to
// exec.CommandContext below is either a literal or resolves to one: that is
// what lets this pass gosec's G204 check structurally instead of via
// suppression. G204 flags any subprocess argument it cannot prove constant;
// a previous revision here took the binary path as a flag-configurable
// parameter (validated post hoc by an allow-list) specifically for
// testability, but gosec's analysis doesn't follow that validation, so it
// kept flagging the variable regardless. Since loadConfig already restricts
// TunnelType to a closed set before run() is ever reached, there is no
// legitimate case where a different binary or config path should be used
// for a given provider, so hardcoding both as consts loses nothing at
// runtime. Tests cover the resulting argument lists directly (see
// TestBuildCommandFrp et al.) rather than by exec'ing anything.
//
// The command is tied to ctx so cancellation stops the child (see
// runCommand, which overrides the default Cancel behavior to signal
// SIGTERM rather than SIGKILL).
func buildCommand(ctx context.Context, cfg Config) *exec.Cmd {
	switch cfg.TunnelType {
	case providerFrp:
		// Confirmed against fatedier/frp's cmd/frpc/sub/root.go: "-c"/"--config"
		// is frpc's real config-file flag.
		return exec.CommandContext(ctx, "/usr/local/bin/frpc", "-c", frpConfigPath)
	case providerPlayit:
		// Confirmed against playit-cloud/playit-agent's packages/playitd/src/bin/playitd.rs
		// and its own Dockerfile/docker/entrypoint.sh, which exec exactly this
		// (playitd --secret ... --platform-docker) as the foreground process in
		// their official container image. playit-cli (historically installed as
		// "playit") is a separate *service manager* around playitd with no flag
		// to run a tunnel in the foreground under this file's exec+Wait
		// supervision model, so playitd -- not playit-cli -- is the binary here.
		//
		// --socket-path moves playitd's IPC control socket from its Linux
		// default (/run/playit/playitd.sock, which this non-root distroless
		// image can't create) to a fixed /tmp path; the address reporter in
		// playit_reporter.go polls it for the assigned public address (F-174).
		return exec.CommandContext(ctx, "/usr/local/bin/playitd",
			"--secret-path", playitAuthPath,
			"--socket-path", playitSocketPath,
			"--platform-docker",
		)
	default:
		return nil
	}
}

// runCommand executes the relay command and waits for it to exit or ctx to cancel.
//
// cmd must have been built with exec.CommandContext against the same ctx
// (see buildCommand). By default that arranges to SIGKILL the child the
// instant ctx is done; that's too abrupt for a relay process, so this
// overrides Cancel to send SIGTERM instead and gives it WaitDelay to exit
// cleanly before exec falls back to a hard kill.
func runCommand(ctx context.Context, cmd *exec.Cmd) error {
	// Inherit stdio so relay logs flow through to the pod's stdout/stderr.
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin

	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return cmd.Process.Signal(syscall.SIGTERM)
	}
	cmd.WaitDelay = relayWaitDelay

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start relay: %w", err)
	}

	err := cmd.Wait()
	if ctx.Err() != nil {
		// Context was cancelled; cmd.Cancel already signalled the child and
		// exec.Cmd waited (up to WaitDelay) for it to exit.
		return ctx.Err()
	}
	return err
}

// writePrivateFile replaces path with a regular file holding data, mode 0600.
// The existing path is removed first (a symlink is removed itself, not
// followed), and the file is then created with O_EXCL. Removing first and
// opening with O_EXCL means a pre-planted file or symlink at the fixed /tmp
// path can neither redirect the write nor keep a wider mode.
func writePrivateFile(path string, data []byte) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove %s: %w", path, err)
	}
	f, err := os.OpenFile(filepath.Clean(path), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", path, err)
	}
	return nil
}
