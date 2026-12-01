package spawn

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benlocal/team-worker/internal/model"
)

func TestBuildRejectsTmuxAndSupportsAppServer(t *testing.T) {
	dir := t.TempDir()
	mockCodex := filepath.Join(dir, "codex")
	if err := os.WriteFile(mockCodex, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	if _, err := Build(Options{Backend: "tmux", Command: []string{"codex"}}); err == nil {
		t.Fatal("expected tmux backend to be rejected")
	}

	built, err := Build(Options{
		Backend: model.BackendAppServer,
		Command: []string{"codex", "--model", "gpt-5"},
		Team:    "demo",
		Agent:   "alice",
		Cwd:     dir,
	})
	if err != nil {
		t.Fatalf("Build app-server failed: %v", err)
	}
	if len(built.Plan.Args) < 4 || built.Plan.Args[0] != "codex" || built.Plan.Args[1] != "app-server" {
		t.Fatalf("unexpected Plan.Args: %v", built.Plan.Args)
	}
	if _, err := built.Start(); err == nil || !strings.Contains(err.Error(), "app-server") {
		t.Fatalf("expected Built.Start to direct callers to app-server manager, got %v", err)
	}
}
