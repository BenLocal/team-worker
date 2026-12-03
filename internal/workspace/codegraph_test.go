package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitCodeGraphIndexesCodeWorktreeAndKeepsTrackedIgnore(t *testing.T) {
	ctx := context.Background()
	binDir := t.TempDir()
	log := filepath.Join(binDir, "calls")
	program := `#!/bin/sh
set -eu
printf '%s|%s\n' "$PWD" "$*" >> "$CODEGRAPH_TEST_LOG"
mkdir -p .codegraph
: > .codegraph/codegraph.db
`
	if err := os.WriteFile(filepath.Join(binDir, "codegraph"), []byte(program), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CODEGRAPH_TEST_LOG", log)

	root := newRepo(t, "app")
	path := filepath.Join(t.TempDir(), "docs")
	if _, err := Create(ctx, root, path, "docs", "main"); err != nil {
		t.Fatal(err)
	}
	if err := InitCodeGraph(ctx, path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatalf("documentation-only worktree tried to initialize CodeGraph: %v", err)
	}

	write(t, filepath.Join(root, "demo.go"), "package demo\n")
	mustGit(t, root, "add", "demo.go")
	mustGit(t, root, "commit", "-qm", "add code")
	plain := filepath.Join(t.TempDir(), "plain")
	if _, err := Create(ctx, root, plain, "plain", "main"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := InitCodeGraph(ctx, plain); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, ".codegraph")); !os.IsNotExist(err) {
		t.Fatalf("the main checkout was indexed: %v", err)
	}

	if err := os.Mkdir(filepath.Join(root, ".codegraph"), 0o755); err != nil {
		t.Fatal(err)
	}
	const ignore = "*\n!.gitignore\n"
	write(t, filepath.Join(root, ".codegraph", ".gitignore"), ignore)
	mustGit(t, root, "add", ".codegraph/.gitignore")
	mustGit(t, root, "commit", "-qm", "record index ignore rules")
	tracked := filepath.Join(t.TempDir(), "tracked")
	if _, err := Create(ctx, root, tracked, "tracked", "main"); err != nil {
		t.Fatal(err)
	}
	if err := InitCodeGraph(ctx, tracked); err != nil {
		t.Fatal(err)
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(string(calls)), realPath(plain)+"|init --yes\n"+realPath(tracked)+"|init --yes"; got != want {
		t.Fatalf("CodeGraph invocations = %q, want %q", got, want)
	}
	for _, path := range []string{plain, tracked} {
		if got := mustGit(t, path, "status", "--porcelain"); got != "" {
			t.Fatalf("index changed %s: %s", path, got)
		}
	}
}
