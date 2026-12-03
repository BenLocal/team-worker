package store

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/benlocal/team-worker/internal/model"
)

func TestSessionsSurviveExitAndReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	newTeam(t, s, "alice", "bob")
	for _, name := range []string{"alice", "bob"} {
		_, err = s.RegisterAgent(ctx, model.Agent{Team: "demo", Name: name, RunID: name + "-run"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.SaveSession(ctx, model.Session{Team: "demo", Agent: name, RunID: name + "-run", Client: "codex", SessionID: name + "-session", Cwd: "/shared", Command: []string{"claude"}})
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.AgentExitedRun(ctx, "demo", "alice", "alice-run", 1); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, name := range []string{"alice", "bob"} {
		got, err := s.GetSession(ctx, "demo", name, "")
		if err != nil || got.SessionID != name+"-session" {
			t.Fatalf("%s: %+v, %v", name, got, err)
		}
	}
}

func TestOldRunCannotExitOrOverwriteNewSession(t *testing.T) {
	s := newTestStore(t)
	newTeam(t, s, "alice")
	ctx := context.Background()
	for _, run := range []string{"old", "new"} {
		if run == "new" {
			if _, err := s.AgentExitedRun(ctx, "demo", "alice", "old", 0); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.RegisterAgent(ctx, model.Agent{Team: "demo", Name: "alice", RunID: run}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.SaveSession(ctx, model.Session{Team: "demo", Agent: "alice", RunID: run, Client: "codex", SessionID: run}); err != nil {
			t.Fatal(err)
		}
	}
	res, err := s.AgentExitedRun(ctx, "demo", "alice", "old", 1)
	if err != nil || res.Changed {
		t.Fatalf("late exit: %+v %v", res, err)
	}
	if _, err := s.SaveSession(ctx, model.Session{Team: "demo", Agent: "alice", RunID: "old", Client: "codex", SessionID: "wrong"}); KindOf(err) != KindConflict {
		t.Fatalf("late capture: %v", err)
	}
	got, err := s.GetAgent(ctx, "demo", "alice")
	if err != nil || got.Status != model.AgentRunning || got.RunID != "new" {
		t.Fatalf("new run: %+v %v", got, err)
	}
	if _, err := s.RequestAgentStop(ctx, "demo", "alice", "new"); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetAgent(ctx, "demo", "alice")
	if !got.StopRequested {
		t.Fatal("stop intent was not persisted")
	}
	if _, err := s.AgentExitedRun(ctx, "demo", "alice", "new", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RegisterAgent(ctx, model.Agent{Team: "demo", Name: "alice", RunID: "retry", PreviousRunID: "new"}); KindOf(err) != KindConflict {
		t.Fatalf("queued retry ignored stop: %v", err)
	}
}

func TestKeepaliveCanPublishItsReservedRun(t *testing.T) {
	s := newTestStore(t)
	newTeam(t, s, "alice")
	ctx := context.Background()
	rec := model.Agent{Team: "demo", Name: "alice", Backend: model.BackendAppServer, RunID: "old"}
	if _, err := s.RegisterAgent(ctx, rec); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AgentExitedRun(ctx, rec.Team, rec.Name, rec.RunID, 7); err != nil {
		t.Fatal(err)
	}
	rec.RunID, rec.PreviousRunID = "new", rec.RunID
	if _, err := s.RegisterAgent(ctx, rec); err != nil {
		t.Fatal(err)
	}
	rec.PID = 42
	got, err := s.RegisterAgent(ctx, rec)
	if err != nil || got.PID != 42 || got.RunID != "new" || got.Status != model.AgentRunning {
		t.Fatalf("publish reserved run: %+v %v", got, err)
	}
	stale := rec
	stale.RunID = "stale"
	if _, err := s.RegisterAgent(ctx, stale); KindOf(err) != KindConflict {
		t.Fatalf("an outdated restart must not replace the reserved run: %v", err)
	}
}
