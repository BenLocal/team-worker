package transcript

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func TestStoreLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "release#1", "transcripts.db")
	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	if info, err := os.Stat(path); err != nil {
		t.Fatalf("Stat transcript db: %v", err)
	} else if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("transcript db mode = %#o, want 0600", mode)
	}

	ctx := context.Background()
	if err := st.UpsertSession(ctx, Session{
		Team:         "demo",
		Agent:        "alice",
		RunID:        "run-1",
		ThreadID:     "thr-1",
		Model:        "gpt-5",
		Cwd:          "/tmp/ws",
		Instructions: "v1 instructions",
	}); err != nil {
		t.Fatalf("UpsertSession: %v", err)
	}

	if err := st.UpdateInstructions(ctx, "demo", "alice", "run-1", "v2 instructions"); err != nil {
		t.Fatalf("UpdateInstructions: %v", err)
	}

	if err := st.AppendMessage(ctx, Message{
		Team: "demo", Agent: "alice", RunID: "run-1", ThreadID: "thr-1",
		TurnID: "turn-1", Role: "user", Kind: "prompt", Content: "start task",
	}); err != nil {
		t.Fatalf("AppendMessage 1: %v", err)
	}
	if err := st.AppendMessage(ctx, Message{
		Team: "demo", Agent: "alice", RunID: "run-1", ThreadID: "thr-1",
		TurnID: "turn-1", ItemID: "item-1", Role: "assistant", Kind: "agentMessage", Content: "done!",
	}); err != nil {
		t.Fatalf("AppendMessage 2: %v", err)
	}

	if err := st.EndSession(ctx, "demo", "alice", "run-1"); err != nil {
		t.Fatalf("EndSession: %v", err)
	}

	sessions, err := st.ListSessions(ctx, "demo", "alice", 10)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("ListSessions: %v, len=%d", err, len(sessions))
	}
	if sessions[0].Instructions != "v2 instructions" || sessions[0].EndedAt == "" {
		t.Fatalf("unexpected session: %+v", sessions[0])
	}

	summaries, err := st.ListSessionSummaries(ctx, "demo", "alice", 10)
	if err != nil || len(summaries) != 1 {
		t.Fatalf("ListSessionSummaries: %v, len=%d", err, len(summaries))
	}
	if summaries[0].Instructions != "" || summaries[0].ThreadID != "thr-1" {
		t.Fatalf("summary should omit instructions: %+v", summaries[0])
	}

	msgs, err := st.ListMessages(ctx, "demo", "alice", "", 10)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("ListMessages: %v, len=%d", err, len(msgs))
	}
	if msgs[0].Role != "user" || msgs[1].Content != "done!" {
		t.Fatalf("unexpected messages: %+v", msgs)
	}
}

func TestAppendTruncatesOversizedContentSafely(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "transcripts.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	hugeTool := "HEAD-" + strings.Repeat("中文输出日志", 12000) + "-TAIL"
	if err := st.AppendMessage(ctx, Message{
		Team: "demo", Agent: "alice", RunID: "run-1", ThreadID: "thr-1",
		Role: "tool", Kind: "commandExecution", Content: hugeTool,
	}); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}

	msgs, err := st.ListMessages(ctx, "demo", "alice", "", 10)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("ListMessages: %v, len=%d", err, len(msgs))
	}
	got := msgs[0].Content
	if len(got) > MaxToolContentBytes+64 {
		t.Fatalf("truncated length = %d, exceeds cap %d", len(got), MaxToolContentBytes)
	}
	if !utf8.ValidString(got) {
		t.Fatal("truncated content broke UTF-8 boundary")
	}
	if !strings.HasPrefix(got, "HEAD-") || !strings.HasSuffix(got, "-TAIL") || !strings.Contains(got, "[truncated ") {
		t.Fatalf("expected head, tail, and marker; got len=%d", len(got))
	}
}

func TestMaintainPrunesMessagesTrimsLegacyAndConcurrentReads(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "transcripts.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	oldTS := time.Now().UTC().Add(-60 * 24 * time.Hour).Format(time.RFC3339Nano)
	if err := st.UpsertSession(ctx, Session{
		Team: "demo", Agent: "alice", RunID: "run-old", ThreadID: "thr-old", StartedAt: oldTS, EndedAt: oldTS,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertSession(ctx, Session{
		Team: "demo", Agent: "alice", RunID: "run-new", ThreadID: "thr-new",
	}); err != nil {
		t.Fatal(err)
	}

	for i := range 25 {
		if err := st.AppendMessage(ctx, Message{
			Team: "demo", Agent: "alice", RunID: "run-new", ThreadID: "thr-new",
			Role: "assistant", Kind: "agentMessage", Content: fmt.Sprintf("msg-%02d", i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Insert one oversized legacy tool message directly to verify Maintain trims it.
	legacyHuge := "LEGACY-" + strings.Repeat("x", MaxToolContentBytes+5000) + "-END"
	if _, err := st.db.ExecContext(ctx, `
INSERT INTO messages (team, agent, run_id, thread_id, role, kind, content, metadata, created_at)
VALUES ('demo', 'alice', 'run-new', 'thr-new', 'tool', 'commandExecution', ?, '{}', ?)
`, legacyHuge, nowTS()); err != nil {
		t.Fatal(err)
	}

	stats, err := st.Maintain(ctx, 10, 30*24*time.Hour, 0)
	if err != nil {
		t.Fatalf("Maintain: %v", err)
	}
	if stats.MessagesDeleted != 16 || stats.MessagesTruncated != 1 || stats.SessionsDeleted != 1 {
		t.Fatalf("unexpected maintain stats: %+v", stats)
	}

	msgs, err := st.ListMessages(ctx, "demo", "alice", "", 50)
	if err != nil || len(msgs) != 10 {
		t.Fatalf("after prune len = %d (%v), want 10", len(msgs), err)
	}
	last := msgs[len(msgs)-1]
	if last.Role != "tool" || len(last.Content) > MaxToolContentBytes+64 || !strings.Contains(last.Content, "[truncated ") {
		t.Fatalf("legacy oversized message not trimmed: len=%d", len(last.Content))
	}

	sessions, err := st.ListSessionSummaries(ctx, "demo", "alice", 10)
	if err != nil || len(sessions) != 1 || sessions[0].RunID != "run-new" {
		t.Fatalf("unexpected sessions after prune: %+v (%v)", sessions, err)
	}

	// Verify concurrent writes and reads under WAL pool.
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Go(func() {
			for i := range 15 {
				_ = st.AppendMessage(ctx, Message{
					Team: "demo", Agent: "alice", RunID: "run-new", ThreadID: "thr-new",
					Role: "assistant", Kind: "agentMessage", Content: fmt.Sprintf("w%d-%d", g, i),
				})
				_, _ = st.ListMessages(ctx, "demo", "alice", "thr-new", 20)
			}
		})
	}
	wg.Wait()
}

func TestRunReplayFiltersResumedThreadsAndPreservesRecentRuns(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "replay.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := t.Context()
	start, end := "2025-10-01T00:00:00Z", "2025-10-01T00:00:05Z"
	for _, id := range []string{"pruned", "older", "newer"} {
		if err := st.UpsertSession(ctx, Session{
			Team: "demo", Agent: "alice", RunID: id, ThreadID: "resumed", StartedAt: start, EndedAt: end,
		}); err != nil {
			t.Fatal(err)
		}
		for _, item := range []struct{ kind, content, at string }{
			{"turnStarted", "", start}, {"prompt", id, start}, {"agentMessage", id, end}, {"turnCompleted", "completed", end},
		} {
			if err := st.AppendMessage(ctx, Message{
				Team: "demo", Agent: "alice", RunID: id, ThreadID: "resumed", TurnID: "same-turn",
				Role: "system", Kind: item.kind, Content: item.content, CreatedAt: item.at,
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := st.Maintain(ctx, 1, 24*time.Hour, 2); err != nil {
		t.Fatal(err)
	}
	filter := MessageFilter{ThreadID: "resumed", RunID: "older", Limit: 2}
	latest, cursor, err := st.ReadMessages(ctx, "demo", "alice", filter)
	if err != nil || cursor <= 0 || len(latest) != 2 || latest[0].Content != "older" || latest[1].Kind != "turnCompleted" {
		t.Fatalf("latest page: %+v, next cursor %d, %v", latest, cursor, err)
	}
	times, err := st.TurnTimings(ctx, "demo", "alice", filter.RunID, latest)
	if got := times["same-turn"]; err != nil || got.StartedAt != start || got.EndedAt != end || got.Status != "completed" {
		t.Fatalf("turn timing with start on older page: %+v, %v", times, err)
	}
	filter.BeforeID = cursor
	older, cursor, err := st.ReadMessages(ctx, "demo", "alice", filter)
	if err != nil || cursor != 0 || len(older) != 2 || older[0].Kind != "turnStarted" || older[1].Content != "older" || older[1].ID >= latest[0].ID {
		t.Fatalf("older page: %+v, next cursor %d, %v", older, cursor, err)
	}
	sessions, err := st.ListSessionSummaries(ctx, "demo", "alice", 20)
	if err != nil || len(sessions) != 2 || sessions[1].RunID != "older" {
		t.Fatalf("protected session summaries: %+v, %v", sessions, err)
	}
	removed, _, err := st.ReadMessages(ctx, "demo", "alice", MessageFilter{RunID: "pruned"})
	if err != nil || len(removed) != 0 {
		t.Fatalf("unprotected old messages: %+v, %v", removed, err)
	}
	recent, err := st.ListMessages(ctx, "demo", "alice", "resumed", 20)
	if err != nil || len(recent) != 4 {
		t.Fatalf("thread history should hide turn markers: %+v, %v", recent, err)
	}
}
