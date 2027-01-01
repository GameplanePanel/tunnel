# tunnel — Specification

> This repository is checked out as the `tunnel/` submodule of [GameplanePanel/Gameplane](https://github.com/GameplanePanel/Gameplane). Paths such as `docs/`, `operator/`, `api/`, `charts/` and `web/` below refer to that repository.

**Status:** pre-v1  
**Module / command:** `github.com/GameplanePanel/gameplane/tunnel`  
**Dependencies:** Go stdlib and `tailscale.com/tsnet` (F-173, #722); pinned versions are in `go.mod`

## Purpose

Relay client supervisor that configures and supervises frp/playit child processes or an embedded Tailscale node. The supervisor runs as a single-replica Deployment per GameServer, reads provider-specific configuration and credentials via environment variables and a mounted Secret, renders provider-specific config files, spawns the relay binary, and supervises it with exponential backoff until context cancellation or an unrecoverable error. The tunnel pod never sleeps — it holds the public relay address across the full GameServer lifecycle so connection attempts can trigger wake-on-connect.

## Responsibilities

1. Parse environment variables to determine the tunnel provider (frp, tailscale, or playit), backing service address, and provider-specific config.
2. Read provider-specific credentials from the mounted Secret at `/etc/gameplane/tunnel-auth` (read-only).
3. Render frp TOML or playit credentials at fixed paths, with secrets excluded from argv.
4. Start and supervise frpc or playitd as child processes.
5. For Tailscale, authenticate an embedded tsnet node, open advertised TCP/UDP listeners, and forward only to the GameServer's backing Service.
6. On transient failure (exit code other than 126/127, not a permission error), apply exponential backoff (2^n seconds, capped at 300 seconds) and restart.
7. On unrecoverable failure (the child exits with code 126/127, or the error is a real permission error such as one from starting the relay binary; message text is never matched), exit immediately.
8. Forward SIGTERM for graceful shutdown, waiting up to 10 seconds before SIGKILL.
9. (Playit only) Poll playitd's IPC control socket for the assigned relay addresses and patch them into the GameServer's `status.tunnelEndpoints`, which the operator validates and merges into `status.endpoints` (see "Playit Address Reporting").
10. Tailscale readiness requires an online tailnet identity with the requested hostname/tags and all forwarding listeners active. Invalid or denied tags remain not ready; there is no untagged fallback.
11. Expose cached provider evidence as bounded Prometheus gauges on `/metrics`, on port 9092 over mTLS (see "Metrics port"), including known/unknown connection, confirmed forwards/assignment and observation timestamp. Scraping never queries the provider; unknown or stale connection evidence has no `connected` value. Tailscale uses the same snapshot for readiness and metrics. See [`docs/monitoring.md`](https://github.com/GameplanePanel/Gameplane/blob/master/docs/monitoring.md).

## Non-goals / boundaries

- Does **not** run the game server itself — that is the operator and game container's job.
- Does **not** create or manage the relay infrastructure — frp/Tailscale/playit accounts and credentials are pre-configured.
- Does **not** authenticate or authorize clients connecting to the relay — relay access control is the provider's responsibility.
- Does **not** validate or filter traffic — the provider handles access control; the Tailscale bridge copies bytes/datagrams to fixed destinations.
- Does **not** modify the game pod or game container — the tunnel runs as a separate Deployment.
- Does **not** report metrics or logs to external systems — logs flow to the pod's stdout/stderr for the cluster to capture.
- Does **not** support runtime configuration changes — config is read once at startup and cannot be updated without redeploying.
- Does **not** implement Tailscale, frp, or playit protocols — uses official frp/playit binaries and the official Tailscale Go library.

## Directory & package layout

```
tunnel/
├── main.go                 # Entry point and run loop; credential reading; config rendering dispatch; relay command building and execution
├── config.go               # Config struct and loadConfig: env parsing and per-provider validation
├── ports.go                # parseValidPort: the one decimal port parser (1-65535)
├── frp.go                  # frp: frpc TOML rendering, BACKING_SERVICE_PORT mapping parser, TOML escaping, UID identity check, frpc admin API health check
├── playit.go               # playit: secret-path file rendering, health observation from playitd state
├── playit_ipc.go           # playit: IPC client for playitd's control socket (hello, get_state, frame decoding)
├── playit_reporter.go      # playit: maps playitd's addresses to backing ports; patches status.tunnelEndpoints; reporter loop
├── supervise.go            # Relay supervision: attempt lifecycle, health monitor, error classification, exponential backoff
├── relay_health.go         # Health state and freshness; /healthz and /readyz handler and server; per-provider health query
├── relay_metrics.go        # /metrics: bounded relay health gauges
├── metrics_server.go       # Metrics port: mTLS for the monitoring certificate
├── refused.go              # Metrics port: check of the caller; log and counter of refused ones
├── forward_metrics.go      # Tailscale forwarding counters and the UDP latency histogram
├── tailscale.go            # Embedded tsnet node lifecycle, tag parsing, health and identity checks
├── tailscale_forward.go    # Bounded TCP/UDP bridge to the fixed Service
├── config_test.go          # loadConfig: env parsing, per-provider validation and Tailscale forward limits
├── render_test.go          # Config rendering per provider, renderConfig dispatch and TOML escaping
├── tailscale_tags_test.go  # Tailscale tag parsing and deduplication
├── credentials_test.go     # Credential reading; private file writes replacing a symlink
├── command_test.go         # Relay command building and execution
├── backoff_test.go         # Exponential backoff and isUnrecoverable error classification
├── run_test.go             # run lifecycle: cancellation, transient failure backoff, setup failures
├── relay_health_test.go    # Health freshness and reset, HTTP endpoints, frp health query, supervised attempt lifecycle
├── frp_ca_test.go          # frp server certificate: CA parsing, rendering and rejection
├── frp_health_test.go      # frp health: empty BACKING_SERVICE_PORT entries ignored, malformed ones unknown
├── relay_metrics_test.go   # /metrics output for unknown, stale and unsupported health
├── metrics_server_test.go  # Metrics port: which certificates get in; health port answers
├── playit_reporter_test.go # Fake playitd IPC server + httptest API server tests for the reporter
├── tailscale_test.go       # Registration configuration and readiness lifecycle
├── tailscale_retry_test.go # Retry escalation and health confirmation across attempts
├── tailscale_forward_test.go # Real TCP/UDP sockets, isolation, limits, metrics and shutdown
├── helpers_test.go         # Table tests for small pure helpers (peer address, tailnet readiness, port parsing, latency buckets, metrics text, retry waits)
├── supervise_test.go       # Unrecoverable-error classification: start permission errors, wrapped exit codes, missing binary, message text ignored
├── cmd/relay-load/         # Benchmark driver: open-loop UDP or TCP load against targets, or a UDP/TCP echo server
│   ├── main.go
│   ├── tcp_echo.go         # TCP echo server for fixed-size messages, run alongside another task
│   ├── main_test.go        # End-to-end measurement against the echo server
│   ├── run_test.go         # run() error paths and serveEcho behaviour
│   └── tcp_echo_test.go    # TCP echo measurement, cancellation and argument errors
├── internal/relayload/     # Load measurement: profile validation, open-loop sender, RTT/jitter percentiles
│   ├── load.go
│   ├── load_test.go
│   ├── cancel_test.go      # Cancellation during a measurement
│   └── tcp_test.go         # Network validation and TCP measurement: echo, unresolvable and refused targets
├── bench/                  # frp_udp.py: loopback UDP comparison; frp_netns.py: UDP+TCP across network namespaces; tailscale_headscale.py: Tailscale relay on a private Headscale (direct and DERP); results/ holds recorded series
├── frpc/                   # Separate module (go.mod, go.sum) that pins frp and newer x/net and x/crypto; Dockerfile.frp builds frpc from it; CI scans the built frpc binary with govulncheck because the shared `govulncheck ./...` run does not cover this nested module
├── system-deps.toml        # System packages the dev container profiles install for this repository
├── README.md, specs.md     # Overview and this contract
├── AGENTS.md, CLAUDE.md    # Contributor and AI assistant rules
├── .github/                # CI and code-health callers of Gameplane's shared workflows, Dependabot
├── .gitignore              # Ignored local files
├── Dockerfile.frp          # Image build for frp provider (sets Version via -ldflags)
├── Dockerfile.playit       # Image build for playit provider (one image per provider)
├── Dockerfile.tailscale    # Image build for tailscale provider
├── go.mod                  # Pinned tsnet dependency; go.sum records the transitive graph
└── .testcoverage.yml       # 70% coverage gate
```

## External Interface / Contracts

### Environment Variables

| Variable | Type | Required | Description |
|---|---|---|---|
| `GAMESERVER_NAME` | string | yes | Name of the GameServer resource (used in logs) |
| `GAMESERVER_NAMESPACE` | string | yes | Kubernetes namespace of the GameServer |
| `GAMESERVER_UID` | string | if frp | Immutable GameServer UID, used as frpc `user`; nonempty, up to 128 letters/digits/hyphens. No namespace/name fallback. |
| `TUNNEL_TYPE` | enum (frp\|tailscale\|playit) | yes | Relay provider to use |
| `BACKING_SERVICE_DNS` | string | yes | DNS name of the game pod Service, format `<gs-name>.<namespace>.svc` |
| `TUNNEL_PKI_DIR` | path | no | Folder with this tunnel's own certificate and the authority of the install (`tls.crt`, `tls.key`, `ca.crt`). Without it there is no metrics port |
| `FRP_SERVER_ADDR` | string | if frp | Hostname or IP of the frp server |
| `FRP_SERVER_PORT` | int | no (default 7000) | frp server port; validated 1–65535 |
| `FRP_CA_CERTIFICATE` | string (PEM) | no | One or more CA certificates. When set, frpc accepts the frp server only with a certificate signed by one of them that names `FRP_SERVER_ADDR`. When unset, the connection is encrypted but the server is not checked. A value with no valid certificate, or with any other PEM block, is fatal. |
| `BACKING_SERVICE_PORT` | string | if frp | Port mappings for frp, format `name:localPort:remotePort:protocol,...` (e.g., `game:34197:30000:udp`); localPort and protocol come from the GameTemplate port, remotePort from `spec.networking.tunnel.frp.remotePorts` (F-052) |
| `TAILSCALE_HOSTNAME` | string | if tailscale | MagicDNS hostname in the tailnet; fatal if unset for tailscale provider |
| `TAILSCALE_TAGS` | string | no | Comma-separated requested tags. Whitespace/empty entries are removed, bare names receive `tag:`, duplicates are removed. Invalid tags fail startup. Requested tags must be granted by tailnet `tagOwners`; refusal does not fall back to an untagged identity. |
| `TAILSCALE_MAX_SESSIONS` | int | no (default 128) | Tailscale forwarding session budget shared by all ports and protocols; 1–256. `sessions × (1 + TAILSCALE_UDP_QUEUE)` must not exceed 640, or startup fails. |
| `TAILSCALE_UDP_QUEUE` | int | no (default 4) | Queued UDP datagrams per Tailscale UDP session; 1–16. Subject to the same 640 limit as `TAILSCALE_MAX_SESSIONS`. |
| `BACKING_SERVICE_PORTS` | string | if tailscale or playit | Tailscale: `name:port:protocol,...`, only `tcp` and `udp`, at most 32 unique protocol/port pairs. Playit retains `name:port,...`. Upgrade operator and tunnel images together; ambiguous legacy Tailscale mappings fail closed. |
| `PLAYIT_TUNNEL_NAME` | string | if playit | Required for the playit provider (fatal if unset); validated only, never passed to playitd |

**Validation**: At startup, `loadConfig` enforces mutual requirement rules: frp mandates `FRP_SERVER_ADDR` and `BACKING_SERVICE_PORT`; tailscale mandates `TAILSCALE_HOSTNAME` and `BACKING_SERVICE_PORTS`; playit mandates `PLAYIT_TUNNEL_NAME` and `BACKING_SERVICE_PORTS`. Invalid `FRP_SERVER_PORT` values (non-numeric, out of range 1–65535) and `FRP_CA_CERTIFICATE` values are fatal. Unknown `TUNNEL_TYPE` values are fatal.

### Credentials & Secrets

The operator mounts a read-only Secret volume at `/etc/gameplane/tunnel-auth` containing provider-specific credential keys:

| Provider | Key Name | Example Usage | Notes |
|---|---|---|---|
| frp | `token` | Auth token for the frpc client | Read by `readCredentials` and embedded in rendered `/tmp/gameplane-tunnel-frpc.toml` |
| tailscale | `authKey` | Reusable auth key for registration | Read into tsnet.Server.AuthKey in memory; identity state is stored in the Pod volume |
| playit | `secretKey` | API secret key for playitd authentication | Read and written to `/tmp/gameplane-tunnel-playit-auth` for playitd's `--secret-path` flag |

Whitespace (leading/trailing newlines, spaces) is trimmed from credential values before use. Missing credentials are fatal errors and prevent relay startup.

### Rendered Config Paths

| Provider | Path | Format | Ownership |
|---|---|---|---|
| frp | `/tmp/gameplane-tunnel-frpc.toml` | TOML | Rendered by `renderFrpConfig`; read by frpc process |
| frp | `/tmp/gameplane-tunnel-frp-ca.pem` | PEM | Only with `FRP_CA_CERTIFICATE`; written by `renderFrpConfig`; read by frpc through `transport.tls.trustedCaFile` |
| playit | `/tmp/gameplane-tunnel-playit-auth` | Raw text (secret key) | Rendered by `renderPlayitConfig`; read by playitd via `--secret-path` flag |

frp ports are validated as integers in 1–65535 before rendering; anything else is rejected and never written into the TOML. frp TOML strings (including `localIP`) are escaped, and control characters become `\uXXXX`. frp/playit config and secret files are recreated on each render: any existing path (including a symlink) is removed, then the file is created with `O_EXCL` at mode 0600, so a planted file cannot redirect the write or keep a wider mode. frp/playit rendered files use mode 0600 and are removed when `run` returns. Tailscale uses the state volume described below; no daemon config or CLI auth file is produced.

### Relay Binaries and Command-Line Arguments

| Provider | Binary | Arguments |
|---|---|---|
| frp | `/usr/local/bin/frpc` | `-c /tmp/gameplane-tunnel-frpc.toml` (config file flag) |
| playit | `/usr/local/bin/playitd` | `--secret-path /tmp/gameplane-tunnel-playit-auth`, `--socket-path /tmp/gameplane-tunnel-playitd.sock`, `--platform-docker` |

All binary paths are fixed constants, not configurable. Secrets are never passed via command-line arguments (gosec G204 compliance).

### Playit Address Reporting (F-174)

playit.gg assigns a tunnel's public address server-side, so the supervisor learns it at runtime (`playit_reporter.go`, with the IPC client in `playit_ipc.go`) and reports it back:

1. `playitd` is started with `--socket-path /tmp/gameplane-tunnel-playitd.sock`. Its Linux default, `/run/playit/playitd.sock`, can't be created by the non-root distroless image. `playitd` chmods the socket to `0660` under its own uid (65532), which the supervisor shares.
2. A goroutine started by `run` polls that socket with playitd's IPC protocol (playit-agent v1.0.10, `packages/playit-ipc`). The protocol is newline-delimited JSON over a Unix stream socket. The server sends `{"message_kind":"hello","data":{"protocol":{"ipc_version":2,...}}}`. The client then sends `{"ipc_version":2,"request_id":1,"request":{"type":"get_state"}}`. The reply is `{"message_kind":"response","data":{...,"response":{"type":"state","data":{"state":"running","data":{"tunnels":[{"display_address","destination","is_disabled",...}]}}}}}`. Any IPC version other than 2 is treated as an error.
3. `TunnelState` carries no tunnel name, so each enabled tunnel is mapped to a `BACKING_SERVICE_PORTS` name by matching the port in its `destination` (the local origin, `ip:port`). With exactly one advertised port and one enabled tunnel, the two are paired even if the ports differ. A `display_address` without a port (an SRV-style playit hostname) is reported with the backing port number. HTTPS tunnels and unmatched tunnels are skipped. The list is capped at 32 entries (the CRD's `MaxItems`).
4. When the mapped set differs from the last one reported, it's merge-patched into `status.tunnelEndpoints` on `PATCH https://kubernetes.default.svc/apis/gameplane.local/v1alpha1/namespaces/<ns>/gameservers/<name>/status`. The request uses the pod's projected ServiceAccount token and CA from `/var/run/secrets/kubernetes.io/serviceaccount`. The first report after startup is always sent, and an empty set is sent as `null` so stale addresses from a previous pod are cleared. The operator validates those entries (`validatePlayitEndpoints`) and merges them into `status.endpoints`, the same place frp/tailscale endpoints land.
5. Timing: while the socket is down, playitd isn't `running` yet, or a patch fails, the reporter backs off from 1s, doubling up to 30s. Once a set has been reported, it re-polls every 30s so address changes are picked up. It stops when `run`'s context ends. If the ServiceAccount CA can't be read (not in a cluster) or `BACKING_SERVICE_PORTS` doesn't parse, the reporter logs and is skipped. The relay still runs.

### Embedded Tailscale forwarding (F-173 / #722)

The maintainer chose embedded `tailscale.com/tsnet` for TCP and UDP; the decision is recorded in [OPEN-DECISIONS.md](https://github.com/GameplanePanel/Gameplane/blob/master/specs/done_018-v0-3-release-readiness/OPEN-DECISIONS.md#od-031-tailscale-game-forwarding-f-173--resolved-2026-10-21). No tailscaled executable, CLI, subnet router, exit node, Serve or Funnel configuration is used.

- `tailscaleForwardPlan` accepts only the exact `<gameserver>.<namespace>.svc` host and explicitly advertised protocol/port pairs. Inbound bytes never select a backend address. TCP listens on both tailnet families; UDP binds each assigned tailnet IP because tsnet requires an explicit address.
- The ordinary Go network dialer resolves the Service for each new TCP connection or UDP session. Existing streams/sessions can fail during Service/backend replacement; reconnecting clients resolve the current Service. UDP sessions expire after 30 seconds without traffic in either direction; server-only updates keep an established session alive.
- A shared budget covers every port, protocol and address family. The default is 128 sessions and four queued UDP datagrams per peer (65,507 bytes each) plus one response buffer per UDP session. The operator supplies `TAILSCALE_MAX_SESSIONS` and `TAILSCALE_UDP_QUEUE`. One tailnet source address may hold at most a quarter of the session budget (at least two; 32 of the default 128) across all ports and protocols, so a single peer cannot lock other players out. Full budgets, per-peer shares or queues drop incoming UDP and excess TCP connections close. Dials and UDP writes time out after five seconds. TCP sockets have five-minute activity timeouts. Shutdown closes listeners and sockets, cancels pending dials, then joins workers. See [relay capacity and measurements](https://github.com/GameplanePanel/Gameplane/blob/master/docs/relay-health.md#forwarding-capacity) for configuration bounds, counters and workload methodology.
- `tsnet.Server` receives the existing hostname, normalized requested tags and mounted auth key. There is no untagged fallback. The fixed state directory `/var/lib/gameplane-tailscale` uses a per-Pod EmptyDir owned through fsGroup 65532. Container restarts reuse identity. Pod replacement loses state and needs a reusable valid auth key; the Deployment uses Recreate. This is not durable identity across Pod replacement. Remove stale devices in the tailnet admin console to free the hostname. A suffixed/conflicting MagicDNS name cannot report the originally advertised name as ready.
- The operator validates tag syntax before creating the Deployment. Invalid tags remove a prior Deployment and report `TunnelReady=False/InvalidTailscaleTags` with correction guidance; fixing the tags resumes reconciliation. Authentication or tag-authorization failures still fail closed inside tsnet, with no registration attempt that omits requested tags.
- `Up` has a two-minute attempt deadline; failed attempts use the existing capped retry delay. After binding every listener, the binary polls local tailnet status every two seconds with a two-second deadline. Loss of online status, tags or hostname clears readiness. Address changes recreate listeners. Failed listeners close all forwarding sockets and retry. Credentials and interactive login URLs are excluded from logs.
- Tailscale retry escalation resets to one second only after one uninterrupted minute of confirmed online identity and bound listeners. An unhealthy observation, a new session, or a gap of ten seconds or more between observations starts a new healthy interval. Brief ready states do not reset escalation. The deterministic no-jitter schedule and 300-second cap remain unchanged; cancellation does not retry.
- HTTP `:8091/readyz` returns 200 only while that state is ready, otherwise 503. `/healthz` remains independent of tailnet availability. The operator probes every five seconds and requires a current observed Deployment generation with an updated ready replica. Legacy deployments without the forwarding probe cannot report `TunnelReady=True`. Tailscale endpoints are published only while ready.
- Readiness establishes local forwarding capacity and tailnet authentication. It does not prove a particular player's grant or game application health, and it deliberately remains ready while the game sleeps so traffic can reach the sentinel. Tailnet grants/ACLs still determine which peers may connect. Missing tags, denied registration, device approval and hostname conflicts require administrator repair.
- Upgrading from the former daemon implementation re-registers the Pod. Replace the auth key first if it was single-use. Coordinate operator and tunnel image upgrades; the new protocol-bearing port contract rejects old ambiguous entries.

The disposable integration procedure in [tailscale-forwarding-integration.md](https://github.com/GameplanePanel/Gameplane/blob/master/docs/tailscale-forwarding-integration.md) covers actual tailnet TCP/UDP, denied grants, backend replacement and registration/restart outcomes. Unit transports use real local sockets; they do not establish live tailnet coverage.

## Key Invariants

1. **Tunnel pod never sleeps.** The tunnel Deployment persists for the full GameServer lifecycle, even when the server idles or suspends. The pod must remain running to hold the relay address so a connection attempt can trigger wake-on-connect.

2. **Credentials are never passed via command-line.** frp embeds credentials in a private config file, playitd reads a secret file via `--secret-path`, and tsnet receives its key in memory. This guards against argv scraping and satisfies gosec's G204 (subprocess argument constant verification).

3. **Exponential backoff is capped, with no jitter.** On transient failure, retry delays follow 2^n seconds (1s, 2s, 4s, ..., 256s) capped at 300 seconds (5 minutes). No jitter is added because each pod runs a single replica against its own relay connection; jitter spreads out a thundering herd, not a singleton.

4. **Exit codes 126/127 and permission errors are unrecoverable.** Exit code 126 (permission denied) and 127 (command not found) indicate misconfiguration, missing binaries, or permission issues. The check reads the child's real exit code (`*exec.ExitError`) and the error chain (`errors.Is(err, fs.ErrPermission)`, e.g. from starting the relay binary), never the message text: an error that merely says "permission denied" or "exit status 126" is retried. A binary that does not exist (ENOENT) is also retried. All other exit codes trigger backoff retry.

5. **SIGTERM is forwarded for graceful shutdown.** When the pod is terminated, SIGTERM is sent to the relay child process. The relay has 10 seconds (cmd.WaitDelay) to shut down cleanly before SIGKILL is sent. Relay logs (stdout/stderr) flow through the pod's container logs.

6. **Config file paths are compile-time constants.** To pass gosec's subprocess-argument verification, all config file paths are defined as package-level constants, not variables. This ensures `buildCommand` can pass `exec.CommandContext` with only literal or constant-resolved arguments.

7. **Operator image selection per provider.** The operator injects provider-specific tunnel images via flags (`--tunnel-frp-image`, `--tunnel-tailscale-image`, `--tunnel-playit-image`), each with a `dev` default. Each pod runs exactly one provider's binary, selected by `TUNNEL_TYPE`.

## Known Limits

Tailscale identity survives container restarts but not Pod replacement; a reusable auth key and free MagicDNS hostname are required for re-registration. Live tailnet integration needs an explicitly provisioned disposable tailnet and is separate from ordinary unit CI. The prior registration-only F-173 gap is replaced by the embedded TCP/UDP bridge above.

## CRD Integration

The tunnel configuration is anchored in the `GameServer` CRD at `spec.networking.tunnel`:

| Field | Type | Applies To | Notes |
|---|---|---|---|
| `enabled` | bool | All providers | Must be true to create a tunnel Deployment |
| `provider` | enum (frp\|tailscale\|playit) | All providers | Selects tunnel binary and config rendering strategy |
| `credentialsSecretRef` | SecretNameRef (optional) | All providers | Required if enabled=true (enforced by kubebuilder validation) |
| `frp` | FrpTunnelSpec (optional) | frp only | `serverAddr` (required), `serverPort` (optional, default 7000), `caCertificate` (optional PEM, passed as `FRP_CA_CERTIFICATE`), `remotePorts[]` (required, min 1 item) |
| `tailscale` | TailscaleTunnelSpec (optional) | tailscale only | `hostname` (optional, defaults to GameServer name), `tags[]` (optional, max 8) |
| `playit` | PlayitTunnelSpec (optional) | playit only | `tunnelName` (optional, defaults to GameServer name) |

The operator's `reconcileTunnel` reconciler materializes these fields into the tunnel Deployment's environment variables and Secret mount.

## Operator Integration

**Image Flags** (set at operator startup via `cmd/main.go`):
- `--tunnel-frp-image` (default: `ghcr.io/gameplanepanel/gameplane/tunnel-frp:dev`)
- `--tunnel-tailscale-image` (default: `ghcr.io/gameplanepanel/gameplane/tunnel-tailscale:dev`)
- `--tunnel-playit-image` (default: `ghcr.io/gameplanepanel/gameplane/tunnel-playit:dev`)

**Deployment Structure** (per GameServer):
- Name: `<gameserver-name>-tunnel`
- Replicas: 1 (never zero during sleep); 0 while the operator refuses the credentials Secret (`TunnelReady=False`, reason `TunnelCredentialRefused`), so a tunnel already running with it stops
- Container name: `tunnel`
- Security context: uid 65532 (nonroot), runAsNonRoot=true, allowPrivilegeEscalation=false, ALL capabilities dropped
- Mounts: read-only Secret at `/etc/gameplane/tunnel-auth` (if credentialsSecretRef is set; the operator refuses to mount a Secret with no `ownerReference` to the GameServer, or one that has another purpose (a reserved service credential, the backup repository Secret, a template credential or a Secret used in `spec.env`) — see operator/specs.md's TunnelReady condition)

**RBAC** (playit provider only):
- ServiceAccount: `<gameserver-name>-tunnel`
- Role: `<gameserver-name>-tunnel-tunnel` (immutable naming)
- Permissions: `gameplane.local/gameservers/status patch` (narrow to the specific GameServer by resourceNames)

The playit provider alone needs RBAC because it must patch the GameServer's status subresource to report discovered addresses. frp and tailscale use static/pre-configured addresses and do not need this grant.

**NetworkPolicy** (all providers):
- A per-server egress policy (`<gameserver-name>-tunnel-egress`) admits outbound traffic from the tunnel pod to:
  - DNS (UDP/TCP port 53, all destinations)
  - Relay provider ports on public addresses only (frp: TCP `serverPort`, default 7000; tailscale: TCP 443 + UDP 41641; playit: all ports and protocols). Private and link-local ranges stay closed (chart value `networkPolicies.tunnelEgress.exceptCIDRs`), except `allowCIDRs` and an frp `serverAddr` written as an IP (never loopback, link-local, unspecified or multicast)
  - This server's game and waker pods on the advertised ports (inbound relay traffic forwarded to the game)
- With the operator's `--restrict-tunnel-egress`, the policy admits only the last rule, and `<gameserver-name>-tunnel-ingress` admits the tunnel pod to those pods. Administrators then supply the DNS and provider egress policies.

Without this policy, the default-deny egress rule in the games namespace would silently drop relay connections.

## Supervision and Failure Handling

### Backoff Strategy

```
retry 1: 1 second   (2^0)
retry 2: 2 seconds  (2^1)
retry 3: 4 seconds  (2^2)
retry 4: 8 seconds  (2^3)
...
retry N: min(2^(N-1), 300) seconds
```

Capping at 300 seconds (5 minutes) prevents arbitrarily long waits. No jitter or randomization (unnecessary for a singleton pod).

### Exit Code Classification

- **Unrecoverable (fatal):** The child exits with code 126 or 127, or the error chain holds a permission error (`fs.ErrPermission`). Message text is not inspected. Pod logs the error and exits immediately.
- **Transient (retry):** All other exit codes and errors. Pod computes backoff delay, sleeps, and spawns the relay binary again.
- **Graceful shutdown:** Context cancelled (e.g., pod termination). Pod sends SIGTERM to child, waits 10 seconds, then SIGKILL if needed. No retry.

### Graceful Shutdown (SIGTERM → 10s grace → SIGKILL)

When the pod receives SIGTERM (e.g., during cluster shutdown or pod deletion):
1. The signal handler cancels the context.
2. The main loop observes `ctx.Done()` and stops spawning new relay processes.
3. The currently-running relay process receives SIGTERM (via cmd.Cancel, which calls `cmd.Process.Signal(syscall.SIGTERM)`).
4. The relay process has 10 seconds (cmd.WaitDelay) to shut down.
5. If the relay doesn't exit within 10 seconds, exec.Cmd automatically sends SIGKILL.
6. The pod exits cleanly once the child is dead.

## Dependencies

**Internal:** None  
**External:** `tailscale.com/tsnet` and Go stdlib; `go.mod` pins the tsnet version and `go.sum` its transitive graph. The playit status patch uses plain `net/http` against the API server without adding client-go.
**Go version:** the `go` directive in `go.mod` (1.27.4), which is the minimum Tailscale requires.

The maintainer explicitly approved ending the stdlib-only policy for tsnet in #722. CI resolves the latest Go 1.27 patch; the tunnel module requires at least the Go version in `go.mod` (1.27.4, the dev container version) and names Go 1.27.5 as its `toolchain`, like audit-syslog-bridge, capture-sidecar and dns. The tunnel image builders (every `golang:` stage of `Dockerfile.frp`, `Dockerfile.tailscale` and `Dockerfile.playit`) are pinned to Go 1.27.5, the first patch release with the GO-2026-7051 standard library fix, so shipped binaries are not compiled with an older toolchain; raise the pin together with the next stdlib advisory fix. Track tsnet and security updates through `go.mod`/`go.sum` (Dependabot raises them). frpc and playitd remain external binaries.

## Security Considerations

1. **Secret mounting (read-only):** Credentials are mounted from Kubernetes Secrets into the pod at `/etc/gameplane/tunnel-auth` as a read-only VolumeMount. The credential files are accessed only after a path-containment check via `filepath.Rel` to ensure the resolved path does not escape the mount directory, providing defense-in-depth against directory traversal.

2. **Credentials never on argv:** frp/playit accept secrets via private files; Tailscale receives the mounted key in memory. This ensures secrets don't appear in `/proc/<pid>/cmdline`.

3. **Hardened pod security context:** UID 65532 (nonroot), runAsNonRoot=true, allowPrivilegeEscalation=false, all capabilities dropped. No privileged escalation or host access.

4. **Narrow RBAC for playit:** Only playit needs a Kubernetes grant (patch gameservers/status), and the Role is scoped to the single GameServer by resourceNames. frp and tailscale run without RBAC grants.

5. **Network egress policy:** The tunnel pod's outbound traffic is controlled by a per-server NetworkPolicy. Without it, the games namespace's default-deny-egress would block relay connections.

6. **Image provider isolation:** Provider images remain separate. The shared Go executable now links tsnet; all three tunnel images must be rebuilt for a dependency security update.

7. **No credential validation at tunnel pod level:** The tunnel supervisor does not validate frp tokens, Tailscale auth keys, or playit secret keys. Validation happens at the provider's server. Invalid credentials manifest as authentication failures on the provider side.

## Testing & Coverage

**Test structure:**

- **Config loading:** `TestLoadConfigFrp`, `TestLoadConfigTailscale`, `TestLoadConfigPlayit` verify environment variable parsing and provider-specific validation (required fields per provider, default values).
- **Config validation errors:** `TestLoadConfigMissingRequired`, `TestLoadConfigFrpMissingAddress`, `TestLoadConfigInvalidFrpPort`, `TestLoadConfigTailscaleMissingHostname`, `TestLoadConfigPlayitMissingTunnelName` verify that missing or invalid required fields are fatal with clear error messages.
- **Credential reading:** `TestReadCredentialsSuccess`, `TestReadCredentialsMissingFile`, `TestReadCredentialsKeyNames`, `TestReadCredentialsUnknownTunnelType` verify credential path isolation (defense-in-depth `filepath.Rel` check) and per-provider key names.
- **Config rendering:** frp and playit tests verify private file formats, escaping, credential delivery and invalid mappings.
- **frp server certificate** (`frp_ca_test.go`): the CA is written and referenced only when set, and bad PEM, a private key or a non-certificate block is rejected at startup.
- **Command building:** frp/playit tests check argv and fixed paths.
- **Tailscale:** local socket regressions cover bidirectional TCP/UDP, peer isolation, shared session limits, idle eviction and shutdown. Lifecycle tests cover hostname/tag configuration, denied registration/tags, dual-stack listener creation, partial bind cleanup, online/offline readiness and hostname collisions. Operator tests verify protocol projection, readiness generation/probe requirements, unsupported protocols and EmptyDir/Recreate deployment wiring.
- **Exponential backoff:** `TestExponentialBackoff`, `TestExponentialBackoffCap`, `TestExponentialBackoffNeverZeroAcrossLifetimeRetries` verify delay calculations, the 300-second cap and that the delay never wraps to zero.
- **Relay health and metrics** (`relay_health_test.go`, `frp_health_test.go`, `relay_metrics_test.go`): `TestRelayHealthExpiresAndResetsOnlyAfterConfirmedInterval` and `TestRelayHealthHTTPSeparatesLivenessAndReadiness` cover freshness, the backoff reset interval and the `/healthz`, `/readyz` split. `TestFrpHealthRequiresEveryRegisteredProxy`, `TestFrpHealthCancelsBlockedProviderQuery`, `TestFrpHealthIgnoresEmptyPortEntries` (empty entries are skipped like the renderer, malformed ones stay unknown) and `TestPlayitCachedRunningCannotConfirmConnection` cover provider evidence. `TestSupervisionBoundsCleanExitRetriesAndCancels` and `TestExitedChildCannotBeMadeReadyByLateStatus` cover the supervised attempt lifecycle. `TestRelayMetrics*` cover unknown, stale, recovered and unsupported-health metrics.
- **Helpers** (`helpers_test.go`): table tests for `peerAddr`, `tailnetReady`, `checkTailnetHostname`, `tailnetHealthObservation`, the latency histogram buckets, the exact `writeMetrics` text, port parsing (`parseValidPort`, `parsePort`, `parsePortNumber`, `destinationPort`), `validFrpIdentity`, `splitFrpMapping` and the retry waits.
- **Benchmark driver** (`internal/relayload/load_test.go`, `cmd/relay-load/`): profile bounds and the sample cap, percentile indexes, `Measure` against an invalid profile, an unresolvable endpoint, a cancelled context and a real loopback echo; the echo server's size window and shutdown; `run`'s error paths; the TCP mode (`tcp_test.go`, `tcp_echo_test.go`): network validation, a loopback TCP echo, unresolvable and refused targets, and the TCP echo server's shutdown and errors; cancellation during a measurement (`cancel_test.go`). Listeners bind only to `127.0.0.1:0`; the invalid-profile and cancelled-context cases target `127.0.0.1:9` and send nothing.
- **Tailnet retry health:** production and retry regressions share `tailnetRetryObserver`. Tests verify failed authentication, denied tags and listener failures never record a ready observation or reset escalation, and only continuous fresh health resets the delay.
- **Tailscale retry recovery:** `TestTailnetRetryHealthRequiresContinuousConfirmation`, `TestTailnetRetryObserverConfirmedSessionClosesListeners`, and `TestTailnetFailedAttemptsCannotResetRetryEscalation` cover sustained health, short sessions, offline interruptions, stale observations, failed registration/listener setup, and cancellation with listener teardown. Observation times are explicit, so the one-minute reset contract does not require a wall-clock minute in CI.
- **Error classification:** `TestIsUnrecoverable` uses real `*exec.ExitError` values (from `sh -c "exit N"`) and `fs.ErrPermission` to verify that exit codes 126/127 and permission errors are unrecoverable, and that exit 1, plain errors whose text only says "permission denied" and other errors trigger retry. `supervise_test.go` adds a real start-permission failure (non-executable file; skipped as root), a twice-wrapped exit 126, a missing binary (retried) and a plain error whose text says "exit status 126" (retried).
- **Supervision lifecycle:** `TestRunContextCancellation`, `TestRunTransientFailureBacksOffThenCancels`, `TestRunRenderConfigFailure`, `TestRunReadCredentialsFailure`, `TestRunPlayitConfigDispatch` verify clean context cancellation, backoff retry, and error path handling.
- **Playit address reporting** (`playit_reporter_test.go`): a fake playitd IPC server on a Unix socket speaks the v1.0.10 wire format. `TestQueryPlayitState*` cover running/starting/error lifecycles, skipped event frames, protocol errors (wrong IPC version, missing hello, service error, mismatched request id, blank frame), a missing socket and a context timeout. `TestParseBackingPorts` and `TestPlayitEndpoints*` cover the port-name mapping, the single-port fallback, portless addresses, dedup and the 32-entry cap. `TestKubeStatusPatcher*` and `TestNewInClusterStatusPatcher` run against an `httptest` TLS server and check the merge-patch path, headers, body and `null` clear. `TestRunPlayitReporter*` check backoff, patching only on change, the initial empty clear, and shutdown on context end.
- **Process execution:** `TestRunCommandSuccess`, `TestRunCommandNonZeroExit`, `TestRunCommandStartError`, `TestRunCommandContextCancellation` verify command spawning, exit code propagation, and graceful SIGTERM shutdown with 10-second grace period.

**Test doubles:**

- **`withCredentialsDir`:** Temporary directory helper that repoints the package-level `credentialsDir` var at `t.TempDir()` for the duration of a test, allowing credential reads to be exercised without touching the real mount point.
- **`fakeTailnetNode`:** controls registration/status outcomes while opening real local listeners; no provider credentials are needed.
- **Real system binaries in some tests:** `TestRunCommandContextCancellation` uses the real `sleep` command (no relay binary needed) to verify that context cancellation triggers SIGTERM forwarding, allowing the child to exit cleanly within the 10-second grace period.

**Coverage gate:** 70% per `.testcoverage.yml`. Uncovered paths include error cases in relay binary spawning (operator-level validation and pod constraints already catch most configuration issues before the tunnel binary runs) and platform-specific signal handling edge cases.

**Coverage rationale:** The tunnel supervisor's primary responsibility is configuration management and child process supervision. Tests cover all config parsing, credential reading, config rendering, command building, and supervision loop paths. frpc/playitd and the embedded tsnet library are third-party; local socket tests cover Gameplane's bridge. The tunnel pod's job is to correctly invoke them and restart on failure; actual relay functionality is end-to-end tested at the e2e suite level.

## References

- **Architecture:** [`docs/tunnels.md`](https://github.com/GameplanePanel/Gameplane/blob/master/docs/tunnels.md) (tunnel provider setup, wake-on-connect interaction, troubleshooting)
- **CRD & operator integration:** `operator/internal/controller/gameserver_tunnel.go` (deployment creation, env var composition), `operator/internal/controller/tunnel_rbac.go` (RBAC for playit), `operator/api/v1alpha1/gameserver_types.go` (CRD fields)
- **Consumers:** Operator (operator/internal/controller/gameserver_controller.go invokes planTunnel and reconcileTunnel), API (api/internal/handlers may report tunnel endpoints to dashboard)
- **Related specs:** `operator/specs.md` (CRD reconciliation), `api/specs.md` (endpoint reporting)
- **Gameplane [`AGENTS.md`](https://github.com/GameplanePanel/Gameplane/blob/master/AGENTS.md):** "Kubernetes primitives first" (core rule 9) and "Operator authority" (core rule 10)

## Metrics port

`metrics_server.go` serves `/metrics`, and nothing else, on Pod TCP 9092. TLS 1.3
with a client certificate: it must come from the authority in `ca.crt` and name the
part `monitoring` (`spiffe://gameplane.internal/ns/<namespace>/part/monitoring`).
Any other caller is refused in the handshake, logged with the name in its certificate
and nothing else from it, and counted in `gameplane_tls_refused_callers_total{reason}`
(`no_certificate`, `unknown_authority`, `expired`, `role_not_allowed`).
The files are read again for every connection, so a renewed certificate needs no
restart. Metrics never stop a relay: a port that is taken is logged, and an
unreadable certificate fails the scrape only.

## Relay health and identity contract (#721, #723)

`relay_health.go` owns the wrapper health state and its HTTP interface, `supervise.go`
the supervised attempt lifecycle, and `frp.go` / `playit.go` the provider health
observations. `/healthz` and `/readyz` listen on Pod TCP 8091, for `GET` only, and answer
`ok` or `not ok` without a detail: the port has no caller check.
The startup probe checks wrapper liveness; frp's readiness probe requires actual
provider evidence. Playit Pod readiness uses `/healthz`, independently of its
unknown relay connection. No liveness probe restarts a healthy wrapper for a provider
outage. Each attempt owns its monitor, cancels and joins it on exit, then clears
readiness so a late response cannot resurrect the exited child. Queries have a
two-second deadline and two-second cadence. Observations expire after ten
seconds. All health responses use closed-set state; raw provider errors and
credentials are not exposed.

Tailscale reports observed failures as unavailable. While no forwarding attempt
is serving, including retry backoff and replacement registration, the supervisor
retains that known unavailable state without a provider-observation timestamp.
This local lifecycle fact does not expire. Once forwarding is established, fresh
provider observations replace it and retain the ten-second staleness limit.
The served health handler and metrics are checked after a real listener failure,
during a blocked replacement join, and after recovery in the regression source.

frpc's authenticated loopback API `/api/status` on 127.0.0.1:7400 must confirm
every configured proxy is running without error, with the expected protocol.
Empty `BACKING_SERVICE_PORT` entries (trailing, leading or doubled commas, whitespace-only) are ignored by both the config rendering and this health check through the shared `frpMappingEntries`; a malformed entry still yields an unknown observation, as does a value with no entries at all.
The generated `user` is the GameServer UID, preserving advertised proxy names
while making their wire identities unique. Heartbeat interval/timeout are 5/15
seconds and multiplex keepalive is five seconds. frp and Playit Deployments use
Recreate and a single replica to avoid simultaneous owners of an identity.

Playit v1.0.10 IPC has no relay heartbeat: `Running` and addresses are cached API
data that survive refresh errors. Assignment remains reportable, but connection
readiness stays unknown and `/readyz` fails closed. The Kubernetes probe instead
uses `/healthz` so the Pod can become ready. The operator reports
`RelayConnectionUnknown`, or `AwaitingAddress` before assignment. Future positive
readiness needs a provider interface with fresh connection evidence. Never infer
it from process lifetime or repeated reads of a cached address.

Backoff has no jitter and remains capped at 300 seconds. Both nonzero and clean
unexpected exits back off. It resets to one second only after one uninterrupted
minute of confirmed, non-stale readiness. Resource configuration retains #724's
`TunnelResources` interface (nil defaults 25m/64Mi requests, non-nil overrides,
empty object clears). See [relay health and upgrade guidance](https://github.com/GameplanePanel/Gameplane/blob/master/docs/relay-health.md)
for migration and integration coverage. Tests run in CI only.
