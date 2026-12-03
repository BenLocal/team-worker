package client

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/transcript"
)

func (c *Client) GetSession(ctx context.Context, team, name, user string) (model.Session, error) {
	var out model.Session
	return out, c.do(ctx, http.MethodGet, teamPath(team, "sessions", name), url.Values{"user": {user}}, nil, &out)
}

func (c *Client) SaveSession(ctx context.Context, session model.Session) (model.Session, error) {
	var out model.Session
	return out, c.do(ctx, http.MethodPut, teamPath(session.Team, "sessions", session.Agent), url.Values{"user": {session.User}}, session, &out)
}

// ClearSessions deletes the named agent's saved session for user, or every
// saved session in the team when name is empty, and returns how many.
func (c *Client) ClearSessions(ctx context.Context, team, name, user string) (int, error) {
	var out struct {
		Cleared int `json:"cleared"`
	}
	path := teamPath(team, "sessions")
	var query url.Values
	if name != "" {
		path, query = teamPath(team, "sessions", name), url.Values{"user": {user}}
	}
	return out.Cleared, c.do(ctx, http.MethodDelete, path, query, nil, &out)
}

func (c *Client) AgentExitedRun(ctx context.Context, team, name, runID string, code int) (model.AgentExit, error) {
	var out model.AgentExit
	return out, c.do(ctx, http.MethodPost, teamPath(team, "agents", name, "exit"), url.Values{"run_id": {runID}, "code": {strconv.Itoa(code)}}, struct{}{}, &out)
}

func (c *Client) RequestAgentStop(ctx context.Context, team, name, runID string) (model.Agent, error) {
	var out model.Agent
	return out, c.do(ctx, http.MethodPost, teamPath(team, "agents", name, "stop"), url.Values{"run_id": {runID}}, struct{}{}, &out)
}

// SetAgentActivity reports what an agent is doing for its run runID.
func (c *Client) SetAgentActivity(ctx context.Context, team, name, runID string, activity model.AgentActivity) error {
	body := map[string]string{"runId": runID, "activity": string(activity)}
	return c.do(ctx, http.MethodPost, teamPath(team, "agents", name, "activity"), nil, body, nil)
}

func (c *Client) StopTeamAgents(ctx context.Context, team string) ([]model.Agent, error) {
	var out []model.Agent
	return out, c.do(ctx, http.MethodPost, teamPath(team, "agents", "stop"), nil, struct{}{}, &out)
}

// SpawnAgent has the daemon start an agent on its machine.
func (c *Client) SpawnAgent(ctx context.Context, req model.SpawnRequest) (model.SpawnResult, error) {
	var out model.SpawnResult
	return out, c.do(ctx, http.MethodPost, teamPath(req.Team, "agents", req.Name, "spawn"), nil, req, &out)
}

// ResumeAgent has the daemon resume an agent's saved session on its machine.
func (c *Client) ResumeAgent(ctx context.Context, in model.ResumeRequest) (model.SpawnResult, error) {
	var out model.SpawnResult
	return out, c.do(ctx, http.MethodPost, teamPath(in.Team, "agents", in.Name, "resume"), nil, in, &out)
}

// RestoreAgents has the daemon resume the agents a restart left behind, in
// every team; see Server.Restore.
func (c *Client) RestoreAgents(ctx context.Context) ([]model.RestoredAgent, error) {
	var out []model.RestoredAgent
	return out, c.do(ctx, http.MethodPost, "/v1/agents/restore", nil, nil, &out)
}

// Launch has the daemon create a team from a template and spawn its agents.
func (c *Client) Launch(ctx context.Context, in model.LaunchRequest) (model.LaunchResult, error) {
	var out model.LaunchResult
	return out, c.do(ctx, http.MethodPost, "/v1/launch", nil, in, &out)
}

// TerminateAgent has the daemon stop an agent's process on its machine:
// it saves the session, records the stop as intended, ends the process and
// returns the agent's tasks to pending.
func (c *Client) TerminateAgent(ctx context.Context, team, name string) (model.AgentExit, error) {
	var out model.AgentExit
	return out, c.do(ctx, http.MethodPost, teamPath(team, "agents", name, "terminate"), nil, struct{}{}, &out)
}

// AgentScreen returns the recent output of an agent's app-server stream or log
// file, with lines more of scrollback.
func (c *Client) AgentScreen(ctx context.Context, team, name string, lines int) (string, error) {
	var out struct {
		Screen string `json:"screen"`
	}
	q := url.Values{"lines": {strconv.Itoa(lines)}}
	return out.Screen, c.do(ctx, http.MethodGet, teamPath(team, "agents", name, "screen"), q, nil, &out)
}

func (c *Client) AgentProtocol(ctx context.Context, team, name string, in *model.ProtocolRequest) (model.ProtocolContext, error) {
	var out model.ProtocolContext
	method := http.MethodGet
	if in != nil {
		method = http.MethodPost
	}
	return out, c.do(ctx, method, teamPath(team, "agents", name, "protocol"), nil, in, &out)
}

// AgentTranscriptResult is returned by AgentTranscript.
type AgentTranscriptResult struct {
	Team     string               `json:"team"`
	Agent    string               `json:"agent"`
	Sessions []transcript.Session `json:"sessions"`
	Messages []transcript.Message `json:"messages"`
}

// AgentTranscript reads persisted conversation messages from the daemon's
// dedicated transcript SQLite database.
func (c *Client) AgentTranscript(ctx context.Context, team, name, threadID string, limit int) (AgentTranscriptResult, error) {
	q := url.Values{}
	if threadID != "" {
		q.Set("thread_id", threadID)
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var out AgentTranscriptResult
	return out, c.do(ctx, http.MethodGet, teamPath(team, "agents", name, "transcript"), q, nil, &out)
}
