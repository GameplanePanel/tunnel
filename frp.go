package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// frpHealthURL is the frpc admin API status endpoint the health check polls.
const frpHealthURL = "http://" + frpAdminAddr + ":" + frpAdminPort + "/api/status"

// The frpc admin (webServer) API listens on loopback only; the rendered
// config and the health check derive from these so they cannot drift apart.
const (
	frpAdminAddr = "127.0.0.1"
	frpAdminPort = "7400"
	frpAdminUser = "gameplane"

	// frpStatusBodyLimit caps how much of the admin API status response is read.
	frpStatusBodyLimit = 1 << 20
)

// renderFrpConfig generates an frpc config file at the fixed frpConfigPath
// (see the const block near the top of the file for why the path is fixed
// rather than a random os.CreateTemp name).
func renderFrpConfig(cfg Config, token string) (string, error) {
	if !validFrpIdentity(cfg.GameServerUID) {
		return "", errors.New("invalid GameServer UID for frp identity")
	}
	// Build the frpc config: server address/port, auth token, and per-port proxies.
	config := fmt.Sprintf(`
user = "%s"
serverAddr = "%s"
serverPort = %d
auth.method = "token"
auth.token = "%s"
webServer.addr = "%s"
webServer.port = %s
webServer.user = "%s"
webServer.password = "%s"
transport.heartbeatInterval = 5
transport.heartbeatTimeout = 15
transport.tcpMuxKeepaliveInterval = 5
`, escapeTomlString(cfg.GameServerUID), escapeTomlString(cfg.FrpServerAddr), cfg.FrpServerPort, escapeTomlString(token),
		frpAdminAddr, frpAdminPort, frpAdminUser, escapeTomlString(token))

	// Parse BACKING_SERVICE_PORT format:
	// "name:localPort:remotePort:protocol,name:localPort:remotePort:protocol,...".
	// localPort is the backing Service's own port (from the GameTemplate's
	// containerPort) and remotePort is the public port on the frps host the
	// user picked (spec.networking.tunnel.frp.remotePorts); they are
	// independent values. protocol is "tcp" or "udp", from the template
	// port's own protocol. Using localPort/protocol unconditionally, rather
	// than assuming remotePort also names the Service port and the port is
	// always TCP, is the fix for F-052: frp only worked before when a
	// user's remotePort happened to equal the Service port and the game
	// used TCP.
	for _, entry := range strings.Split(cfg.BackingServicePort, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		parts := strings.Split(entry, ":")
		if len(parts) != 4 {
			return "", fmt.Errorf("invalid port mapping: %q", entry)
		}
		name := strings.TrimSpace(parts[0])
		protocol := strings.ToLower(strings.TrimSpace(parts[3]))
		if protocol != "tcp" && protocol != "udp" {
			return "", fmt.Errorf("invalid port mapping protocol: %q", entry)
		}
		localPort, err := parsePortNumber(parts[1])
		if err != nil {
			return "", fmt.Errorf("invalid port mapping port: %q", entry)
		}
		remotePort, err := parsePortNumber(parts[2])
		if err != nil {
			return "", fmt.Errorf("invalid port mapping port: %q", entry)
		}

		config += fmt.Sprintf(`
[[proxies]]
name = "%s"
type = "%s"
localIP = "%s"
localPort = %d
remotePort = %d
`, escapeTomlString(name), protocol, escapeTomlString(cfg.BackingServiceDNS), localPort, remotePort)
	}

	if err := writePrivateFile(frpConfigPath, []byte(config)); err != nil {
		return "", fmt.Errorf("write frpc config: %w", err)
	}

	return frpConfigPath, nil
}

// parsePortNumber parses a TCP/UDP port from a BACKING_SERVICE_PORT entry and
// rejects anything that is not a decimal integer in 1..65535. Rejecting
// non-numeric input here keeps raw text out of the rendered TOML.
func parsePortNumber(s string) (int, error) {
	port, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("parse port %q: %w", s, err)
	}
	if port < minPort || port > maxPort {
		return 0, fmt.Errorf("port %d out of range %d-%d", port, minPort, maxPort)
	}
	return port, nil
}

// escapeTomlString escapes special characters in a TOML string value.
// Backslash, quote, newline, carriage return and tab get their short escapes;
// any other control byte (< 0x20 or 0x7f) becomes a \uXXXX escape. Bytes are
// handled one at a time, so multi-byte UTF-8 passes through unchanged.
func escapeTomlString(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\':
			b.WriteString("\\\\")
		case c == '"':
			b.WriteString("\\\"")
		case c == '\n':
			b.WriteString("\\n")
		case c == '\r':
			b.WriteString("\\r")
		case c == '\t':
			b.WriteString("\\t")
		case c < 0x20 || c == 0x7f:
			fmt.Fprintf(&b, "\\u%04X", c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func validFrpIdentity(uid string) bool {
	if len(uid) == 0 || len(uid) > 128 {
		return false
	}
	for _, r := range uid {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

func checkFrpHealth(ctx context.Context, client *http.Client, endpoint string, cfg Config, credential string) relayObservation {
	unknown := relayObservation{Connection: connUnknown}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return unknown
	}
	req.SetBasicAuth(frpAdminUser, credential)
	response, err := client.Do(req)
	if err != nil {
		return unknown
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return unknown
	}
	var status map[string][]struct {
		Name   string `json:"name"`
		Type   string `json:"type"`
		Status string `json:"status"`
		Error  string `json:"err"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, frpStatusBodyLimit)).Decode(&status); err != nil {
		return unknown
	}
	count := 0
	allRegistered := true
	connection := connUnavailable
	for _, entry := range strings.Split(cfg.BackingServicePort, ",") {
		parts := strings.Split(strings.TrimSpace(entry), ":")
		if len(parts) != 4 {
			return unknown
		}
		name, protocol := strings.TrimSpace(parts[0]), strings.ToLower(strings.TrimSpace(parts[3]))
		found := false
		for _, proxy := range status[protocol] {
			if proxy.Name == name && proxy.Type == protocol {
				// These states belong to an authenticated control session.
				// A rejected registration is distinct from a missing connection.
				if proxy.Status == "running" || proxy.Status == "start error" || proxy.Status == "wait start" {
					connection = connConnected
				}
				if proxy.Status == "running" && proxy.Error == "" {
					found = true
				}
			}
		}
		if !found {
			allRegistered = false
		}
		count++
	}
	if count == 0 {
		return unknown
	}
	return relayObservation{Connection: connection, Forwards: allRegistered, Assigned: allRegistered}
}
