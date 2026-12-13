package main

import (
	"fmt"
)

// renderPlayitConfig writes the secret key to the fixed playitAuthPath
// (see the const block in main.go for why the path is fixed
// rather than a random os.CreateTemp name) for playitd's --secret-path flag.
//
// playitd (confirmed against playit-cloud/playit-agent's own source: the
// playitd CLI in packages/playitd/src/bin/playitd.rs takes only --secret,
// --secret-path, --socket-path, --log-path, --platform-docker, and
// --version-overrides) has no local config file for port forwards or a
// tunnel name -- those are configured against the account tied to this
// secret key via the playit.gg dashboard/API, not by this supervisor. The
// PlayitTunnelName and BackingServicePorts fields on Config are
// intentionally not used here; see the package doc comment.
//
// --secret-path (rather than passing the key inline via --secret) is used
// so the secret never appears in the process's argv, which is readable by
// anything that can see /proc/<pid>/cmdline in the pod.
func renderPlayitConfig(secretKey string) (string, error) {
	if err := writePrivateFile(playitAuthPath, []byte(secretKey)); err != nil {
		return "", fmt.Errorf("write playit secret: %w", err)
	}

	return playitAuthPath, nil
}

// playitHealthObservation maps playitd's state to a relayObservation: the
// endpoint is assigned when playitd is running with an address for every port.
func playitHealthObservation(state playitState, ports []backingPort) relayObservation {
	// v1.0.10's IPC reports cached API assignment, not relay heartbeat. Its
	// daemon retains Running on refresh errors. Keep connection unknown even
	// when addresses exist; polling cached state cannot renew a health lease.
	assigned := state.Phase == "running" && len(ports) > 0 && len(playitEndpoints(state.Tunnels, ports)) == len(ports)
	return relayObservation{Connection: connUnknown, Assigned: assigned}
}
