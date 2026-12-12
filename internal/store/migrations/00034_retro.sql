-- +goose Up
CREATE TABLE task_run_observations (
    team TEXT NOT NULL,
    task_id TEXT NOT NULL,
    agent TEXT NOT NULL,
    run_id TEXT NOT NULL,
    turn_id TEXT NOT NULL,
    observed_at TEXT NOT NULL,
    PRIMARY KEY (team,task_id,agent,run_id,turn_id),
    FOREIGN KEY (team,task_id) REFERENCES tasks(team,id) ON DELETE CASCADE
);
CREATE INDEX task_run_observations_by_run ON task_run_observations(team,agent,run_id,turn_id);
CREATE INDEX task_run_observations_run_team ON task_run_observations(team,run_id);
CREATE TABLE retro_reports (
    team TEXT NOT NULL REFERENCES teams(name) ON DELETE CASCADE,
    day TEXT NOT NULL,
    notified INTEGER NOT NULL DEFAULT 0,
    body TEXT NOT NULL,
    PRIMARY KEY (team,day)
);
CREATE TABLE retro_changes (
    team TEXT NOT NULL REFERENCES teams(name) ON DELETE CASCADE,
    id TEXT NOT NULL,
    body TEXT NOT NULL,
    PRIMARY KEY (team,id)
);
PRAGMA user_version = 34;
