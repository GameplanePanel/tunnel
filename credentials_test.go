package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// -----------------------------------------------------------------------
// readCredentials tests
// -----------------------------------------------------------------------

// withCredentialsDir repoints the package-level credentialsDir var at dir
// for the duration of the test, restoring the original afterward. This is
// what lets readCredentials be exercised end-to-end without touching the
// real /etc/gameplane/tunnel-auth mount.
func withCredentialsDir(t *testing.T, dir string) {
	t.Helper()
	orig := credentialsDir
	credentialsDir = dir
	t.Cleanup(func() { credentialsDir = orig })
}

func TestReadCredentialsSuccess(t *testing.T) {
	tests := []struct {
		tunnelType string
		keyName    string
	}{
		{"frp", "token"},
		{"tailscale", "authKey"},
		{"playit", "secretKey"},
	}

	for _, tt := range tests {
		t.Run(tt.tunnelType, func(t *testing.T) {
			tmpdir := t.TempDir()
			withCredentialsDir(t, tmpdir)

			credPath := filepath.Join(tmpdir, tt.keyName)
			// Leading/trailing whitespace should be trimmed, as it commonly
			// is when a Secret value ends in a trailing newline.
			if err := os.WriteFile(credPath, []byte("  test-value\n"), 0o600); err != nil {
				t.Fatalf("write test credential: %v", err)
			}

			got, err := readCredentials(Config{TunnelType: tt.tunnelType})
			if err != nil {
				t.Fatalf("readCredentials() error = %v", err)
			}
			if got != "test-value" {
				t.Errorf("readCredentials() = %q, want %q", got, "test-value")
			}
		})
	}
}

func TestReadCredentialsMissingFile(t *testing.T) {
	tmpdir := t.TempDir() // empty; no credential files written

	withCredentialsDir(t, tmpdir)

	_, err := readCredentials(Config{TunnelType: "tailscale"})
	if err == nil || !strings.Contains(err.Error(), "read credential") {
		t.Errorf("readCredentials() error = %v, want credential read error", err)
	}
}

func TestReadCredentialsKeyNames(t *testing.T) {
	tests := []struct {
		tunnelType  string
		expectedKey string
	}{
		{"frp", "token"},
		{"tailscale", "authKey"},
		{"playit", "secretKey"},
	}

	tmpdir := t.TempDir() // empty; every lookup below is expected to fail
	withCredentialsDir(t, tmpdir)

	for _, tt := range tests {
		t.Run(tt.tunnelType, func(t *testing.T) {
			_, err := readCredentials(Config{TunnelType: tt.tunnelType})
			if err == nil {
				t.Fatal("expected error for missing credential file")
			}
			if !strings.Contains(err.Error(), tt.expectedKey) {
				t.Errorf("error should mention key name %q, got %v", tt.expectedKey, err)
			}
		})
	}
}

func TestReadCredentialsUnknownTunnelType(t *testing.T) {
	_, err := readCredentials(Config{TunnelType: "bogus"})
	if err == nil || !strings.Contains(err.Error(), "unknown tunnel type") {
		t.Errorf("readCredentials() error = %v, want unknown tunnel type error", err)
	}
}

func TestWritePrivateFileReplacesSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	path := filepath.Join(dir, "secret")

	if err := os.WriteFile(target, []byte("original"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	if err := writePrivateFile(path, []byte("x")); err != nil {
		t.Fatalf("writePrivateFile() error = %v", err)
	}

	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if string(got) != "original" {
		t.Errorf("symlink target was modified: %q", got)
	}

	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat path: %v", err)
	}
	if !info.Mode().IsRegular() {
		t.Errorf("path mode = %v, want regular file", info.Mode())
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("path permissions = %o, want 600", perm)
	}
}
