-- +goose Up
CREATE TABLE schedules (
    team TEXT NOT NULL REFERENCES teams(name) ON DELETE CASCADE,
    name TEXT NOT NULL,
    cron TEXT NOT NULL,
    timezone TEXT NOT NULL,
    action TEXT NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 1,
    next_run_at INTEGER NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 0,
    retry_at INTEGER NOT NULL DEFAULT 0,
    lease_until INTEGER NOT NULL DEFAULT 0,
    lease_token TEXT NOT NULL DEFAULT '',
    last_run_at INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    last_result TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (team, name)
);
CREATE INDEX schedules_due ON schedules(MAX(next_run_at, retry_at, lease_until)) WHERE enabled = 1;
PRAGMA user_version = 33;
