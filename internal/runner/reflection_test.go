package runner

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/benlocal/team-worker/internal/model"
)

func TestPrepareBatchCommand(t *testing.T) {
	args, stdin := prepareBatchCommand([]string{"codex", "--model", "o3", "--no-daemon"}, "check it", true, false)
	want := []string{"codex", "--no-daemon", "exec", "--model", "o3", "--dangerously-bypass-approvals-and-sandbox", "check it"}
	if !slices.Equal(args, want) || stdin != "" {
		t.Fatalf("codex arg mode = (%v, %q), want (%v, \"\")", args, stdin, want)
	}

	args, stdin = prepareBatchCommand([]string{"codex", "--no-daemon", "--sandbox", "read-only"}, "big prompt", false, true)
	want = []string{"codex", "--no-daemon", "exec", "--sandbox", "read-only", "-"}
	if !slices.Equal(args, want) || stdin != "big prompt" {
		t.Fatalf("codex stdin mode = (%v, %q), want (%v, \"big prompt\")", args, stdin, want)
	}

	args, stdin = prepareBatchCommand([]string{"sh", "-c", "cat"}, "hello", true, false)
	want = []string{"sh", "-c", "cat"}
	if !slices.Equal(args, want) || stdin != "hello" {
		t.Fatalf("generic mode = (%v, %q), want (%v, \"hello\")", args, stdin, want)
	}
}

func TestReflectionCommandHonorsCancellation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := Reflect(ctx, model.ReflectionConfig{Command: []string{"sh", "-c", "sleep 30"}}, "Return an empty edits array.")
	if err == nil {
		t.Fatal("cancelled reflection succeeded")
	}
	if time.Since(started) > 3*time.Second {
		t.Fatal("reflection outlived its cancellation")
	}
}
