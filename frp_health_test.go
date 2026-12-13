package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFrpHealthIgnoresEmptyPortEntries(t *testing.T) {
	t.Parallel()
	const allRunning = `{"tcp":[{"name":"a","type":"tcp","status":"running","err":""}],"udp":[{"name":"b","type":"udp","status":"running","err":""}]}`
	const udpStopped = `{"tcp":[{"name":"a","type":"tcp","status":"running","err":""}],"udp":[{"name":"b","type":"udp","status":"check error","err":""}]}`
	connected := relayObservation{Connection: connConnected, Forwards: true, Assigned: true}
	unknown := relayObservation{Connection: connUnknown}
	notForwarding := relayObservation{Connection: connConnected}
	cases := []struct {
		name, ports, body string
		want              relayObservation
	}{
		{"clean list", "a:1:2:tcp,b:3:4:udp", allRunning, connected},
		{"trailing comma", "a:1:2:tcp,b:3:4:udp,", allRunning, connected},
		{"leading comma", ",a:1:2:tcp,b:3:4:udp", allRunning, connected},
		{"doubled comma", "a:1:2:tcp,,b:3:4:udp", allRunning, connected},
		{"whitespace-only entry", "a:1:2:tcp, \t ,b:3:4:udp", allRunning, connected},
		{"single entry trailing comma", "a:1:2:tcp,", allRunning, connected},
		{"only a comma", ",", allRunning, unknown},
		{"only whitespace", " ", allRunning, unknown},
		{"empty", "", allRunning, unknown},
		{"malformed among good", "a:1:2:tcp,broken,b:3:4:udp", allRunning, unknown},
		{"malformed after empty", "a:1:2:tcp,,b:3", allRunning, unknown},
		{"clean list, proxy not running", "a:1:2:tcp,b:3:4:udp", udpStopped, notForwarding},
		{"trailing comma, proxy not running", "a:1:2:tcp,b:3:4:udp,", udpStopped, notForwarding},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			defer s.Close()
			got := checkFrpHealth(context.Background(), s.Client(), s.URL, Config{BackingServicePort: tc.ports}, "token")
			if got != tc.want {
				t.Fatalf("checkFrpHealth(%q) = %+v, want %+v", tc.ports, got, tc.want)
			}
		})
	}
}
