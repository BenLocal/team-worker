package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/benlocal/team-worker/internal/model"
)

type CreateTaskInput struct {
	Kind        string         `json:"kind,omitempty"`
	ParentID    string         `json:"parentId,omitempty"`
	Subject     string         `json:"subject"`
	Description string         `json:"description"`
	Owner       string         `json:"owner"`
	Priority    model.Priority `json:"priority"`
	Blocks      []string       `json:"blocks"`
	BlockedBy   []string       `json:"blockedBy"`
	Metadata    map[string]any `json:"metadata"`
}

func (s *Store) CreateTask(ctx context.Context, team string, in CreateTaskInput) (model.Task, error) {
	var task model.Task
	err := s.write(ctx, func(tx *sql.Tx) error {
		var err error
		task, err = s.createTask(ctx, tx, team, in)
		return err
	})
	return task, err
}

func (s *Store) createTask(ctx context.Context, tx *sql.Tx, team string, in CreateTaskInput) (model.Task, error) {
	if in.Subject == "" {
		return model.Task{}, invalidf("Task subject must not be empty")
	}
	if in.Priority == "" {
		in.Priority = model.PriorityMedium
	}
	if _, err := model.ParsePriority(string(in.Priority)); err != nil {
		return model.Task{}, invalidf("%s", err)
	}
	now := s.timestamp()
	t := model.Task{
		TaskTracking: model.TaskTracking{Kind: in.Kind, ParentID: in.ParentID},
		ID:           randomHex(8),
		Subject:      in.Subject,
		Description:  in.Description,
		Status:       model.StatusPending,
		Priority:     in.Priority,
		Owner:        in.Owner,
		Blocks:       dedupe(in.Blocks),
		BlockedBy:    dedupe(in.BlockedBy),
		CreatedAt:    now,
		UpdatedAt:    now,
		Metadata:     in.Metadata,
	}
	if t.Metadata == nil {
		t.Metadata = map[string]any{}
	}
	if err := requireTeam(ctx, tx, team); err != nil {
		return t, err
	}
	open, err := openBlockers(ctx, tx, team, t.BlockedBy)
	if err != nil {
		return t, err
	}
	t.BlockedBy = open
	if len(t.BlockedBy) > 0 {
		t.Status = model.StatusBlocked
	}
	if err := checkDeps(ctx, tx, team, t.ID, t.BlockedBy); err != nil {
		return t, err
	}
	if err := validateTaskTracking(ctx, tx, team, t, false); err != nil {
		return t, err
	}
	if err := insertTask(ctx, tx, team, t); err != nil {
		return t, err
	}
	if err := addDeps(ctx, tx, team, t.ID, t.BlockedBy); err != nil {
		return t, err
	}
	return t, s.emit(ctx, tx, team, "TaskCreated", map[string]any{"task_id": t.ID, "subject": t.Subject, "owner": t.Owner})
}

func (s *Store) GetTask(ctx context.Context, team, id string) (model.Task, error) {
	if err := validate(team, "team name"); err != nil {
		return model.Task{}, err
	}
	t, err := s.getTaskFast(ctx, team, id)
	if err != nil {
		if KindOf(err) == KindNotFound {
			if teamErr := requireTeam(ctx, s.readDB(), team); teamErr != nil {
				return model.Task{}, teamErr
			}
		}
		return t, err
	}
	tasks := []model.Task{t}
	if err := s.enrichTaskTracking(ctx, team, tasks); err != nil {
		return t, err
	}
	return tasks[0], nil
}

func (s *Store) getTaskFast(ctx context.Context, team, id string) (model.Task, error) {
	taskStmt, err := s.readStmt(ctx, "SELECT "+taskColumns+" FROM tasks WHERE team = ? AND id = ?")
	if err != nil {
		return model.Task{}, err
	}
	t, err := scanTask(taskStmt.QueryRowContext(ctx, team, id))
	if errors.Is(err, sql.ErrNoRows) {
		return t, notFoundf("Task '%s' not found", id)
	}
	if err != nil {
		return t, err
	}
	depStmt, err := s.readStmt(ctx, "SELECT blocked_by FROM task_deps WHERE team = ? AND task_id = ? ORDER BY seq")
	if err != nil {
		return t, err
	}
	rows, err := depStmt.QueryContext(ctx, team, id)
	if err != nil {
		return t, err
	}
	defer rows.Close()
	for rows.Next() {
		var dep string
		if err := rows.Scan(&dep); err != nil {
			return t, err
		}
		t.BlockedBy = append(t.BlockedBy, dep)
	}
	return t, rows.Err()
}

type UpdateTaskInput struct {
	Acceptance   *TaskAcceptanceUpdate `json:"acceptance,omitempty"`
	WaitReview   *model.TaskWaitReview `json:"waitReview,omitempty"`
	Kind         *string               `json:"kind,omitempty"`
	ParentID     *string               `json:"parentId,omitempty"`
	SupersededBy *string               `json:"supersededBy,omitempty"`
	Progress     *model.TaskProgress   `json:"progress,omitempty"`
	Result       *model.TaskResult     `json:"result,omitempty"`
	Status       *model.TaskStatus     `json:"status,omitempty"`
	Owner        *string               `json:"owner,omitempty"`
	Subject      *string               `json:"subject,omitempty"`
	Description  *string               `json:"description,omitempty"`
	Priority     *model.Priority       `json:"priority,omitempty"`
	AddBlocks    []string              `json:"addBlocks,omitempty"`
	AddBlockedBy []string              `json:"addBlockedBy,omitempty"`
	// RemoveBlockedBy drops blockers; a blocked task left without any
	// becomes pending.
	RemoveBlockedBy []string       `json:"removeBlockedBy,omitempty"`
	Metadata        map[string]any `json:"metadata,omitempty"`
	// Caller is the agent making the change; it takes the lock when starting a task.
	Caller        string `json:"caller,omitempty"`
	ReporterRunID string `json:"reporterRunId,omitempty"`
	retroTurn     string
	Force         bool `json:"force,omitempty"`
}

// WithTurn associates an update with a turn observed by the daemon.
func (in UpdateTaskInput) WithTurn(turn string) UpdateTaskInput {
	in.retroTurn = turn
	return in
}

// UpdateTask applies a partial update. Completing a task unblocks its
// dependents in the same transaction.
func (s *Store) UpdateTask(ctx context.Context, team, id string, in UpdateTaskInput) (model.Task, error) {
	runID, turnID := in.ReporterRunID, in.retroTurn
	in.ReporterRunID, in.retroTurn = "", ""
	if in.Status != nil {
		if _, err := model.ParseTaskStatus(string(*in.Status)); err != nil {
			return model.Task{}, invalidf("%s", err)
		}
	}
	if in.Priority != nil {
		if _, err := model.ParsePriority(string(*in.Priority)); err != nil {
			return model.Task{}, invalidf("%s", err)
		}
	}
	if in.Result != nil && strings.TrimSpace(in.Result.Summary) == "" {
		return model.Task{}, invalidf("Result summary must not be empty")
	}
	if in.WaitReview != nil {
		rest := in
		rest.WaitReview = nil
		rest.Caller = ""
		if !reflect.DeepEqual(rest, UpdateTaskInput{}) {
			return model.Task{}, invalidf("Submit a wait review separately from task changes")
		}
	}
	if in.Acceptance != nil {
		rest := in
		rest.Acceptance, rest.Caller = nil, ""
		if !reflect.DeepEqual(rest, UpdateTaskInput{}) {
			return model.Task{}, invalidf("Submit acceptance separately from task changes")
		}
	}
	var (
		preCheckedHolder string
		preCheckedDead   bool
		preCheckedErr    error
	)
	if in.Status != nil && *in.Status == model.StatusInProgress && !in.Force {
		rdb := s.readDB()
		if existing, preErr := getTask(ctx, rdb, team, id); preErr == nil && existing.LockedBy != "" && existing.LockedBy != in.Caller {
			preCheckedHolder = existing.LockedBy
			preCheckedDead, preCheckedErr = s.lockHolderDead(ctx, rdb, team, existing.LockedBy)
		}
	}
	var t model.Task
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := requireTeam(ctx, tx, team); err != nil {
			return err
		}
		var err error
		t, err = getTask(ctx, tx, team, id)
		if err != nil {
			return err
		}
		if in.Acceptance != nil {
			previous := t.Acceptance
			t.Acceptance, err = updateTaskAcceptance(ctx, tx, team, t, *in.Acceptance, in.Caller, s.timestamp())
			if err != nil || reflect.DeepEqual(previous, t.Acceptance) {
				return err
			}
			if err := saveTask(ctx, tx, team, t); err != nil {
				return err
			}
			if in.Acceptance.Report != nil && in.Acceptance.Report.Outcome == "failed" {
				return s.retroEvent(ctx, tx, team, "retro-acceptance-failed", map[string]string{"taskId": id})
			}
			return nil
		}
		oldStatus := t.Status
		oldKind := t.Kind
		if in.SupersededBy != nil && t.Status == model.StatusCompleted {
			return conflictf("Completed tasks cannot be superseded")
		}
		oldOwner := t.Owner
		oldHolder := t.LockedBy
		if t.Status == model.StatusSuperseded && supersessionRetry(t, in) {
			return nil
		}
		if t.Status == model.StatusSuperseded && (in.Status != nil || in.SupersededBy != nil || in.Progress != nil || in.WaitReview != nil || in.Kind != nil || in.ParentID != nil) {
			return conflictf("Superseded task is closed; update its replacement instead")
		}
		now := s.timestamp()

		if in.Status != nil && (*in.Status == model.StatusInProgress || *in.Status == model.StatusCompleted) {
			if err := requireApprovedPlan(ctx, tx, team, in.Caller); err != nil {
				return err
			}
		}
		if in.Status != nil {
			switch *in.Status {
			case model.StatusInProgress:
				if t.Status != model.StatusInProgress {
					if err := budgetExhausted(ctx, tx, team); err != nil {
						return err
					}
				}
				if t.LockedBy != "" && t.LockedBy != in.Caller && !in.Force {
					var dead bool
					var err error
					if t.LockedBy == preCheckedHolder && preCheckedErr == nil {
						dead = preCheckedDead
					} else {
						dead, err = s.lockHolderDead(ctx, tx, team, t.LockedBy)
					}
					if err != nil {
						return err
					}
					if !dead {
						return conflictf("Task '%s' is locked by '%s' (since %s). Use --force to override.",
							t.ID, t.LockedBy, t.LockedAt)
					}
				}
				t.LockedBy = in.Caller
				t.LockedAt = ""
				if in.Caller != "" {
					t.LockedAt = now
				}
				if t.StartedAt == "" {
					t.StartedAt = now
				}
				if in.Owner == nil && in.Caller != "" && t.Owner == "" {
					t.Owner = in.Caller
				}
			case model.StatusCompleted, model.StatusPending, model.StatusBlocked, model.StatusSuperseded:
				t.LockedBy, t.LockedAt = "", ""
			}
			if *in.Status == model.StatusCompleted && t.StartedAt != "" {
				if start, err := time.Parse(time.RFC3339Nano, t.StartedAt); err == nil {
					secs := s.Now().Sub(start).Seconds()
					t.Metadata["duration_seconds"] = math.Round(secs*100) / 100
				}
			}
			t.Status = *in.Status
		}
		if in.Owner != nil {
			t.Owner = *in.Owner
		}
		if in.Subject != nil {
			t.Subject = *in.Subject
		}
		if in.Description != nil {
			t.Description = *in.Description
		}
		if in.Priority != nil {
			t.Priority = *in.Priority
		}
		for _, b := range in.AddBlocks {
			if b != "" && !slices.Contains(t.Blocks, b) {
				t.Blocks = append(t.Blocks, b)
			}
		}
		unblocked := false
		for _, b := range dedupe(in.RemoveBlockedBy) {
			if !slices.Contains(t.BlockedBy, b) {
				return invalidf("Task '%s' is not blocked by '%s'", t.ID, b)
			}
			if _, err := tx.ExecContext(ctx,
				"DELETE FROM task_deps WHERE team = ? AND task_id = ? AND blocked_by = ?", team, t.ID, b); err != nil {
				return err
			}
			t.BlockedBy = slices.DeleteFunc(t.BlockedBy, func(x string) bool { return x == b })
		}
		if len(in.RemoveBlockedBy) > 0 && len(t.BlockedBy) == 0 && t.Status == model.StatusBlocked {
			t.Status = model.StatusPending
			unblocked = true
		}
		var newDeps []string
		for _, b := range dedupe(in.AddBlockedBy) {
			if !slices.Contains(t.BlockedBy, b) {
				newDeps = append(newDeps, b)
			}
		}
		if newDeps, err = openBlockers(ctx, tx, team, newDeps); err != nil {
			return err
		}
		if len(newDeps) > 0 {
			if err := checkDeps(ctx, tx, team, t.ID, newDeps); err != nil {
				return err
			}
			if err := addDeps(ctx, tx, team, t.ID, newDeps); err != nil {
				return err
			}
			t.BlockedBy = append(t.BlockedBy, newDeps...)
			if t.Status == model.StatusPending {
				t.Status = model.StatusBlocked
			}
		}
		for k, v := range in.Metadata {
			t.Metadata[k] = v
		}
		if in.Result != nil {
			result := *in.Result
			result.Artifacts = dedupe(result.Artifacts)
			result.ReportedAt = now
			t.Result = &result
		}
		if in.Kind != nil {
			t.Kind = *in.Kind
		}
		if in.ParentID != nil {
			t.ParentID = *in.ParentID
		}
		if in.SupersededBy != nil {
			t.SupersededBy = *in.SupersededBy
		}
		if oldStatus != model.StatusSuperseded {
			if err := validateTaskTracking(ctx, tx, team, t, oldKind == "goal" && t.Kind != "goal"); err != nil {
				return err
			}
		}
		if t.Kind == "goal" {
			t.LockedBy, t.LockedAt = "", ""
		}
		if in.Progress != nil {
			oldReports := len(t.Progress)
			if err := appendTaskProgress(ctx, tx, team, &t, *in.Progress, in.Caller, now); err != nil {
				return err
			}
			if len(t.Progress) == oldReports && progressOnlyUpdate(in) {
				return nil
			}
		}
		if t.Status == model.StatusSuperseded && oldStatus != model.StatusSuperseded {
			if in.Result == nil {
				return invalidf("Superseding a task requires a result describing completed work and remaining gaps")
			}
			if err := transferTaskDependents(ctx, tx, team, t.ID, t.SupersededBy, now); err != nil {
				return err
			}
		}
		if in.WaitReview != nil {
			if err := reviewTaskWait(ctx, tx, team, &t, *in.WaitReview, in.Caller, now, s.Now()); err != nil {
				return err
			}
		}
		t.UpdatedAt = now

		if err := saveTask(ctx, tx, team, t); err != nil {
			return err
		}
		if t.Kind != "goal" && turnID != "" && (in.Caller == oldOwner || in.Caller == oldHolder || in.Caller == t.LockedBy) {
			if err := recordTaskTurn(ctx, tx, team, t.ID, in.Caller, runID, turnID, now); err != nil {
				return err
			}
		}
		if oldStatus != t.Status && t.Kind != "goal" {
			if err := s.retroEvent(ctx, tx, team, "retro-task-status", map[string]string{
				"taskId": id, "from": string(oldStatus), "to": string(t.Status),
			}); err != nil {
				return err
			}
		}
		if t.Owner != oldOwner || t.Status == model.StatusCompleted || t.Status == model.StatusSuperseded {
			if err := cancelTaskCheckpoints(ctx, tx, team, t.ID, now, "Task owner changed or task closed; register a new checkpoint if needed"); err != nil {
				return err
			}
		}
		// The owner that dropped the last blocker itself already knows.
		if unblocked && t.Status == model.StatusPending && t.Owner != in.Caller {
			if err := notifyUnblocked(ctx, tx, team, t.ID, t.Subject, t.Owner, now); err != nil {
				return err
			}
		}
		if t.Status == model.StatusCompleted {
			if err := resolveDependents(ctx, tx, team, t.ID, now); err != nil {
				return err
			}
		}
		return s.emitTaskUpdate(ctx, tx, team, t, oldStatus)
	})
	return t, err
}

// emitTaskUpdate records AfterTaskUpdate and, when the task just completed,
// TaskCompleted.
func (s *Store) emitTaskUpdate(ctx context.Context, tx *sql.Tx, team string, t model.Task, oldStatus model.TaskStatus) error {
	if err := s.emit(ctx, tx, team, "AfterTaskUpdate", map[string]any{
		"task_id": t.ID, "old_status": oldStatus, "new_status": t.Status, "owner": t.Owner}); err != nil {
		return err
	}
	if t.Status != model.StatusCompleted || oldStatus == model.StatusCompleted {
		return nil
	}
	duration := t.Metadata["duration_seconds"]
	if duration == nil {
		duration = 0.0
	}
	return s.emit(ctx, tx, team, "TaskCompleted", map[string]any{"task_id": t.ID, "owner": t.Owner, "duration_seconds": duration})
}

type TaskFilter struct {
	Status       model.TaskStatus
	Owner        string
	Priority     model.Priority
	SortPriority bool
}

// ListTasks returns tasks in creation order, or urgent-first with SortPriority.
func (s *Store) ListTasks(ctx context.Context, team string, f TaskFilter) ([]model.Task, error) {
	if err := validate(team, "team name"); err != nil {
		return nil, err
	}
	rdb := s.readDB()
	tasks, err := s.listTasks(ctx, rdb, team, f)
	if err != nil {
		return nil, err
	}
	if len(tasks) == 0 {
		if err := requireTeam(ctx, rdb, team); err != nil {
			return nil, err
		}
	}
	return tasks, nil
}

func (s *Store) listTasks(ctx context.Context, rdb queryer, team string, f TaskFilter) ([]model.Task, error) {
	query := "SELECT " + taskColumns + " FROM tasks WHERE team = ?"
	args := []any{team}
	if f.Status != "" {
		query += " AND status = ?"
		args = append(args, f.Status)
	}
	if f.Owner != "" {
		query += " AND owner = ?"
		args = append(args, f.Owner)
	}
	if f.Priority != "" {
		query += " AND priority = ?"
		args = append(args, f.Priority)
	}
	query += " ORDER BY rowid"
	stmt, err := s.readStmt(ctx, query)
	if err != nil {
		return nil, err
	}
	rows, err := stmt.QueryContext(ctx, args...)
	if err != nil {
		return nil, err
	}
	tasks := []model.Task{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		tasks = append(tasks, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(tasks) == 0 {
		return tasks, nil
	}
	var deps map[string][]string
	if (f.Status != "" || f.Owner != "" || f.Priority != "") && len(tasks) <= 64 {
		deps, err = tasksDeps(ctx, rdb, team, tasks)
	} else {
		deps, err = teamDeps(ctx, rdb, team)
	}
	if err != nil {
		return nil, err
	}
	for i := range tasks {
		if d := deps[tasks[i].ID]; d != nil {
			tasks[i].BlockedBy = d
		}
	}
	if err := s.enrichTaskTracking(ctx, team, tasks); err != nil {
		return nil, err
	}
	if f.SortPriority {
		sort.SliceStable(tasks, func(i, j int) bool {
			ri, rj := model.PriorityRank(tasks[i].Priority), model.PriorityRank(tasks[j].Priority)
			if ri != rj {
				return ri < rj
			}
			return tasks[i].CreatedAt < tasks[j].CreatedAt
		})
	}
	return tasks, nil
}

func (s *Store) TaskStats(ctx context.Context, team string) (model.TaskStats, error) {
	if err := validate(team, "team name"); err != nil {
		return model.TaskStats{}, err
	}
	const statsQuery = `SELECT
		status,
		coalesce(json_extract(tracking, '$.kind'), ''),
		coalesce(json_type(metadata, '$.duration_seconds'), ''),
		COUNT(*),
		COALESCE(SUM(CASE WHEN json_type(metadata, '$.duration_seconds') IN ('integer', 'real')
			THEN CAST(json_extract(metadata, '$.duration_seconds') AS REAL) ELSE 0.0 END), 0.0)
	FROM tasks WHERE team = ?
	GROUP BY status, json_extract(tracking, '$.kind'), json_type(metadata, '$.duration_seconds')`
	stmt, err := s.readStmt(ctx, statsQuery)
	if err != nil {
		return model.TaskStats{}, err
	}
	rows, err := stmt.QueryContext(ctx, team)
	if err != nil {
		return model.TaskStats{}, err
	}
	var st model.TaskStats
	var sum float64
	for rows.Next() {
		var status model.TaskStatus
		var kind, durType string
		var cnt int
		var durSum float64
		if err := rows.Scan(&status, &kind, &durType, &cnt, &durSum); err != nil {
			rows.Close()
			return model.TaskStats{}, err
		}
		st.Total += cnt
		if kind == "goal" {
			st.Goals += cnt
			continue
		}
		switch status {
		case model.StatusSuperseded:
			st.Superseded += cnt
		case model.StatusCompleted:
			st.Completed += cnt
			if durType == "integer" || durType == "real" {
				st.TimedCompleted += cnt
				sum += durSum
			}
		case model.StatusInProgress:
			st.InProgress += cnt
		case model.StatusPending:
			st.Pending += cnt
		case model.StatusBlocked:
			st.Blocked += cnt
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return model.TaskStats{}, err
	}
	if st.Total == 0 {
		if err := requireTeam(ctx, s.readDB(), team); err != nil {
			return model.TaskStats{}, err
		}
		return st, nil
	}
	if st.TimedCompleted > 0 {
		st.AvgDurationSeconds = math.Round(sum/float64(st.TimedCompleted)*100) / 100
	}
	if st.InProgress > 0 {
		wStmt, err := s.readStmt(ctx, `SELECT id, tracking FROM tasks WHERE team = ? AND status = 'in_progress' AND tracking != '{}'`)
		if err != nil {
			return model.TaskStats{}, err
		}
		rows, err := wStmt.QueryContext(ctx, team)
		if err != nil {
			return model.TaskStats{}, err
		}
		var waitingCandidates []model.Task
		for rows.Next() {
			var id, tracking string
			if err := rows.Scan(&id, &tracking); err != nil {
				rows.Close()
				return model.TaskStats{}, err
			}
			var tr model.TaskTracking
			if err := json.Unmarshal([]byte(tracking), &tr); err != nil {
				rows.Close()
				return model.TaskStats{}, err
			}
			if tr.Kind == "goal" || len(tr.Progress) == 0 {
				continue
			}
			if tr.Progress[len(tr.Progress)-1].State == "waiting" {
				waitingCandidates = append(waitingCandidates, model.Task{ID: id, Status: model.StatusInProgress, TaskTracking: tr})
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return model.TaskStats{}, err
		}
		if len(waitingCandidates) > 0 {
			if err := s.enrichTaskTracking(ctx, team, waitingCandidates); err != nil {
				return model.TaskStats{}, err
			}
			for _, t := range waitingCandidates {
				if t.ExecutionState == "waiting" || t.ExecutionState == "unregistered" {
					st.Waiting++
				}
			}
		}
	}
	return st, nil
}

func computeTaskStats(tasks []model.Task) model.TaskStats {
	st := model.TaskStats{Total: len(tasks)}
	var sum float64
	for _, t := range tasks {
		if t.Kind == "goal" {
			st.Goals++
			continue
		}
		if t.Status == model.StatusInProgress && (t.ExecutionState == "waiting" || t.ExecutionState == "unregistered") {
			st.Waiting++
		}
		switch t.Status {
		case model.StatusSuperseded:
			st.Superseded++
		case model.StatusCompleted:
			st.Completed++
			if d, ok := t.Metadata["duration_seconds"].(float64); ok {
				st.TimedCompleted++
				sum += d
			}
		case model.StatusInProgress:
			st.InProgress++
		case model.StatusPending:
			st.Pending++
		case model.StatusBlocked:
			st.Blocked++
		}
	}
	if st.TimedCompleted > 0 {
		st.AvgDurationSeconds = math.Round(sum/float64(st.TimedCompleted)*100) / 100
	}
	return st
}

const taskColumns = `id, subject, description, status, priority, owner, locked_by, locked_at,
	blocks, started_at, created_at, updated_at, metadata, result, tracking`

type scanner interface{ Scan(dest ...any) error }

func scanTask(row scanner) (model.Task, error) {
	var t model.Task
	var blocks, metadata, result, tracking string
	if err := row.Scan(&t.ID, &t.Subject, &t.Description, &t.Status, &t.Priority, &t.Owner,
		&t.LockedBy, &t.LockedAt, &blocks, &t.StartedAt, &t.CreatedAt, &t.UpdatedAt, &metadata, &result, &tracking); err != nil {
		return t, err
	}
	if blocks == "[]" || blocks == "" {
		t.Blocks = []string{}
	} else if err := json.Unmarshal([]byte(blocks), &t.Blocks); err != nil {
		return t, err
	} else if t.Blocks == nil {
		t.Blocks = []string{}
	}
	if metadata == "{}" || metadata == "" {
		t.Metadata = map[string]any{}
	} else if err := json.Unmarshal([]byte(metadata), &t.Metadata); err != nil {
		return t, err
	} else if t.Metadata == nil {
		t.Metadata = map[string]any{}
	}
	if result != "null" && result != "" {
		if err := json.Unmarshal([]byte(result), &t.Result); err != nil {
			return t, err
		}
	}
	if tracking != "{}" && tracking != "" {
		if err := json.Unmarshal([]byte(tracking), &t.TaskTracking); err != nil {
			return t, err
		}
	}
	t.BlockedBy = []string{}
	return t, nil
}

func getTask(ctx context.Context, q queryer, team, id string) (model.Task, error) {
	t, err := scanTask(q.QueryRowContext(ctx,
		"SELECT "+taskColumns+" FROM tasks WHERE team = ? AND id = ?", team, id))
	if errors.Is(err, sql.ErrNoRows) {
		return t, notFoundf("Task '%s' not found", id)
	}
	if err != nil {
		return t, err
	}
	rows, err := q.QueryContext(ctx,
		"SELECT blocked_by FROM task_deps WHERE team = ? AND task_id = ? ORDER BY seq", team, id)
	if err != nil {
		return t, err
	}
	defer rows.Close()
	for rows.Next() {
		var dep string
		if err := rows.Scan(&dep); err != nil {
			return t, err
		}
		t.BlockedBy = append(t.BlockedBy, dep)
	}
	return t, rows.Err()
}

func teamDeps(ctx context.Context, q queryer, team string) (map[string][]string, error) {
	rows, err := q.QueryContext(ctx,
		"SELECT task_id, blocked_by FROM task_deps WHERE team = ? ORDER BY seq", team)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	deps := map[string][]string{}
	for rows.Next() {
		var id, dep string
		if err := rows.Scan(&id, &dep); err != nil {
			return nil, err
		}
		deps[id] = append(deps[id], dep)
	}
	return deps, rows.Err()
}

func tasksDeps(ctx context.Context, q queryer, team string, tasks []model.Task) (map[string][]string, error) {
	ids := make([]string, len(tasks))
	for i, t := range tasks {
		ids[i] = t.ID
	}
	encoded, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx,
		"SELECT task_id, blocked_by FROM task_deps WHERE team = ? AND task_id IN (SELECT value FROM json_each(?)) ORDER BY seq",
		team, string(encoded))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	deps := map[string][]string{}
	for rows.Next() {
		var id, dep string
		if err := rows.Scan(&id, &dep); err != nil {
			return nil, err
		}
		deps[id] = append(deps[id], dep)
	}
	return deps, rows.Err()
}

func insertTask(ctx context.Context, q queryer, team string, t model.Task) error {
	blocks, metadata, err := encodeTaskJSON(t)
	if err != nil {
		return err
	}
	tracking, err := json.Marshal(t.TaskTracking)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx,
		`INSERT INTO tasks (team, id, subject, description, status, priority, owner, locked_by,
		 locked_at, blocks, started_at, created_at, updated_at, metadata, tracking)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		team, t.ID, t.Subject, t.Description, t.Status, t.Priority, t.Owner, t.LockedBy,
		t.LockedAt, blocks, t.StartedAt, t.CreatedAt, t.UpdatedAt, metadata, string(tracking))
	return err
}

func saveTask(ctx context.Context, q queryer, team string, t model.Task) error {
	result, err := json.Marshal(t.Result)
	if err != nil {
		return err
	}
	blocks, metadata, err := encodeTaskJSON(t)
	if err != nil {
		return err
	}
	tracking, err := json.Marshal(t.TaskTracking)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx,
		`UPDATE tasks SET subject = ?, description = ?, status = ?, priority = ?, owner = ?,
		 locked_by = ?, locked_at = ?, blocks = ?, started_at = ?, updated_at = ?, metadata = ?, result = ?, tracking = ?
		 WHERE team = ? AND id = ?`,
		t.Subject, t.Description, t.Status, t.Priority, t.Owner, t.LockedBy, t.LockedAt,
		blocks, t.StartedAt, t.UpdatedAt, metadata, string(result), string(tracking), team, t.ID)
	return err
}

func encodeTaskJSON(t model.Task) (string, string, error) {
	blocks, err := json.Marshal(t.Blocks)
	if err != nil {
		return "", "", err
	}
	metadata, err := json.Marshal(t.Metadata)
	if err != nil {
		return "", "", err
	}
	return string(blocks), string(metadata), nil
}

// openBlockers checks that every blocker is a task of the team and returns
// those not yet completed. A completed blocker would never unblock the task
// again, since dependents are released only when a blocker completes, and a
// mistyped id would block it for good.
func openBlockers(ctx context.Context, q queryer, team string, deps []string) ([]string, error) {
	if len(deps) == 0 {
		return []string{}, nil
	}
	encoded, err := json.Marshal(deps)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `WITH RECURSIVE resolved(root,id,status,next) AS (
 SELECT value,t.id,t.status,coalesce(json_extract(t.tracking,'$.supersededBy'),'')
 FROM json_each(?) LEFT JOIN tasks t ON t.team=? AND t.id=value
 UNION ALL
 SELECT r.root,t.id,t.status,coalesce(json_extract(t.tracking,'$.supersededBy'),'')
 FROM resolved r LEFT JOIN tasks t ON t.team=? AND t.id=r.next
 WHERE r.status='superseded' AND r.next!=''
 ) SELECT root,coalesce(id,''),coalesce(status,'') FROM resolved WHERE status IS NULL OR status!='superseded' OR next=''`, string(encoded), team, team)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	open := []string{}
	for rows.Next() {
		var root, id, status string
		if err := rows.Scan(&root, &id, &status); err != nil {
			return nil, err
		}
		if id == "" {
			return nil, invalidf("Blocking task '%s' does not exist in team '%s'", root, team)
		}
		if model.TaskStatus(status) != model.StatusCompleted {
			open = append(open, id)
		}
	}
	return dedupe(open), rows.Err()
}

// checkDeps rejects self-dependencies and any new edge that would close a
// cycle, i.e. when the task is reachable from one of its proposed blockers.
func checkDeps(ctx context.Context, q queryer, team, id string, deps []string) error {
	if len(deps) == 0 {
		return nil
	}
	if slices.Contains(deps, id) {
		return invalidf("Task '%s' cannot be blocked by itself", id)
	}
	encoded, err := json.Marshal(deps)
	if err != nil {
		return err
	}
	var one int
	err = q.QueryRowContext(ctx,
		`WITH RECURSIVE reach(id) AS (
			SELECT value FROM json_each(?)
			UNION
			SELECT d.blocked_by FROM task_deps d JOIN reach r ON d.team = ? AND d.task_id = r.id
		) SELECT 1 FROM reach WHERE id = ? LIMIT 1`,
		string(encoded), team, id).Scan(&one)
	if err == nil {
		return invalidf("Task dependencies cannot contain cycles")
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

func addDeps(ctx context.Context, q queryer, team, id string, deps []string) error {
	for _, dep := range deps {
		if _, err := q.ExecContext(ctx,
			"INSERT OR IGNORE INTO task_deps (team, task_id, blocked_by) VALUES (?, ?, ?)",
			team, id, dep); err != nil {
			return err
		}
	}
	return nil
}

// resolveDependents drops the completed task from every blocker list and
// moves blocked tasks with no remaining blockers back to pending, telling
// their owners.
func resolveDependents(ctx context.Context, tx *sql.Tx, team, completedID, now string) error {
	rows, err := tx.QueryContext(ctx,
		`SELECT d.task_id, t.status FROM task_deps d JOIN tasks t ON t.team = d.team AND t.id = d.task_id
		 WHERE d.team = ? AND d.blocked_by = ?`, team, completedID)
	if err != nil {
		return err
	}
	type dependent struct {
		id     string
		status model.TaskStatus
	}
	var dependents []dependent
	for rows.Next() {
		var d dependent
		if err := rows.Scan(&d.id, &d.status); err != nil {
			rows.Close()
			return err
		}
		dependents = append(dependents, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(dependents) == 0 {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		"DELETE FROM task_deps WHERE team = ? AND blocked_by = ?", team, completedID); err != nil {
		return err
	}
	for _, d := range dependents {
		var status model.TaskStatus
		var owner, subject string
		if err := tx.QueryRowContext(ctx,
			`UPDATE tasks SET updated_at = ?,
			   status = CASE WHEN status = 'blocked' AND NOT EXISTS (
			     SELECT 1 FROM task_deps d WHERE d.team = tasks.team AND d.task_id = tasks.id
			   ) THEN 'pending' ELSE status END
			 WHERE team = ? AND id = ? RETURNING status, owner, subject`,
			now, team, d.id).Scan(&status, &owner, &subject); err != nil {
			return err
		}
		if d.status == model.StatusBlocked && status == model.StatusPending {
			if err := notifyUnblocked(ctx, tx, team, d.id, subject, owner, now); err != nil {
				return err
			}
		}
	}
	return nil
}

// notifyUnblocked tells a task's owner that the task no longer waits for
// anything. An owner idle at its prompt hears of it no other way: the
// Nudger only follows in-progress tasks and the Announcer unowned ones.
func notifyUnblocked(ctx context.Context, tx *sql.Tx, team, id, subject, owner, now string) error {
	if owner == "" {
		return nil
	}
	inbox, err := resolveInbox(ctx, tx, team, owner, "")
	if KindOf(err) == KindInvalid {
		// Owners are free text; one no inbox can have must not stop the
		// task change itself.
		return nil
	}
	if err != nil {
		return err
	}
	return deliver(ctx, tx, team, inbox, model.Message{
		Type: "message",
		From: "team-worker",
		To:   inbox,
		Content: fmt.Sprintf("Task %s %q is no longer blocked and is pending for you. Start it with "+
			"`team-worker task update %s %s --status in_progress`.", id, subject, team, id),
		RequestID: randomHex(12),
		Timestamp: now,
	})
}

func dedupe(items []string) []string {
	out := []string{}
	for _, item := range items {
		if item != "" && !slices.Contains(out, item) {
			out = append(out, item)
		}
	}
	return out
}

// UnassignedPending returns, for every team, the pending tasks nobody owns,
// in creation order, in one query. Dependencies are not filled in.
func (s *Store) UnassignedPending(ctx context.Context) (map[string][]model.Task, error) {
	stmt, err := s.readStmt(ctx, "SELECT team, "+taskColumns+
		" FROM tasks WHERE status = 'pending' AND owner = '' AND coalesce(json_extract(tracking, '$.kind'), 'task') != 'goal' ORDER BY rowid")
	if err != nil {
		return nil, err
	}
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]model.Task{}
	for rows.Next() {
		var team string
		t, err := scanTask(teamScanner{rows, &team})
		if err != nil {
			return nil, err
		}
		out[team] = append(out[team], t)
	}
	return out, rows.Err()
}

// teamScanner reads a leading team column before the task columns.
type teamScanner struct {
	row  scanner
	team *string
}

func (t teamScanner) Scan(dest ...any) error {
	return t.row.Scan(append([]any{t.team}, dest...)...)
}

// MemoryTaskEvidence gathers bounded completed-task reports in one query.
// Ambiguous owner names are excluded rather than assigned to another user.
func (s *Store) MemoryTaskEvidence(ctx context.Context) (map[model.MemoryIdentity]string, error) {
	const evidenceQuery = `SELECT t.team, m.user_name, t.owner, t.id, t.subject, t.result
 FROM tasks t JOIN members m ON m.team = t.team AND m.name = t.owner
 WHERE t.status = 'completed' AND t.result <> 'null'
 AND NOT EXISTS (SELECT 1 FROM members other WHERE other.team = m.team AND other.name = m.name AND other.user_name <> m.user_name)
 ORDER BY t.updated_at DESC LIMIT 1000`
	stmt, err := s.readStmt(ctx, evidenceQuery)
	if err != nil {
		return nil, err
	}
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	const (
		prefix = "Task "
		mid1   = " ("
		mid2   = "), self-reported result, not independent verification:\n"
		suffix = "\n"
		fixed  = len(prefix) + len(mid1) + len(mid2) + len(suffix)
	)
	builders := map[model.MemoryIdentity]*strings.Builder{}
	for rows.Next() {
		var id model.MemoryIdentity
		var task, subject, result string
		if err = rows.Scan(&id.Team, &id.User, &id.Name, &task, &subject, &result); err != nil {
			return nil, err
		}
		need := fixed + len(task) + len(subject) + len(result)
		b := builders[id]
		if b == nil {
			b = &strings.Builder{}
			builders[id] = b
		}
		if b.Len()+need <= 64<<10 {
			b.WriteString(prefix)
			b.WriteString(task)
			b.WriteString(mid1)
			b.WriteString(subject)
			b.WriteString(mid2)
			b.WriteString(result)
			b.WriteString(suffix)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make(map[model.MemoryIdentity]string, len(builders))
	for id, b := range builders {
		if b.Len() > 0 {
			out[id] = b.String()
		}
	}
	return out, nil
}
