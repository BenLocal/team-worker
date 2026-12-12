package client

import (
	"context"
	"net/http"

	"github.com/benlocal/team-worker/internal/model"
)

func (c *Client) CreateSchedule(ctx context.Context, team string, spec model.ScheduleSpec) (model.Schedule, error) {
	return doJSON[model.Schedule](c, ctx, http.MethodPost, teamPath(team, "schedules"), nil, spec)
}

func (c *Client) ListSchedules(ctx context.Context, team string) ([]model.Schedule, error) {
	return doJSON[[]model.Schedule](c, ctx, http.MethodGet, teamPath(team, "schedules"), nil, nil)
}

func (c *Client) GetSchedule(ctx context.Context, team, name string) (model.Schedule, error) {
	return doJSON[model.Schedule](c, ctx, http.MethodGet, teamPath(team, "schedules", name), nil, nil)
}

func (c *Client) SetScheduleEnabled(ctx context.Context, team, name string, enabled bool) (model.Schedule, error) {
	return doJSON[model.Schedule](c, ctx, http.MethodPatch, teamPath(team, "schedules", name), nil, map[string]bool{"enabled": enabled})
}

func (c *Client) DeleteSchedule(ctx context.Context, team, name string) (map[string]bool, error) {
	return doJSON[map[string]bool](c, ctx, http.MethodDelete, teamPath(team, "schedules", name), nil, nil)
}
