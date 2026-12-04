package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/benlocal/team-worker/internal/model"
)

// FuzzCanceledTxReportsContextError turns fix f5d979b into a property test:
// any canceled context during a write transaction must return the context
// error rather than sql.ErrTxDone.
func FuzzCanceledTxReportsContextError(f *testing.F) {
	f.Add(uint8(0), "task-a")
	f.Add(uint8(1), "task-b")
	f.Fuzz(func(t *testing.T, mode uint8, subject string) {
		s := newTestStore(t)
		newTeam(t, s, "worker")
		if strings.TrimSpace(subject) == "" {
			subject = "work"
		}
		ctx, cancel := context.WithCancel(t.Context())
		if mode%2 == 0 {
			cancel()
		}
		err := s.write(ctx, func(tx *sql.Tx) error {
			cancel()
			_, execErr := tx.ExecContext(ctx,
				`INSERT INTO tasks (team, id, subject, description, status, priority, owner, locked_by, locked_at, blocks, started_at, created_at, updated_at, metadata, tracking)
				 VALUES ('demo', ?, ?, '', 'pending', 'medium', '', '', '', '[]', '', '', '', '{}', '{}')`,
				randomHex(8), subject)
			return execErr
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled write returned %v, want context.Canceled", err)
		}
		if errors.Is(err, sql.ErrTxDone) {
			t.Fatalf("canceled write leaked sql.ErrTxDone: %v", err)
		}
	})
}

// FuzzWaitReviewVersionInvalidation turns fix bf17a40 into a property test:
// mutating a waiting task's scope or waiting report invalidates its review
// version so stale leader reviews are rejected with KindConflict.
func FuzzWaitReviewVersionInvalidation(f *testing.F) {
	f.Add("Initial subject", "Initial desc", "waiting on upstream", "check logs", uint8(0))
	f.Add("Build", "Compile release", "CI queue", "poll status", uint8(1))
	f.Add("Audit", "Check DB", "lock wait", "re-run", uint8(2))
	f.Fuzz(func(t *testing.T, subject, desc, scope, indep string, mutation uint8) {
		if strings.TrimSpace(subject) == "" {
			subject = "task"
		}
		if strings.TrimSpace(scope) == "" {
			scope = "scope"
		}
		if strings.TrimSpace(indep) == "" {
			indep = "none"
		}
		s := newTestStore(t)
		now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		s.Now = func() time.Time { return now }
		newTeam(t, s, "worker")
		ctx := t.Context()

		task, err := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: subject, Description: desc, Owner: "worker"})
		if err != nil {
			t.Fatal(err)
		}
		cp, err := s.CreateCheckpoint(ctx, "demo", CreateCheckpointInput{
			Key: "cp-1", TaskID: task.ID, Caller: "worker", Action: "observe", ExpectedEvidence: "log",
			DueAt: now.Add(time.Hour), AckTimeoutSeconds: 60, ResultDueAt: now.Add(2 * time.Hour), EscalateAfterSeconds: 60,
		})
		if err != nil {
			t.Fatal(err)
		}
		waitingTask, err := s.UpdateTask(ctx, "demo", task.ID, UpdateTaskInput{
			Caller: "worker",
			Status: ptr(model.StatusInProgress),
			Progress: &model.TaskProgress{
				Key: "w1", State: "waiting", Summary: "blocked externally",
				Reason: "external", NextAction: "check", CheckpointID: cp.ID,
				WaitScope: scope, IndependentWork: indep,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		staleVersion := model.TaskWaitVersion(waitingTask)

		// Mutate task scope or waiting report.
		switch mutation % 3 {
		case 0:
			newSubj := subject + "!"
			if _, err := s.UpdateTask(ctx, "demo", task.ID, UpdateTaskInput{Subject: &newSubj}); err != nil {
				t.Fatal(err)
			}
		case 1:
			newDesc := desc + " (expanded)"
			if _, err := s.UpdateTask(ctx, "demo", task.ID, UpdateTaskInput{Description: &newDesc}); err != nil {
				t.Fatal(err)
			}
		case 2:
			if _, err := s.UpdateTask(ctx, "demo", task.ID, UpdateTaskInput{
				Caller: "worker",
				Progress: &model.TaskProgress{
					Key: "w2", State: "waiting", Summary: "updated wait",
					Reason: "external-2", NextAction: "check-2", CheckpointID: cp.ID,
					WaitScope: scope + "-v2", IndependentWork: indep,
				},
			}); err != nil {
				t.Fatal(err)
			}
		}

		// Stale version must be rejected with conflict.
		if _, err := s.UpdateTask(ctx, "demo", task.ID, UpdateTaskInput{
			Caller:     "leader",
			WaitReview: &model.TaskWaitReview{Version: staleVersion, Summary: "verified"},
		}); KindOf(err) != KindConflict {
			t.Fatalf("stale wait review returned %v, want KindConflict", err)
		}

		// Fresh version read after mutation must succeed.
		fresh, err := s.GetTask(ctx, "demo", task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.UpdateTask(ctx, "demo", task.ID, UpdateTaskInput{
			Caller:     "leader",
			WaitReview: &model.TaskWaitReview{Version: fresh.WaitVersion, Summary: "verified fresh"},
		}); err != nil {
			t.Fatalf("fresh wait review failed: %v", err)
		}
	})
}

// FuzzStoreMaintainSilenceAndRetention turns fix cec91b1 into a property test:
// Maintain never triggers OnChange and never prunes events at or beyond an
// active chat cursor.
func FuzzStoreMaintainSilenceAndRetention(f *testing.F) {
	f.Add(uint8(5), uint8(2))
	f.Add(uint8(20), uint8(10))
	f.Fuzz(func(t *testing.T, eventCount, cursorOffset uint8) {
		s := newTestStore(t)
		base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		s.Now = func() time.Time { return base }
		newTeam(t, s, "worker")
		ctx := t.Context()

		n := int(eventCount%25) + 1
		for i := range n {
			if _, err := s.Send(ctx, "demo", SendInput{From: "leader", To: "worker", Content: fmt.Sprintf("m-%d", i)}); err != nil {
				t.Fatal(err)
			}
		}
		page, err := s.MessageLogAfter(ctx, "demo", "0", 100, false)
		if err != nil {
			t.Fatal(err)
		}
		cursorIdx := int(cursorOffset) % len(page.Items)
		cursorID := page.Items[cursorIdx].ID
		if err := s.EnqueueChatPage(ctx, "acct", "bind-1", cursorID, nil); err != nil {
			t.Fatal(err)
		}

		// Advance clock well past retention.
		s.Now = func() time.Time { return base.Add(90 * 24 * time.Hour) }
		changes := 0
		s.OnChange = func() { changes++ }
		if _, err := s.Maintain(ctx, 24*time.Hour); err != nil {
			t.Fatal(err)
		}
		if changes != 0 {
			t.Fatalf("Maintain fired OnChange %d times, want 0", changes)
		}
		after, err := s.MessageLogAfter(ctx, "demo", cursorID, 100, false)
		if err != nil {
			t.Fatal(err)
		}
		wantRemaining := len(page.Items) - cursorIdx - 1
		if len(after.Items) != wantRemaining {
			t.Fatalf("events after cursor %s = %d, want %d", cursorID, len(after.Items), wantRemaining)
		}
	})
}

// FuzzSQLiteLiteralPaths turns fix f8aef53 into a property test: database paths
// containing URI metacharacters (#, ?, %, spaces) must always open the literal
// file on disk.
func FuzzSQLiteLiteralPaths(f *testing.F) {
	f.Add("a#b")
	f.Add("x?y=1")
	f.Add("dir%20name")
	f.Add("hash#q?pct%2F")
	f.Fuzz(func(t *testing.T, segment string) {
		if segment == "" || segment == "." || segment == ".." || strings.ContainsAny(segment, "/\\\x00") || len(segment) > 64 {
			return
		}
		dir := filepath.Join(t.TempDir(), segment)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return
		}
		dbPath := filepath.Join(dir, "team#1?x=%20.db")
		s, err := Open(dbPath)
		if err != nil {
			t.Fatalf("Open(%q): %v", dbPath, err)
		}
		defer s.Close()
		if _, err := s.CreateTeam(t.Context(), CreateTeamInput{Name: "demo", LeaderName: "leader"}); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(dbPath); err != nil {
			t.Fatalf("literal db file missing at %q: %v", dbPath, err)
		}
	})
}

// FuzzTaskStatsMatchesFullList verifies that SQL-aggregated TaskStats matches
// computeTaskStats(ListTasks) across arbitrary task states, kinds, durations,
// and waiting checkpoints.
func FuzzTaskStatsMatchesFullList(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7})
	f.Add([]byte{7, 7, 2, 4, 1, 0, 5, 6})
	f.Fuzz(func(t *testing.T, ops []byte) {
		s := newTestStore(t)
		now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		s.Now = func() time.Time { return now }
		newTeam(t, s, "worker")
		ctx := t.Context()

		var openID string
		for i, b := range ops[:min(len(ops), 16)] {
			switch b % 8 {
			case 0:
				_, err := s.CreateTask(ctx, "demo", CreateTaskInput{Kind: "goal", Subject: fmt.Sprintf("g-%d", i)})
				if err != nil {
					t.Fatal(err)
				}
			case 1:
				task, err := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: fmt.Sprintf("p-%d", i), Owner: "worker"})
				if err != nil {
					t.Fatal(err)
				}
				openID = task.ID
			case 2:
				if openID == "" {
					continue
				}
				if _, err := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: fmt.Sprintf("b-%d", i), BlockedBy: []string{openID}}); err != nil {
					t.Fatal(err)
				}
			case 3:
				task, err := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: fmt.Sprintf("c-%d", i), Owner: "worker"})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.UpdateTask(ctx, "demo", task.ID, UpdateTaskInput{
					Status:   ptr(model.StatusCompleted),
					Metadata: map[string]any{"duration_seconds": float64(b) + 0.25},
				}); err != nil {
					t.Fatal(err)
				}
			case 4:
				task, err := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: fmt.Sprintf("c-str-%d", i), Owner: "worker"})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.UpdateTask(ctx, "demo", task.ID, UpdateTaskInput{
					Status:   ptr(model.StatusCompleted),
					Metadata: map[string]any{"duration_seconds": "not-a-number"},
				}); err != nil {
					t.Fatal(err)
				}
			case 5:
				task, err := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: fmt.Sprintf("w-unreg-%d", i), Owner: "worker"})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.UpdateTask(ctx, "demo", task.ID, UpdateTaskInput{
					Caller: "worker", Status: ptr(model.StatusInProgress),
					Progress: &model.TaskProgress{Key: "k1", State: "waiting", Summary: "wait", Reason: "r", NextAction: "n"},
				}); err != nil {
					t.Fatal(err)
				}
			case 6:
				task, err := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: fmt.Sprintf("w-cp-%d", i), Owner: "worker"})
				if err != nil {
					t.Fatal(err)
				}
				cp, err := s.CreateCheckpoint(ctx, "demo", CreateCheckpointInput{
					Key: fmt.Sprintf("cp-%d", i), TaskID: task.ID, Caller: "worker", Action: "a", ExpectedEvidence: "e",
					DueAt: now.Add(time.Hour), AckTimeoutSeconds: 60, ResultDueAt: now.Add(2 * time.Hour), EscalateAfterSeconds: 60,
				})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.UpdateTask(ctx, "demo", task.ID, UpdateTaskInput{
					Caller: "worker", Status: ptr(model.StatusInProgress),
					Progress: &model.TaskProgress{Key: "k1", State: "waiting", Summary: "wait", Reason: "r", NextAction: "n", CheckpointID: cp.ID},
				}); err != nil {
					t.Fatal(err)
				}
			case 7:
				if openID == "" {
					continue
				}
				old, err := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: fmt.Sprintf("sup-%d", i)})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.UpdateTask(ctx, "demo", old.ID, UpdateTaskInput{
					Status: ptr(model.StatusSuperseded), SupersededBy: &openID,
					Result: &model.TaskResult{Summary: "handoff"},
				}); err != nil {
					t.Fatal(err)
				}
			}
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
	})
}
