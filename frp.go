package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// The frpc admin (webServer) API listens on loopback only; the rendered
// config and the health check derive from these so they cannot drift apart.
const (
	frpAdminAddr = "127.0.0.1"
	frpAdminPort = "7400"
	frpAdminUser = "gameplane"

	// frpStatusBodyLimit caps how much of the admin API status response is read.
	frpStatusBodyLimit = 1 << 20
)

// frpHealthURL is the frpc admin API status endpoint the health check polls.
const frpHealthURL = "http://" + frpAdminAddr + ":" + frpAdminPort + "/api/status"

// renderFrpConfig generates an frpc config file at the fixed frpConfigPath
// (see the const block in main.go for why the path is fixed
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

	// frpc checks the server's certificate, including that it names serverAddr,
	// only when trustedCaFile is set; without it any certificate is accepted.
	if cfg.FrpCACertificate != "" {
		if err := writePrivateFile(frpCAPath, []byte(cfg.FrpCACertificate)); err != nil {
			return "", fmt.Errorf("write frp CA certificate: %w", err)
		}
		config += fmt.Sprintf("transport.tls.enable = true\ntransport.tls.trustedCaFile = %q\n", frpCAPath)
	}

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
	for _, entry := range frpMappingEntries(cfg.BackingServicePort) {
		mapping, ok := splitFrpMapping(entry)
		if !ok {
			return "", fmt.Errorf("invalid port mapping: %q", entry)
		}
		name, protocol := mapping.name, mapping.protocol
		if protocol != "tcp" && protocol != "udp" {
			return "", fmt.Errorf("invalid port mapping protocol: %q", entry)
		}
		localPort, err := parsePortNumber(mapping.localPort)
		if err != nil {
			return "", fmt.Errorf("invalid port mapping port: %q", entry)
		}
		remotePort, err := parsePortNumber(mapping.remotePort)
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

// normalizeCACertificate returns the certificates in raw re-encoded as PEM.
// Text around the blocks is dropped. It rejects input with no certificate, an
// unparseable one, or any other block type, so a private key pasted by mistake
// is refused instead of written out, and a bad CA never means "unchecked".
func normalizeCACertificate(raw string) (string, error) {
	var out bytes.Buffer
	rest := []byte(raw)
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			return "", fmt.Errorf("unexpected PEM block %q, want only CERTIFICATE", block.Type)
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return "", fmt.Errorf("parse certificate: %w", err)
		}
		out.Write(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: block.Bytes}))
	}
	if out.Len() == 0 {
		return "", errors.New("no PEM certificate found")
	}
	return out.String(), nil
}

// frpMapping is one "name:localPort:remotePort:protocol" entry of
// BACKING_SERVICE_PORT. The ports stay raw text: callers differ in whether
// they validate them.
type frpMapping struct {
	name, protocol        string
	localPort, remotePort string
}

// frpMappingEntries returns the comma-separated entries of raw with
// surrounding whitespace trimmed and empty entries dropped. The frpc config
// rendering and the health check both use it, so they agree on which entries
// exist.
func frpMappingEntries(raw string) []string {
	var entries []string
	for _, entry := range strings.Split(raw, ",") {
		if entry = strings.TrimSpace(entry); entry != "" {
			entries = append(entries, entry)
		}
	}
	return entries
}

// splitFrpMapping splits one BACKING_SERVICE_PORT entry into its four fields.
// It trims the entry and the name and protocol (the protocol is lower-cased)
// and reports false unless there are exactly four colon-separated fields.
func splitFrpMapping(entry string) (frpMapping, bool) {
	parts := strings.Split(strings.TrimSpace(entry), ":")
	if len(parts) != 4 {
		return frpMapping{}, false
	}
	return frpMapping{
		name:       strings.TrimSpace(parts[0]),
		protocol:   strings.ToLower(strings.TrimSpace(parts[3])),
		localPort:  parts[1],
		remotePort: parts[2],
	}, true
}

// parsePortNumber parses a TCP/UDP port from a BACKING_SERVICE_PORT entry and
// rejects anything that is not a decimal integer in 1..65535. Rejecting
// non-numeric input here keeps raw text out of the rendered TOML.
func parsePortNumber(s string) (int, error) {
	port, err := parseValidPort(strings.TrimSpace(s))
	if err != nil {
		var numErr *strconv.NumError
		if errors.As(err, &numErr) {
			return 0, fmt.Errorf("parse port %q: %w", s, err)
		}
		return 0, err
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

// validFrpIdentity reports whether uid is a valid frp proxy user: 1 to 128
// ASCII letters, digits or hyphens.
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

// checkFrpHealth asks the frpc admin API at endpoint about every proxy in
// cfg.BackingServicePort. Any failure to ask or parse yields an unknown
// observation; it never reports provider text.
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
	for _, entry := range frpMappingEntries(cfg.BackingServicePort) {
		mapping, ok := splitFrpMapping(entry)
		if !ok {
			return unknown
		}
		name, protocol := mapping.name, mapping.protocol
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
