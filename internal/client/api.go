package client

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/benlocal/team-worker/internal/config"
	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/profile"
	"github.com/benlocal/team-worker/internal/store"
	"github.com/benlocal/team-worker/internal/transcript"
)

// AccessKey retrieves the shared key through the owner-only Unix socket.
func (c *Client) AccessKey(ctx context.Context) (string, error) {
	out, err := doJSON[struct {
		Key string `json:"key"`
	}](c, ctx, http.MethodGet, "/v1/access-key", nil, nil)
	return out.Key, err
}

// BoardKey returns the key a board served by this client accepts at sign-in.
func (c *Client) BoardKey(ctx context.Context) (string, error) {
	if c.remote {
		if c.apiKey == "" {
			return "", errors.New("the remote has no API key; set one to serve its board")
		}
		return c.apiKey, nil
	}
	return c.AccessKey(ctx)
}

// Changes returns the daemon's write version, waiting up to wait for it to move past after.
func (c *Client) Changes(ctx context.Context, after uint64, wait time.Duration) (uint64, error) {
	q := url.Values{"after": {strconv.FormatUint(after, 10)}}
	if wait > 0 {
		q.Set("wait", wait.String())
	}
	out, err := doJSON[struct {
		Version uint64 `json:"version"`
	}](c, ctx, http.MethodGet, "/v1/changes", q, nil)
	return out.Version, err
}

// Teams & members.

func (c *Client) Overview(ctx context.Context) ([]model.TeamOverview, error) {
	return doJSON[[]model.TeamOverview](c, ctx, http.MethodGet, "/v1/overview", nil, nil)
}
func (c *Client) ListTeams(ctx context.Context) ([]model.TeamSummary, error) {
	return doJSON[[]model.TeamSummary](c, ctx, http.MethodGet, "/v1/teams", nil, nil)
}
func (c *Client) CreateTeam(ctx context.Context, in store.CreateTeamInput) (model.Team, error) {
	return doJSON[model.Team](c, ctx, http.MethodPost, "/v1/teams", nil, in)
}
func (c *Client) GetTeam(ctx context.Context, team string) (model.Team, error) {
	return doJSON[model.Team](c, ctx, http.MethodGet, teamPath(team), nil, nil)
}
func (c *Client) DeleteTeam(ctx context.Context, team string) (bool, error) {
	out, err := doJSON[struct {
		Deleted bool `json:"deleted"`
	}](c, ctx, http.MethodDelete, teamPath(team), nil, nil)
	return out.Deleted, err
}
func (c *Client) AddMember(ctx context.Context, team string, in store.AddMemberInput) (model.Member, error) {
	return doJSON[model.Member](c, ctx, http.MethodPost, teamPath(team, "members"), nil, in)
}
func (c *Client) RemoveMember(ctx context.Context, team, name string) (bool, error) {
	out, err := doJSON[struct {
		Removed bool `json:"removed"`
	}](c, ctx, http.MethodDelete, teamPath(team, "members", name), nil, nil)
	return out.Removed, err
}
func (c *Client) Leader(ctx context.Context, team string) (model.Member, error) {
	return doJSON[model.Member](c, ctx, http.MethodGet, teamPath(team, "leader"), nil, nil)
}
func (c *Client) Board(ctx context.Context, team string, messages int) (model.Board, error) {
	return doJSON[model.Board](c, ctx, http.MethodGet, teamPath(team, "board"), url.Values{"messages": {strconv.Itoa(messages)}}, nil)
}

// Prompts.

func (c *Client) TeamPrompt(ctx context.Context, team string) (string, error) {
	out, err := doJSON[struct {
		Prompt string `json:"prompt"`
	}](c, ctx, http.MethodGet, teamPath(team, "prompt"), nil, nil)
	return out.Prompt, err
}
func (c *Client) SetTeamPrompt(ctx context.Context, team, prompt string) (bool, error) {
	out, err := doJSON[struct {
		Changed bool `json:"changed"`
	}](c, ctx, http.MethodPut, teamPath(team, "prompt"), nil, map[string]string{"prompt": prompt})
	return out.Changed, err
}
func (c *Client) AgentPrompt(ctx context.Context, team, name, user string) (string, error) {
	out, err := doJSON[struct {
		Prompt string `json:"prompt"`
	}](c, ctx, http.MethodGet, teamPath(team, "members", name, "prompt"), url.Values{"user": {user}}, nil)
	return out.Prompt, err
}
func (c *Client) SetAgentPrompt(ctx context.Context, team, name, user, prompt string) (bool, error) {
	out, err := doJSON[struct {
		Changed bool `json:"changed"`
	}](c, ctx, http.MethodPut, teamPath(team, "members", name, "prompt"), url.Values{"user": {user}}, map[string]string{"prompt": prompt})
	return out.Changed, err
}

// Tasks.

func (c *Client) CreateTask(ctx context.Context, team string, in store.CreateTaskInput) (model.Task, error) {
	return doJSON[model.Task](c, ctx, http.MethodPost, teamPath(team, "tasks"), nil, in)
}
func (c *Client) GetTask(ctx context.Context, team, id string) (model.Task, error) {
	return doJSON[model.Task](c, ctx, http.MethodGet, teamPath(team, "tasks", id), nil, nil)
}
func (c *Client) UpdateTask(ctx context.Context, team, id string, in store.UpdateTaskInput) (model.Task, error) {
	return doJSON[model.Task](c, ctx, http.MethodPatch, teamPath(team, "tasks", id), nil, in)
}
func (c *Client) ListTasks(ctx context.Context, team string, f store.TaskFilter) ([]model.Task, error) {
	sortVal := ""
	if f.SortPriority {
		sortVal = "priority"
	}
	q := nonEmptyQuery("status", string(f.Status), "owner", f.Owner, "priority", string(f.Priority), "sort", sortVal)
	return doJSON[[]model.Task](c, ctx, http.MethodGet, teamPath(team, "tasks"), q, nil)
}
func (c *Client) TaskStats(ctx context.Context, team string) (model.TaskStats, error) {
	return doJSON[model.TaskStats](c, ctx, http.MethodGet, teamPath(team, "tasks", "stats"), nil, nil)
}

// Inbox & messages.

func (c *Client) Send(ctx context.Context, team string, in store.SendInput) (model.Message, error) {
	return doJSON[model.Message](c, ctx, http.MethodPost, teamPath(team, "messages"), nil, in)
}
func (c *Client) Broadcast(ctx context.Context, team string, in store.BroadcastInput) ([]model.Message, error) {
	return doJSON[[]model.Message](c, ctx, http.MethodPost, teamPath(team, "broadcast"), nil, in)
}
func (c *Client) Receive(ctx context.Context, team, agent, user string, limit int, wait time.Duration) ([]model.Message, error) {
	waitVal := ""
	if wait > 0 {
		waitVal = wait.String()
	}
	q := nonEmptyQuery("limit", strconv.Itoa(limit), "user", user, "wait", waitVal)
	return doJSON[[]model.Message](c, ctx, http.MethodPost, teamPath(team, "inboxes", agent, "receive"), q, nil)
}
func (c *Client) Peek(ctx context.Context, team, agent, user string) ([]model.Message, error) {
	return doJSON[[]model.Message](c, ctx, http.MethodGet, teamPath(team, "inboxes", agent), nonEmptyQuery("user", user), nil)
}
func (c *Client) MessageLog(ctx context.Context, team string, limit int, from string) ([]model.Message, error) {
	return doJSON[[]model.Message](c, ctx, http.MethodGet, teamPath(team, "messages", "log"), nonEmptyQuery("limit", strconv.Itoa(limit), "from", from), nil)
}

// Agents, sessions, protocol & transcripts.

type AgentTranscriptResult struct {
	Team         string                           `json:"team"`
	Agent        string                           `json:"agent"`
	Sessions     []transcript.Session             `json:"sessions"`
	Messages     []transcript.Message             `json:"messages"`
	NextBeforeID int64                            `json:"nextBeforeId,omitempty"`
	Turns        map[string]transcript.TurnTiming `json:"turns,omitempty"`
}

type TranscriptQuery = transcript.MessageFilter

func (c *Client) RegisterAgent(ctx context.Context, a model.Agent) (model.Agent, error) {
	return doJSON[model.Agent](c, ctx, http.MethodPost, teamPath(a.Team, "agents"), nil, a)
}
func (c *Client) ListAgents(ctx context.Context, team string) ([]model.Agent, error) {
	return doJSON[[]model.Agent](c, ctx, http.MethodGet, teamPath(team, "agents"), nil, nil)
}
func (c *Client) GetAgent(ctx context.Context, team, name string) (model.Agent, error) {
	return doJSON[model.Agent](c, ctx, http.MethodGet, teamPath(team, "agents", name), nil, nil)
}
func (c *Client) AgentExited(ctx context.Context, team, name string) (model.AgentExit, error) {
	return doJSON[model.AgentExit](c, ctx, http.MethodPost, teamPath(team, "agents", name, "exit"), nil, struct{}{})
}
func (c *Client) AgentExitedRun(ctx context.Context, team, name, runID string, code int) (model.AgentExit, error) {
	return doJSON[model.AgentExit](c, ctx, http.MethodPost, teamPath(team, "agents", name, "exit"), url.Values{"run_id": {runID}, "code": {strconv.Itoa(code)}}, struct{}{})
}
func (c *Client) RequestAgentStop(ctx context.Context, team, name, runID string) (model.Agent, error) {
	return doJSON[model.Agent](c, ctx, http.MethodPost, teamPath(team, "agents", name, "stop"), url.Values{"run_id": {runID}}, struct{}{})
}
func (c *Client) SetAgentActivity(ctx context.Context, team, name, runID string, activity model.AgentActivity) error {
	return c.do(ctx, http.MethodPost, teamPath(team, "agents", name, "activity"), nil, map[string]string{"runId": runID, "activity": string(activity)}, nil)
}
func (c *Client) StopTeamAgents(ctx context.Context, team string) ([]model.Agent, error) {
	return doJSON[[]model.Agent](c, ctx, http.MethodPost, teamPath(team, "agents", "stop"), nil, struct{}{})
}
func (c *Client) SpawnAgent(ctx context.Context, req model.SpawnRequest) (model.SpawnResult, error) {
	return doJSON[model.SpawnResult](c, ctx, http.MethodPost, teamPath(req.Team, "agents", req.Name, "spawn"), nil, req)
}
func (c *Client) ResumeAgent(ctx context.Context, in model.ResumeRequest) (model.SpawnResult, error) {
	return doJSON[model.SpawnResult](c, ctx, http.MethodPost, teamPath(in.Team, "agents", in.Name, "resume"), nil, in)
}
func (c *Client) RestoreAgents(ctx context.Context) ([]model.RestoredAgent, error) {
	return doJSON[[]model.RestoredAgent](c, ctx, http.MethodPost, "/v1/agents/restore", nil, nil)
}
func (c *Client) Launch(ctx context.Context, in model.LaunchRequest) (model.LaunchResult, error) {
	return doJSON[model.LaunchResult](c, ctx, http.MethodPost, "/v1/launch", nil, in)
}
func (c *Client) TerminateAgent(ctx context.Context, team, name string) (model.AgentExit, error) {
	return doJSON[model.AgentExit](c, ctx, http.MethodPost, teamPath(team, "agents", name, "terminate"), nil, struct{}{})
}
func (c *Client) AgentScreen(ctx context.Context, team, name string, lines int) (string, error) {
	out, err := doJSON[struct {
		Screen string `json:"screen"`
	}](c, ctx, http.MethodGet, teamPath(team, "agents", name, "screen"), url.Values{"lines": {strconv.Itoa(lines)}}, nil)
	return out.Screen, err
}
func (c *Client) AgentProtocol(ctx context.Context, team, name string, in *model.ProtocolRequest) (model.ProtocolContext, error) {
	method := http.MethodGet
	if in != nil {
		method = http.MethodPost
	}
	return doJSON[model.ProtocolContext](c, ctx, method, teamPath(team, "agents", name, "protocol"), nil, in)
}
func (c *Client) AgentTranscript(ctx context.Context, team, name, threadID string, limit int) (AgentTranscriptResult, error) {
	return c.AgentTranscriptPage(ctx, team, name, transcript.MessageFilter{ThreadID: threadID, Limit: limit})
}
func (c *Client) AgentTranscriptPage(ctx context.Context, team, name string, filter TranscriptQuery) (AgentTranscriptResult, error) {
	limitStr := ""
	if filter.Limit > 0 {
		limitStr = strconv.Itoa(filter.Limit)
	}
	before := ""
	if filter.BeforeID > 0 {
		before = strconv.FormatInt(filter.BeforeID, 10)
	}
	q := nonEmptyQuery("thread_id", filter.ThreadID, "run_id", filter.RunID, "limit", limitStr, "before_id", before)
	return doJSON[AgentTranscriptResult](c, ctx, http.MethodGet, teamPath(team, "agents", name, "transcript"), q, nil)
}
func (c *Client) GetSession(ctx context.Context, team, name, user string) (model.Session, error) {
	return doJSON[model.Session](c, ctx, http.MethodGet, teamPath(team, "sessions", name), url.Values{"user": {user}}, nil)
}
func (c *Client) SaveSession(ctx context.Context, session model.Session) (model.Session, error) {
	return doJSON[model.Session](c, ctx, http.MethodPut, teamPath(session.Team, "sessions", session.Agent), url.Values{"user": {session.User}}, session)
}
func (c *Client) ClearSessions(ctx context.Context, team, name, user string) (int, error) {
	path, query := teamPath(team, "sessions"), url.Values(nil)
	if name != "" {
		path, query = teamPath(team, "sessions", name), url.Values{"user": {user}}
	}
	out, err := doJSON[struct {
		Cleared int `json:"cleared"`
	}](c, ctx, http.MethodDelete, path, query, nil)
	return out.Cleared, err
}

// Checkpoints, plans, join requests & snapshots.

func (c *Client) CreateCheckpoint(ctx context.Context, team string, in store.CreateCheckpointInput) (model.Checkpoint, error) {
	return doJSON[model.Checkpoint](c, ctx, http.MethodPost, teamPath(team, "checkpoints"), nil, in)
}
func (c *Client) ListCheckpoints(ctx context.Context, team string) ([]model.Checkpoint, error) {
	return doJSON[[]model.Checkpoint](c, ctx, http.MethodGet, teamPath(team, "checkpoints"), nil, nil)
}
func (c *Client) GetCheckpoint(ctx context.Context, team, id string) (model.Checkpoint, error) {
	return doJSON[model.Checkpoint](c, ctx, http.MethodGet, teamPath(team, "checkpoints", id), nil, nil)
}
func (c *Client) UpdateCheckpoint(ctx context.Context, team, id string, in store.CheckpointUpdateInput) (model.Checkpoint, error) {
	return doJSON[model.Checkpoint](c, ctx, http.MethodPost, teamPath(team, "checkpoints", id), nil, in)
}
func (c *Client) SubmitPlan(ctx context.Context, team string, in store.SubmitPlanInput) (model.Plan, error) {
	return doJSON[model.Plan](c, ctx, http.MethodPost, teamPath(team, "plans"), nil, in)
}
func (c *Client) DecidePlan(ctx context.Context, team, id string, approve bool, in store.DecidePlanInput) (model.Plan, error) {
	action := "reject"
	if approve {
		action = "approve"
	}
	return doJSON[model.Plan](c, ctx, http.MethodPost, teamPath(team, "plans", id, action), nil, in)
}
func (c *Client) GetPlan(ctx context.Context, team, id string) (model.Plan, error) {
	return doJSON[model.Plan](c, ctx, http.MethodGet, teamPath(team, "plans", id), nil, nil)
}
func (c *Client) ListPlans(ctx context.Context, team, agent string, status model.PlanStatus) ([]model.Plan, error) {
	return doJSON[[]model.Plan](c, ctx, http.MethodGet, teamPath(team, "plans"), nonEmptyQuery("agent", agent, "status", string(status)), nil)
}
func (c *Client) SetPlanRequired(ctx context.Context, team, name, user string, required bool) error {
	return c.do(ctx, http.MethodPut, teamPath(team, "members", name, "plan-required"), nil, map[string]any{"user": user, "required": required}, nil)
}
func (c *Client) RequestJoin(ctx context.Context, team string, in store.JoinRequestInput) (model.JoinRequest, error) {
	return doJSON[model.JoinRequest](c, ctx, http.MethodPost, teamPath(team, "join-requests"), nil, in)
}
func (c *Client) GetJoinRequest(ctx context.Context, team, id string) (model.JoinRequest, error) {
	return doJSON[model.JoinRequest](c, ctx, http.MethodGet, teamPath(team, "join-requests", id), nil, nil)
}
func (c *Client) ListJoinRequests(ctx context.Context, team string, status model.JoinStatus) ([]model.JoinRequest, error) {
	return doJSON[[]model.JoinRequest](c, ctx, http.MethodGet, teamPath(team, "join-requests"), nonEmptyQuery("status", string(status)), nil)
}
func (c *Client) ApproveJoin(ctx context.Context, team, id string, in store.JoinDecisionInput) (model.JoinRequest, error) {
	return doJSON[model.JoinRequest](c, ctx, http.MethodPost, teamPath(team, "join-requests", id, "approve"), nil, in)
}
func (c *Client) RejectJoin(ctx context.Context, team, id string, in store.JoinDecisionInput) (model.JoinRequest, error) {
	return doJSON[model.JoinRequest](c, ctx, http.MethodPost, teamPath(team, "join-requests", id, "reject"), nil, in)
}
func (c *Client) CreateSnapshot(ctx context.Context, team, tag string) (model.SnapshotMeta, error) {
	return doJSON[model.SnapshotMeta](c, ctx, http.MethodPost, teamPath(team, "snapshots"), nil, map[string]string{"tag": tag})
}
func (c *Client) ListSnapshots(ctx context.Context, team string) ([]model.SnapshotMeta, error) {
	return doJSON[[]model.SnapshotMeta](c, ctx, http.MethodGet, teamPath(team, "snapshots"), nil, nil)
}
func (c *Client) RestoreSnapshot(ctx context.Context, team, id string, dryRun bool) (model.RestoreSummary, error) {
	return doJSON[model.RestoreSummary](c, ctx, http.MethodPost, teamPath(team, "snapshots", id, "restore"), nil, map[string]bool{"dryRun": dryRun})
}
func (c *Client) DeleteSnapshot(ctx context.Context, team, id string) error {
	return c.do(ctx, http.MethodDelete, teamPath(team, "snapshots", id), nil, nil, nil)
}

// Costs, event hooks, profiles, memory, chat & Vikunja.

func (c *Client) ReportCost(ctx context.Context, team string, e model.CostEvent) (model.CostEvent, error) {
	return doJSON[model.CostEvent](c, ctx, http.MethodPost, teamPath(team, "costs"), nil, e)
}
func (c *Client) RecordSessionUsage(ctx context.Context, team string, e model.CostEvent) (model.CostEvent, error) {
	return doJSON[model.CostEvent](c, ctx, http.MethodPut, teamPath(team, "costs", "sessions"), nil, e)
}
func (c *Client) Costs(ctx context.Context, team, agent string) (model.CostView, error) {
	return doJSON[model.CostView](c, ctx, http.MethodGet, teamPath(team, "costs"), nonEmptyQuery("agent", agent), nil)
}
func (c *Client) Budget(ctx context.Context, team string) (model.Budget, error) {
	return doJSON[model.Budget](c, ctx, http.MethodGet, teamPath(team, "budget"), nil, nil)
}
func (c *Client) SetBudget(ctx context.Context, team string, cents float64, enforce bool) (model.Budget, error) {
	return doJSON[model.Budget](c, ctx, http.MethodPut, teamPath(team, "budget"), nil, map[string]any{"budgetCents": cents, "enforce": enforce})
}
func (c *Client) SyncCosts(ctx context.Context, team, agent string) ([]model.CostEvent, error) {
	out, err := doJSON[struct {
		Recorded []model.CostEvent `json:"recorded"`
	}](c, ctx, http.MethodPost, teamPath(team, "costs", "sync"), nonEmptyQuery("agent", agent), struct{}{})
	return out.Recorded, err
}
func (c *Client) ListEventHooks(ctx context.Context) ([]model.EventHook, error) {
	return doJSON[[]model.EventHook](c, ctx, http.MethodGet, "/v1/event-hooks", nil, nil)
}
func (c *Client) AddEventHook(ctx context.Context, in store.EventHookInput) (model.EventHook, error) {
	return doJSON[model.EventHook](c, ctx, http.MethodPost, "/v1/event-hooks", nil, in)
}
func (c *Client) RemoveEventHooks(ctx context.Context, event, command string) (int, error) {
	out, err := doJSON[struct {
		Removed int `json:"removed"`
	}](c, ctx, http.MethodDelete, "/v1/event-hooks", nonEmptyQuery("event", event, "command", command), nil)
	return out.Removed, err
}
func (c *Client) TestEventHook(ctx context.Context, event, team, agent string) (model.HookTestResult, error) {
	return doJSON[model.HookTestResult](c, ctx, http.MethodPost, "/v1/event-hooks/test", nil, map[string]string{"event": event, "team": team, "agent": agent})
}
func (c *Client) Profiles(ctx context.Context) (profile.Config, error) {
	return doJSON[profile.Config](c, ctx, http.MethodGet, "/v1/profiles", nil, nil)
}
func (c *Client) SaveProfiles(ctx context.Context, cfg profile.Config) error {
	return c.do(ctx, http.MethodPut, "/v1/profiles", nil, cfg, nil)
}
func (c *Client) TestProfile(ctx context.Context, name, prompt, cwd string) (model.ProfileTest, error) {
	return doJSON[model.ProfileTest](c, ctx, http.MethodPost, "/v1/profiles/"+name+"/test", nil, map[string]string{"prompt": prompt, "cwd": cwd})
}
func (c *Client) Memory(ctx context.Context, id model.MemoryIdentity, action string, in model.MemoryRequest) (model.MemoryResult, error) {
	return doJSON[model.MemoryResult](c, ctx, http.MethodPost, teamPath(id.Team, "members", id.Name, "memory", action), url.Values{"user": {id.User}}, in)
}
func (c *Client) SubmitChatResult(ctx context.Context, team, id string, result model.ChatResultInput) error {
	return c.do(ctx, http.MethodPost, teamPath(team, "chat", "requests", id, "results"), nil, result, nil)
}
func (c *Client) BlockedChatRequests(ctx context.Context) ([]model.ChatBlockedItem, error) {
	return doJSON[[]model.ChatBlockedItem](c, ctx, http.MethodGet, "/v1/chat/blocked", nil, nil)
}
func (c *Client) FeishuApp(ctx context.Context) (model.FeishuAppInfo, error) {
	return doJSON[model.FeishuAppInfo](c, ctx, http.MethodGet, "/v1/chat/feishu/app", nil, nil)
}
func (c *Client) SetFeishuApp(ctx context.Context, app config.FeishuApp) (model.FeishuAppInfo, error) {
	return doJSON[model.FeishuAppInfo](c, ctx, http.MethodPut, "/v1/chat/feishu/app", nil, app)
}
func (c *Client) ChatSettings(ctx context.Context) (model.ChatSettings, error) {
	return doJSON[model.ChatSettings](c, ctx, http.MethodGet, "/v1/chat/settings", nil, nil)
}
func (c *Client) SetChatSettings(ctx context.Context, settings model.ChatSettings) (model.ChatSettings, error) {
	return doJSON[model.ChatSettings](c, ctx, http.MethodPut, "/v1/chat/settings", nil, settings)
}
func (c *Client) ChatConnections(ctx context.Context) ([]model.ChatConnection, error) {
	return doJSON[[]model.ChatConnection](c, ctx, http.MethodGet, "/v1/chat/connections", nil, nil)
}
func (c *Client) VikunjaSettings(ctx context.Context) ([]model.VikunjaHookSettings, error) {
	return doJSON[[]model.VikunjaHookSettings](c, ctx, http.MethodGet, "/v1/hooks/vikunja/settings", nil, nil)
}
func (c *Client) SetVikunjaSettings(ctx context.Context, team string, input model.VikunjaHookUpdate) (model.VikunjaHookSettings, error) {
	return doJSON[model.VikunjaHookSettings](c, ctx, http.MethodPut, "/v1/hooks/vikunja/settings/"+url.PathEscape(team), nil, input)
}

// Workspaces, context & harness.

func (c *Client) ListWorkspaces(ctx context.Context, team, agent string) ([]model.Workspace, error) {
	return doJSON[[]model.Workspace](c, ctx, http.MethodGet, teamPath(team, "workspaces"), url.Values{"agent": {agent}}, nil)
}
func (c *Client) SaveWorkspace(ctx context.Context, ws model.Workspace) (model.Workspace, error) {
	return doJSON[model.Workspace](c, ctx, http.MethodPut, teamPath(ws.TeamName, "workspaces"), nil, ws)
}
func (c *Client) DeleteWorkspace(ctx context.Context, team, agent, repoRoot string) error {
	return c.do(ctx, http.MethodDelete, teamPath(team, "workspaces", agent), url.Values{"repo": {repoRoot}}, nil, nil)
}
func (c *Client) WorkspaceStatus(ctx context.Context, team, agent string, in model.WorkspaceRequest) (model.WorkspaceOp, error) {
	return doJSON[model.WorkspaceOp](c, ctx, http.MethodGet, teamPath(team, "workspaces", agent, "status"), url.Values{"repo": {in.Repo}}, nil)
}
func (c *Client) CheckpointWorkspace(ctx context.Context, team, agent string, in model.WorkspaceRequest) (model.WorkspaceOp, error) {
	return doJSON[model.WorkspaceOp](c, ctx, http.MethodPost, teamPath(team, "workspaces", agent, "checkpoint"), nil, in)
}
func (c *Client) MergeWorkspace(ctx context.Context, team, agent string, in model.WorkspaceRequest) (model.WorkspaceOp, error) {
	return doJSON[model.WorkspaceOp](c, ctx, http.MethodPost, teamPath(team, "workspaces", agent, "merge"), nil, in)
}
func (c *Client) CleanupWorkspaces(ctx context.Context, team string, in model.WorkspaceRequest) (model.WorkspaceOp, error) {
	return doJSON[model.WorkspaceOp](c, ctx, http.MethodPost, teamPath(team, "workspaces", "cleanup"), nil, in)
}
func (c *Client) ImportWorkspaces(ctx context.Context, team string, in model.WorkspaceRequest) (model.WorkspaceOp, error) {
	return doJSON[model.WorkspaceOp](c, ctx, http.MethodPost, teamPath(team, "workspaces", "import"), nil, in)
}
func (c *Client) SetTeamRepos(ctx context.Context, team string, repos []string) (model.Team, error) {
	if repos == nil {
		repos = []string{}
	}
	return doJSON[model.Team](c, ctx, http.MethodPut, teamPath(team, "repos"), nil, map[string][]string{"repos": repos})
}
func (c *Client) ContextDiff(ctx context.Context, team, agent, repo string) (model.AgentDiff, error) {
	return doJSON[model.AgentDiff](c, ctx, http.MethodGet, teamPath(team, "context", "diff", agent), url.Values{"repo": {repo}}, nil)
}
func (c *Client) ContextFiles(ctx context.Context, team, repo string) (map[string][]string, error) {
	return doJSON[map[string][]string](c, ctx, http.MethodGet, teamPath(team, "context", "files"), url.Values{"repo": {repo}}, nil)
}
func (c *Client) ContextConflicts(ctx context.Context, team, repo string) ([]model.FileOverlap, error) {
	return doJSON[[]model.FileOverlap](c, ctx, http.MethodGet, teamPath(team, "context", "conflicts"), url.Values{"repo": {repo}}, nil)
}
func (c *Client) ContextLog(ctx context.Context, team, repo string, limit int) ([]model.AgentCommit, error) {
	return doJSON[[]model.AgentCommit](c, ctx, http.MethodGet, teamPath(team, "context", "log"), url.Values{"repo": {repo}, "limit": {strconv.Itoa(limit)}}, nil)
}
func (c *Client) ContextInject(ctx context.Context, team, agent, repo string) (string, error) {
	out, err := doJSON[struct {
		Context string `json:"context"`
	}](c, ctx, http.MethodGet, teamPath(team, "context", "inject", agent), url.Values{"repo": {repo}}, nil)
	return out.Context, err
}

func harnessRun(id string) string {
	if id == "" {
		return "current"
	}
	return id
}
func (c *Client) StartHarness(ctx context.Context, team string, in store.StartHarnessInput) (model.HarnessRun, error) {
	return doJSON[model.HarnessRun](c, ctx, http.MethodPost, teamPath(team, "harness"), nil, in)
}
func (c *Client) ListHarness(ctx context.Context, team string) ([]model.HarnessRun, error) {
	return doJSON[[]model.HarnessRun](c, ctx, http.MethodGet, teamPath(team, "harness"), nil, nil)
}
func (c *Client) HarnessStatus(ctx context.Context, team, id string) (model.HarnessStatus, error) {
	return doJSON[model.HarnessStatus](c, ctx, http.MethodGet, teamPath(team, "harness", harnessRun(id)), nil, nil)
}
func (c *Client) AdvanceHarness(ctx context.Context, team, id string) (model.HarnessAdvance, error) {
	return doJSON[model.HarnessAdvance](c, ctx, http.MethodPost, teamPath(team, "harness", harnessRun(id), "advance"), nil, struct{}{})
}
func (c *Client) ApproveHarness(ctx context.Context, team, id, caller, feedback string) (model.Plan, error) {
	return doJSON[model.Plan](c, ctx, http.MethodPost, teamPath(team, "harness", harnessRun(id), "approve"), nil, map[string]string{"caller": caller, "feedback": feedback})
}
func (c *Client) AbortHarness(ctx context.Context, team, id, reason string) (model.HarnessStatus, error) {
	return doJSON[model.HarnessStatus](c, ctx, http.MethodPost, teamPath(team, "harness", harnessRun(id), "abort"), nil, map[string]string{"reason": reason})
}
func (c *Client) PutArtifact(ctx context.Context, team, id, name, content string) (model.HarnessArtifact, error) {
	return doJSON[model.HarnessArtifact](c, ctx, http.MethodPut, teamPath(team, "harness", harnessRun(id), "artifacts", name), nil, map[string]string{"content": content})
}
func (c *Client) GetArtifact(ctx context.Context, team, id, name string) (model.HarnessArtifact, error) {
	return doJSON[model.HarnessArtifact](c, ctx, http.MethodGet, teamPath(team, "harness", harnessRun(id), "artifacts", name), nil, nil)
}
func (c *Client) ListArtifacts(ctx context.Context, team, id string) ([]model.HarnessArtifact, error) {
	return doJSON[[]model.HarnessArtifact](c, ctx, http.MethodGet, teamPath(team, "harness", harnessRun(id), "artifacts"), nil, nil)
}
func (c *Client) CreateHarnessTask(ctx context.Context, team, id string, in store.CreateTaskInput) (model.Task, error) {
	return doJSON[model.Task](c, ctx, http.MethodPost, teamPath(team, "harness", harnessRun(id), "tasks"), nil, in)
}
func (c *Client) AddHarnessAgent(ctx context.Context, team, id string, in store.HarnessAgentInput) (model.HarnessAgent, error) {
	return doJSON[model.HarnessAgent](c, ctx, http.MethodPost, teamPath(team, "harness", harnessRun(id), "agents"), nil, in)
}
func (c *Client) Conduct(ctx context.Context, team string, poll time.Duration) (model.Conducting, error) {
	return doJSON[model.Conducting](c, ctx, http.MethodPost, teamPath(team, "harness", "conduct"), nil, map[string]float64{"pollSeconds": poll.Seconds()})
}
func (c *Client) StopConducting(ctx context.Context, team string) (bool, error) {
	out, err := doJSON[struct {
		Stopped bool `json:"stopped"`
	}](c, ctx, http.MethodDelete, teamPath(team, "harness", "conduct"), nil, nil)
	return out.Stopped, err
}

// HealthInfo probes capabilities without auto-starting a daemon.
func (c *Client) HealthInfo(ctx context.Context) (model.HealthInfo, error) {
	var info model.HealthInfo
	err := c.doOnce(ctx, http.MethodGet, "/v1/health", nil, nil, &info)
	return info, err
}
