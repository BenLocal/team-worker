-- +goose Up
CREATE TABLE operator_questions (
    team TEXT NOT NULL REFERENCES teams(name) ON DELETE CASCADE,
    key TEXT NOT NULL,
    sender TEXT NOT NULL,
    content TEXT NOT NULL,
    opened_at TEXT NOT NULL,
    remind_at INTEGER,
    closed INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (team, key)
);
CREATE INDEX operator_questions_due ON operator_questions(remind_at) WHERE remind_at IS NOT NULL;
PRAGMA user_version = 35;
