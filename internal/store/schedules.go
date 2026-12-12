package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/benlocal/team-worker/internal/model"
)

const (
	ScheduleLease       = 30 * time.Second
	scheduleMaxAttempts = 3
)

const scheduleColumns = `team,name,cron,timezone,action,enabled,next_run_at,attempts,retry_at,lease_until,last_run_at,last_error,last_result`

var errScheduleChanged = errors.New("schedule occurrence changed")

type ScheduleClaim struct {
	Schedule model.Schedule
	token    string
}

func scheduleTime(seconds int64) *time.Time {
	if seconds == 0 {
		return nil
	}
	t := time.Unix(seconds, 0).UTC()
	return &t
}

func scanSchedule(row scanner) (model.Schedule, error) {
	var out model.Schedule
	var raw string
	var due, retry, lease, last int64
	if err := row.Scan(&out.Team, &out.Name, &out.Cron, &out.Timezone, &raw, &out.Enabled, &due,
		&out.Attempts, &retry, &lease, &last, &out.LastError, &out.LastResult); err != nil {
		return out, err
	}
	out.NextRunAt = time.Unix(due, 0).UTC()
	out.RetryAt, out.LeaseUntil, out.LastRunAt = scheduleTime(retry), scheduleTime(lease), scheduleTime(last)
	return out, json.Unmarshal([]byte(raw), &out.Action)
}

func nextScheduleTime(spec model.ScheduleSpec, after time.Time) (time.Time, error) {
	fields := strings.Fields(spec.Cron)
	if len(fields) != 5 || strings.Contains(fields[0], "=") {
		return time.Time{}, invalidf("Cron requires five fields: minute, hour, day, month, weekday")
	}
	if spec.Timezone == "Local" || strings.ContainsAny(spec.Timezone, " \t\r\n") {
		return time.Time{}, invalidf("Use an explicit IANA timezone or UTC")
	}
	loc, err := time.LoadLocation(spec.Timezone)
	if err != nil {
		return time.Time{}, invalidf("Invalid schedule timezone %q", spec.Timezone)
	}
	parser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
	rule, err := parser.Parse(strings.Join(fields, " "))
	if err != nil {
		return time.Time{}, invalidf("Invalid cron: %s", err)
	}
	next := rule.Next(after.In(loc)).UTC()
	if next.IsZero() {
		return time.Time{}, invalidf("Cron has no upcoming occurrence")
	}
	return next, nil
}

func checkScheduleAction(ctx context.Context, tx *sql.Tx, team string, a model.ScheduleAction) error {
	n := 0
	if a.Task != nil {
		n++
		if strings.TrimSpace(a.Task.Subject) == "" {
			return invalidf("A scheduled task requires a subject")
		}
		if a.Task.Owner != "" {
			if _, err := teamMemberInbox(ctx, tx, team, a.Task.Owner); err != nil {
				return err
			}
		}
	}
	if a.Message != nil {
		n++
		if strings.TrimSpace(a.Message.To) == "" || strings.TrimSpace(a.Message.Content) == "" {
			return invalidf("A scheduled message requires a recipient and text")
		}
		if _, err := resolveInbox(ctx, tx, team, a.Message.To, ""); err != nil {
			return err
		}
	}
	if a.Prompt != nil {
		n++
		if strings.TrimSpace(a.Prompt.Profile) == "" || strings.TrimSpace(a.Prompt.Text) == "" {
			return invalidf("A scheduled prompt requires a profile and text")
		}
	}
	if a.Reflection != nil {
		n++
		var member string
		err := tx.QueryRowContext(ctx, "SELECT name FROM members WHERE team=? AND name=? AND user_name=?",
			team, a.Reflection.Member, a.Reflection.User).Scan(&member)
		if errors.Is(err, sql.ErrNoRows) {
			return invalidf("Reflection member %q does not exist for this user", a.Reflection.Member)
		}
		if err != nil {
			return err
		}
	}
	if a.Retro != nil {
		n++
	}
	if n != 1 {
		return invalidf("A schedule requires exactly one action")
	}
	return nil
}

func (s *Store) CreateSchedule(ctx context.Context, team string, spec model.ScheduleSpec) (model.Schedule, error) {
	if err := validate(spec.Name, "schedule name"); err != nil {
		return model.Schedule{}, err
	}
	if spec.Timezone == "" {
		spec.Timezone = "UTC"
	}
	next, err := nextScheduleTime(spec, s.Now())
	if err != nil {
		return model.Schedule{}, err
	}
	raw, err := json.Marshal(spec.Action)
	if err != nil {
		return model.Schedule{}, err
	}
	out := model.Schedule{Team: team, ScheduleSpec: spec, Enabled: true, NextRunAt: next}
	err = s.write(ctx, func(tx *sql.Tx) error {
		if err := requireTeam(ctx, tx, team); err != nil {
			return err
		}
		if err := checkScheduleAction(ctx, tx, team, spec.Action); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO schedules(team,name,cron,timezone,action,next_run_at)
VALUES(?,?,?,?,?,?) ON CONFLICT(team,name) DO NOTHING`, team, spec.Name, spec.Cron, spec.Timezone, string(raw), next.Unix())
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err == nil && n == 0 {
			return conflictf("Schedule %q already exists", spec.Name)
		}
		return err
	})
	return out, err
}

func getSchedule(ctx context.Context, q queryer, team, name string) (model.Schedule, error) {
	out, err := scanSchedule(q.QueryRowContext(ctx, "SELECT "+scheduleColumns+" FROM schedules WHERE team=? AND name=?", team, name))
	if errors.Is(err, sql.ErrNoRows) {
		err = notFoundf("Schedule %q not found", name)
	}
	return out, err
}

func (s *Store) GetSchedule(ctx context.Context, team, name string) (model.Schedule, error) {
	return getSchedule(ctx, s.readDB(), team, name)
}

func (s *Store) ListSchedules(ctx context.Context, team string) ([]model.Schedule, error) {
	if err := requireTeam(ctx, s.readDB(), team); err != nil {
		return nil, err
	}
	rows, err := s.readDB().QueryContext(ctx, "SELECT "+scheduleColumns+" FROM schedules WHERE team=? ORDER BY name", team)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Schedule{}
	for rows.Next() {
		spec, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, spec)
	}
	return out, rows.Err()
}

func (s *Store) SetScheduleEnabled(ctx context.Context, team, name string, enabled bool) (model.Schedule, error) {
	var out model.Schedule
	err := s.write(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = getSchedule(ctx, tx, team, name)
		if err != nil || out.Enabled == enabled {
			return err
		}
		now := s.Now()
		if out.LeaseUntil != nil && out.LeaseUntil.After(now) {
			return conflictf("Schedule %q has an active occurrence", name)
		}
		if enabled {
			out.NextRunAt, err = nextScheduleTime(out.ScheduleSpec, now)
			if err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE schedules SET enabled=?, next_run_at=?, attempts=0, retry_at=0, lease_until=0, lease_token=''
WHERE team=? AND name=?`, enabled, out.NextRunAt.Unix(), team, name)
		out.Enabled, out.Attempts, out.RetryAt, out.LeaseUntil = enabled, 0, nil, nil
		return err
	})
	return out, err
}

func (s *Store) DeleteSchedule(ctx context.Context, team, name string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		out, err := getSchedule(ctx, tx, team, name)
		if err != nil {
			return err
		}
		if out.LeaseUntil != nil && out.LeaseUntil.After(s.Now()) {
			return conflictf("Schedule %q has an active occurrence", name)
		}
		_, err = tx.ExecContext(ctx, "DELETE FROM schedules WHERE team=? AND name=?", team, name)
		return err
	})
}

const readySchedule = "enabled=1 AND MAX(next_run_at,retry_at,lease_until)<=?"

// ClaimSchedule leases the oldest ready occurrence. A crashed attempt consumes
// an attempt and becomes available again after its lease expires.
func (s *Store) ClaimSchedule(ctx context.Context) (ScheduleClaim, error) {
	now := s.Now()
	query := "SELECT " + scheduleColumns + " FROM schedules WHERE " + readySchedule +
		" ORDER BY MAX(next_run_at,retry_at,lease_until) LIMIT 1"
	out, err := scanSchedule(s.readDB().QueryRowContext(ctx, query, now.Unix()))
	if errors.Is(err, sql.ErrNoRows) {
		return ScheduleClaim{}, nil
	}
	if err != nil {
		return ScheduleClaim{}, err
	}
	var claim ScheduleClaim
	err = s.write(ctx, func(tx *sql.Tx) error {
		if out.Attempts >= scheduleMaxAttempts {
			next, enabled, message := advanceSchedule(out, now, "Last attempt lease expired")
			res, err := tx.ExecContext(ctx, `UPDATE schedules SET next_run_at=?,enabled=?,attempts=0,retry_at=0,
lease_until=0,lease_token='',last_run_at=?,last_error=?,last_result=''
WHERE team=? AND name=? AND next_run_at=? AND attempts=? AND `+readySchedule,
				next.Unix(), enabled, now.Unix(), message, out.Team, out.Name, out.NextRunAt.Unix(), out.Attempts, now.Unix())
			return checkScheduleUpdate(res, err)
		}
		token := randomHex(24)
		until := now.Add(ScheduleLease)
		res, err := tx.ExecContext(ctx, `UPDATE schedules SET attempts=attempts+1, retry_at=0, lease_until=?, lease_token=?
WHERE team=? AND name=? AND next_run_at=? AND attempts=? AND `+readySchedule,
			until.Unix(), token, out.Team, out.Name, out.NextRunAt.Unix(), out.Attempts, now.Unix())
		if err := checkScheduleUpdate(res, err); err != nil {
			return err
		}
		out.Attempts++
		out.LeaseUntil, out.RetryAt = scheduleTime(until.Unix()), nil
		claim = ScheduleClaim{Schedule: out, token: token}
		return nil
	})
	if errors.Is(err, errScheduleChanged) {
		return ScheduleClaim{}, nil
	}
	return claim, err
}

func checkScheduleUpdate(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return errScheduleChanged
	}
	return err
}

func (s *Store) RenewSchedule(ctx context.Context, claim ScheduleClaim) error {
	now := s.Now()
	res, err := s.db.ExecContext(ctx, `UPDATE schedules SET lease_until=? WHERE team=? AND name=? AND lease_token=? AND lease_until>?`,
		now.Add(ScheduleLease).Unix(), claim.Schedule.Team, claim.Schedule.Name, claim.token, now.Unix())
	return checkScheduleUpdate(res, err)
}

func advanceSchedule(out model.Schedule, now time.Time, message string) (time.Time, bool, string) {
	next, err := nextScheduleTime(out.ScheduleSpec, now)
	if err != nil {
		return out.NextRunAt, false, err.Error()
	}
	return next, true, message
}

// CompleteSchedule commits a local action and its schedule transition in the
// same transaction. External actions supply their outcome after execution.
func (s *Store) CompleteSchedule(ctx context.Context, claim ScheduleClaim, output string, runErr error) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		out, now := claim.Schedule, s.Now()
		var message string
		if runErr != nil {
			message = runErr.Error()
			if len(message) > 2048 {
				message = strings.ToValidUTF8(message[:2048], "")
			}
		}
		next, enabled, attempts, retry, last := out.NextRunAt, true, out.Attempts, int64(0), int64(0)
		if runErr != nil && out.Attempts < scheduleMaxAttempts {
			retry = now.Add(time.Duration(out.Attempts) * 15 * time.Second).Unix()
		} else {
			next, enabled, message = advanceSchedule(out, now, message)
			attempts, last = 0, now.Unix()
		}
		res, err := tx.ExecContext(ctx, `UPDATE schedules SET next_run_at=?, enabled=?, attempts=?, retry_at=?,
lease_until=0, lease_token='', last_run_at=CASE WHEN ?=0 THEN last_run_at ELSE ? END, last_error=?,
last_result=CASE WHEN ?=0 THEN last_result ELSE ? END
WHERE team=? AND name=? AND lease_token=? AND lease_until>?`,
			next.Unix(), enabled, attempts, retry, last, last, message, last, output, out.Team, out.Name, claim.token, now.Unix())
		if err := checkScheduleUpdate(res, err); err != nil {
			return err
		}
		if runErr == nil {
			return s.runLocalSchedule(ctx, tx, out)
		}
		return nil
	})
}

func (s *Store) runLocalSchedule(ctx context.Context, tx *sql.Tx, out model.Schedule) error {
	if task := out.Action.Task; task != nil {
		if task.Owner != "" {
			if _, err := teamMemberInbox(ctx, tx, out.Team, task.Owner); err != nil {
				return err
			}
		}
		_, err := s.createTask(ctx, tx, out.Team, CreateTaskInput{
			Subject: task.Subject, Description: task.Description, Owner: task.Owner,
			Metadata: map[string]any{"schedule": out.Name, "scheduledAt": out.NextRunAt},
		})
		return err
	}
	if msg := out.Action.Message; msg != nil {
		inbox, err := resolveInbox(ctx, tx, out.Team, msg.To, "")
		if err != nil {
			return err
		}
		return deliver(ctx, tx, out.Team, inbox, model.Message{
			Type: "message", From: "team-worker", To: msg.To, Content: msg.Content,
			RequestID: randomHex(12), Timestamp: s.timestamp(),
		})
	}
	return nil
}
