package transcript

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestStoreLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcripts.db")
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

	msgs, err := st.ListMessages(ctx, "demo", "alice", "", 10)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("ListMessages: %v, len=%d", err, len(msgs))
	}
	if msgs[0].Role != "user" || msgs[1].Content != "done!" {
		t.Fatalf("unexpected messages: %+v", msgs)
	}
}
