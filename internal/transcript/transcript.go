// Package transcript persists agent conversation histories in a dedicated
// SQLite database separate from team-worker's primary state store.
package transcript

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

const (
	// MaxToolContentBytes caps a single stored tool output (shell stdout, diff,
	// MCP response) so one noisy command cannot bloat transcripts.db or slow
	// down Web board loads.
	MaxToolContentBytes = 64 << 10
	// MaxMessageContentBytes caps non-tool messages (prompts, assistant replies).
	MaxMessageContentBytes = 256 << 10
	// DefaultMaxMessagesPerAgent is how many recent messages Maintain keeps per
	// (team, agent).
	DefaultMaxMessagesPerAgent = 2000
	// DefaultProtectedRuns keeps all recorded messages for the newest runs.
	DefaultProtectedRuns = 5
	// DefaultSessionRetention is how long ended sessions are kept before pruning.
	DefaultSessionRetention = 30 * 24 * time.Hour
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

// MaintenanceStats reports what Maintain cleaned up.
type MaintenanceStats struct {
	MessagesDeleted   int64
	MessagesTruncated int64
	SessionsDeleted   int64
	Vacuumed          bool
}

// Total reports how many rows Maintain modified.
func (m MaintenanceStats) Total() int64 {
	return m.MessagesDeleted + m.MessagesTruncated + m.SessionsDeleted
}

// Store wraps the dedicated SQLite database for agent transcripts.
// Writes are serialized in-process via writeMu while WAL mode lets read queries
// run concurrently on the remaining pool connections.
type Store struct {
	db      *sql.DB
	writeMu sync.Mutex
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
CREATE INDEX IF NOT EXISTS idx_messages_team_agent_thread ON messages(team, agent, thread_id, id);
CREATE INDEX IF NOT EXISTS idx_messages_team_agent_run ON messages(team, agent, run_id, id);
CREATE INDEX IF NOT EXISTS idx_messages_thread ON messages(thread_id, id);
CREATE INDEX IF NOT EXISTS idx_sessions_team_agent_id ON sessions(team, agent, id);
CREATE INDEX IF NOT EXISTS idx_messages_team_created ON messages(team, created_at);
CREATE TABLE IF NOT EXISTS run_stats (
	team TEXT NOT NULL,
	agent TEXT NOT NULL,
	run_id TEXT NOT NULL,
	thread_id TEXT NOT NULL,
	started_at TEXT NOT NULL,
	ended_at TEXT NOT NULL,
	body TEXT NOT NULL,
	PRIMARY KEY(team,agent,run_id)
);
CREATE INDEX IF NOT EXISTS idx_run_stats_team_ended ON run_stats(team,ended_at);
`

// Open creates or opens the transcript SQLite database at path.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create transcript db dir: %w", err)
	}
	location := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	dsn := location.String() + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=cache_size(-8000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open transcript db: %w", err)
	}
	db.SetMaxOpenConns(4)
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

func maxContentBytesForRole(role string) int {
	if role == "tool" {
		return MaxToolContentBytes
	}
	return MaxMessageContentBytes
}

// truncateContent keeps the head and tail of s when len(s) exceeds maxBytes,
// cutting on valid UTF-8 rune boundaries so multibyte characters stay intact.
func truncateContent(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	omitted := len(s) - maxBytes
	marker := fmt.Sprintf("\n... [truncated %d bytes] ...\n", omitted)
	budget := maxBytes - len(marker)
	if budget <= 16 {
		return cutUTF8Prefix(s, maxBytes)
	}
	headBudget := (budget * 2) / 3
	tailBudget := budget - headBudget
	head := cutUTF8Prefix(s, headBudget)
	tail := cutUTF8Suffix(s, tailBudget)
	actualOmitted := len(s) - len(head) - len(tail)
	if actualOmitted <= 0 {
		return s
	}
	return head + fmt.Sprintf("\n... [truncated %d bytes] ...\n", actualOmitted) + tail
}

func cutUTF8Prefix(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	i := maxBytes
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}

func cutUTF8Suffix(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	i := len(s) - maxBytes
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return s[i:]
}

// UpsertSession records or updates a session row when a thread starts or resumes.
func (s *Store) UpsertSession(ctx context.Context, sess Session) error {
	if s == nil || s.db == nil {
		return nil
	}
	if sess.StartedAt == "" {
		sess.StartedAt = nowTS()
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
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
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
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
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `
UPDATE sessions SET ended_at = ? WHERE team = ? AND agent = ? AND run_id = ? AND ended_at = ''
`, nowTS(), team, agent, runID)
	if err != nil {
		return err
	}
	if err = summarizeRun(ctx, tx, team, agent, runID); err != nil {
		return err
	}
	return tx.Commit()
}

// AppendMessage inserts one conversation message into the transcript database,
// capping oversized payloads to keep storage and read latency bounded.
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
	if msg.Role == "tool" {
		var meta map[string]any
		if err := json.Unmarshal([]byte(msg.Metadata), &meta); err == nil && meta != nil {
			meta["outputBytes"] = len(msg.Content)
			if data, err := json.Marshal(meta); err == nil {
				msg.Metadata = string(data)
			}
		}
	}
	msg.Content = truncateContent(msg.Content, maxContentBytesForRole(msg.Role))
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.db.ExecContext(ctx, `
INSERT INTO messages (team, agent, run_id, thread_id, turn_id, item_id, role, kind, content, metadata, created_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`, msg.Team, msg.Agent, msg.RunID, msg.ThreadID, msg.TurnID, msg.ItemID, msg.Role, msg.Kind, msg.Content, msg.Metadata, msg.CreatedAt)
	return err
}

// ListMessages returns the most recent limit messages for an agent (optionally
// filtered by threadID), ordered chronologically from oldest to newest.
func (s *Store) ListMessages(ctx context.Context, team, agent, threadID string, limit int) ([]Message, error) {
	out, _, err := s.ReadMessages(ctx, team, agent, MessageFilter{ThreadID: threadID, Limit: limit})
	return out, err
}

type MessageFilter struct {
	ThreadID string
	RunID    string
	BeforeID int64
	Limit    int
}

type TurnTiming struct {
	StartedAt string `json:"startedAt,omitempty"`
	EndedAt   string `json:"endedAt,omitempty"`
	Status    string `json:"status,omitempty"`
}

// TurnTimings includes both boundaries even when a turn spans page boundaries.
func (s *Store) TurnTimings(ctx context.Context, team, agent, runID string, messages []Message) (map[string]TurnTiming, error) {
	timings := map[string]TurnTiming{}
	args := []any{team, agent, runID}
	for _, msg := range messages {
		if msg.TurnID != "" {
			if _, ok := timings[msg.TurnID]; !ok {
				timings[msg.TurnID] = TurnTiming{}
				args = append(args, msg.TurnID)
			}
		}
	}
	if len(timings) == 0 {
		return timings, nil
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(timings)), ",")
	rows, err := s.db.QueryContext(ctx, `
SELECT turn_id, kind, created_at, content FROM messages
WHERE team = ? AND agent = ? AND run_id = ?
  AND kind IN ('turnStarted', 'turnCompleted') AND turn_id IN (`+marks+`)
ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, kind, at, content string
		if err := rows.Scan(&id, &kind, &at, &content); err != nil {
			return nil, err
		}
		timing := timings[id]
		if kind == "turnStarted" && timing.StartedAt == "" {
			timing.StartedAt = at
		}
		if kind == "turnCompleted" {
			timing.EndedAt, timing.Status = at, content
		}
		timings[id] = timing
	}
	return timings, rows.Err()
}

// ReadMessages returns one page in conversation order and the cursor for older items.
func (s *Store) ReadMessages(ctx context.Context, team, agent string, filter MessageFilter) ([]Message, int64, error) {
	if s == nil || s.db == nil {
		return []Message{}, 0, nil
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	query := `
SELECT id, team, agent, run_id, thread_id, turn_id, item_id, role, kind, content, metadata, created_at
FROM (
	SELECT id, team, agent, run_id, thread_id, turn_id, item_id, role, kind, content, metadata, created_at
	FROM messages
	WHERE team = ? AND agent = ?`
	args := []any{team, agent}
	if filter.ThreadID != "" {
		query += " AND thread_id = ?"
		args = append(args, filter.ThreadID)
	}
	if filter.RunID != "" {
		query += " AND run_id = ?"
		args = append(args, filter.RunID)
	} else {
		query += " AND kind NOT IN ('turnStarted', 'turnCompleted')"
	}
	query += " AND kind NOT IN ('turnUsage','toolStarted')"
	if filter.BeforeID > 0 {
		query += " AND id < ?"
		args = append(args, filter.BeforeID)
	}
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY id DESC LIMIT ?) ORDER BY id ASC", append(args, limit+1)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Message{}
	for rows.Next() {
		var m Message
		if err := rows.Scan(&m.ID, &m.Team, &m.Agent, &m.RunID, &m.ThreadID, &m.TurnID, &m.ItemID, &m.Role, &m.Kind, &m.Content, &m.Metadata, &m.CreatedAt); err != nil {
			return nil, 0, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if len(out) > limit {
		return out[1:], out[1].ID, nil
	}
	return out, 0, nil
}

// ListSessions returns recorded sessions for an agent, newest first.
func (s *Store) ListSessions(ctx context.Context, team, agent string, limit int) ([]Session, error) {
	return s.listSessions(ctx, team, agent, limit, true)
}

// ListSessionSummaries returns recorded sessions for an agent without the
// bulky developer instructions column, keeping API and Web board loads light.
func (s *Store) ListSessionSummaries(ctx context.Context, team, agent string, limit int) ([]Session, error) {
	return s.listSessions(ctx, team, agent, limit, false)
}

func (s *Store) listSessions(ctx context.Context, team, agent string, limit int, includeInstructions bool) ([]Session, error) {
	if s == nil || s.db == nil {
		return []Session{}, nil
	}
	if limit <= 0 {
		limit = 20
	}
	instCol := "''"
	if includeInstructions {
		instCol = "instructions"
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT id, team, agent, run_id, thread_id, model, cwd, `+instCol+`, started_at, ended_at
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

// Maintain prunes messages beyond maxMessagesPerAgent per (team, agent), trims
// oversized historical messages, removes aged ended sessions, checkpoints the
// WAL, and vacuums when significant free space can be reclaimed.
func (s *Store) Maintain(ctx context.Context, maxMessagesPerAgent int, sessionRetention time.Duration, protectedRuns int) (MaintenanceStats, error) {
	var stats MaintenanceStats
	if s == nil || s.db == nil {
		return stats, nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if maxMessagesPerAgent > 0 {
		res, err := s.db.ExecContext(ctx, `
WITH protected AS (
	SELECT team, agent, run_id FROM (
		SELECT team, agent, run_id, ROW_NUMBER() OVER (PARTITION BY team, agent ORDER BY id DESC) AS rn FROM sessions
	) WHERE rn <= ?
), excess AS (
	SELECT id FROM (
		SELECT id, team, agent, run_id, ROW_NUMBER() OVER (PARTITION BY team, agent ORDER BY id DESC) AS rn FROM messages
	) AS m WHERE rn > ? AND NOT EXISTS (
		SELECT 1 FROM protected p WHERE p.team = m.team AND p.agent = m.agent AND p.run_id = m.run_id
	)
)
DELETE FROM messages WHERE id IN (SELECT id FROM excess)
`, protectedRuns, maxMessagesPerAgent)
		if err != nil {
			return stats, err
		}
		stats.MessagesDeleted, err = res.RowsAffected()
		if err != nil {
			return stats, err
		}
	}

	// Trim legacy oversized messages created before write-time capping existed.
	type bigRow struct {
		id      int64
		role    string
		content string
	}
	bigRows, err := s.db.QueryContext(ctx, `
SELECT id, role, content FROM messages
WHERE (role = 'tool' AND length(CAST(content AS BLOB)) > ?)
   OR (role != 'tool' AND length(CAST(content AS BLOB)) > ?)
LIMIT 200
`, MaxToolContentBytes, MaxMessageContentBytes)
	if err != nil {
		return stats, err
	}
	var toTrim []bigRow
	for bigRows.Next() {
		var r bigRow
		if err := bigRows.Scan(&r.id, &r.role, &r.content); err != nil {
			_ = bigRows.Close()
			return stats, err
		}
		toTrim = append(toTrim, r)
	}
	if err := bigRows.Err(); err != nil {
		_ = bigRows.Close()
		return stats, err
	}
	_ = bigRows.Close()

	for _, r := range toTrim {
		trimmed := truncateContent(r.content, maxContentBytesForRole(r.role))
		if trimmed == r.content {
			continue
		}
		res, err := s.db.ExecContext(ctx, `UPDATE messages SET content = ? WHERE id = ?`, trimmed, r.id)
		if err != nil {
			return stats, err
		}
		n, _ := res.RowsAffected()
		stats.MessagesTruncated += n
	}

	if sessionRetention > 0 {
		cutoffTS := time.Now().UTC().Add(-sessionRetention).Format(time.RFC3339Nano)
		res, err := s.db.ExecContext(ctx, `
DELETE FROM sessions
WHERE ended_at != '' AND ended_at < ?
  AND id NOT IN (
	SELECT id FROM (
		SELECT id, ROW_NUMBER() OVER (PARTITION BY team, agent ORDER BY id DESC) AS rn FROM sessions
	) WHERE rn <= ?
  )
`, cutoffTS, max(protectedRuns, 1))
		if err != nil {
			return stats, err
		}
		n, _ := res.RowsAffected()
		stats.SessionsDeleted += n
	}

	_, _ = s.db.ExecContext(ctx, `PRAGMA optimize`)
	_, _ = s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)

	var pageCount, freeCount int64
	if err := s.db.QueryRowContext(ctx, `PRAGMA page_count`).Scan(&pageCount); err == nil {
		if err := s.db.QueryRowContext(ctx, `PRAGMA freelist_count`).Scan(&freeCount); err == nil {
			if freeCount > 1000 && pageCount > 0 && freeCount*5 >= pageCount {
				if _, err := s.db.ExecContext(ctx, `VACUUM`); err == nil {
					stats.Vacuumed = true
					// VACUUM writes the rebuilt pages into the WAL; truncate it immediately.
					_, _ = s.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
				}
			}
		}
	}
	return stats, nil
}
