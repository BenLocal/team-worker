// Package transcript persists agent conversation histories in a dedicated
// SQLite database separate from team-worker's primary state store.
package transcript

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// Session records one app-server run and its Codex thread metadata.
type Session struct {
	ID           int64  `json:"id"`
	Team         string `json:"team"`
	Agent        string `json:"agent"`
	RunID        string `json:"runId"`
	ThreadID     string `json:"threadId"`
	Model        string `json:"model,omitempty"`
	Cwd          string `json:"cwd,omitempty"`
	Instructions string `json:"instructions,omitempty"`
	StartedAt    string `json:"startedAt"`
	EndedAt      string `json:"endedAt,omitempty"`
}

// Message records a single conversation item (user turn, assistant reply,
// tool/command execution, system sync, or error) for an agent session.
type Message struct {
	ID        int64  `json:"id"`
	Team      string `json:"team"`
	Agent     string `json:"agent"`
	RunID     string `json:"runId"`
	ThreadID  string `json:"threadId"`
	TurnID    string `json:"turnId,omitempty"`
	ItemID    string `json:"itemId,omitempty"`
	Role      string `json:"role"` // user, assistant, tool, system, error
	Kind      string `json:"kind"` // prompt, steer, agentMessage, commandExecution, fileChange, mcpToolCall, instructionsSync, error
	Content   string `json:"content"`
	Metadata  string `json:"metadata,omitempty"`
	CreatedAt string `json:"createdAt"`
}

// Store wraps the dedicated SQLite database for agent transcripts.
type Store struct {
	db *sql.DB
}

const schemaSQL = `
CREATE TABLE IF NOT EXISTS sessions (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	team TEXT NOT NULL,
	agent TEXT NOT NULL,
	run_id TEXT NOT NULL,
	thread_id TEXT NOT NULL,
	model TEXT NOT NULL DEFAULT '',
	cwd TEXT NOT NULL DEFAULT '',
	instructions TEXT NOT NULL DEFAULT '',
	started_at TEXT NOT NULL,
	ended_at TEXT NOT NULL DEFAULT '',
	UNIQUE(team, agent, run_id)
);

CREATE TABLE IF NOT EXISTS messages (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	team TEXT NOT NULL,
	agent TEXT NOT NULL,
	run_id TEXT NOT NULL,
	thread_id TEXT NOT NULL,
	turn_id TEXT NOT NULL DEFAULT '',
	item_id TEXT NOT NULL DEFAULT '',
	role TEXT NOT NULL,
	kind TEXT NOT NULL,
	content TEXT NOT NULL,
	metadata TEXT NOT NULL DEFAULT '{}',
	created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_messages_team_agent ON messages(team, agent, id);
CREATE INDEX IF NOT EXISTS idx_messages_thread ON messages(thread_id, id);
`

// Open creates or opens the transcript SQLite database at path.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create transcript db dir: %w", err)
	}
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open transcript db: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init transcript schema: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil && !os.IsNotExist(err) {
		_ = db.Close()
		return nil, fmt.Errorf("chmod transcript db: %w", err)
	}
	return &Store{db: db}, nil
}

// Close closes the underlying SQLite connection.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func nowTS() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

// UpsertSession records or updates a session row when a thread starts or resumes.
func (s *Store) UpsertSession(ctx context.Context, sess Session) error {
	if s == nil || s.db == nil {
		return nil
	}
	if sess.StartedAt == "" {
		sess.StartedAt = nowTS()
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO sessions (team, agent, run_id, thread_id, model, cwd, instructions, started_at, ended_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(team, agent, run_id) DO UPDATE SET
	thread_id = excluded.thread_id,
	model = CASE WHEN excluded.model != '' THEN excluded.model ELSE sessions.model END,
	cwd = CASE WHEN excluded.cwd != '' THEN excluded.cwd ELSE sessions.cwd END,
	instructions = CASE WHEN excluded.instructions != '' THEN excluded.instructions ELSE sessions.instructions END
`, sess.Team, sess.Agent, sess.RunID, sess.ThreadID, sess.Model, sess.Cwd, sess.Instructions, sess.StartedAt, sess.EndedAt)
	return err
}

// UpdateInstructions stores the latest synced developer instructions for a run.
func (s *Store) UpdateInstructions(ctx context.Context, team, agent, runID, instructions string) error {
	if s == nil || s.db == nil {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
UPDATE sessions SET instructions = ? WHERE team = ? AND agent = ? AND run_id = ?
`, instructions, team, agent, runID)
	return err
}

// EndSession marks a session as finished.
func (s *Store) EndSession(ctx context.Context, team, agent, runID string) error {
	if s == nil || s.db == nil {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
UPDATE sessions SET ended_at = ? WHERE team = ? AND agent = ? AND run_id = ? AND ended_at = ''
`, nowTS(), team, agent, runID)
	return err
}

// AppendMessage inserts one conversation message into the transcript database.
func (s *Store) AppendMessage(ctx context.Context, msg Message) error {
	if s == nil || s.db == nil {
		return nil
	}
	if msg.CreatedAt == "" {
		msg.CreatedAt = nowTS()
	}
	if msg.Metadata == "" {
		msg.Metadata = "{}"
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO messages (team, agent, run_id, thread_id, turn_id, item_id, role, kind, content, metadata, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, msg.Team, msg.Agent, msg.RunID, msg.ThreadID, msg.TurnID, msg.ItemID, msg.Role, msg.Kind, msg.Content, msg.Metadata, msg.CreatedAt)
	return err
}

// ListMessages returns the most recent limit messages for an agent (optionally
// filtered by threadID), ordered chronologically from oldest to newest.
func (s *Store) ListMessages(ctx context.Context, team, agent, threadID string, limit int) ([]Message, error) {
	if s == nil || s.db == nil {
		return []Message{}, nil
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	var rows *sql.Rows
	var err error
	if threadID != "" {
		rows, err = s.db.QueryContext(ctx, `
SELECT id, team, agent, run_id, thread_id, turn_id, item_id, role, kind, content, metadata, created_at
FROM (
	SELECT id, team, agent, run_id, thread_id, turn_id, item_id, role, kind, content, metadata, created_at
	FROM messages
	WHERE team = ? AND agent = ? AND thread_id = ?
	ORDER BY id DESC
	LIMIT ?
) ORDER BY id ASC
`, team, agent, threadID, limit)
	} else {
		rows, err = s.db.QueryContext(ctx, `
SELECT id, team, agent, run_id, thread_id, turn_id, item_id, role, kind, content, metadata, created_at
FROM (
	SELECT id, team, agent, run_id, thread_id, turn_id, item_id, role, kind, content, metadata, created_at
	FROM messages
	WHERE team = ? AND agent = ?
	ORDER BY id DESC
	LIMIT ?
) ORDER BY id ASC
`, team, agent, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Message{}
	for rows.Next() {
		var m Message
		if err := rows.Scan(&m.ID, &m.Team, &m.Agent, &m.RunID, &m.ThreadID, &m.TurnID, &m.ItemID, &m.Role, &m.Kind, &m.Content, &m.Metadata, &m.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ListSessions returns recorded sessions for an agent, newest first.
func (s *Store) ListSessions(ctx context.Context, team, agent string, limit int) ([]Session, error) {
	if s == nil || s.db == nil {
		return []Session{}, nil
	}
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT id, team, agent, run_id, thread_id, model, cwd, instructions, started_at, ended_at
FROM sessions
WHERE team = ? AND agent = ?
ORDER BY id DESC
LIMIT ?
`, team, agent, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Session{}
	for rows.Next() {
		var sess Session
		if err := rows.Scan(&sess.ID, &sess.Team, &sess.Agent, &sess.RunID, &sess.ThreadID, &sess.Model, &sess.Cwd, &sess.Instructions, &sess.StartedAt, &sess.EndedAt); err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}
