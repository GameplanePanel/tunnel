package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const (
	// relayMetricsAddr is where /metrics is served over mTLS (Pod TCP 9092).
	relayMetricsAddr = ":9092"

	// Files of the certificate folder, a mounted Secret.
	certFile = "tls.crt"
	keyFile  = "tls.key"
	caFile   = "ca.crt"
)

// Gameplane gives each of its parts a certificate that names the part in one
// URI, spiffe://gameplane.internal/ns/<namespace>/part/<role>. This is the
// reading half of Gameplane's pki module, which this repository does not
// import.
const (
	identityScheme = "spiffe"
	identityHost   = "gameplane.internal"
	monitoringRole = "monitoring"
)

// startRelayMetrics serves /metrics in the background, to the monitoring
// certificate of the same install only. Metrics never stop a relay: without a
// certificate folder there is no metrics port, and an unreadable one fails
// each scrape. The returned function stops the server and waits for it.
func startRelayMetrics(ctx context.Context, pkiDir string, h *relayHealth) func() {
	if pkiDir == "" {
		return func() {}
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", relayMetricsAddr)
	if err != nil {
		log.Printf("relay metrics are unavailable: %v", err)
		return func() {}
	}
	server := newRelayMetricsServer(pkiDir, h)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := server.ServeTLS(listener, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("relay metrics stopped: %v", err)
		}
	}()
	return func() { _ = server.Close(); <-done }
}

func newRelayMetricsServer(pkiDir string, h *relayHealth) *http.Server {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", relayMetrics(h))
	server := newRelayServer(mux)
	server.TLSConfig = &tls.Config{
		MinVersion: tls.VersionTLS13,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return nil, errors.New("no certificate was chosen for this connection")
		},
		GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
			return againIfMissing(func() (*tls.Config, error) { return monitoringTLS(pkiDir) })
		},
	}
	return server
}

// monitoringTLS is the configuration of one new connection. The files are read
// each time, so a renewed certificate needs no restart.
func monitoringTLS(dir string) (*tls.Config, error) {
	// Kubernetes swaps the "..data" link when it renews a mounted Secret.
	// Reading behind it keeps the three files from one generation.
	if generation, err := filepath.EvalSymlinks(filepath.Join(dir, "..data")); err == nil {
		dir = generation
	}
	files := map[string][]byte{}
	for _, name := range []string{certFile, keyFile, caFile} {
		data, err := fs.ReadFile(os.DirFS(dir), name)
		if err != nil {
			return nil, fmt.Errorf("certificate folder %s: %w", dir, err)
		}
		files[name] = data
	}
	cert, err := tls.X509KeyPair(files[certFile], files[keyFile])
	if err != nil {
		return nil, fmt.Errorf("certificate folder %s: %w", dir, err)
	}
	callers := x509.NewCertPool()
	if !callers.AppendCertsFromPEM(files[caFile]) {
		return nil, fmt.Errorf("certificate folder %s: %s holds no certificate", dir, caFile)
	}
	return &tls.Config{
		MinVersion:             tls.VersionTLS13,
		Certificates:           []tls.Certificate{cert},
		ClientCAs:              callers,
		ClientAuth:             tls.RequireAndVerifyClientCert,
		NextProtos:             []string{"h2", "http/1.1"},
		SessionTicketsDisabled: true,
		// The chain of the certificate is already verified here.
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 {
				return errors.New("no client certificate")
			}
			if role := roleOf(state.PeerCertificates[0]); role != monitoringRole {
				return fmt.Errorf("the role %q may not read the metrics", role)
			}
			return nil
		},
	}, nil
}

// roleOf returns the role a certificate names, or "".
func roleOf(cert *x509.Certificate) string {
	if len(cert.URIs) != 1 {
		return ""
	}
	uri := cert.URIs[0]
	if uri.Scheme != identityScheme || uri.Host != identityHost || uri.User != nil || uri.RawQuery != "" || uri.Fragment != "" {
		return ""
	}
	path := strings.Split(uri.Path, "/")
	if len(path) != 5 || path[0] != "" || path[1] != "ns" || path[2] == "" || path[3] != "part" {
		return ""
	}
	return path[4]
}
