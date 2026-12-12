package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/benlocal/team-worker/internal/model"
)

// Questions track correspondence only. A reply grants no permissions.
func trackQuestion(ctx context.Context, tx *sql.Tx, team string, msg model.Message) error {
	if msg.Type != "operator_question" && msg.Type != "operator_reply" {
		return nil
	}
	if err := validate(msg.Key, "question key"); err != nil {
		return err
	}
	if strings.TrimSpace(msg.Content) == "" {
		return invalidf("Question or reply cannot be empty")
	}
	leader, err := joinLeader(ctx, tx, team)
	if err != nil {
		return err
	}
	if msg.Type == "operator_question" {
		if msg.From != leader.Name || msg.To != OperatorInbox {
			return invalidf("Only leader-to-operator questions are supported")
		}
		sent, err := time.Parse(time.RFC3339Nano, msg.Timestamp)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO operator_questions(team,key,sender,content,opened_at,remind_at)
 VALUES(?,?,?,?,?,?) ON CONFLICT(team,key) DO NOTHING`, team, msg.Key, msg.From, msg.Content, msg.Timestamp, sent.Add(time.Hour).UnixMilli())
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return conflictf("Question key already used")
		}
		return nil
	}
	if msg.From != OperatorInbox || msg.To != leader.Name {
		return invalidf("Only operator-to-leader replies are supported")
	}
	res, err := tx.ExecContext(ctx, "UPDATE operator_questions SET closed=1,remind_at=NULL WHERE team=? AND key=? AND closed=0", team, msg.Key)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return notFoundf("No open question with this key")
	}
	return nil
}

func openQuestions(ctx context.Context, q queryer, team string) ([]model.OperatorQuestion, error) {
	rows, err := q.QueryContext(ctx, `SELECT key,sender,content,opened_at,remind_at IS NULL FROM operator_questions WHERE team=? AND closed=0 ORDER BY opened_at,key`, team)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.OperatorQuestion
	for rows.Next() {
		var item model.OperatorQuestion
		if err := rows.Scan(&item.Key, &item.From, &item.Content, &item.OpenedAt, &item.Reminded); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// Claim one due reminder per tick. Delivery and the claim commit together.
func remindQuestion(ctx context.Context, tx *sql.Tx, now time.Time, stamp string) error {
	var team, key, content string
	err := tx.QueryRowContext(ctx, `UPDATE operator_questions SET remind_at=NULL WHERE rowid=(
 SELECT rowid FROM operator_questions WHERE remind_at<=? ORDER BY remind_at,rowid LIMIT 1)
 RETURNING team,key,content`, now.UnixMilli()).Scan(&team, &key, &content)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return deliver(ctx, tx, team, OperatorInbox, model.Message{Type: "message", From: "team-worker", To: OperatorInbox, Key: key, RequestID: randomHex(12), Timestamp: stamp, Content: "Operator reply pending [" + key + "]: " + content})
}
