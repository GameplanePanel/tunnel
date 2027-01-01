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

	// Common
	PKIDir            string // folder with this tunnel's own certificate; empty turns the metrics port off
	BackingServiceDNS string // the backing Service's DNS name (frp localIP, Tailscale forward target; required for all providers)

	// FRP-specific
	FrpServerAddr      string
	FrpServerPort      int
	FrpCACertificate   string // PEM; empty leaves the frp server's certificate unchecked
	BackingServicePort string // frp: "name:localPort:remotePort:protocol,..."

	// Tailscale-specific
	ForwardLimits     forwardLimits
	TailscaleHostname string
	TailscaleTags     string // comma-separated

	// Tailscale and playit
	BackingServicePorts string // tailscale: "name:port:protocol,..."; playit: "name:port,..."

	// Playit-specific
	PlayitTunnelName string
}

// defaultFrpServerPort is the frp server port when FRP_SERVER_PORT is unset.
const defaultFrpServerPort = 7000

// Upper bounds for the Tailscale forwarding options. The session budget is
// sessions*(1+udpQueue) and caps the memory the forwarder may hold.
const (
	maxTailscaleSessions = 256
	maxTailscaleUDPQueue = 16
	maxTailscaleBudget   = 640
)

// loadConfig reads and validates the tunnel's configuration via getenv.
func loadConfig(getenv func(string) string) (Config, error) {
	cfg := Config{
		GameServerName:      getenv("GAMESERVER_NAME"),
		GameServerNamespace: getenv("GAMESERVER_NAMESPACE"),
		GameServerUID:       getenv("GAMESERVER_UID"),
		TunnelType:          getenv("TUNNEL_TYPE"),
		BackingServiceDNS:   getenv("BACKING_SERVICE_DNS"),
		PKIDir:              getenv("TUNNEL_PKI_DIR"),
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
	case providerFrp:
		if !validFrpIdentity(cfg.GameServerUID) {
			return Config{}, errors.New("GAMESERVER_UID must be a nonempty alphanumeric or hyphen identity for frp; update the operator and tunnel images together")
		}
		cfg.FrpServerAddr = getenv("FRP_SERVER_ADDR")
		if cfg.FrpServerAddr == "" {
			return Config{}, errors.New("FRP_SERVER_ADDR is required for frp provider")
		}

		portStr := getenv("FRP_SERVER_PORT")
		if portStr == "" {
			cfg.FrpServerPort = defaultFrpServerPort
		} else {
			port, err := parseValidPort(portStr)
			if err != nil {
				return Config{}, fmt.Errorf("invalid FRP_SERVER_PORT: %q", portStr)
			}
			cfg.FrpServerPort = port
		}

		if raw := getenv("FRP_CA_CERTIFICATE"); raw != "" {
			ca, err := normalizeCACertificate(raw)
			if err != nil {
				return Config{}, fmt.Errorf("invalid FRP_CA_CERTIFICATE: %w", err)
			}
			cfg.FrpCACertificate = ca
		}

		cfg.BackingServicePort = getenv("BACKING_SERVICE_PORT")
		if cfg.BackingServicePort == "" {
			return Config{}, errors.New("BACKING_SERVICE_PORT is required for frp provider")
		}

	case providerTailscale:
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
			{"TAILSCALE_MAX_SESSIONS", &cfg.ForwardLimits.sessions, maxTailscaleSessions},
			{"TAILSCALE_UDP_QUEUE", &cfg.ForwardLimits.udpQueue, maxTailscaleUDPQueue},
		} {
			if raw := getenv(option.key); raw != "" {
				n, err := strconv.Atoi(raw)
				if err != nil || n < 1 || n > option.max {
					return Config{}, fmt.Errorf("%s must be between 1 and %d", option.key, option.max)
				}
				*option.value = n
			}
		}
		if cfg.ForwardLimits.sessions*(1+cfg.ForwardLimits.udpQueue) > maxTailscaleBudget {
			return Config{}, fmt.Errorf("configured Tailscale sessions times (UDP queue + 1) must not exceed %d", maxTailscaleBudget)
		}

		cfg.BackingServicePorts = getenv("BACKING_SERVICE_PORTS")
		if cfg.BackingServicePorts == "" {
			return Config{}, errors.New("BACKING_SERVICE_PORTS is required for tailscale provider")
		}

	case providerPlayit:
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
