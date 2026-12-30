# Relay benchmarks

Dated load measurements of the relay routes. How to run the load driver and how
to read its numbers is in Gameplane's
[relay health guide](https://github.com/GameplanePanel/Gameplane/blob/master/docs/relay-health.md#comparing-direct-and-relayed-udp).

## Isolated FRP capacity qualification

On November 11, 2026, the actual frpc and frps processes forwarded UDP over a
loopback TCP connection on a Core i9-13900K Linux/WSL2 runner (kernel
6.18.54.1). The generator and echo process each had one logical CPU. Both FRP
processes shared a third. This topology measures software forwarding with a
finite relay CPU budget. WAN latency, cross-node CNI and hosted FRP capacity
remain unqualified.

Build the driver in `tunnel` with `go build -o /tmp/relay-load ./cmd/relay-load`.
Build frpc using the pinned Go module in `tunnel/frpc` and take frps from the
upstream FRP 0.71.0 Linux/amd64 archive (SHA-256
`84f27e39f11169f7adcef8e8b70c9329de17747b1f14dad9fb95eef5682ea716`).
On a Linux host with Python 3.11+, `taskset` and three available CPUs:

Run these from a Gameplane checkout with the tunnel submodule initialised (`hack/submodules.sh init`).

```sh
(cd tunnel/frpc && CGO_ENABLED=0 GOWORK=off go build -trimpath -mod=readonly -tags frpc,noweb -o /tmp/frpc github.com/fatedier/frp/cmd/frpc)
python3 tunnel/bench/frp_udp.py --relay-load /tmp/relay-load --frpc /tmp/frpc --frps /tmp/frps --clients 8 32 64 128 --seconds 10
```

Each client sent a 256-byte datagram at 128 Hz. Two series each ran both
route orders. The second series also sampled the FRP dashboard's per-proxy
payload byte counters. Columns give the worst measurement across four trials
per route and rate. CPU is the largest combined frpc + frps CPU-seconds delta
per ten-second trial, including the driver's final one-second receive window.

The [first series](results/frp-loopback-series-1.jsonl) and
[counter-instrumented series](results/frp-loopback-series-2.jsonl)
contain all 32 direct and relayed trial records, the runner kernel and the
SHA-256 digest of each executable.

| Offered packets/s | Route | Minimum sent/s | Loss % | RTT p95/p99 ms | Jitter p95/p99 ms | Relay CPU s |
|---:|---|---:|---:|---:|---:|---:|
| 1,024 | Direct | 1,024 | 0 | 0.14 / 0.19 | 0.07 / 0.13 | 0.00 |
| 1,024 | FRP | 1,021.7 | 0 | 0.61 / 1.13 | 0.32 / 1.20 | 2.71 |
| 4,096 | Direct | 4,050.8 | 0 | 0.13 / 0.18 | 0.10 / 0.17 | 0.00 |
| 4,096 | FRP | 4,093.4 | 0 | 0.96 / 4.79 | 1.24 / 6.14 | 5.70 |
| 8,192 | Direct | 8,045.5 | 0 | 0.18 / 3.00 | 0.21 / 3.62 | 0.01 |
| 8,192 | FRP | 8,189 | 0.22 | 1.06 / 8.98 | 1.41 / 7.88 | 9.16 |
| 16,384 | Direct | 16,384 | 1.32 | 0.13 / 0.28 | 0.13 / 0.30 | 0.01 |
| 16,384 | FRP | 16,364.5 | 0.57 | 32.39 / 98.87 | 7.48 / 14.12 | 10.01 |

For a budget of at least 99% of offered sends, at most 0.1% loss and at most
5 ms each for p99 RTT and jitter, 1,024 offered packets/s passed all four FRP
trials. At 8,192 packets/s one instrumented trial sent 81,920 datagrams. The
server counted 81,738 datagrams' worth of payload in each direction and the
client received 81,738. The direct route left the FRP counters unchanged. One
high-load direct trial also lost packets, so the host contributes variability.
Report the individual trials when repeating this procedure on a deployment.

## Cross-namespace FRP UDP and TCP comparison

On December 18, 2026, `tunnel/bench/frp_netns.py` ran each role in its own
Docker network namespace on one bridge: frps; the echo endpoint with frpc
beside it; and each client. Every packet crossed veth pairs and a Linux
bridge, the same path as between pods on a bridged CNI. Each role had one CPU
on a 4-vCPU Xeon 2.1 GHz Firecracker VM (kernel 6.18.44, cgroup v1, Docker
29.9.3, FRP 0.71.0). Every client sent a 256-byte message at 128 Hz, for
10 seconds per trial. Two series each ran both route orders, so every row is
the worst of four trials. Relay CPU is the combined frpc and frps
CPU-seconds per trial.

```sh
python3 tunnel/bench/frp_netns.py --image <image with /bin/frpc, /bin/frps, /bin/relay-load> --output series.jsonl
```

The [first series](results/frp-netns-series-1.jsonl) and
[second series](results/frp-netns-series-2.jsonl)
hold all 64 trial records.

| Offered packets/s | Protocol | Route | Minimum sent/s | Loss % | RTT p95/p99 ms | Jitter p95/p99 ms | Relay CPU s |
|---:|---|---|---:|---:|---:|---:|---:|
| 1,024 | UDP | Direct | 1,024 | 0 | 0.26 / 0.47 | 0.17 / 0.67 | 0.00 |
| 1,024 | UDP | FRP | 1,024 | 0 | 0.82 / 1.17 | 0.34 / 1.09 | 6.65 |
| 4,096 | UDP | Direct | 4,095.8 | 0 | 0.25 / 0.77 | 0.22 / 1.17 | 0.01 |
| 4,096 | UDP | FRP | 4,096 | 0 | 0.76 / 1.12 | 0.37 / 0.92 | 15.77 |
| 8,192 | UDP | Direct | 8,190.9 | 0 | 0.24 / 0.48 | 0.19 / 0.79 | 0.00 |
| 8,192 | UDP | FRP | 8,192 | 0.01 | 6.21 / 11.74 | 5.97 / 10.47 | 18.44 |
| 16,384 | UDP | Direct | 16,384 | 0 | 0.23 / 0.39 | 0.19 / 0.53 | 0.01 |
| 16,384 | UDP | FRP | 16,384 | 8.60 | 24.29 / 29.14 | 20.41 / 26.36 | 18.59 |
| 1,024 | TCP | Direct | 1,024 | 0 | 0.25 / 0.37 | 0.15 / 0.54 | 0.00 |
| 1,024 | TCP | FRP | 1,024 | 0 | 1.03 / 2.69 | 1.23 / 2.86 | 5.09 |
| 4,096 | TCP | Direct | 4,095.8 | 0 | 0.27 / 0.54 | 0.20 / 0.91 | 0.01 |
| 4,096 | TCP | FRP | 4,096 | 0 | 0.51 / 0.71 | 0.29 / 0.61 | 13.79 |
| 8,192 | TCP | Direct | 8,192 | 0 | 0.26 / 0.42 | 0.20 / 0.58 | 0.00 |
| 8,192 | TCP | FRP | 8,192 | 0 | 0.72 / 1.12 | 0.46 / 1.02 | 17.43 |
| 16,384 | TCP | Direct | 16,370.2 | 0 | 0.26 / 0.40 | 0.21 / 0.51 | 0.01 |
| 16,384 | TCP | FRP | 16,384 | 0 | 18.23 / 24.65 | 15.47 / 23.16 | 18.08 |

Under the same budget as above (at least 99% of offered sends, at most 0.1%
loss, at most 5 ms each for p99 RTT and jitter), FRP passed all four trials
up to 4,096 packets/s for UDP and up to 8,192 packets/s for TCP. Direct
passed at every rate. At the first failing rate frpc and frps together used
about 1.8 of their 2 CPUs. Relay CPU sets the limit, so give the relay more
CPU before adding players to a game near that rate. TCP lost nothing
because every leg is a TCP stream that retransmits: overload shows as delay,
not loss.
UDP over FRP rides the same TCP work connection, so overload first shows as
delay and then as loss.

## Tailscale relay on a private Headscale

On December 20, 2026, `tunnel/bench/tailscale_headscale.py` ran the real
`tunnel` binary in Tailscale mode against a self-hosted Headscale v0.29.8 with
its embedded DERP region (tsnet reads the control server from
`TS_CONTROL_URL`). Each role had its own Docker network namespace and one CPU:
Headscale, the echo endpoint, the relay, and eight tailnet peers running
`tailscaled` with a TUN device. Four peers used the direct WireGuard path. The
other four set `TS_DEBUG_ALWAYS_USE_DERP=true`, and `tailscale ping` confirmed
they went through the DERP server. The relay kept its defaults (128 sessions,
UDP queue 4). Every socket sent a 256-byte message at 128 Hz for 10 seconds.
After each UDP relay trial the script waited 32 seconds, so the relay's
30-second UDP sessions expired before the next trial. The
[result file](results/tailscale-headscale-series-1.jsonl)
holds the routes each peer took, the per-peer results, and the relay CPU,
DERP CPU and relay counter deltas for every trial.

**One peer.** A tailnet address may hold a quarter of the session budget (32
of 128), shared by UDP and TCP. When one peer drove 64 UDP sockets, 50% of its
datagrams were lost; with 128 sockets, 75%. In both cases the
`gameplane_tunnel_flow_rejections_total{protocol="udp"}` delta matched the
missing datagrams exactly (40,960 and 122,880). Refused TCP connections are
closed, so over TCP the client's achieved rate stalls at about 4,100 sends/s
instead of showing loss. A peer that has just used its share for UDP is also
refused TCP until those UDP sessions go idle.

**Four peers.** Here the load is split so that no peer exceeds its share. Each
row is the worse of two trials, one in each of two series that reversed the
route order, and each trial combines the four peers. Relay CPU is CPU-seconds per 11-second trial, with a 1-CPU limit.

| Offered packets/s | Protocol | Route | Loss % | RTT p95/p99 ms | Jitter p95/p99 ms | Relay CPU s |
|---:|---|---|---:|---:|---:|---:|
| 1,024 | UDP | Direct | 0 | 0.34 / 0.66 | 0.25 / 0.96 | 0.02 |
| 1,024 | UDP | Tailscale direct | 0 | 1.06 / 1.69 | 0.49 / 1.52 | 4.04 |
| 1,024 | UDP | Tailscale DERP | 0 | 1.49 / 2.36 | 0.70 / 1.83 | 3.92 |
| 4,096 | UDP | Direct | 0 | 0.26 / 0.53 | 0.22 / 1.03 | 0.02 |
| 4,096 | UDP | Tailscale direct | 0 | 1.13 / 2.21 | 0.85 / 2.44 | 7.51 |
| 4,096 | UDP | Tailscale DERP | 0 | 2.32 / 4.13 | 1.68 / 3.56 | 6.86 |
| 8,192 | UDP | Direct | 0 | 0.28 / 0.59 | 0.25 / 0.93 | 0.03 |
| 8,192 | UDP | Tailscale direct | 0 | 3.15 / 5.73 | 2.50 / 4.83 | 8.73 |
| 8,192 | UDP | Tailscale DERP | 0.65 | 6.70 / 15.50 | 4.49 / 8.13 | 7.61 |
| 16,384 | UDP | Direct | 0 | 0.35 / 0.81 | 0.34 / 1.20 | 0.02 |
| 16,384 | UDP | Tailscale direct | 0.25 | 19.24 / 36.71 | 7.73 / 14.26 | 9.62 |
| 16,384 | UDP | Tailscale DERP | 5.64 | 24.75 / 51.57 | 8.00 / 13.80 | 8.75 |
| 1,024 | TCP | Direct | 0 | 0.36 / 0.67 | 0.25 / 0.89 | 0.02 |
| 1,024 | TCP | Tailscale direct | 0 | 1.30 / 1.87 | 0.71 / 1.52 | 4.71 |
| 1,024 | TCP | Tailscale DERP | 0 | 1.70 / 2.48 | 0.89 / 1.85 | 4.50 |
| 4,096 | TCP | Direct | 0 | 0.27 / 0.43 | 0.21 / 0.49 | 0.02 |
| 4,096 | TCP | Tailscale direct | 0 | 2.67 / 5.01 | 2.10 / 4.24 | 8.43 |
| 4,096 | TCP | Tailscale DERP | 0 | 3.90 / 58.00 | 2.85 / 7.86 | 7.26 |
| 8,192 | TCP | Direct | 0 | 0.31 / 0.56 | 0.27 / 0.87 | 0.03 |
| 8,192 | TCP | Tailscale direct | 0 | 5.62 / 9.76 | 4.22 / 7.45 | 9.61 |
| 8,192 | TCP | Tailscale DERP | 0 | 261.69 / 592.58 | 8.59 / 199.25 | 8.67 |
| 16,384 | TCP | Direct | 0 | 0.37 / 0.57 | 0.32 / 0.60 | 0.02 |
| 16,384 | TCP | Tailscale direct | 0 | 1,039.18 / 1,586.62 | 27.16 / 198.77 | 10.24 |
| 16,384 | TCP | Tailscale DERP | 0.27 | 2,575.28 / 4,232.19 | 23.66 / 205.70 | 10.15 |

Against the budget above, the relay with one CPU passed UDP up to 4,096
packets/s on both routes, and TCP up to 1,024 packets/s. From 8,192 packets/s
the relay used its whole CPU limit. Its UDP queue-drop counter stayed at zero:
overload showed first as delay. On DERP, loss appeared before it did on the
direct path. The DERP server was 1 ms away, so these rows show forwarding
cost, not WAN latency. Up to 14 containers shared the 4-vCPU host (the same VM
as the FRP comparison above), so rows above 4,096 packets/s include host
contention. More relay CPU raises throughput, but it does not change the
per-address share, which is a quarter of the sessions (at least two). The
share is keyed by tailnet source address, so players behind an ordinary NAT
still count separately. When one tailnet address, such as a subnet router
that forwards for many clients, needs more flows, raise
`operator.tailscaleMaxSessions` and lower `operator.tailscaleUDPQueue` so that
sessions × (queue + 1) stays at most 640. With the default queue of 4, at most
128 sessions are accepted.

## Routes not yet measured

All of these results come from one host. Real nodes over a CNI, a WAN path,
the hosted Tailscale coordination and DERP service, and Playit remain open in
[#976](https://github.com/GameplanePanel/Gameplane/issues/976). Repeat these
procedures with the client, relay and endpoint on separate nodes, record the
route actually taken, and add each provider's result here.
