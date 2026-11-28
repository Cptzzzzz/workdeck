package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestInspectCodexCLI(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	status, err := inspectCodexCLI(context.Background())
	if err != nil || status.Installed {
		t.Fatalf("missing: %#v %v", status, err)
	}
	path := filepath.Join(dir, "codex")
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho 'codex-cli 1.2.3'\n"), 0755); err != nil {
		t.Fatal(err)
	}
	status, err = inspectCodexCLI(context.Background())
	if err != nil || !status.Installed || status.Version != "1.2.3" {
		t.Fatalf("installed: %#v %v", status, err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err = inspectCodexCLI(context.Background()); err == nil {
		t.Fatal("expected broken executable error")
	}
}
