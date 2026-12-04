package server

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/runner"
	"github.com/benlocal/team-worker/internal/store"
)

func TestRestoreRunsConcurrentlyWithBoundedWorkersAndOrder(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "restore.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	st.Probe = func(model.Agent) (bool, bool) { return false, true }

	ctx := context.Background()
	if _, err := st.CreateTeam(ctx, store.CreateTeamInput{Name: "demo", LeaderName: "leader"}); err != nil {
		t.Fatal(err)
	}
	const total = 10
	for i := range total {
		name := fmt.Sprintf("w%02d", i)
		if _, err := st.AddMember(ctx, "demo", store.AddMemberInput{Name: name}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.RegisterAgent(ctx, model.Agent{
			Team: "demo", Name: name, RunID: fmt.Sprintf("run-%d", i), Backend: model.BackendAppServer,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.SaveSession(ctx, model.Session{
			Team: "demo", Agent: name, RunID: fmt.Sprintf("run-%d", i), Client: "codex",
			SessionID: fmt.Sprintf("thr-%d", i), Command: []string{"codex"}, Backend: model.BackendAppServer,
		}); err != nil {
			t.Fatal(err)
		}
	}

	srv := New(st, nil)
	var active, peak atomic.Int32
	srv.restoreResume = func(_ context.Context, _ runner.Env, in runner.ResumeRequest) (runner.Result, error) {
		cur := active.Add(1)
		for {
			prev := peak.Load()
			if cur <= prev || peak.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
		active.Add(-1)
		if in.Name == "w03" {
			return runner.Result{}, errors.New("boom")
		}
		return runner.Result{Status: "spawned"}, nil
	}

	out, err := srv.Restore(ctx)
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if len(out) != total {
		t.Fatalf("restored len = %d, want %d", len(out), total)
	}
	if got := peak.Load(); got < 2 || got > RestoreConcurrency {
		t.Fatalf("peak concurrency = %d, want between 2 and %d", got, RestoreConcurrency)
	}
	for i, r := range out {
		wantName := fmt.Sprintf("w%02d", i)
		if r.Agent != wantName {
			t.Fatalf("out[%d].Agent = %q, want %q", i, r.Agent, wantName)
		}
		if wantName == "w03" {
			if r.Status != "failed" || r.Error != "boom" {
				t.Fatalf("out[%d] = %+v, want failed/boom", i, r)
			}
		} else if r.Status != "resumed" {
			t.Fatalf("out[%d] = %+v, want resumed", i, r)
		}
	}
}
