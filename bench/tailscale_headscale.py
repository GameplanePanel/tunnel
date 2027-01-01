#!/usr/bin/env python3
"""Compare direct UDP/TCP echo with the embedded Tailscale relay on a private Headscale.

Every role runs in its own Docker container on one bridge network: a Headscale
control server with its embedded DERP region, the echo endpoint (with the
backing Service name as a network alias), the real tunnel binary in Tailscale
mode, and client tailnet peers running tailscaled with a TUN device. Peers
named derp* set TS_DEBUG_ALWAYS_USE_DERP=true, so their traffic is relayed by
the DERP server instead of the direct WireGuard path. Each container gets one
CPU. Needs Docker on a cgroup v1 host, /dev/net/tun, the Headscale image and an
image holding /bin/tunnel, /bin/relay-load, /bin/tailscale, /bin/tailscaled,
an empty /tmp and SSL_CERT_FILE=/etc/ca.pem; the script mounts its own
self-signed Headscale certificate there.

Two experiments run:
  single-peer: one peer drives 8-128 sockets, showing the per-peer share
  (a quarter of TAILSCALE_MAX_SESSIONS) and comparing relay counters with the
  client's own counts.
  multi-peer: four peers split the same load, so no peer exceeds its share.
"""

import argparse
import json
import platform
import shutil
import ssl
import subprocess
import tempfile
import time
import urllib.request
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

HEADSCALE_CONFIG = """server_url: https://headscale:443
listen_addr: 0.0.0.0:443
metrics_listen_addr: 127.0.0.1:9090
grpc_listen_addr: 127.0.0.1:50443
tls_cert_path: /etc/headscale/cert.pem
tls_key_path: /etc/headscale/key.pem
noise:
  private_key_path: /var/lib/headscale/noise_private.key
prefixes:
  v4: 100.64.0.0/10
  allocation: sequential
derp:
  server:
    enabled: true
    region_id: 999
    region_code: bench
    region_name: Bench DERP
    stun_listen_addr: 0.0.0.0:3478
    private_key_path: /var/lib/headscale/derp_server_private.key
    automatically_add_embedded_derp_region: true
  urls: []
  paths: []
  auto_update_enabled: false
database:
  type: sqlite
  sqlite:
    path: /var/lib/headscale/db.sqlite
dns:
  magic_dns: false
  override_local_dns: false
  base_domain: bench.internal
  nameservers:
    global: []
unix_socket: /var/run/headscale/headscale.sock
unix_socket_permission: "0770"
"""
NETWORK = "tsbenchnet"
PEERS = ["peer1", "peer2", "peer3", "peer4", "derp1", "derp2", "derp3", "derp4"]
UDP_IDLE = 32  # the relay's UDP session idle timeout is 30 seconds


def docker(*args):
    return subprocess.run(["docker", *args], check=True, capture_output=True, text=True).stdout.strip()


def ip_of(name):
    return docker("inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", name)


def cpu_seconds(name):
    cid = docker("inspect", "-f", "{{.Id}}", name)
    return int(Path(f"/sys/fs/cgroup/cpuacct/docker/{cid}/cpuacct.usage").read_text()) / 1e9


def issue(work, folder, identity):
    """Write a certificate that names a Gameplane part, as the operator issues it."""
    out = Path(work, folder)
    out.mkdir(mode=0o755)
    ca = Path(work, "ca")
    subprocess.run(["openssl", "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1",
                    "-nodes", "-keyout", f"{out}/tls.key", "-out", f"{out}/tls.crt", "-days", "2", "-subj", f"/CN={folder}",
                    "-CA", f"{ca}/tls.crt", "-CAkey", f"{ca}/tls.key", "-addext", "basicConstraints=critical,CA:FALSE",
                    "-addext", f"subjectAltName=URI:spiffe://gameplane.internal/ns/bench/{identity},DNS:relay"],
                   check=True, capture_output=True)
    shutil.copy(ca / "tls.crt", out / "ca.crt")
    (out / "tls.key").chmod(0o644)  # the relay's container user is not ours


def counters(relay_ip, work):
    context = ssl.create_default_context(cafile=f"{work}/monitoring/ca.crt")
    context.check_hostname = False  # reached by address; the authority is this run's own
    context.load_cert_chain(f"{work}/monitoring/tls.crt", f"{work}/monitoring/tls.key")
    body = urllib.request.urlopen(f"https://{relay_ip}:9092/metrics", timeout=5, context=context).read().decode()
    wanted = ("gameplane_tunnel_flow_rejections_total", "gameplane_tunnel_udp_queue_drops_total",
              "gameplane_tunnel_udp_forwarded_packets_total")
    return {k: float(v) for k, v in (line.rsplit(" ", 1) for line in body.splitlines() if line.startswith(wanted))}


def setup(args, work):
    subprocess.run(["openssl", "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1",
                    "-nodes", "-keyout", f"{work}/key.pem", "-out", f"{work}/cert.pem", "-days", "2",
                    "-subj", "/CN=headscale", "-addext", "subjectAltName=DNS:headscale"],
                   check=True, capture_output=True)
    Path(work, "ca").mkdir()
    subprocess.run(["openssl", "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1", "-nodes",
                    "-keyout", f"{work}/ca/tls.key", "-out", f"{work}/ca/tls.crt", "-days", "2", "-subj", "/CN=bench-ca"],
                   check=True, capture_output=True)
    issue(work, "pki", "server/bench/part/tunnel")
    issue(work, "monitoring", "part/monitoring")
    Path(work, "config.yaml").write_text(HEADSCALE_CONFIG)
    Path(work, "data").mkdir()
    subprocess.run(["docker", "network", "create", NETWORK], capture_output=True)
    docker("run", "-d", "--name", "headscale", "--network", NETWORK, "--cpus", "1",
           "-v", f"{work}/config.yaml:/etc/headscale/config.yaml:ro",
           "-v", f"{work}/cert.pem:/etc/headscale/cert.pem:ro", "-v", f"{work}/key.pem:/etc/headscale/key.pem:ro",
           "-v", f"{work}/data:/var/lib/headscale", args.headscale_image, "serve")
    time.sleep(5)
    docker("exec", "headscale", "headscale", "users", "create", "bench")
    users = json.loads(docker("exec", "headscale", "headscale", "users", "list", "-o", "json"))
    uid = str(next(u["id"] for u in users if u["name"] == "bench"))
    key = docker("exec", "headscale", "headscale", "preauthkeys", "create", "-u", uid, "--reusable", "-e", "2h").splitlines()[-1]
    Path(work, "auth").mkdir()
    Path(work, "auth", "authKey").write_text(key)
    docker("run", "-d", "--name", "echo", "--network", NETWORK, "--network-alias", "bench.bench.svc", "--cpus", "1",
           args.image, "/bin/relay-load", "-echo", "0.0.0.0:9000", "-echo-tcp", "0.0.0.0:9000", "-bytes", "256")
    docker("run", "-d", "--name", "relay", "--network", NETWORK, "--cpus", "1",
           "-e", "TS_CONTROL_URL=https://headscale:443", "-e", "GAMESERVER_NAME=bench",
           "-e", "GAMESERVER_NAMESPACE=bench", "-e", "GAMESERVER_UID=bench", "-e", "TUNNEL_TYPE=tailscale",
           "-e", "BACKING_SERVICE_DNS=bench.bench.svc", "-e", "TAILSCALE_HOSTNAME=relay",
           "-e", "BACKING_SERVICE_PORTS=u:9000:udp,t:9000:tcp", "-e", "TUNNEL_PKI_DIR=/etc/gameplane/pki",
           "-v", f"{work}/pki:/etc/gameplane/pki:ro",
           "-v", f"{work}/auth:/etc/gameplane/tunnel-auth:ro", "-v", f"{work}/cert.pem:/etc/ca.pem:ro",
           args.image, "/bin/tunnel")
    for peer in PEERS:
        derp = ["-e", "TS_DEBUG_ALWAYS_USE_DERP=true"] if peer.startswith("derp") else []
        docker("run", "-d", "--name", peer, "--network", NETWORK, "--cpus", "1", "--cap-add", "NET_ADMIN",
               "--device", "/dev/net/tun", "-v", f"{work}/cert.pem:/etc/ca.pem:ro", *derp, args.image, "/bin/tailscaled", "--state=/tmp/ts.state",
               "--socket=/tmp/ts.sock")
    time.sleep(4)
    for peer in PEERS:
        docker("exec", peer, "/bin/tailscale", "--socket=/tmp/ts.sock", "up", "--login-server=https://headscale:443",
               f"--authkey={key}", f"--hostname={peer}", "--netfilter-mode=off", "--accept-dns=false", "--timeout=60s")
    time.sleep(5)
    relay_ts = docker("exec", "peer1", "/bin/tailscale", "--socket=/tmp/ts.sock", "ip", "-4", "relay")
    routes = {}
    for peer in PEERS:
        # A DERP-only peer exits non-zero after its pings ("direct connection
        # not established"); the last pong still names the route taken.
        ping = subprocess.run(["docker", "exec", peer, "/bin/tailscale", "--socket=/tmp/ts.sock", "ping", "-c", "5",
                               relay_ts], capture_output=True, text=True).stdout
        routes[peer] = [line for line in ping.splitlines() if line.startswith("pong")][-1]
    return relay_ts, routes


def drive(peer, network, sockets, seconds, target, image):
    run = subprocess.run(["docker", "run", "--rm", "--network", f"container:{peer}", "--cpus", "1", image,
                          "/bin/relay-load", "-network", network, "-clients", str(sockets), "-hz", "128",
                          "-bytes", "256", "-seconds", str(seconds), target], capture_output=True, text=True)
    return json.loads(run.stdout) if run.returncode == 0 else {"error": run.stderr.strip()}


def trial(out, experiment, series, route, peers, network, total, seconds, target, relay_ip, work, image):
    watched = ["relay", "headscale", *peers]
    before, c0 = {n: cpu_seconds(n) for n in watched}, counters(relay_ip, work)
    with ThreadPoolExecutor(len(peers)) as pool:
        parts = list(pool.map(lambda p: drive(p, network, total // len(peers), seconds, target, image), peers))
    after, c1 = {n: cpu_seconds(n) for n in watched}, counters(relay_ip, work)
    ok = [p for p in parts if "error" not in p]
    record = {"experiment": experiment, "series": series, "route": route, "network": network, "peers": len(peers),
              "offeredPerSecond": total * 128, "kernel": platform.release(),
              "relayCpuSeconds": round(after["relay"] - before["relay"], 2),
              "derpCpuSeconds": round(after["headscale"] - before["headscale"], 2),
              "peerTailscaledCpuSeconds": round(sum(after[p] - before[p] for p in peers), 2),
              "relayCounterDeltas": {k: c1[k] - c0.get(k, 0) for k in c1 if c1[k] != c0.get(k, 0)},
              "errors": [p["error"] for p in parts if "error" in p], "perPeer": ok}
    if ok:
        sent, received = sum(p["Sent"] for p in ok), sum(p["Received"] for p in ok)
        record.update(Sent=sent, Received=received, SentPerSecond=sum(p["SentPerSecond"] for p in ok),
                      LossPercent=100 * (sent - received) / sent if sent else None)
        for key in ("RTTP95ms", "RTTP99ms", "JitterP95ms", "JitterP99ms"):
            values = [p[key] for p in ok if p[key] is not None]
            record["max" + key] = max(values) if values else None
    out.write(json.dumps(record) + "\n")
    out.flush()
    print(experiment, series, total, network, route, record.get("LossPercent"), record.get("maxRTTP99ms"), flush=True)
    if network == "udp" and route != "direct":
        time.sleep(UDP_IDLE)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--image", required=True)
    parser.add_argument("--headscale-image", default="ghcr.io/juanfont/headscale:v0.29.8")
    parser.add_argument("--seconds", type=int, default=10)
    parser.add_argument("--output", required=True)
    args = parser.parse_args()
    names = ["relay", "echo", "headscale", *PEERS]
    subprocess.run(["docker", "rm", "-f", *names], capture_output=True)
    work = tempfile.mkdtemp()
    try:
        relay_ts, routes = setup(args, work)
        relay_ip, echo_ip = ip_of("relay"), ip_of("echo")
        with open(args.output, "w") as out:
            out.write(json.dumps({"setup": True, "relayTailnetIP": relay_ts, "peerRoutes": routes,
                                  "headscaleImage": args.headscale_image}) + "\n")
            tailnet, direct = f"{relay_ts}:9000", f"{echo_ip}:9000"
            for total in (8, 32, 64, 128):
                for network in ("udp", "tcp"):
                    for route, peer in (("tailscale-direct", "peer1"), ("tailscale-derp", "derp1")):
                        trial(out, "single-peer", 1, route, [peer], network, total, args.seconds, tailnet,
                              relay_ip, work, args.image)
            routes = [("direct", PEERS[:4], direct), ("tailscale-direct", PEERS[:4], tailnet),
                      ("tailscale-derp", PEERS[4:], tailnet)]
            for series in (1, 2):
                for total in (8, 32, 64, 128):
                    for network in ("udp", "tcp"):
                        for route, peers, target in (routes if series == 1 else routes[::-1]):
                            trial(out, "multi-peer", series, route, peers, network, total, args.seconds, target,
                                  relay_ip, work, args.image)
    finally:
        subprocess.run(["docker", "rm", "-f", *names], capture_output=True)
        subprocess.run(["docker", "network", "rm", NETWORK], capture_output=True)
        shutil.rmtree(work, ignore_errors=True)


if __name__ == "__main__":
    main()
