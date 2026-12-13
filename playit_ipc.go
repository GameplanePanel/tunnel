package main

// Playit address discovery (F-174, OD-026 option a).
//
// playit.gg assigns a tunnel's public address server-side, so -- unlike frp
// and Tailscale, whose addresses the operator computes from the spec -- the
// supervisor has to learn it at runtime and report it back. This file is the
// client for playitd's local IPC control socket, which reports the assigned
// addresses; playit_reporter.go polls it and patches them into the
// GameServer's status.tunnelEndpoints. The operator validates those entries
// (validatePlayitEndpoints in
// operator/internal/controller/gameserver_status.go) and merges them into
// status.endpoints, exactly like the endpoints it computes for frp/tailscale.
//
// IPC protocol, established from playit-cloud/playit-agent at the pinned
// v1.0.10 (packages/playit-ipc/src/ipc.rs + model.rs, and
// packages/playitd/src/ipc_server.rs):
//
//   - Transport: a Unix-domain stream socket at the path given by playitd's
//     --socket-path flag (default /run/playit/playitd.sock on Linux, which a
//     non-root distroless container cannot create -- hence the explicit
//     /tmp path below). playitd chmods it 0660 owned by its own uid, so this
//     supervisor (same uid 65532) can connect.
//   - Framing: newline-delimited JSON (tokio LinesCodec), one object per line.
//   - On connect the server immediately writes a hello frame:
//     {"message_kind":"hello","data":{"protocol":{"ipc_version":2,"capabilities":[...]}}}
//   - Client request: {"ipc_version":2,"request_id":N,"request":{"type":"get_state"}}
//   - Server response:
//     {"message_kind":"response","data":{"ipc_version":2,"request_id":N,
//     "response":{"type":"state","data":<AgentLifecycle>}}}
//     where AgentLifecycle is {"state":"starting"} (and other unit states) or
//     {"state":"running","data":{"tunnels":[{"display_address":"host:port",
//     "destination":"ip:port","is_disabled":false,"disabled_reason":null}],...}}.
//     An error is {"type":"error","data":{"code":...,"message":...}}.
//   - Event frames ("message_kind":"event") are only sent after a subscribe
//     request, which this client never makes; they are skipped defensively.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

const (
	// playitSocketPath is the IPC socket playitd is told to listen on via
	// --socket-path. A compile-time constant for the same G204 reason as
	// the other fixed paths in main.go.
	playitSocketPath = "/tmp/gameplane-tunnel-playitd.sock"

	// playitIPCVersion is playit-ipc's IPC_VERSION at v1.0.10. A server that
	// reports another version is treated as an error rather than guessed at.
	playitIPCVersion = 2

	// playitIOTimeout bounds one whole query (dial, hello, request, reply).
	playitIOTimeout = 5 * time.Second

	// playitMaxFrameBytes caps one JSON line; a state frame is a few KiB.
	playitMaxFrameBytes = 1 << 20
)

// playitTunnel is one entry of AgentState.tunnels.
type playitTunnel struct {
	DisplayAddress string `json:"display_address"`
	Destination    string `json:"destination"`
	IsDisabled     bool   `json:"is_disabled"`
}

// playitState is the decoded result of one get_state query.
type playitState struct {
	// Phase is the AgentLifecycle state tag ("running", "starting", ...).
	Phase   string
	Tunnels []playitTunnel
}

// queryPlayitState connects to playitd's IPC socket, performs one get_state
// request, and returns the decoded lifecycle.
func queryPlayitState(ctx context.Context, socketPath string) (playitState, error) {
	ctx, cancel := context.WithTimeout(ctx, playitIOTimeout)
	defer cancel()

	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return playitState{}, fmt.Errorf("dial playitd socket %s: %w", socketPath, err)
	}
	defer func() { _ = conn.Close() }()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return playitState{}, fmt.Errorf("set playitd socket deadline: %w", err)
		}
	}

	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 0, 64*1024), playitMaxFrameBytes)

	var hello struct {
		MessageKind string `json:"message_kind"`
		Data        struct {
			Protocol struct {
				IPCVersion int `json:"ipc_version"`
			} `json:"protocol"`
		} `json:"data"`
	}
	if err := readFrame(sc, &hello); err != nil {
		return playitState{}, fmt.Errorf("read playitd hello: %w", err)
	}
	if hello.MessageKind != "hello" {
		return playitState{}, fmt.Errorf("playitd sent %q frame, want hello", hello.MessageKind)
	}
	if hello.Data.Protocol.IPCVersion != playitIPCVersion {
		return playitState{}, fmt.Errorf("playitd IPC version %d, want %d", hello.Data.Protocol.IPCVersion, playitIPCVersion)
	}

	const requestID = 1
	req, err := json.Marshal(map[string]any{
		"ipc_version": playitIPCVersion,
		"request_id":  requestID,
		"request":     map[string]string{"type": "get_state"},
	})
	if err != nil {
		return playitState{}, fmt.Errorf("encode get_state request: %w", err)
	}
	if _, err := conn.Write(append(req, '\n')); err != nil {
		return playitState{}, fmt.Errorf("write get_state request: %w", err)
	}

	for {
		var frame struct {
			MessageKind string `json:"message_kind"`
			Data        struct {
				IPCVersion int `json:"ipc_version"`
				RequestID  int `json:"request_id"`
				Response   struct {
					Type string          `json:"type"`
					Data json.RawMessage `json:"data"`
				} `json:"response"`
			} `json:"data"`
		}
		if err := readFrame(sc, &frame); err != nil {
			return playitState{}, fmt.Errorf("read get_state response: %w", err)
		}
		if frame.MessageKind == "event" {
			continue
		}
		if frame.MessageKind != "response" {
			return playitState{}, fmt.Errorf("playitd sent unexpected %q frame", frame.MessageKind)
		}
		if frame.Data.RequestID != requestID {
			return playitState{}, fmt.Errorf("playitd response id %d, want %d", frame.Data.RequestID, requestID)
		}
		return decodePlayitResponse(frame.Data.Response.Type, frame.Data.Response.Data)
	}
}

// readFrame reads one newline-delimited JSON frame into v.
func readFrame(sc *bufio.Scanner, v any) error {
	if !sc.Scan() {
		if err := sc.Err(); err != nil {
			return fmt.Errorf("scan frame: %w", err)
		}
		return io.ErrUnexpectedEOF
	}
	if err := json.Unmarshal(sc.Bytes(), v); err != nil {
		return fmt.Errorf("decode frame: %w", err)
	}
	return nil
}

// decodePlayitResponse turns a ServiceResponse body into a playitState.
func decodePlayitResponse(respType string, data json.RawMessage) (playitState, error) {
	switch respType {
	case "state":
		var lifecycle struct {
			State string `json:"state"`
			Data  struct {
				Tunnels []playitTunnel `json:"tunnels"`
			} `json:"data"`
		}
		// Unit lifecycle states carry no "data"; error states carry a
		// ServiceError object there, which the anonymous struct above simply
		// decodes to zero tunnels.
		if err := json.Unmarshal(data, &lifecycle); err != nil {
			return playitState{}, fmt.Errorf("decode playitd lifecycle: %w", err)
		}
		if lifecycle.State == "" {
			return playitState{}, errors.New("playitd lifecycle has no state")
		}
		return playitState{Phase: lifecycle.State, Tunnels: lifecycle.Data.Tunnels}, nil
	case "error":
		var svcErr struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(data, &svcErr); err != nil {
			return playitState{}, fmt.Errorf("decode playitd error: %w", err)
		}
		return playitState{}, fmt.Errorf("playitd error %s: %s", svcErr.Code, svcErr.Message)
	default:
		return playitState{}, fmt.Errorf("playitd sent unexpected %q response to get_state", respType)
	}
}
