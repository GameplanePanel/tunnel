package main

import (
	"errors"
	"fmt"
	"strconv"
)

// Config holds the parsed configuration for the tunnel supervisor.
type Config struct {
	GameServerName      string
	GameServerNamespace string
	GameServerUID       string
	TunnelType          string // "frp", "tailscale", or "playit"

	// FRP-specific
	FrpServerAddr      string
	FrpServerPort      int
	BackingServiceDNS  string
	BackingServicePort string // "name:port,..." format

	// Tailscale-specific
	ForwardLimits       forwardLimits
	TailscaleHostname   string
	TailscaleTags       string // comma-separated
	BackingServicePorts string // Tailscale: name:port:protocol; playit: name:port

	// Playit-specific
	PlayitTunnelName string
	// BackingServicePorts shared with Tailscale
}

// loadConfig reads and validates the tunnel's configuration via getenv.
func loadConfig(getenv func(string) string) (Config, error) {
	cfg := Config{
		GameServerName:      getenv("GAMESERVER_NAME"),
		GameServerNamespace: getenv("GAMESERVER_NAMESPACE"),
		GameServerUID:       getenv("GAMESERVER_UID"),
		TunnelType:          getenv("TUNNEL_TYPE"),
		BackingServiceDNS:   getenv("BACKING_SERVICE_DNS"),
	}

	if cfg.GameServerName == "" {
		return Config{}, errors.New("GAMESERVER_NAME is required")
	}
	if cfg.GameServerNamespace == "" {
		return Config{}, errors.New("GAMESERVER_NAMESPACE is required")
	}
	if cfg.TunnelType == "" {
		return Config{}, errors.New("TUNNEL_TYPE is required")
	}
	if cfg.BackingServiceDNS == "" {
		return Config{}, errors.New("BACKING_SERVICE_DNS is required")
	}

	switch cfg.TunnelType {
	case "frp":
		if !validFrpIdentity(cfg.GameServerUID) {
			return Config{}, errors.New("GAMESERVER_UID must be a nonempty alphanumeric or hyphen identity for frp; update the operator and tunnel images together")
		}
		cfg.FrpServerAddr = getenv("FRP_SERVER_ADDR")
		if cfg.FrpServerAddr == "" {
			return Config{}, errors.New("FRP_SERVER_ADDR is required for frp provider")
		}

		portStr := getenv("FRP_SERVER_PORT")
		if portStr == "" {
			cfg.FrpServerPort = 7000
		} else {
			port, err := strconv.Atoi(portStr)
			if err != nil || port < 1 || port > 65535 {
				return Config{}, fmt.Errorf("invalid FRP_SERVER_PORT: %q", portStr)
			}
			cfg.FrpServerPort = port
		}

		cfg.BackingServicePort = getenv("BACKING_SERVICE_PORT")
		if cfg.BackingServicePort == "" {
			return Config{}, errors.New("BACKING_SERVICE_PORT is required for frp provider")
		}

	case "tailscale":
		cfg.TailscaleHostname = getenv("TAILSCALE_HOSTNAME")
		if cfg.TailscaleHostname == "" {
			return Config{}, errors.New("TAILSCALE_HOSTNAME is required for tailscale provider")
		}
		cfg.TailscaleTags = getenv("TAILSCALE_TAGS")
		cfg.ForwardLimits = defaultForwardLimits
		for _, option := range []struct {
			key   string
			value *int
			max   int
		}{
			{"TAILSCALE_MAX_SESSIONS", &cfg.ForwardLimits.sessions, 256},
			{"TAILSCALE_UDP_QUEUE", &cfg.ForwardLimits.udpQueue, 16},
		} {
			if raw := getenv(option.key); raw != "" {
				n, err := strconv.Atoi(raw)
				if err != nil || n < 1 || n > option.max {
					return Config{}, fmt.Errorf("%s must be between 1 and %d", option.key, option.max)
				}
				*option.value = n
			}
		}
		if cfg.ForwardLimits.sessions*(1+cfg.ForwardLimits.udpQueue) > 640 {
			return Config{}, errors.New("configured Tailscale sessions times (UDP queue + 1) must not exceed 640")
		}

		cfg.BackingServicePorts = getenv("BACKING_SERVICE_PORTS")
		if cfg.BackingServicePorts == "" {
			return Config{}, errors.New("BACKING_SERVICE_PORTS is required for tailscale provider")
		}

	case "playit":
		cfg.PlayitTunnelName = getenv("PLAYIT_TUNNEL_NAME")
		if cfg.PlayitTunnelName == "" {
			return Config{}, errors.New("PLAYIT_TUNNEL_NAME is required for playit provider")
		}

		cfg.BackingServicePorts = getenv("BACKING_SERVICE_PORTS")
		if cfg.BackingServicePorts == "" {
			return Config{}, errors.New("BACKING_SERVICE_PORTS is required for playit provider")
		}

	default:
		return Config{}, fmt.Errorf("unsupported TUNNEL_TYPE: %q", cfg.TunnelType)
	}

	return cfg, nil
}
