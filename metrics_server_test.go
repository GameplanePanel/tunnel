package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testAuthority issues certificates the way Gameplane's operator does.
type testAuthority struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newTestAuthority(t *testing.T) *testAuthority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "gameplane-ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &testAuthority{cert: cert, key: key}
}

// folder writes a certificate with the given identity, "" for none, the way
// its Secret is mounted.
func (a *testAuthority) folder(t *testing.T, identity string) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(2), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	if identity != "" {
		uri, err := url.Parse(identity)
		if err != nil {
			t.Fatal(err)
		}
		template.URIs = []*url.URL{uri}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, a.cert, key.Public(), a.key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, block := range map[string]*pem.Block{
		certFile: {Type: "CERTIFICATE", Bytes: der}, keyFile: {Type: "PRIVATE KEY", Bytes: keyDER},
		caFile: {Type: "CERTIFICATE", Bytes: a.cert.Raw},
	} {
		if err := os.WriteFile(filepath.Join(dir, name), pem.EncodeToMemory(block), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const (
	monitoringIdentity = "spiffe://gameplane.internal/ns/gameplane-system/part/monitoring"
	tunnelIdentity     = "spiffe://gameplane.internal/ns/games/server/mc/part/tunnel"
)

func TestMetricsNeedTheMonitoringCertificate(t *testing.T) {
	t.Parallel()
	authority := newTestAuthority(t)
	own := authority.folder(t, tunnelIdentity)
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := newRelayMetricsServer(own, &relayHealth{})
	go func() { _ = server.ServeTLS(listener, "", "") }()
	t.Cleanup(func() { _ = server.Close() })

	trusted := x509.NewCertPool()
	trusted.AddCert(authority.cert)
	get := func(path, folder string) (int, string, error) {
		config := &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: trusted}
		if folder != "" {
			cert, err := tls.LoadX509KeyPair(filepath.Join(folder, certFile), filepath.Join(folder, keyFile))
			if err != nil {
				t.Fatal(err)
			}
			config.Certificates = []tls.Certificate{cert}
		}
		client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true, TLSClientConfig: config}}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+listener.Addr().String()+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, "", err
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body), err
	}

	scraper := authority.folder(t, monitoringIdentity)
	if status, body, err := get("/metrics", scraper); err != nil || status != http.StatusOK || !strings.Contains(body, "gameplane_tunnel_ready 0\n") {
		t.Errorf("a scrape: %d, %v\n%s", status, err, body)
	}
	if status, _, err := get("/healthz", scraper); err != nil || status != http.StatusNotFound {
		t.Errorf("another path: %d, %v, want 404", status, err)
	}
	for name, folder := range map[string]string{
		"no certificate": "", "another part": authority.folder(t, tunnelIdentity), "no identity": authority.folder(t, ""),
		"another install": newTestAuthority(t).folder(t, monitoringIdentity),
	} {
		if _, _, err := get("/metrics", folder); err == nil {
			t.Errorf("%s was let in", name)
		}
	}
	_, body, err := get("/metrics", scraper)
	if err != nil {
		t.Fatal(err)
	}
	for reason, count := range map[string]int{refusedNoCertificate: 1, refusedUnknownAuthority: 1, refusedExpired: 0, refusedRole: 2} {
		if want := fmt.Sprintf("gameplane_tls_refused_callers_total{reason=%q} %d\n", reason, count); !strings.Contains(body, want) {
			t.Errorf("the metrics lack %q:\n%s", want, body)
		}
	}

	if err := os.Remove(filepath.Join(own, keyFile)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := get("/metrics", scraper); err == nil {
		t.Error("a missing key did not fail the handshake")
	}
}

func TestNoCertificateFolderMeansNoMetricsPort(t *testing.T) {
	t.Parallel()
	startRelayMetrics(t.Context(), "", &relayHealth{})()
}

func TestHealthPortSaysNothingElse(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		method, path string
		status       int
		body         string
	}{
		{http.MethodGet, "/healthz", http.StatusOK, "ok"},
		{http.MethodGet, "/readyz?x=1", http.StatusServiceUnavailable, "not ok"},
		{http.MethodPost, "/healthz", http.StatusMethodNotAllowed, ""},
		{http.MethodGet, "/metrics", http.StatusNotFound, ""},
		{http.MethodGet, "/status", http.StatusNotFound, ""},
	} {
		answer := httptest.NewRecorder()
		relayHealthHandler(&relayHealth{}).ServeHTTP(answer, httptest.NewRequestWithContext(t.Context(), test.method, test.path, nil))
		if answer.Code != test.status || answer.Body.String() != test.body {
			t.Errorf("%s %s: %d %q", test.method, test.path, answer.Code, answer.Body)
		}
	}
}
