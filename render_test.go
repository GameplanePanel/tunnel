package main

import (
	"os"
	"strings"
	"testing"
)

// -----------------------------------------------------------------------
// renderConfig tests
// -----------------------------------------------------------------------

func TestRenderFrpConfig(t *testing.T) {
	cfg := Config{
		GameServerName:      "my-server",
		GameServerNamespace: "games",
		TunnelType:          "frp",
		FrpServerAddr:       "frp.example.com",
		FrpServerPort:       7000,
		BackingServiceDNS:   "my-server.games.svc",
		BackingServicePort:  "game:25565:30000:tcp",
	}

	cfg.GameServerUID = "fixture-uid"
	path, err := renderFrpConfig(cfg, "test-token")
	if err != nil {
		t.Fatalf("renderFrpConfig() error = %v", err)
	}
	defer os.Remove(path)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config file: %v", err)
	}

	content := string(data)
	if !strings.Contains(content, "serverAddr = \"frp.example.com\"") {
		t.Errorf("config missing serverAddr")
	}
	if !strings.Contains(content, "serverPort = 7000") {
		t.Errorf("config missing serverPort")
	}
	if !strings.Contains(content, "auth.token = \"test-token\"") {
		t.Errorf("config missing auth token")
	}
	if !strings.Contains(content, "localIP = \"my-server.games.svc\"") {
		t.Errorf("config missing backing service DNS")
	}
	if !strings.Contains(content, "type = \"tcp\"") {
		t.Errorf("config missing proxy type")
	}
	if !strings.Contains(content, "localPort = 25565") {
		t.Errorf("config missing local (Service) port")
	}
	if !strings.Contains(content, "remotePort = 30000") {
		t.Errorf("config missing remote (public) port")
	}
}

func TestRenderFrpConfigInvalidPortMapping(t *testing.T) {
	cfg := Config{
		FrpServerAddr:      "frp.example.com",
		FrpServerPort:      7000,
		BackingServiceDNS:  "my-server.games.svc",
		BackingServicePort: "not-a-valid-mapping",
	}

	cfg.GameServerUID = "fixture-uid"
	_, err := renderFrpConfig(cfg, "token")
	if err == nil || !strings.Contains(err.Error(), "invalid port mapping") {
		t.Errorf("renderFrpConfig() error = %v, want invalid port mapping error", err)
	}
}

func TestRenderFrpConfigMultiplePorts(t *testing.T) {
	cfg := Config{
		FrpServerAddr:      "frp.example.com",
		FrpServerPort:      7000,
		BackingServiceDNS:  "my-server.games.svc",
		BackingServicePort: "java:25565:25565:tcp,bedrock:19133:19133:udp",
	}

	cfg.GameServerUID = "fixture-uid"
	path, err := renderFrpConfig(cfg, "token")
	if err != nil {
		t.Fatalf("renderFrpConfig() error = %v", err)
	}
	defer os.Remove(path)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config file: %v", err)
	}

	content := string(data)
	if !strings.Contains(content, "name = \"java\"") {
		t.Errorf("config missing java port mapping")
	}
	if !strings.Contains(content, "name = \"bedrock\"") {
		t.Errorf("config missing bedrock port mapping")
	}
}

func TestRenderFrpConfigUDPProtocol(t *testing.T) {
	// F-052: a UDP-advertised port (e.g. Factorio 34197/UDP) must render
	// type = "udp", not the old hard-coded "tcp", and localPort must be the
	// backing Service's own port even when it differs from the public
	// remotePort the user chose.
	cfg := Config{
		FrpServerAddr:      "frp.example.com",
		FrpServerPort:      7000,
		BackingServiceDNS:  "factorio.games.svc",
		BackingServicePort: "game:34197:30000:udp",
	}

	cfg.GameServerUID = "fixture-uid"
	path, err := renderFrpConfig(cfg, "token")
	if err != nil {
		t.Fatalf("renderFrpConfig() error = %v", err)
	}
	defer os.Remove(path)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config file: %v", err)
	}

	content := string(data)
	if !strings.Contains(content, "type = \"udp\"") {
		t.Errorf("config missing udp proxy type, got:\n%s", content)
	}
	if !strings.Contains(content, "localPort = 34197") {
		t.Errorf("config missing local (Service) port 34197, got:\n%s", content)
	}
	if !strings.Contains(content, "remotePort = 30000") {
		t.Errorf("config missing remote (public) port 30000, got:\n%s", content)
	}
}

func TestRenderFrpConfigInvalidProtocol(t *testing.T) {
	cfg := Config{
		FrpServerAddr:      "frp.example.com",
		FrpServerPort:      7000,
		BackingServiceDNS:  "my-server.games.svc",
		BackingServicePort: "game:25565:25565:sctp",
	}

	cfg.GameServerUID = "fixture-uid"
	_, err := renderFrpConfig(cfg, "token")
	if err == nil || !strings.Contains(err.Error(), "invalid port mapping protocol") {
		t.Errorf("renderFrpConfig() error = %v, want invalid port mapping protocol error", err)
	}
}

func TestRenderFrpConfigServerAddrEscaped(t *testing.T) {
	cfg := Config{
		FrpServerAddr:      `server.example.com"` + "\n" + `extra = "value`,
		FrpServerPort:      7000,
		BackingServiceDNS:  "my-server.games.svc",
		BackingServicePort: "game:25565:30000:tcp",
	}
	cfg.GameServerUID = "fixture-uid"
	path, err := renderFrpConfig(cfg, "test-token")
	if err != nil {
		t.Fatalf("renderFrpConfig() error = %v", err)
	}
	defer os.Remove(path)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}

	config := string(data)
	// escapeTomlString backslash-escapes both the embedded quote and the
	// embedded newline, so the whole malicious value collapses onto a
	// single serverAddr line rather than the newline terminating that
	// line and "extra" starting a real new TOML key. Assert the exact
	// rendered line rather than a substring shape, since the escaped
	// quote is not immediately followed by the line's closing quote.
	wantLine := `serverAddr = "server.example.com\"\nextra = \"value"`
	foundServerAddr := false
	for _, line := range strings.Split(config, "\n") {
		if strings.HasPrefix(line, "serverAddr = ") {
			foundServerAddr = true
			if line != wantLine {
				t.Errorf("serverAddr line = %q, want %q", line, wantLine)
			}
		}
		// A real (unescaped) "extra = ..." line would mean the newline
		// broke out of the serverAddr string and injected a new key.
		if strings.TrimSpace(line) == `extra = "value` {
			t.Errorf("TOML injection detected: found injected line %q in:\n%s", line, config)
		}
	}
	if !foundServerAddr {
		t.Errorf("serverAddr line not found in:\n%s", config)
	}
	// Verify the file parses as valid TOML (basic check: no parse error)
	// We'd use encoding/toml but we want to avoid external imports for simple checks
	if !strings.Contains(config, "auth.token") {
		t.Errorf("rendered TOML missing auth.token")
	}
}

func TestRenderFrpConfigProxyNameEscaped(t *testing.T) {
	cfg := Config{
		FrpServerAddr:      "frp.example.com",
		FrpServerPort:      7000,
		BackingServiceDNS:  "my-server.games.svc",
		BackingServicePort: `bad"name:25565:30000:tcp`,
	}
	cfg.GameServerUID = "fixture-uid"
	path, err := renderFrpConfig(cfg, "test-token")
	if err != nil {
		t.Fatalf("renderFrpConfig() error = %v", err)
	}
	defer os.Remove(path)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}

	config := string(data)
	// Verify the proxy name is properly escaped
	if !strings.Contains(config, `name = "bad\"name"`) {
		t.Errorf("proxy name not properly escaped, got:\n%s", config)
	}
	// Verify no TOML injection
	if strings.Count(config, "[[proxies]]") != 1 {
		t.Errorf("TOML injection detected in proxy name escaping, got:\n%s", config)
	}
}

// TestRenderPlayitConfig covers what renderPlayitConfig actually does: write
// the raw secret to a file for playitd's --secret-path flag. playitd has no
// local config file for tunnel name or port forwards (see the function's
// doc comment), so there is nothing else to assert here.
func TestRenderPlayitConfig(t *testing.T) {
	path, err := renderPlayitConfig("test-secret-key")
	if err != nil {
		t.Fatalf("renderPlayitConfig() error = %v", err)
	}
	defer os.Remove(path)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read secret file: %v", err)
	}

	if string(data) != "test-secret-key" {
		t.Errorf("playit secret file content = %q, want %q", string(data), "test-secret-key")
	}
}

func TestRenderConfigDispatchesByType(t *testing.T) {
	tests := []struct {
		tunnelType string
		cfg        Config
	}{
		{
			"frp",
			Config{
				TunnelType:         "frp",
				GameServerUID:      "fixture-uid",
				FrpServerAddr:      "frp.example.com",
				BackingServiceDNS:  "svc.svc",
				BackingServicePort: "game:25565:30000:tcp",
			},
		},
		{
			"playit",
			Config{
				TunnelType:          "playit",
				PlayitTunnelName:    "my-tunnel",
				BackingServicePorts: "game:25565",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.tunnelType, func(t *testing.T) {
			path, err := renderConfig(tt.cfg, "cred")
			if err != nil {
				t.Errorf("renderConfig() error = %v", err)
				return
			}
			defer os.Remove(path)
			if path == "" {
				t.Error("renderConfig() returned empty path")
			}
		})
	}
}

func TestRenderConfigUnknownType(t *testing.T) {
	_, err := renderConfig(Config{TunnelType: "bogus"}, "cred")
	if err == nil || !strings.Contains(err.Error(), "unknown tunnel type") {
		t.Errorf("renderConfig() error = %v, want unknown tunnel type error", err)
	}
}

// -----------------------------------------------------------------------
// escapeTomlString tests
// -----------------------------------------------------------------------

func TestEscapeTomlString(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"simple", "simple"},
		{"with\"quote", "with\\\"quote"},
		{"with\\slash", "with\\\\slash"},
		{"with\nnewline", "with\\nnewline"},
		{"with\ttab", "with\\ttab"},
		{"combined\\\"both", "combined\\\\\\\"both"},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := escapeTomlString(tt.input)
			if got != tt.want {
				t.Errorf("escapeTomlString(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestRenderFrpConfigRejectsNonNumericPort(t *testing.T) {
	cfg := Config{
		FrpServerAddr:      "frp.example.com",
		FrpServerPort:      7000,
		BackingServiceDNS:  "my-server.games.svc",
		BackingServicePort: "game:25565\n[[proxies]]:30000:tcp",
	}

	cfg.GameServerUID = "fixture-uid"
	_, err := renderFrpConfig(cfg, "token")
	if err == nil || !strings.Contains(err.Error(), "invalid port mapping port") {
		t.Errorf("renderFrpConfig() error = %v, want invalid port mapping port error", err)
	}
}

func TestRenderFrpConfigRejectsOutOfRangePort(t *testing.T) {
	for _, mapping := range []string{"game:0:30000:tcp", "game:25565:70000:tcp"} {
		cfg := Config{
			FrpServerAddr:      "frp.example.com",
			FrpServerPort:      7000,
			BackingServiceDNS:  "my-server.games.svc",
			BackingServicePort: mapping,
		}

		cfg.GameServerUID = "fixture-uid"
		_, err := renderFrpConfig(cfg, "token")
		if err == nil || !strings.Contains(err.Error(), "invalid port mapping port") {
			t.Errorf("renderFrpConfig(%q) error = %v, want invalid port mapping port error", mapping, err)
		}
	}
}

func TestEscapeTomlStringControlChars(t *testing.T) {
	if got, want := escapeTomlString("a\x00b\x1b"), "a\\u0000b\\u001B"; got != want {
		t.Errorf("escapeTomlString() = %q, want %q", got, want)
	}
}
