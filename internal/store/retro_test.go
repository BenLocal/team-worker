package store

import (
	"testing"
	"time"

	"github.com/benlocal/team-worker/internal/model"
)

func TestRetroFallbackTransfersOnlyOptedInUnclaimedWork(t *testing.T) {
	s := newTestStore(t)
	newTeam(t, s, "alice", "bob")
	ctx := t.Context()
	var workers []model.Agent
	for _, name := range []string{"alice", "bob"} {
		a, err := s.RegisterAgent(ctx, model.Agent{Team: "demo", Name: name, RunID: name + "-run",
			Backend: model.BackendAppServer, Activity: model.ActivityWaiting})
		if err != nil {
			t.Fatal(err)
		}
		workers = append(workers, a)
	}
	create := func() model.Task {
		t.Helper()
		task, err := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: "Check sample", Owner: "alice",
			Metadata: map[string]any{"fallback_owner": "bob"}})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	open, locked, independentReview := create(), create(), create()
	if _, err := s.UpdateTask(ctx, "demo", locked.ID, UpdateTaskInput{Caller: "alice", Status: ptr(model.StatusInProgress)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateTask(ctx, "demo", independentReview.ID, UpdateTaskInput{Caller: OperatorInbox,
		Acceptance: &TaskAcceptanceUpdate{Reviewer: "bob", Required: []string{"Verify the sample"}}}); err != nil {
		t.Fatal(err)
	}
	ids := []string{open.ID, locked.ID, independentReview.ID}
	moved, err := s.ReassignStalledPending(ctx, workers[0], ids, time.Now().Add(time.Second))
	if err != nil || len(moved) != 1 || moved[0] != open.ID {
		t.Fatalf("reassigned: %v %v", moved, err)
	}
	updated, err := s.GetTask(ctx, "demo", open.ID)
	if err != nil || updated.Owner != "bob" || updated.Status != model.StatusPending {
		t.Fatalf("updated task: %+v %v", updated, err)
	}
	again, err := s.ReassignStalledPending(ctx, workers[0], ids, time.Now().Add(time.Second))
	if err != nil || len(again) != 0 {
		t.Fatalf("repeated handoff: %v %v", again, err)
	}
}
