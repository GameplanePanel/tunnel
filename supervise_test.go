package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestIsUnrecoverableStartPermissionError(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root can execute any file; no permission error to observe")
	}
	path := filepath.Join(t.TempDir(), "relay")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := exec.CommandContext(t.Context(), path).Run()
	if err == nil {
		t.Fatal("starting a non-executable file succeeded")
	}
	if !isUnrecoverable(err) {
		t.Errorf("isUnrecoverable(%v) = false, want true", err)
	}
	wrapped := fmt.Errorf("start relay: %w", err)
	if !isUnrecoverable(wrapped) {
		t.Errorf("isUnrecoverable(%v) = false, want true", wrapped)
	}
}

func TestIsUnrecoverableWrappedExitCode(t *testing.T) {
	t.Parallel()
	err := fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", exitError(t, 126)))
	if !isUnrecoverable(err) {
		t.Errorf("isUnrecoverable(%v) = false, want true", err)
	}
}

func TestIsUnrecoverableMissingBinaryRetries(t *testing.T) {
	t.Parallel()
	err := exec.CommandContext(t.Context(), filepath.Join(t.TempDir(), "missing")).Run()
	if err == nil {
		t.Fatal("starting a missing binary succeeded")
	}
	if isUnrecoverable(err) {
		t.Errorf("isUnrecoverable(%v) = true, want false (ENOENT is retried)", err)
	}
}

func TestIsUnrecoverableIgnoresMessageText(t *testing.T) {
	t.Parallel()
	if isUnrecoverable(errors.New("exit status 126")) {
		t.Error("plain error whose text mentions exit status 126 must not be unrecoverable")
	}
}
