package store

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/benlocal/team-worker/internal/model"
)

func TestTaskStatsMatchesFullList(t *testing.T) {
	s, _, in := checkpointFixture(t)
	ctx := t.Context()
	cp, err := s.CreateCheckpoint(ctx, "demo", in)
	if err != nil {
		t.Fatal(err)
	}
	// Open task with waiting progress referencing scheduled checkpoint.
	if _, err := s.UpdateTask(ctx, "demo", in.TaskID, UpdateTaskInput{
		Caller: "worker",
		Status: ptr(model.StatusInProgress),
		Progress: &model.TaskProgress{
			Key: "wait-1", State: "waiting", Summary: "waiting for check",
			Reason: "scheduled", NextAction: "check", CheckpointID: cp.ID,
		},
	}); err != nil {
		t.Fatal(err)
	}
	// Goal task.
	goal, err := s.CreateTask(ctx, "demo", CreateTaskInput{Kind: "goal", Subject: "Top goal"})
	if err != nil {
		t.Fatal(err)
	}
	// Completed task with numeric duration and one with non-numeric duration metadata.
	done1, err := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: "Done 1", ParentID: goal.ID, Owner: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateTask(ctx, "demo", done1.ID, UpdateTaskInput{
		Status:   ptr(model.StatusCompleted),
		Metadata: map[string]any{"duration_seconds": 12.5},
	}); err != nil {
		t.Fatal(err)
	}
	done2, err := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: "Done 2", Owner: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateTask(ctx, "demo", done2.ID, UpdateTaskInput{
		Status:   ptr(model.StatusCompleted),
		Metadata: map[string]any{"duration_seconds": "invalid"},
	}); err != nil {
		t.Fatal(err)
	}
	// Pending and blocked tasks.
	pend, err := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: "Pending"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: "Blocked", BlockedBy: []string{pend.ID}}); err != nil {
		t.Fatal(err)
	}
	// Superseded task.
	old, err := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: "Old"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateTask(ctx, "demo", old.ID, UpdateTaskInput{
		Status:       ptr(model.StatusSuperseded),
		SupersededBy: ptr(pend.ID),
		Result:       &model.TaskResult{Summary: "handed off"},
	}); err != nil {
		t.Fatal(err)
	}

	got, err := s.TaskStats(ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	tasks, err := s.ListTasks(ctx, "demo", TaskFilter{})
	if err != nil {
		t.Fatal(err)
	}
	want := computeTaskStats(tasks)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("TaskStats() = %+v, want %+v", got, want)
	}
	if got.Waiting != 1 || got.Goals != 1 || got.TimedCompleted != 1 || got.AvgDurationSeconds != 12.5 {
		t.Fatalf("unexpected stats breakdown: %+v", got)
	}
}

func TestTaskReadsWhileWriterTransactionIsOpen(t *testing.T) {
	s, _, in := checkpointFixture(t)
	ctx := t.Context()
	cp, err := s.CreateCheckpoint(ctx, "demo", in)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tx.Rollback(); err != nil {
			t.Error(err)
		}
	}()
	if _, err := tx.ExecContext(ctx, "UPDATE tasks SET subject=? WHERE team=? AND id=?", "Uncommitted", "demo", in.TaskID); err != nil {
		t.Fatal(err)
	}
	for _, route := range []struct {
		name string
		read func(context.Context) (model.Task, error)
	}{
		{"detail", func(ctx context.Context) (model.Task, error) { return s.GetTask(ctx, "demo", in.TaskID) }},
		{"list", func(ctx context.Context) (model.Task, error) {
			tasks, err := s.ListTasks(ctx, "demo", TaskFilter{})
			if err != nil || len(tasks) != 1 {
				return model.Task{}, err
			}
			return tasks[0], nil
		}},
	} {
		readCtx, cancel := context.WithTimeout(ctx, time.Second)
		task, err := route.read(readCtx)
		cancel()
		if err != nil || task.Subject != "Observe" || task.NextCheckpoint == nil || task.NextCheckpoint.ID != cp.ID {
			t.Errorf("%s must return the committed task and checkpoint while the writer is held: %+v %v", route.name, task, err)
		}
	}
}
