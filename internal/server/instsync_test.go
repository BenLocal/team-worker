package server

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/benlocal/team-worker/internal/store"
)

// TestInstructionSyncCoalescesPerAgent checks that edits during a running
// sync lead to exactly one more sync of that agent, never to two at once.
func TestInstructionSyncCoalescesPerAgent(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := New(st, nil)
	release := make(chan struct{})
	var mu sync.Mutex
	calls, active, overlap := 0, 0, false
	srv.instSync.sync = func(ctx context.Context, team, name, user string) {
		mu.Lock()
		calls++
		active++
		overlap = overlap || active > 1
		first := calls == 1
		mu.Unlock()
		if first {
			<-release
		}
		mu.Lock()
		active--
		mu.Unlock()
	}
	srv.queueAgentInstructions("demo", "alice", "")
	for range 5 {
		srv.queueAgentInstructions("demo", "alice", "")
	}
	close(release)
	deadline := time.Now().Add(3 * time.Second)
	for {
		srv.instSync.mu.Lock()
		done := !srv.instSync.running["demo/alice"]
		srv.instSync.mu.Unlock()
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("sync did not finish")
		}
		time.Sleep(5 * time.Millisecond)
	}
	srv.Close()
	mu.Lock()
	defer mu.Unlock()
	if calls != 2 || overlap {
		t.Fatalf("calls = %d, overlap = %v; want 2 sequential syncs", calls, overlap)
	}
}
