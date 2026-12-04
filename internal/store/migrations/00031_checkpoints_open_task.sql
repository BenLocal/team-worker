-- +goose Up
CREATE INDEX checkpoints_open_task ON checkpoints(team, task_id)
    WHERE status NOT IN ('completed', 'canceled');
PRAGMA user_version = 31;
