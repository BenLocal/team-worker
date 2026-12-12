package client

import (
	"context"
	"net/http"

	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/store"
)

func (c *Client) RunRetro(ctx context.Context, team, day, zone string) (model.RetroReport, error) {
	return doJSON[model.RetroReport](c, ctx, http.MethodPost, teamPath(team, "retro"), nil, map[string]string{"day": day, "timezone": zone})
}

func (c *Client) GetRetro(ctx context.Context, team, day string) (model.RetroReport, error) {
	return doJSON[model.RetroReport](c, ctx, http.MethodGet, teamPath(team, "retro", day), nil, nil)
}

func (c *Client) RetroChanges(ctx context.Context, team string) ([]model.RetroChange, error) {
	return doJSON[[]model.RetroChange](c, ctx, http.MethodGet, teamPath(team, "retro", "changes"), nil, nil)
}

func (c *Client) RecordRetroChange(ctx context.Context, team string, in store.RetroChangeInput) (model.RetroChange, error) {
	return doJSON[model.RetroChange](c, ctx, http.MethodPost, teamPath(team, "retro", "changes"), nil, in)
}

func (c *Client) RecordRetroRollback(ctx context.Context, team, id, caller, evidence string) (model.RetroChange, error) {
	return doJSON[model.RetroChange](c, ctx, http.MethodPost, teamPath(team, "retro", "changes", id, "rollback"), nil,
		map[string]string{"caller": caller, "evidence": evidence})
}
