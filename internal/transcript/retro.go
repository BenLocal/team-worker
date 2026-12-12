package transcript

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/benlocal/team-worker/internal/model"
)

const retroToolBytes = `CASE WHEN role='tool' THEN
	COALESCE(CASE WHEN json_valid(metadata) THEN json_extract(metadata,'$.outputBytes') END,length(CAST(content AS BLOB))) ELSE 0 END`

type retroQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func retroTurns(ctx context.Context, q retroQueryer, where string, args ...any) ([]model.RetroTurn, error) {
	rows, err := q.QueryContext(ctx, `SELECT agent,run_id,turn_id,
	COALESCE((SELECT model FROM sessions s WHERE s.team=messages.team AND s.agent=messages.agent AND s.run_id=messages.run_id),''),
	COALESCE(MIN(CASE WHEN kind='turnStarted' THEN created_at END),''),
	COALESCE(MAX(CASE WHEN kind='turnCompleted' THEN created_at END),''),
	COALESCE(MIN(CASE WHEN role='tool' OR kind='toolStarted' THEN created_at END),''),
	SUM(role='tool'), SUM(`+retroToolBytes+`), SUM(kind='steer'), SUM(kind='contextCompaction'),
	SUM(CASE WHEN kind='turnUsage' AND json_valid(metadata) THEN COALESCE(json_extract(metadata,'$.inputTokens'),0) ELSE 0 END),
	SUM(CASE WHEN kind='turnUsage' AND json_valid(metadata) THEN COALESCE(json_extract(metadata,'$.outputTokens'),0) ELSE 0 END),
	SUM(CASE WHEN kind='turnUsage' AND json_valid(metadata) THEN COALESCE(json_extract(metadata,'$.cachedInputTokens'),0) ELSE 0 END),
	MAX(kind='turnUsage') FROM messages WHERE `+where+`
	GROUP BY agent,run_id,turn_id ORDER BY MIN(id)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.RetroTurn{}
	for rows.Next() {
		var t model.RetroTurn
		if err := rows.Scan(&t.Agent, &t.RunID, &t.TurnID, &t.Model, &t.StartedAt, &t.EndedAt, &t.FirstTool, &t.Tools,
			&t.ToolBytes, &t.Steers, &t.Compacted, &t.Usage.Input, &t.Usage.Output, &t.Usage.Cached, &t.Usage.Turns); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) RetroToolSizes(ctx context.Context, team string, from, to time.Time) (map[string]model.RetroMetric, error) {
	var p50, p90 float64
	var n int
	err := s.db.QueryRowContext(ctx, `WITH items AS (
		SELECT `+retroToolBytes+` AS bytes FROM messages
		WHERE team=? AND created_at>=? AND created_at<? AND role='tool'
	), ranked AS (
		SELECT bytes, ROW_NUMBER() OVER (ORDER BY bytes) AS i, COUNT(*) OVER () AS n FROM items
	)
	SELECT COALESCE(MAX(CASE WHEN i=(n+1)/2 THEN bytes END),0),
		COALESCE(MAX(CASE WHEN i=(9*n+9)/10 THEN bytes END),0), COALESCE(MAX(n),0) FROM ranked`,
		team, retroBoundary(from), retroBoundary(to)).Scan(&p50, &p90, &n)
	if err != nil {
		return nil, err
	}
	return map[string]model.RetroMetric{
		"tool_output_bytes_p50": {Value: p50, Samples: n},
		"tool_output_bytes_p90": {Value: p90, Samples: n},
	}, nil
}

type runSummary struct {
	Model       string           `json:"model,omitempty"`
	Seconds     float64          `json:"seconds"`
	Turns       int              `json:"turns"`
	Tools       int              `json:"tools"`
	Steers      int              `json:"steers"`
	Compactions int              `json:"compactions"`
	ToolBytes   int64            `json:"toolBytes"`
	Tokens      model.RetroUsage `json:"tokens"`
}

func summarizeRun(ctx context.Context, tx *sql.Tx, team, agent, runID string) error {
	var threadID, started, ended string
	var out runSummary
	err := tx.QueryRowContext(ctx, `SELECT thread_id,model,started_at,ended_at FROM sessions WHERE team=? AND agent=? AND run_id=?`,
		team, agent, runID).Scan(&threadID, &out.Model, &started, &ended)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	turns, err := retroTurns(ctx, tx, "team=? AND agent=? AND run_id=?", team, agent, runID)
	if err != nil {
		return err
	}
	start, e1 := time.Parse(time.RFC3339Nano, started)
	end, e2 := time.Parse(time.RFC3339Nano, ended)
	if e1 == nil && e2 == nil && !end.Before(start) {
		out.Seconds = end.Sub(start).Seconds()
	}
	for _, t := range turns {
		if t.TurnID != "" {
			out.Turns++
		}
		out.Tools += t.Tools
		out.Steers += t.Steers
		out.Compactions += t.Compacted
		out.ToolBytes += t.ToolBytes
		out.Tokens.Add(t.Usage)
	}
	body, err := json.Marshal(out)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO run_stats(team,agent,run_id,thread_id,started_at,ended_at,body)
		VALUES(?,?,?,?,?,?,?) ON CONFLICT(team,agent,run_id) DO NOTHING`, team, agent, runID, threadID, started, ended, string(body))
	return err
}

// RetroActivity reads observations during the requested period, including
// active runs. Ended run summaries survive regular transcript pruning.
func (s *Store) RetroActivity(ctx context.Context, team string, from, to time.Time) ([]model.RetroTurn, []model.RetroFinding, int, error) {
	const where = "team=? AND created_at>=? AND created_at<?"
	args := []any{team, retroBoundary(from), retroBoundary(to)}
	turns, err := retroTurns(ctx, s.db, where, args...)
	if err != nil {
		return nil, nil, 0, err
	}
	var ended int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM run_stats WHERE team=? AND ended_at>=? AND ended_at<?", args...).Scan(&ended); err != nil {
		return nil, nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, `WITH commands AS (
		SELECT agent,run_id,turn_id,id,json_extract(metadata,'$.command') AS command,`+retroToolBytes+` AS bytes
		FROM messages WHERE `+where+` AND kind='commandExecution' AND json_valid(metadata)
	), ranked AS (
		SELECT *, COUNT(*) OVER (PARTITION BY command) AS calls,
		 SUM(bytes) OVER (PARTITION BY command) AS output_bytes,
		 ROW_NUMBER() OVER (PARTITION BY command ORDER BY id DESC) AS rn
		FROM commands WHERE command IS NOT NULL AND command <> ''
	)
	SELECT agent,run_id,turn_id,SUBSTR(command,1,512),calls,output_bytes FROM ranked
	WHERE rn=1 AND calls>1 ORDER BY calls DESC,output_bytes DESC,command LIMIT 5`, args...)
	if err != nil {
		return nil, nil, 0, err
	}
	defer rows.Close()
	findings := []model.RetroFinding{}
	for rows.Next() {
		f := model.RetroFinding{Kind: "repeated-command"}
		if err := rows.Scan(&f.Agent, &f.RunID, &f.TurnID, &f.Detail, &f.Count, &f.Bytes); err != nil {
			return nil, nil, 0, err
		}
		findings = append(findings, f)
	}
	return turns, findings, ended, rows.Err()
}

func retroBoundary(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05")
}
