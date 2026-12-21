#!/usr/bin/env python3
"""Compare direct and FRP-relayed UDP and TCP echo across network namespaces.

Each role runs in its own Docker container on one bridge network, so packets
cross veth pairs and a Linux bridge as they would between pods on a bridged
CNI. frps, the echo endpoint with frpc beside it, and every client get one CPU
each. Needs Docker on a cgroup v1 host (CPU is read from cpuacct), and an
image holding /bin/frpc, /bin/frps and /bin/relay-load.
"""

import argparse
import json
import platform
import shutil
import subprocess
import tempfile
import time
from pathlib import Path

FRPS = 'bindPort = 7000\nauth.token = "bench-only"\n'
FRPC = """serverAddr = "frps"
serverPort = 7000
auth.token = "bench-only"
[[proxies]]
name = "u"
type = "udp"
localIP = "127.0.0.1"
localPort = 9000
remotePort = 7001
[[proxies]]
name = "t"
type = "tcp"
localIP = "127.0.0.1"
localPort = 9000
remotePort = 7002
"""


def docker(*args):
    return subprocess.run(["docker", *args], check=True, capture_output=True, text=True).stdout.strip()


def cpu_seconds(name):
    cid = docker("inspect", "-f", "{{.Id}}", name)
    return int(Path(f"/sys/fs/cgroup/cpuacct/docker/{cid}/cpuacct.usage").read_text()) / 1e9


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--image", required=True)
    parser.add_argument("--clients", type=int, nargs="+", default=[8, 32, 64, 128])
    parser.add_argument("--seconds", type=int, default=10)
    parser.add_argument("--output", required=True)
    args = parser.parse_args()
    work = Path(tempfile.mkdtemp())
    (work / "frps.toml").write_text(FRPS)
    (work / "frpc.toml").write_text(FRPC)
    names = ["frpc", "echo", "frps"]
    subprocess.run(["docker", "rm", "-f", *names], capture_output=True)
    subprocess.run(["docker", "network", "create", "benchnet"], capture_output=True)
    try:
        docker("run", "-d", "--name", "frps", "--network", "benchnet", "--cpus", "1",
               "-v", f"{work}/frps.toml:/frps.toml:ro", args.image, "/bin/frps", "-c", "/frps.toml")
        docker("run", "-d", "--name", "echo", "--network", "benchnet", "--cpus", "1", args.image,
               "/bin/relay-load", "-echo", "0.0.0.0:9000", "-echo-tcp", "0.0.0.0:9000", "-bytes", "256")
        docker("run", "-d", "--name", "frpc", "--network", "container:echo", "--cpus", "1",
               "-v", f"{work}/frpc.toml:/frpc.toml:ro", args.image, "/bin/frpc", "-c", "/frpc.toml")
        time.sleep(3)
        with open(args.output, "w") as out:
            for series in (1, 2):
                for clients in args.clients:
                    for network, relay in (("udp", "frps:7001"), ("tcp", "frps:7002")):
                        routes = [("direct", "echo:9000"), ("frp", relay)]
                        if series == 2:
                            routes.reverse()
                        for route, target in routes:
                            before = cpu_seconds("frps") + cpu_seconds("frpc")
                            run = subprocess.run(
                                ["docker", "run", "--rm", "--network", "benchnet", "--cpus", "1", args.image,
                                 "/bin/relay-load", "-network", network, "-clients", str(clients), "-hz", "128",
                                 "-bytes", "256", "-seconds", str(args.seconds), target],
                                capture_output=True, text=True)
                            after = cpu_seconds("frps") + cpu_seconds("frpc")
                            record = {"series": series, "route": route, "kernel": platform.release(),
                                      "relayCpuSeconds": round(after - before, 2)}
                            if run.returncode:
                                record["error"] = run.stderr.strip()
                            else:
                                record.update(json.loads(run.stdout))
                            out.write(json.dumps(record) + "\n")
                            out.flush()
    finally:
        subprocess.run(["docker", "rm", "-f", *names], capture_output=True)
        subprocess.run(["docker", "network", "rm", "benchnet"], capture_output=True)
        shutil.rmtree(work, ignore_errors=True)


if __name__ == "__main__":
    main()
