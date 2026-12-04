package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/benlocal/team-worker/internal/model"
)

func (s *Store) SaveSession(ctx context.Context, session model.Session) (model.Session, error) {
	if err := validate(session.Agent, "agent name"); err != nil {
		return session, err
	}
	if err := model.ValidateIdentifier(session.User, "user", true); err != nil {
		return session, invalidf("%s", err)
	}
	if len(session.SessionID) > 1024 || session.Client == "" || session.MaxRestarts < 0 || session.RestartDelayMillis < 0 || session.RestartDelayMillis > 60000 {
		return session, invalidf("invalid session id or client")
	}
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := requireTeam(ctx, tx, session.Team); err != nil {
			return err
		}
		a, err := getAgent(ctx, tx, session.Team, session.Agent)
		if err != nil {
			return err
		}
		if a.RunID != session.RunID {
			return conflictf("Session belongs to a different agent run")
		}
		session.UpdatedAt = s.timestamp()
		data, err := json.Marshal(session)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO sessions(team, agent, user_name, data) VALUES (?, ?, ?, ?)
			ON CONFLICT(team, agent, user_name) DO UPDATE SET data = excluded.data`, session.Team, session.Agent, session.User, string(data))
		return err
	})
	return session, err
}

func (s *Store) GetSession(ctx context.Context, team, name, user string) (model.Session, error) {
	var out model.Session
	var data string
	err := s.readDB().QueryRowContext(ctx, "SELECT data FROM sessions WHERE team = ? AND agent = ? AND user_name = ?", team, name, user).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return out, notFoundf("No saved session for '%s'", name)
	}
	if err != nil {
		return out, err
	}
	err = json.Unmarshal([]byte(data), &out)
	return out, err
}

// ClearSessions deletes saved sessions: the named agent's for user, or every
// session in the team when name is empty. It returns how many it deleted.
func (s *Store) ClearSessions(ctx context.Context, team, name, user string) (int, error) {
	var n int64
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := requireTeam(ctx, tx, team); err != nil {
			return err
		}
		query, args := "DELETE FROM sessions WHERE team = ?", []any{team}
		if name != "" {
			query, args = query+" AND agent = ? AND user_name = ?", append(args, name, user)
		}
		res, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return int(n), err
}

func (s *Store) RequestAgentStop(ctx context.Context, team, name, runID string) (model.Agent, error) {
	var out model.Agent
	err := s.write(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = getAgent(ctx, tx, team, name)
		if err != nil {
			return err
		}
		if out.RunID != runID {
			return conflictf("Agent run has changed")
		}
		_, err = tx.ExecContext(ctx, "UPDATE agents SET stop_requested = 1 WHERE team = ? AND name = ?", team, name)
		out.StopRequested = true
		return err
	})
	return out, err
}

// StopTeamAgents records all stop intentions in one transaction before cleanup.
func (s *Store) StopTeamAgents(ctx context.Context, team string) ([]model.Agent, error) {
	agents := []model.Agent{}
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := requireTeam(ctx, tx, team); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, "SELECT "+agentColumns+" FROM agents WHERE team = ?", team)
		if err != nil {
			return err
		}
		for rows.Next() {
			a, scanErr := scanAgent(rows)
			if scanErr != nil {
				rows.Close()
				return scanErr
			}
			agents = append(agents, a)
		}
		rowErr := rows.Err()
		closeErr := rows.Close()
		if rowErr != nil {
			return rowErr
		}
		if closeErr != nil {
			return closeErr
		}
		_, err = tx.ExecContext(ctx, "UPDATE agents SET stop_requested = 1 WHERE team = ?", team)
		return err
	})
	return agents, err
}

// Sessions returns every saved session without a user, keyed by team and
// agent ("team/agent"), in one query.
func (s *Store) Sessions(ctx context.Context) (map[string]model.Session, error) {
	rows, err := s.readDB().QueryContext(ctx, "SELECT team, agent, data FROM sessions WHERE user_name = ''")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]model.Session{}
	for rows.Next() {
		var team, agent, data string
		if err := rows.Scan(&team, &agent, &data); err != nil {
			return nil, err
		}
		var session model.Session
		if err := json.Unmarshal([]byte(data), &session); err != nil {
			return nil, err
		}
		out[team+"/"+agent] = session
	}
	return out, rows.Err()
}

// AllSessions returns saved sessions in one query, including user-scoped members.
func (s *Store) AllSessions(ctx context.Context) ([]model.Session, error) {
	rows, err := s.readDB().QueryContext(ctx, "SELECT data FROM sessions ORDER BY team, user_name, agent")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Session{}
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var session model.Session
		if err := json.Unmarshal([]byte(data), &session); err != nil {
			return nil, err
		}
		out = append(out, session)
	}
	return out, rows.Err()
}
