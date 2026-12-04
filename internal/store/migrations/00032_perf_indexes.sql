-- +goose Up
CREATE INDEX tasks_team_status ON tasks(team, status);
CREATE INDEX tasks_parent_id ON tasks(team, json_extract(tracking, '$.parentId'))
    WHERE json_extract(tracking, '$.parentId') IS NOT NULL AND json_extract(tracking, '$.parentId') != '';
CREATE INDEX tasks_unassigned_pending ON tasks(status, owner)
    WHERE status = 'pending' AND owner = '';
CREATE INDEX tasks_completed_result_updated ON tasks(updated_at DESC)
    WHERE status = 'completed' AND result <> 'null';
CREATE INDEX tasks_stats_cover ON tasks(
    team,
    status,
    json_extract(tracking, '$.kind'),
    json_type(metadata, '$.duration_seconds'),
    json_extract(metadata, '$.duration_seconds')
);
CREATE INDEX events_team_chat_id ON events(team, id)
    WHERE kind IN ('message', 'chat-event');
PRAGMA user_version = 32;
