package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io/fs"
	"math/big"
	"os"
	"strings"
	"testing"
	"time"
)

// testCA returns a self-signed certificate and its private key as PEM.
func testCA(t *testing.T) (certPEM, keyPEM string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test frp CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
}

func frpCAEnv(ca string) func(string) string {
	return stubEnv(map[string]string{
		"GAMESERVER_NAME":      "my-server",
		"GAMESERVER_NAMESPACE": "games",
		"TUNNEL_TYPE":          "frp",
		"FRP_SERVER_ADDR":      "frp.example.com",
		"FRP_CA_CERTIFICATE":   ca,
		"BACKING_SERVICE_DNS":  "my-server.games.svc",
		"BACKING_SERVICE_PORT": "game:25565:30000:tcp",
	})
}

func TestLoadConfigFrpCACertificate(t *testing.T) {
	cert, key := testCA(t)
	other, _ := testCA(t)
	broken := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not DER")}))

	for _, tc := range []struct{ name, in, want string }{
		{"unset", "", ""},
		{"one certificate", cert, cert},
		{"surrounding text is dropped", "{{ comment }}\n" + cert + "\ntrailing", cert},
		{"bundle", cert + other, cert + other},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := loadConfig(frpCAEnv(tc.in))
			if err != nil {
				t.Fatalf("loadConfig() error = %v", err)
			}
			if cfg.FrpCACertificate != tc.want {
				t.Errorf("FrpCACertificate = %q, want %q", cfg.FrpCACertificate, tc.want)
			}
		})
	}

	for _, tc := range []struct{ name, in string }{
		{"not PEM", "hello"},
		{"whitespace only", " \n"},
		{"unparseable certificate", broken},
		{"private key", key},
		{"certificate followed by private key", cert + key},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadConfig(frpCAEnv(tc.in))
			if err == nil || !strings.Contains(err.Error(), "FRP_CA_CERTIFICATE") {
				t.Fatalf("loadConfig() error = %v, want an FRP_CA_CERTIFICATE error", err)
			}
		})
	}
}

func TestRenderFrpConfigCACertificate(t *testing.T) {
	cert, _ := testCA(t)
	_ = os.Remove(frpCAPath)
	t.Cleanup(func() {
		_ = os.Remove(frpCAPath)
		_ = os.Remove(frpConfigPath)
	})

	render := func(ca string) string {
		t.Helper()
		cfg, err := loadConfig(frpCAEnv(ca))
		if err != nil {
			t.Fatal(err)
		}
		path, err := renderFrpConfig(cfg, "test-token")
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}

	if got := render(""); strings.Contains(got, "transport.tls") {
		t.Errorf("config without a CA sets transport.tls:\n%s", got)
	}
	if _, err := os.Stat(frpCAPath); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("CA file exists without a CA: %v", err)
	}

	got := render(cert)
	line := `transport.tls.trustedCaFile = "` + frpCAPath + `"`
	at := strings.Index(got, line)
	if at < 0 {
		t.Fatalf("config missing %s:\n%s", line, got)
	}
	// After the first [[proxies]] table the key would belong to that proxy.
	if at > strings.Index(got, "[[proxies]]") {
		t.Errorf("trustedCaFile is rendered inside a proxy table:\n%s", got)
	}
	data, err := os.ReadFile(frpCAPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != cert {
		t.Errorf("CA file = %q, want %q", data, cert)
	}
}
