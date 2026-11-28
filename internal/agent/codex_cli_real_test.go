package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCodexInstallDoesNotOverwriteUnrelatedBinary(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", dir)
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	_, err := installCodexCLI(context.Background())
	if err == nil || !strings.Contains(err.Error(), "现有 Codex") {
		t.Fatalf("unexpected: %v", err)
	}
}

func TestCodexInstallActualMirror(t *testing.T) {
	if os.Getenv("WORKDECK_INSTALL_INTEGRATION") != "1" {
		t.Skip("requires mirror access")
	}
	if os.Geteuid() == 0 {
		t.Skip("must use a non-root test user")
	}
	home := t.TempDir()
	bin := filepath.Join(home, ".local/bin")
	if err := os.MkdirAll(bin, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", bin)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	version, err := installCodexCLI(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(ctx, filepath.Join(bin, "codex"), "--version").Output()
	if err != nil || strings.TrimSpace(string(out)) != "codex-cli "+version {
		t.Fatalf("installed version: %s %v", out, err)
	}
	again, err := installCodexCLI(ctx)
	if err != nil || again != version {
		t.Fatalf("repeat installation: %s %v", again, err)
	}
}
