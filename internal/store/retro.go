package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/benlocal/team-worker/internal/model"
)

func recordTaskTurn(ctx context.Context, tx *sql.Tx, team, task, caller, run, turn, at string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO task_run_observations(team,task_id,agent,run_id,turn_id,observed_at)
	SELECT ?,?,?,?,?,? WHERE EXISTS(SELECT 1 FROM agents WHERE team=? AND name=? AND run_id=?)
	ON CONFLICT DO NOTHING`, team, task, caller, run, turn, at, team, caller, run)
	return err
}

func (s *Store) retroEvent(ctx context.Context, tx *sql.Tx, team, kind string, fields any) error {
	body, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO events(team,kind,body,created_at) VALUES(?,?,?,?)",
		team, kind, string(body), s.timestamp())
	return err
}

func (s *Store) RecordNudge(ctx context.Context, a model.Agent, kind string, tasks []string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		return s.retroEvent(ctx, tx, a.Team, "retro-nudge", map[string]any{
			"agent": a.Name, "runId": a.RunID, "kind": kind, "tasks": tasks,
		})
	})
}

type RetroEvent struct {
	Kind string
	At   string
	Body string
}

type RetroInputs struct {
	Tasks         []model.Task
	Checkpoints   []model.Checkpoint
	Observations  []model.RetroTaskTurn
	Events        []RetroEvent
	ReportedCents float64
	ChargeReports int
}

func (s *Store) RetroInputs(ctx context.Context, team string, from, to time.Time, runs []string) (RetroInputs, error) {
	var out RetroInputs
	var err error
	out.Tasks, err = s.ListTasks(ctx, team, TaskFilter{})
	if err != nil {
		return out, err
	}
	out.Checkpoints, err = s.ListCheckpoints(ctx, team)
	if err != nil {
		return out, err
	}
	boundary := func(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05") }
	q := s.readDB()
	if len(runs) > 0 {
		ids, err := json.Marshal(runs)
		if err != nil {
			return out, err
		}
		out.Observations, err = querySlice(ctx, q, func(row scanner) (model.RetroTaskTurn, error) {
			var item model.RetroTaskTurn
			err := row.Scan(&item.TaskID, &item.Agent, &item.RunID, &item.TurnID, &item.ObservedAt)
			return item, err
		}, `SELECT task_id,agent,run_id,turn_id,observed_at FROM task_run_observations
			WHERE team=? AND run_id IN (SELECT value FROM json_each(?)) ORDER BY observed_at`, team, string(ids))
		if err != nil {
			return out, err
		}
	}
	out.Events, err = querySlice(ctx, q, func(row scanner) (RetroEvent, error) {
		var item RetroEvent
		err := row.Scan(&item.Kind, &item.At, &item.Body)
		return item, err
	}, `SELECT kind,created_at,body FROM events
		WHERE team=? AND kind IN ('retro-task-status','retro-nudge','retro-acceptance-failed','retro-task-reassigned','chat-event') AND created_at>=? AND created_at<?
		ORDER BY created_at,id`, team, boundary(from), boundary(to))
	if err != nil {
		return out, err
	}
	err = q.QueryRowContext(ctx, `SELECT COALESCE(SUM(cost_cents),0),COUNT(*) FROM cost_events
		WHERE team=? AND source='report' AND cost_cents>0 AND reported_at>=? AND reported_at<?`, team, boundary(from), boundary(to)).
		Scan(&out.ReportedCents, &out.ChargeReports)
	return out, err
}

func getRetroReport(ctx context.Context, q queryer, team, day string) (model.RetroReport, error) {
	var out model.RetroReport
	var body string
	err := q.QueryRowContext(ctx, "SELECT body FROM retro_reports WHERE team=? AND day=?", team, day).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return out, notFoundf("Retro report for %s not found", day)
	}
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal([]byte(body), &out)
}

func (s *Store) GetRetroReport(ctx context.Context, team, day string) (model.RetroReport, error) {
	return getRetroReport(ctx, s.readDB(), team, day)
}

func (s *Store) SaveRetroReport(ctx context.Context, report model.RetroReport) (model.RetroReport, error) {
	err := s.write(ctx, func(tx *sql.Tx) error {
		prior, err := getRetroReport(ctx, tx, report.Team, report.Day)
		if err == nil {
			report = prior
			return nil
		}
		if KindOf(err) != KindNotFound {
			return err
		}
		all, err := retroChanges(ctx, tx, report.Team)
		if err != nil {
			return err
		}
		report.Changes = []model.RetroChange{}
		for _, change := range all {
			metric := report.Metrics[change.Metric]
			if change.State != "monitoring" || report.Timezone != change.Timezone || report.Day <= change.AppliedDay || metric.Samples < change.MinSamples {
				continue
			}
			change.Result = metric.Value
			change.CheckedDay = report.Day
			change.State = "target_met"
			if (change.Target < change.Baseline && metric.Value > change.Target) ||
				(change.Target > change.Baseline && metric.Value < change.Target) {
				change.State = "rollback_required"
			}
			if err := saveRetroChange(ctx, tx, report.Team, change); err != nil {
				return err
			}
			report.Changes = append(report.Changes, change)
		}
		body, err := json.Marshal(report)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO retro_reports(team,day,body) VALUES(?,?,?)", report.Team, report.Day, string(body))
		return err
	})
	return report, err
}

func (s *Store) NotifyRetro(ctx context.Context, team, day, summary string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "UPDATE retro_reports SET notified=1 WHERE team=? AND day=? AND notified=0", team, day)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		leader, err := leaderInbox(ctx, tx, team)
		if err != nil {
			return err
		}
		if leader == "" {
			leader = OperatorInbox
		}
		return deliver(ctx, tx, team, leader, model.Message{Type: "message", From: "team-worker", To: leader,
			Content: summary, RequestID: randomHex(12), Timestamp: s.timestamp()})
	})
}

func retroChanges(ctx context.Context, q queryer, team string) ([]model.RetroChange, error) {
	return querySlice(ctx, q, func(row scanner) (model.RetroChange, error) {
		var body string
		var c model.RetroChange
		if err := row.Scan(&body); err != nil {
			return c, err
		}
		return c, json.Unmarshal([]byte(body), &c)
	}, `SELECT body FROM retro_changes WHERE team=? ORDER BY rowid`, team)
}

func (s *Store) RetroChanges(ctx context.Context, team string) ([]model.RetroChange, error) {
	if err := requireTeam(ctx, s.readDB(), team); err != nil {
		return nil, err
	}
	return retroChanges(ctx, s.readDB(), team)
}

func saveRetroChange(ctx context.Context, tx *sql.Tx, team string, c model.RetroChange) error {
	body, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO retro_changes(team,id,body) VALUES(?,?,?)
		ON CONFLICT(team,id) DO UPDATE SET body=excluded.body`, team, c.ID, string(body))
	return err
}

type RetroChangeInput struct {
	Caller      string  `json:"caller"`
	PlanID      string  `json:"planId"`
	BaselineDay string  `json:"baselineDay"`
	AppliedDay  string  `json:"appliedDay"`
	Metric      string  `json:"metric"`
	Target      float64 `json:"target"`
	MinSamples  int     `json:"minSamples"`
	Change      string  `json:"change"`
	Rollback    string  `json:"rollback"`
}

func (s *Store) RecordRetroChange(ctx context.Context, team string, in RetroChangeInput) (model.RetroChange, error) {
	if in.Caller != OperatorInbox {
		return model.RetroChange{}, conflictf("Only the operator may register applied retro changes")
	}
	applied, err := time.Parse(time.DateOnly, in.AppliedDay)
	if err != nil {
		return model.RetroChange{}, invalidf("Applied day must be a date on or before today")
	}
	base, err := time.Parse(time.DateOnly, in.BaselineDay)
	if err != nil || !base.Before(applied) {
		return model.RetroChange{}, invalidf("Baseline day must precede the applied day")
	}
	if in.MinSamples < 1 || strings.TrimSpace(in.Change) == "" || strings.TrimSpace(in.Rollback) == "" ||
		in.Target < 0 || math.IsNaN(in.Target) || math.IsInf(in.Target, 0) {
		return model.RetroChange{}, invalidf("Specify a target, a positive sample minimum, a change and a rollback procedure")
	}
	var out model.RetroChange
	err = s.write(ctx, func(tx *sql.Tx) error {
		p, err := getPlan(ctx, tx, team, in.PlanID)
		if err != nil {
			return err
		}
		if p.Status != model.PlanApproved {
			return conflictf("Record the change after its plan has been approved")
		}
		base, err := getRetroReport(ctx, tx, team, in.BaselineDay)
		if err != nil {
			return err
		}
		loc, err := time.LoadLocation(base.Timezone)
		if err != nil {
			return err
		}
		if in.AppliedDay > s.Now().In(loc).Format(time.DateOnly) {
			return invalidf("Applied day cannot be in the future in the baseline timezone")
		}
		m, ok := base.Metrics[in.Metric]
		if !ok || m.Samples < in.MinSamples || in.Target == m.Value {
			return invalidf("The baseline needs enough samples and a target different from its value")
		}
		out = model.RetroChange{ID: randomHex(12), PlanID: p.ID, Timezone: base.Timezone, Metric: in.Metric, AppliedDay: in.AppliedDay,
			Baseline: m.Value, Target: in.Target, MinSamples: in.MinSamples, Change: in.Change, Rollback: in.Rollback, State: "monitoring"}
		return saveRetroChange(ctx, tx, team, out)
	})
	return out, err
}

func (s *Store) RecordRetroRollback(ctx context.Context, team, id, caller, evidence string) (model.RetroChange, error) {
	var c model.RetroChange
	if caller != OperatorInbox || strings.TrimSpace(evidence) == "" {
		return c, invalidf("The operator must include evidence of the rollback")
	}
	err := s.write(ctx, func(tx *sql.Tx) error {
		var body string
		err := tx.QueryRowContext(ctx, "SELECT body FROM retro_changes WHERE team=? AND id=?", team, id).Scan(&body)
		if errors.Is(err, sql.ErrNoRows) {
			return notFoundf("Retro change %q not found", id)
		}
		if err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(body), &c); err != nil {
			return err
		}
		if c.State == "rolled_back" && evidence == c.RollbackEvidence {
			return nil
		}
		if c.State != "rollback_required" {
			return conflictf("The report has not marked this change for rollback")
		}
		c.State, c.RollbackEvidence = "rolled_back", evidence
		return saveRetroChange(ctx, tx, team, c)
	})
	return c, err
}

// ReassignStalledPending applies a one-shot fallback to opt-in assignments
// that are still unclaimed and unchanged since the first reminder.
func (s *Store) ReassignStalledPending(ctx context.Context, a model.Agent, ids []string, since time.Time) ([]string, error) {
	data, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	var moved []string
	err = s.write(ctx, func(tx *sql.Tx) error {
		now := s.timestamp()
		cutoff := since.UTC().Format("2006-01-02T15:04:05.000000-07:00")
		type change struct{ id, owner string }
		items, err := querySlice(ctx, tx, func(r scanner) (change, error) {
			var out change
			err := r.Scan(&out.id, &out.owner)
			return out, err
		}, `UPDATE tasks SET owner=json_extract(metadata,'$.fallback_owner'),
			updated_at=?,metadata=json_remove(metadata,'$.fallback_owner')
			WHERE team=? AND owner=? AND locked_by='' AND status='pending' AND updated_at<=?
			AND id IN (SELECT value FROM json_each(?))
			AND COALESCE(json_extract(tracking,'$.kind'),'')<>'goal'
			AND COALESCE(json_extract(tracking,'$.progress[#-1].state'),'')<>'waiting'
			AND NOT EXISTS(SELECT 1 FROM checkpoints c WHERE c.team=tasks.team AND c.task_id=tasks.id
				AND c.status NOT IN ('completed','canceled'))
			AND NOT EXISTS(SELECT 1 FROM task_deps d WHERE d.team=tasks.team AND d.task_id=tasks.id)
			AND EXISTS(SELECT 1 FROM agents x WHERE x.team=tasks.team AND x.name=tasks.owner
				AND x.run_id=? AND x.status='running' AND x.activity IN ('','waiting'))
			AND EXISTS(SELECT 1 FROM agents y WHERE y.team=tasks.team AND y.name=json_extract(tasks.metadata,'$.fallback_owner')
				AND y.name<>tasks.owner AND y.status='running' AND y.activity<>'blocked'
				AND EXISTS(SELECT 1 FROM members m WHERE m.team=y.team AND m.name=y.name))
			AND NOT EXISTS(SELECT 1 FROM members m WHERE m.team=tasks.team
				AND m.name=json_extract(tasks.metadata,'$.fallback_owner')
				AND json_extract(tasks.tracking,'$.acceptance.reviewer') IN (
					m.name, CASE WHEN m.user_name='' THEN m.name ELSE m.user_name||'_'||m.name END))
			RETURNING id,owner`, now, a.Team, a.Name, cutoff, string(data), a.RunID)
		if err != nil {
			return err
		}
		if len(items) == 0 {
			return nil
		}
		members, err := listMembers(ctx, tx, a.Team)
		if err != nil {
			return err
		}
		inboxes := make(map[string]string, len(members))
		for _, m := range members {
			if _, ok := inboxes[m.Name]; ok {
				inboxes[m.Name] = m.Name
			} else {
				inboxes[m.Name] = m.InboxName()
			}
		}
		for _, item := range items {
			moved = append(moved, item.id)
			if err := s.retroEvent(ctx, tx, a.Team, "retro-task-reassigned", map[string]string{
				"taskId": item.id, "from": a.Name, "to": item.owner, "runId": a.RunID,
			}); err != nil {
				return err
			}
			if err := deliver(ctx, tx, a.Team, inboxes[item.owner], model.Message{Type: "message", From: "team-worker",
				To: item.owner, RequestID: randomHex(12), Timestamp: now,
				Content: "You are the configured fallback for unclaimed task " + item.id + ". Review it before claiming it.",
			}); err != nil {
				return err
			}
		}
		return nil
	})
	return moved, err
}
