package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// InitCodeGraph indexes a code checkout at its Git root when the CLI is available.
func InitCodeGraph(ctx context.Context, path string) error {
	bin, err := exec.LookPath("codegraph")
	if errors.Is(err, exec.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	root, err := Toplevel(ctx, path)
	if err != nil || root != realPath(path) {
		return nil
	}

	index := filepath.Join(root, ".codegraph")
	if info, err := os.Lstat(index); err == nil {
		// A worktree may refer to an existing index outside the checkout.
		if !info.IsDir() {
			return nil
		}
		if _, err := os.Lstat(filepath.Join(index, "codegraph.db")); !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	files, err := git(ctx, root, "ls-files", "-z")
	if err != nil {
		return err
	}
	if !hasCodeGraphSource(files) {
		return nil
	}

	if err := excludeCodeGraphData(ctx, root, index); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, bin, "init", "--yes")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "CODEGRAPH_TELEMETRY=0")
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("initialize CodeGraph: %w", err)
	}
	return nil
}

func excludeCodeGraphData(ctx context.Context, root, index string) error {
	if err := os.MkdirAll(index, 0o755); err != nil {
		return err
	}
	// Older CodeGraph releases have no --local-only flag. An ignore file that
	// ignores itself and other index files still keeps the worktree clean.
	ignore, err := os.OpenFile(filepath.Join(index, ".gitignore"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err == nil {
		_, writeErr := ignore.WriteString("*\n")
		if err := errors.Join(writeErr, ignore.Close()); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrExist) {
		return err
	}
	// A checkout can already have its own tracked ignore file.
	_, _, code, err := run(ctx, root, "check-ignore", "-q", "--", ".codegraph/codegraph.db")
	if err != nil {
		return err
	}
	if code != 0 {
		return errors.New("Git ignore rules do not exclude .codegraph/codegraph.db")
	}
	return nil
}

func hasCodeGraphSource(files string) bool {
	for name := range strings.SplitSeq(files, "\x00") {
		switch strings.ToLower(filepath.Ext(name)) {
		case ".go", ".rs", ".py", ".pyi", ".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx", ".mts", ".cts",
			".java", ".kt", ".kts", ".scala", ".c", ".h", ".cc", ".cpp", ".cxx", ".hh", ".hpp",
			".cs", ".swift", ".m", ".mm", ".rb", ".php", ".lua", ".dart", ".ex", ".exs", ".erl",
			".sh", ".bash", ".zsh", ".ps1", ".fish", ".sql", ".vue", ".svelte", ".html", ".css",
			".scss", ".tf", ".el", ".hs", ".ml", ".mli", ".jl", ".zig", ".r", ".fs", ".fsx":
			return true
		}
	}
	return false
}
