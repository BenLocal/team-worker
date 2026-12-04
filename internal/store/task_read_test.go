package store

import (
	"context"
	"testing"
	"time"

	"github.com/benlocal/team-worker/internal/model"
)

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
