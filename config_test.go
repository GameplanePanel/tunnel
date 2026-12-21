package main

import (
	"strings"
	"testing"
)

// -----------------------------------------------------------------------
// loadConfig tests
// -----------------------------------------------------------------------

func stubEnv(vars map[string]string) func(string) string {
	return func(key string) string {
		if key == "GAMESERVER_UID" && vars["TUNNEL_TYPE"] == "frp" {
			return "fixture-uid"
		}
		return vars[key]
	}
}

func TestLoadConfigFrp(t *testing.T) {
	cfg, err := loadConfig(stubEnv(map[string]string{
		"GAMESERVER_NAME":      "my-server",
		"GAMESERVER_NAMESPACE": "games",
		"TUNNEL_TYPE":          "frp",
		"FRP_SERVER_ADDR":      "frp.example.com",
		"FRP_SERVER_PORT":      "7000",
		"BACKING_SERVICE_DNS":  "my-server.games.svc",
		"BACKING_SERVICE_PORT": "game:25565",
	}))
	if err != nil {
		t.Fatalf("loadConfig() error = %v", err)
	}
	if cfg.GameServerName != "my-server" {
		t.Errorf("GameServerName = %q, want %q", cfg.GameServerName, "my-server")
	}
	if cfg.TunnelType != "frp" {
		t.Errorf("TunnelType = %q, want %q", cfg.TunnelType, "frp")
	}
	if cfg.FrpServerAddr != "frp.example.com" {
		t.Errorf("FrpServerAddr = %q, want %q", cfg.FrpServerAddr, "frp.example.com")
	}
	if cfg.FrpServerPort != 7000 {
		t.Errorf("FrpServerPort = %d, want %d", cfg.FrpServerPort, 7000)
	}
}

func TestLoadConfigFrpDefaultPort(t *testing.T) {
	cfg, err := loadConfig(stubEnv(map[string]string{
		"GAMESERVER_NAME":      "my-server",
		"GAMESERVER_NAMESPACE": "games",
		"TUNNEL_TYPE":          "frp",
		"FRP_SERVER_ADDR":      "frp.example.com",
		"BACKING_SERVICE_DNS":  "my-server.games.svc",
		"BACKING_SERVICE_PORT": "game:25565",
	}))
	if err != nil {
		t.Fatalf("loadConfig() error = %v", err)
	}
	if cfg.FrpServerPort != 7000 {
		t.Errorf("default FrpServerPort = %d, want %d", cfg.FrpServerPort, 7000)
	}
}

func TestLoadConfigTailscale(t *testing.T) {
	cfg, err := loadConfig(stubEnv(map[string]string{
		"GAMESERVER_NAME":       "my-server",
		"GAMESERVER_NAMESPACE":  "games",
		"TUNNEL_TYPE":           "tailscale",
		"TAILSCALE_HOSTNAME":    "my-game",
		"TAILSCALE_TAGS":        "tag:gameplane,tag:game",
		"BACKING_SERVICE_DNS":   "my-server.games.svc",
		"BACKING_SERVICE_PORTS": "game:25565:tcp",
	}))
	if err != nil {
		t.Fatalf("loadConfig() error = %v", err)
	}
	if cfg.TunnelType != "tailscale" {
		t.Errorf("TunnelType = %q, want %q", cfg.TunnelType, "tailscale")
	}
	if cfg.TailscaleHostname != "my-game" {
		t.Errorf("TailscaleHostname = %q, want %q", cfg.TailscaleHostname, "my-game")
	}
	if cfg.TailscaleTags != "tag:gameplane,tag:game" {
		t.Errorf("TailscaleTags = %q, want %q", cfg.TailscaleTags, "tag:gameplane,tag:game")
	}
}

func TestTailscaleForwardLimits(t *testing.T) {
	env := map[string]string{"GAMESERVER_NAME": "game", "GAMESERVER_NAMESPACE": "games", "TUNNEL_TYPE": "tailscale", "TAILSCALE_HOSTNAME": "game", "BACKING_SERVICE_DNS": "game.games.svc", "BACKING_SERVICE_PORTS": "echo:9000:udp"}
	for _, tc := range []struct {
		sessions, queue string
		ok              bool
	}{{"", "", true}, {"256", "1", true}, {"32", "16", true}, {"0", "1", false}, {"257", "1", false}, {"1", "17", false}, {"256", "4", false}, {"bad", "1", false}} {
		env["TAILSCALE_MAX_SESSIONS"], env["TAILSCALE_UDP_QUEUE"] = tc.sessions, tc.queue
		cfg, err := loadConfig(stubEnv(env))
		if (err == nil) != tc.ok {
			t.Fatalf("limits %q/%q: %v", tc.sessions, tc.queue, err)
		}
		if tc.sessions == "" && cfg.ForwardLimits != defaultForwardLimits {
			t.Fatalf("changed default: %+v", cfg.ForwardLimits)
		}
	}
}

func TestLoadConfigPlayit(t *testing.T) {
	cfg, err := loadConfig(stubEnv(map[string]string{
		"GAMESERVER_NAME":       "my-server",
		"GAMESERVER_NAMESPACE":  "games",
		"TUNNEL_TYPE":           "playit",
		"PLAYIT_TUNNEL_NAME":    "my-tunnel",
		"BACKING_SERVICE_DNS":   "my-server.games.svc",
		"BACKING_SERVICE_PORTS": "game:25565",
	}))
	if err != nil {
		t.Fatalf("loadConfig() error = %v", err)
	}
	if cfg.TunnelType != "playit" {
		t.Errorf("TunnelType = %q, want %q", cfg.TunnelType, "playit")
	}
	if cfg.PlayitTunnelName != "my-tunnel" {
		t.Errorf("PlayitTunnelName = %q, want %q", cfg.PlayitTunnelName, "my-tunnel")
	}
}

func TestLoadConfigMissingRequired(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
	}{
		{
			name: "missing GAMESERVER_NAME",
			env: map[string]string{
				"GAMESERVER_NAMESPACE": "games",
				"TUNNEL_TYPE":          "frp",
			},
		},
		{
			name: "missing GAMESERVER_NAMESPACE",
			env: map[string]string{
				"GAMESERVER_NAME": "my-server",
				"TUNNEL_TYPE":     "frp",
			},
		},
		{
			name: "missing TUNNEL_TYPE",
			env: map[string]string{
				"GAMESERVER_NAME":      "my-server",
				"GAMESERVER_NAMESPACE": "games",
			},
		},
		{
			name: "missing BACKING_SERVICE_DNS",
			env: map[string]string{
				"GAMESERVER_NAME":      "my-server",
				"GAMESERVER_NAMESPACE": "games",
				"TUNNEL_TYPE":          "frp",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadConfig(stubEnv(tt.env))
			if err == nil {
				t.Error("expected error, got nil")
			}
		})
	}
}

func TestLoadConfigFrpMissingAddress(t *testing.T) {
	_, err := loadConfig(stubEnv(map[string]string{
		"GAMESERVER_NAME":      "my-server",
		"GAMESERVER_NAMESPACE": "games",
		"TUNNEL_TYPE":          "frp",
		"BACKING_SERVICE_DNS":  "my-server.games.svc",
	}))
	if err == nil {
		t.Error("expected error for missing FRP_SERVER_ADDR")
	}
}

func TestLoadConfigFrpMissingPortMapping(t *testing.T) {
	_, err := loadConfig(stubEnv(map[string]string{
		"GAMESERVER_NAME":      "my-server",
		"GAMESERVER_NAMESPACE": "games",
		"TUNNEL_TYPE":          "frp",
		"FRP_SERVER_ADDR":      "frp.example.com",
		"BACKING_SERVICE_DNS":  "my-server.games.svc",
	}))
	if err == nil {
		t.Error("expected error for missing BACKING_SERVICE_PORT")
	}
}

func TestLoadConfigInvalidFrpPort(t *testing.T) {
	tests := []struct {
		name    string
		portVal string
		wantErr bool
	}{
		{"valid", "7000", false},
		{"out of range", "70000", true},
		{"non-numeric", "abc", true},
		{"zero", "0", true},
		{"negative", "-1", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadConfig(stubEnv(map[string]string{
				"GAMESERVER_NAME":      "my-server",
				"GAMESERVER_NAMESPACE": "games",
				"TUNNEL_TYPE":          "frp",
				"FRP_SERVER_ADDR":      "frp.example.com",
				"FRP_SERVER_PORT":      tt.portVal,
				"BACKING_SERVICE_DNS":  "my-server.games.svc",
				"BACKING_SERVICE_PORT": "game:25565",
			}))
			if (err != nil) != tt.wantErr {
				t.Errorf("error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestLoadConfigTailscaleMissingHostname(t *testing.T) {
	_, err := loadConfig(stubEnv(map[string]string{
		"GAMESERVER_NAME":       "my-server",
		"GAMESERVER_NAMESPACE":  "games",
		"TUNNEL_TYPE":           "tailscale",
		"BACKING_SERVICE_DNS":   "my-server.games.svc",
		"BACKING_SERVICE_PORTS": "game:25565",
	}))
	if err == nil || !strings.Contains(err.Error(), "TAILSCALE_HOSTNAME") {
		t.Errorf("loadConfig() error = %v, want it to mention TAILSCALE_HOSTNAME", err)
	}
}

func TestLoadConfigTailscaleMissingBackingServicePorts(t *testing.T) {
	_, err := loadConfig(stubEnv(map[string]string{
		"GAMESERVER_NAME":      "my-server",
		"GAMESERVER_NAMESPACE": "games",
		"TUNNEL_TYPE":          "tailscale",
		"TAILSCALE_HOSTNAME":   "my-game",
		"BACKING_SERVICE_DNS":  "my-server.games.svc",
	}))
	if err == nil || !strings.Contains(err.Error(), "BACKING_SERVICE_PORTS") {
		t.Errorf("loadConfig() error = %v, want it to mention BACKING_SERVICE_PORTS", err)
	}
}

func TestLoadConfigPlayitMissingTunnelName(t *testing.T) {
	_, err := loadConfig(stubEnv(map[string]string{
		"GAMESERVER_NAME":       "my-server",
		"GAMESERVER_NAMESPACE":  "games",
		"TUNNEL_TYPE":           "playit",
		"BACKING_SERVICE_DNS":   "my-server.games.svc",
		"BACKING_SERVICE_PORTS": "game:25565",
	}))
	if err == nil || !strings.Contains(err.Error(), "PLAYIT_TUNNEL_NAME") {
		t.Errorf("loadConfig() error = %v, want it to mention PLAYIT_TUNNEL_NAME", err)
	}
}

func TestLoadConfigPlayitMissingBackingServicePorts(t *testing.T) {
	_, err := loadConfig(stubEnv(map[string]string{
		"GAMESERVER_NAME":      "my-server",
		"GAMESERVER_NAMESPACE": "games",
		"TUNNEL_TYPE":          "playit",
		"PLAYIT_TUNNEL_NAME":   "my-tunnel",
		"BACKING_SERVICE_DNS":  "my-server.games.svc",
	}))
	if err == nil || !strings.Contains(err.Error(), "BACKING_SERVICE_PORTS") {
		t.Errorf("loadConfig() error = %v, want it to mention BACKING_SERVICE_PORTS", err)
	}
}

func TestLoadConfigUnsupportedTunnelType(t *testing.T) {
	_, err := loadConfig(stubEnv(map[string]string{
		"GAMESERVER_NAME":      "my-server",
		"GAMESERVER_NAMESPACE": "games",
		"TUNNEL_TYPE":          "invalid-provider",
		"BACKING_SERVICE_DNS":  "my-server.games.svc",
	}))
	if err == nil {
		t.Error("expected error for unsupported TUNNEL_TYPE")
	}
}
