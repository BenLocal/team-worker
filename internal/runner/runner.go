// Package runner starts agents on the daemon's machine: spawn, resume and
// launch. team-workerd runs it for every client, over the socket or HTTP,
// so a CLI never starts agents itself.
package runner

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/benlocal/team-worker/internal/agent"
	"github.com/benlocal/team-worker/internal/agent/builtin"
	"github.com/benlocal/team-worker/internal/appserver"
	"github.com/benlocal/team-worker/internal/client"
	"github.com/benlocal/team-worker/internal/config"
	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/proc"
	"github.com/benlocal/team-worker/internal/spawn"
	"github.com/benlocal/team-worker/internal/store"
	"github.com/benlocal/team-worker/internal/transcript"
)

// Env is what starting agents takes from the daemon: its API, called in
// process, its data directory, the app-server manager and the team-worker CLI.
type Env struct {
	Client       *client.Client
	AppServer    *appserver.Manager
	Transcripts  *transcript.Store
	DataDir      string
	WorkerBin    string
	LockPersonal func(model.MemoryIdentity) func()
	// Go runs a daemon-owned background task with a context canceled on
	// Server.Close; nil falls back to a plain goroutine.
	Go func(func(context.Context))
}

// The request and result types are the API's, in model.
type (
	Request   = model.SpawnRequest
	Result    = model.SpawnResult
	EnvOrigin = model.EnvOrigin
)

// requireBudget refuses new work when the team's enforced budget is spent.
func requireBudget(ctx context.Context, c *client.Client, team string) error {
	b, err := c.Budget(ctx, team)
	if err != nil || !b.Exhausted {
		return err
	}
	return fmt.Errorf("team budget is exhausted (%s of %s); raise it with team-worker cost budget %s <dollars>",
		dollars(b.SpentCents), dollars(b.BudgetCents), team)
}

func dollars(cents float64) string { return fmt.Sprintf("$%.2f", cents/100) }

// Spawn registers the agent in its team (creating the team with the
// agent as leader when needed), prepares its workspace and prompt, starts
// it and records the process with the daemon. Everything that can fail is
// checked before the team is changed, and a dry run stops there.
func Spawn(ctx context.Context, e Env, req Request) (_ Result, err error) {
	if e.LockPersonal != nil {
		unlock := e.LockPersonal(model.MemoryIdentity{User: req.User, Team: req.Team, Name: req.Name})
		defer unlock()
	}
	c := e.Client
	if req.AgentType == "" {
		req.AgentType = "general-purpose"
	}
	backend, err := model.ValidateBackend(req.Backend)
	if err != nil {
		return Result{}, err
	}
	req.Backend = backend
	if len(req.Command) == 0 {
		req.Command = []string{"codex"}
	}
	registry, err := builtin.Load(config.AgentsDir())
	if err != nil {
		return Result{}, err
	}
	adapter := registry.For(req.Command)
	if req.MaxRestarts < 0 || req.RestartDelay < 0 {
		return Result{}, fmt.Errorf("restart limits must not be negative")
	}
	if req.RestartDelay > time.Minute {
		return Result{}, fmt.Errorf("restart delay must be at most 1m")
	}
	if req.RestartDelay == 0 {
		req.RestartDelay = time.Second
	}
	req.RunID = store.NewAgentID()

	nativeCommand := req.Command
	clientName := "codex"
	nativeID := req.ResumeID
	if req.Backend != model.BackendAppServer {
		if req.KeepAlive && agent.SessionClient(req.Command) == "" {
			return Result{}, fmt.Errorf("keepalive is not supported by this CLI")
		}
		nativeCommand, clientName, nativeID, err = agent.StartSessionCommand(req.Command)
		if req.ResumeID != "" {
			nativeCommand, err = agent.ResumeCommand(req.Command, req.ResumeID)
			nativeID = req.ResumeID
		}
		if err != nil {
			return Result{}, err
		}
	}

	team, err := c.GetTeam(ctx, req.Team)
	teamExists := err == nil
	if err != nil && !client.IsNotFound(err) {
		return Result{}, err
	}
	if teamExists && !req.DryRun {
		if err := requireBudget(ctx, c, req.Team); err != nil {
			return Result{}, err
		}
	}
	member := findMember(team, req.Name, req.User)
	if member != nil && !req.TaskSet && req.Task == "" {
		if req.Task, err = c.AgentPrompt(ctx, req.Team, req.Name, req.User); err != nil {
			return Result{}, err
		}
	}
	if len(req.Task) > store.MaxAgentPromptLength {
		return Result{}, fmt.Errorf("Agent instructions must be at most %d bytes", store.MaxAgentPromptLength)
	}
	if member != nil {
		req.AgentID = member.AgentID
	} else if req.AgentID == "" {
		req.AgentID = store.NewAgentID()
	}
	leader := leaderOf(team)
	if leader == "" {
		leader = req.Name
	}
	teamPrompt := ""
	if teamExists {
		if teamPrompt, err = c.TeamPrompt(ctx, req.Team); err != nil {
			return Result{}, err
		}
	}

	dataDir := e.DataDir
	planned, cwd, err := planWorkspaces(ctx, c, dataDir, req, team.Repos)
	if err != nil {
		return Result{}, err
	}
	var worktrees []spawn.Worktree
	for _, p := range planned {
		worktrees = append(worktrees, spawn.Worktree{Path: p.WorktreePath, Repo: p.RepoRoot, Branch: p.BranchName, Base: p.BaseBranch})
	}
	// As in ClawTeam, an agent with worktrees starts knowing what the
	// others' work touches; the context is a courtesy, so it never fails a spawn.
	gitContext := ""
	if teamExists && len(planned) > 0 {
		if text, err := c.ContextInject(ctx, req.Team, req.Name, ""); err == nil && !strings.HasPrefix(text, "No cross-agent context") {
			gitContext = text
		}
	}
	basePrompt := spawn.BuildPrompt(spawn.PromptParams{
		AgentName: req.Name, AgentID: req.AgentID, AgentType: req.AgentType, Team: req.Team,
		Leader: leader, User: req.User, Workspace: cwd, Worktrees: worktrees, TeamPrompt: teamPrompt, Task: req.Task,
		Context: gitContext, PlanRequired: req.PlanRequired,
	})
	personal, err := c.Memory(ctx, model.MemoryIdentity{Team: req.Team, Name: req.Name, User: req.User}, "prepare", model.MemoryRequest{RunID: req.RunID, DryRun: true})
	if err != nil {
		return Result{}, err
	}
	prompt := basePrompt + personal.Context
	identity := map[string]string{
		"TEAM_WORKER_AGENT_ID":      req.AgentID,
		"TEAM_WORKER_RUN_ID":        req.RunID,
		"TEAM_WORKER_USER":          req.User,
		"TEAM_WORKER_AGENT_NAME":    req.Name,
		"TEAM_WORKER_AGENT_TYPE":    req.AgentType,
		"TEAM_WORKER_TEAM_NAME":     req.Team,
		"TEAM_WORKER_AGENT_LEADER":  boolEnv(req.Name == leader),
		"TEAM_WORKER_DATA_DIR":      dataDir,
		"TEAM_WORKER_SOCKET":        config.SocketPath(dataDir),
		"TEAM_WORKER_WORKSPACE_DIR": cwd,
		"TEAM_WORKER_BIN":           e.WorkerBin,
	}
	if req.PlanRequired {
		identity["TEAM_WORKER_PLAN_MODE_REQUIRED"] = "1"
	}
	logPath := config.AgentLogPath(dataDir, req.Team, req.Name)
	options := spawn.Options{
		Backend: req.Backend, Command: nativeCommand, RunID: req.RunID, KeepAlive: req.KeepAlive, Adapter: adapter, Team: req.Team, Agent: req.Name,
		Prompt: prompt, Cwd: cwd, SkipPermissions: req.SkipPerms, IsLeader: req.Name == leader,
		EnvLayers: req.EnvLayers, Identity: identity, WorkerBin: e.WorkerBin,
		RunDir: filepath.Join(dataDir, "run"), LogPath: logPath,
	}
	built, err := spawn.Build(options)
	if err != nil {
		return Result{}, err
	}
	adapterLabel := adapter.Name() + " (" + adapter.Source() + ")"
	if req.Backend == model.BackendAppServer {
		adapterLabel = "codex (app-server)"
	}
	result := Result{Backend: req.Backend, AgentName: req.Name, AgentID: req.AgentID, Workspace: cwd,
		Command: req.Command, Adapter: adapterLabel, Workspaces: workspacesOf(planned)}
	if req.DryRun {
		result.Status = "dry-run"
		result.Args = HidePrompt(built.Plan.Args, prompt)
		result.Prompt = prompt
		for name, origin := range built.Env.Origin {
			result.Env = append(result.Env, EnvOrigin{Name: name, Origin: origin})
		}
		sort.Slice(result.Env, func(i, j int) bool { return result.Env[i].Name < result.Env[j].Name })
		return result, nil
	}

	if !teamExists {
		if _, err := c.CreateTeam(ctx, store.CreateTeamInput{
			Name: req.Team, Description: "Created by team-worker spawn", LeaderName: req.Name,
			LeaderID: req.AgentID, User: req.User, LeaderAgentType: req.AgentType,
		}); err != nil {
			return Result{}, err
		}
	} else if member == nil {
		if _, err := c.AddMember(ctx, req.Team, store.AddMemberInput{
			Name: req.Name, AgentID: req.AgentID, AgentType: req.AgentType, User: req.User}); err != nil {
			return Result{}, err
		}
	}
	// The flag is only ever turned on here, so a member added with
	// --plan-required keeps it when spawned again without the flag.
	if req.PlanRequired {
		if err := c.SetPlanRequired(ctx, req.Team, req.Name, req.User, true); err != nil {
			return Result{}, err
		}
	}
	stopExisting := func(a model.Agent) error {
		if e.AppServer != nil && a.Backend == model.BackendAppServer {
			_ = e.AppServer.Stop(a.Team+"/"+a.Name, a.RunID)
		}
		return proc.Stop(a)
	}
	if existing, err := c.GetAgent(ctx, req.Team, req.Name); err == nil {
		if req.PreviousRunID != "" {
			if existing.RunID != req.PreviousRunID || existing.StopRequested || isRunning(existing) {
				return Result{}, fmt.Errorf("agent '%s' was stopped or replaced before keepalive restart", req.Name)
			}
		} else if isRunning(existing) {
			if !req.Replace {
				return Result{}, fmt.Errorf(
					"Agent '%s' is already running in team '%s'. Use --replace to stop it and spawn a new instance.",
					req.Name, req.Team)
			}
			if _, err := c.RequestAgentStop(ctx, req.Team, req.Name, existing.RunID); err != nil {
				return Result{}, err
			}
			if err := stopExisting(existing); err != nil {
				return Result{}, fmt.Errorf("stop running agent '%s': %w", req.Name, err)
			}
			if _, err := c.AgentExitedRun(ctx, req.Team, req.Name, existing.RunID, 0); err != nil {
				return Result{}, err
			}
		} else {
			if err := stopExisting(existing); err != nil {
				return Result{}, err
			}
			if _, err := c.AgentExitedRun(ctx, req.Team, req.Name, existing.RunID, existing.ExitCode); err != nil {
				return Result{}, err
			}
		}
	} else if !client.IsNotFound(err) {
		return Result{}, err
	}
	rollback, err := createWorkspaces(ctx, c, planned)
	if err != nil {
		return Result{}, err
	}
	// Worktrees created for an agent that then fails to start go again.
	defer func() {
		if err != nil {
			rollback()
		}
	}()
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		return Result{}, err
	}
	if req.TaskSet || req.Task != "" {
		if _, err := c.SetAgentPrompt(ctx, req.Team, req.Name, req.User, req.Task); err != nil {
			return Result{}, err
		}
	}

	rec := model.Agent{Team: req.Team, Name: req.Name, AgentID: req.AgentID, RunID: req.RunID, PreviousRunID: req.PreviousRunID, Backend: req.Backend,
		Command: req.Command, Cwd: cwd, Nudge: req.Backend == model.BackendAppServer}
	if _, err := c.RegisterAgent(ctx, rec); err != nil {
		return Result{}, err
	}
	// Registration invalidates the previous run's hooks before publishing
	// this run's document versions. Preflight above remains read-only.
	personal, err = c.Memory(ctx, model.MemoryIdentity{Team: req.Team, Name: req.Name, User: req.User}, "prepare", model.MemoryRequest{RunID: req.RunID})
	if err == nil {
		options.Prompt = basePrompt + personal.Context
		built, err = spawn.Build(options)
	}
	if err != nil {
		if _, cleanupErr := c.AgentExitedRun(ctx, req.Team, req.Name, req.RunID, -1); cleanupErr != nil {
			return Result{}, fmt.Errorf("prepare personal context: %w; release reservation: %v", err, cleanupErr)
		}
		return Result{}, err
	}

	keys := append([]string{}, req.RequiredEnvKeys...)
	for _, layer := range req.EnvLayers {
		for key := range layer.Set {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)

	sessionBase := model.Session{
		Team: req.Team, Agent: req.Name, User: req.User, RunID: req.RunID, Client: clientName,
		SessionID: nativeID, Source: "launch", Cwd: cwd, Command: req.Command, Backend: req.Backend,
		SkipPermissions: req.SkipPerms, KeepAlive: req.KeepAlive, MaxRestarts: req.MaxRestarts,
		RestartDelayMillis: req.RestartDelay.Milliseconds(), EnvKeys: keys,
	}
	if clientName != "" {
		if _, err := c.SaveSession(ctx, sessionBase); err != nil {
			if _, cleanupErr := c.AgentExitedRun(ctx, req.Team, req.Name, req.RunID, -1); cleanupErr != nil {
				return Result{}, fmt.Errorf("save session: %w; release reservation: %v", err, cleanupErr)
			}
			return Result{}, err
		}
	}

	var res spawn.Result
	if req.Backend == model.BackendAppServer {
		if e.AppServer == nil {
			_, _ = c.AgentExitedRun(ctx, req.Team, req.Name, req.RunID, -1)
			return Result{}, fmt.Errorf("daemon app-server manager is not configured")
		}
		initialPrompt := fmt.Sprintf("Begin your work as %s in team %s following your session instructions.", req.Name, req.Team)
		if strings.TrimSpace(req.Task) != "" {
			initialPrompt = fmt.Sprintf("Begin your work as %s in team %s. Your assigned task:\n%s", req.Name, req.Team, req.Task)
		}
		if req.ResumeID != "" {
			if req.TaskSet && strings.TrimSpace(req.Task) != "" {
				initialPrompt = req.Task
			} else {
				initialPrompt = fmt.Sprintf(
					"Session resumed for team %s as %s. Check your inbox and open tasks (`team-worker inbox peek %s`, `team-worker task list %s --owner %s`) and continue your work.",
					req.Team, req.Name, req.Team, req.Team, req.Name,
				)
			}
		}
		startedAt := time.Now()
		teamName, agentName, runID, userName := req.Team, req.Name, req.RunID, req.User
		restart := keepAliveRestart{
			team: teamName, name: agentName, user: userName, runID: runID, startedAt: startedAt,
			maxRestarts: req.MaxRestarts, delay: req.RestartDelay,
			quickRestarts: req.QuickRestarts, envLayers: req.EnvLayers,
		}
		if restart.maxRestarts == 0 {
			restart.maxRestarts = 3
		}
		keepAlive := req.KeepAlive
		inst, startErr := e.AppServer.Start(ctx, appserver.StartConfig{
			Team:                  teamName,
			Agent:                 agentName,
			Key:                   teamName + "/" + agentName,
			RunID:                 runID,
			Command:               req.Command,
			Cwd:                   cwd,
			Env:                   built.EnvList(),
			DeveloperInstructions: options.Prompt,
			Prompt:                initialPrompt,
			ResumeThreadID:        req.ResumeID,
			SkipPermissions:       req.SkipPerms,
			LogPath:               logPath,
			Transcripts:           e.Transcripts,
			OnThread: func(threadID string) {
				s := sessionBase
				s.SessionID = threadID
				s.Source = "app-server"
				if _, err := c.SaveSession(context.Background(), s); err != nil {
					// Without the thread id the agent cannot be resumed later.
					slog.Default().Warn("save app-server thread id", "team", teamName, "agent", agentName, "err", err)
				}
			},
			OnActivity: func(activity string) {
				_ = c.SetAgentActivity(context.Background(), teamName, agentName, runID, model.AgentActivity(activity))
			},
			OnExit: func(exitCode int, intentional bool) {
				if intentional {
					return
				}
				bg := context.Background()
				cur, err := c.GetAgent(bg, teamName, agentName)
				if err != nil || cur.RunID != runID || cur.StopRequested {
					return
				}
				if _, err := c.AgentExitedRun(bg, teamName, agentName, runID, exitCode); err != nil {
					slog.Default().Warn("record app-server exit", "team", teamName, "agent", agentName, "err", err)
				}
				if keepAlive {
					if e.Go != nil {
						e.Go(func(shutdownCtx context.Context) { restartAppServerAgent(shutdownCtx, e, restart) })
					} else {
						go restartAppServerAgent(context.Background(), e, restart)
					}
				}
			},
		})
		if startErr != nil {
			if _, cleanupErr := c.AgentExitedRun(ctx, req.Team, req.Name, req.RunID, -1); cleanupErr != nil {
				return Result{}, fmt.Errorf("start codex app-server: %w; release reservation: %v", startErr, cleanupErr)
			}
			return Result{}, startErr
		}
		res = spawn.Result{Backend: model.BackendAppServer, Target: logPath, PID: inst.PID(), Command: built.Plan.Args}
	} else {
		res, err = built.Start()
		if err != nil {
			if _, cleanupErr := c.AgentExitedRun(ctx, req.Team, req.Name, req.RunID, -1); cleanupErr != nil {
				return Result{}, fmt.Errorf("start agent: %w; release reservation: %v", err, cleanupErr)
			}
			return Result{}, err
		}
	}

	rec.Target, rec.PID = res.Target, res.PID
	if _, err := c.RegisterAgent(ctx, rec); err != nil {
		if stopErr := stopExisting(rec); stopErr != nil {
			return Result{}, fmt.Errorf("publish agent: %w; stop child: %v", err, stopErr)
		}
		return Result{}, err
	}
	current, err := c.GetAgent(ctx, req.Team, req.Name)
	if err != nil {
		return Result{}, err
	}
	if current.RunID != req.RunID || current.StopRequested {
		if err := stopExisting(rec); err != nil {
			return Result{}, err
		}
		return Result{}, fmt.Errorf("agent launch was stopped or replaced")
	}
	result.Status, result.Target, result.PID = "spawned", res.Target, res.PID
	return result, nil
}

// keepAliveRestart is what a keepalive app-server agent needs to be resumed
// after an unexpected exit.
type keepAliveRestart struct {
	team, name, user, runID string
	startedAt               time.Time
	// maxRestarts limits restarts without a run lasting a minute.
	maxRestarts int
	delay       time.Duration
	// quickRestarts is how many restarts led to the current run since the
	// last run that lasted a minute.
	quickRestarts int
	// envLayers are the spawn's resolved layers (profile, template, --env),
	// which the daemon environment alone may not provide.
	envLayers []spawn.EnvLayer
}

// next decides the restart after a run that lasted ran: quick is the number
// of restarts since the last run that lasted a minute, and ok is false once
// that reaches maxRestarts.
func (r keepAliveRestart) next(ran time.Duration) (quick int, delay time.Duration, ok bool) {
	if ran < time.Minute {
		quick = r.quickRestarts
		if quick >= r.maxRestarts {
			return quick, 0, false
		}
	}
	delay = r.delay
	if delay <= 0 {
		delay = time.Second
	}
	for range quick {
		delay = min(delay*2, time.Minute)
	}
	return quick, delay, true
}

// restartAppServerAgent waits for a backoff and resumes a keepalive
// app-server agent unless it was stopped or already replaced. It gives up
// once maxRestarts restarts happened without any run lasting a minute; the
// backoff doubles with each of those restarts.
func restartAppServerAgent(shutdownCtx context.Context, e Env, r keepAliveRestart) {
	log := slog.Default().With("team", r.team, "agent", r.name)
	quick, delay, ok := r.next(time.Since(r.startedAt))
	if !ok {
		log.Warn("keepalive agent exited too often; not restarting", "restarts", quick)
		return
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-shutdownCtx.Done():
		return
	case <-timer.C:
	}

	ctx, cancel := context.WithTimeout(shutdownCtx, 45*time.Second)
	defer cancel()
	cur, err := e.Client.GetAgent(ctx, r.team, r.name)
	if err != nil {
		log.Warn("keepalive restart: look up agent", "err", err)
		return
	}
	if cur.RunID != r.runID || cur.StopRequested || isRunning(cur) {
		return
	}
	if _, err := Resume(ctx, e, ResumeRequest{
		Team:          r.team,
		Name:          r.name,
		User:          r.user,
		EnvLayers:     r.envLayers,
		PreviousRunID: r.runID,
		QuickRestarts: quick + 1,
	}); err != nil {
		log.Warn("keepalive restart failed", "err", err)
	}
}

// BuildMemberInstructions renders the complete per-session developerInstructions
// for a team member (coordination protocol, team prompt, member prompt, and
// personal context) so running app-server sessions stay synchronized when any
// prompt changes.
func BuildMemberInstructions(ctx context.Context, c *client.Client, teamName, name, user, cwd string) (string, error) {
	team, err := c.GetTeam(ctx, teamName)
	if err != nil {
		return "", err
	}
	member := findMember(team, name, user)
	if member == nil {
		return "", fmt.Errorf("member %q not found in team %q", name, teamName)
	}
	teamPrompt, err := c.TeamPrompt(ctx, teamName)
	if err != nil {
		return "", err
	}
	agentPrompt, err := c.AgentPrompt(ctx, teamName, name, member.User)
	if err != nil {
		return "", err
	}
	leader := leaderOf(team)
	// Rebuild the same sections spawn gave the session: its recorded
	// worktrees and, when it has some, the other agents' git context.
	recorded, err := c.ListWorkspaces(ctx, teamName, member.Name)
	if err != nil {
		return "", err
	}
	var worktrees []spawn.Worktree
	for _, w := range recorded {
		worktrees = append(worktrees, spawn.Worktree{Path: w.WorktreePath, Repo: w.RepoRoot, Branch: w.BranchName, Base: w.BaseBranch})
	}
	gitContext := ""
	if len(worktrees) > 0 {
		if text, err := c.ContextInject(ctx, teamName, member.Name, ""); err == nil && !strings.HasPrefix(text, "No cross-agent context") {
			gitContext = text
		}
	}
	base := spawn.BuildPrompt(spawn.PromptParams{
		AgentName:    member.Name,
		AgentID:      member.AgentID,
		AgentType:    member.AgentType,
		Team:         teamName,
		Leader:       leader,
		User:         member.User,
		Workspace:    cwd,
		Worktrees:    worktrees,
		TeamPrompt:   teamPrompt,
		Task:         agentPrompt,
		Context:      gitContext,
		PlanRequired: member.PlanRequired,
	})
	// Without personal memory the instructions would drop sections the
	// session already has, so a failure skips this update instead.
	personal, err := c.Memory(ctx, model.MemoryIdentity{Team: teamName, Name: member.Name, User: member.User}, "prepare", model.MemoryRequest{DryRun: true})
	if err != nil {
		return "", fmt.Errorf("read personal memory: %w", err)
	}
	return base + personal.Context, nil
}

// HidePrompt shortens the prompt argument so dry-run output stays readable.
func HidePrompt(args []string, prompt string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		if a == prompt {
			a = fmt.Sprintf("<prompt: %d chars>", len(prompt))
		}
		out[i] = a
	}
	return out
}

func findMember(t model.Team, name, user string) *model.Member {
	for i, m := range t.Members {
		if m.Name == name && m.User == user {
			return &t.Members[i]
		}
	}
	return nil
}

func leaderOf(t model.Team) string {
	for _, m := range t.Members {
		if m.AgentID == t.LeadAgentID {
			return m.Name
		}
	}
	if len(t.Members) > 0 {
		return t.Members[0].Name
	}
	return ""
}

// isRunning treats an agent as running unless a probe has shown it dead.
func isRunning(a model.Agent) bool {
	return a.Status == model.AgentRunning && (a.Alive == nil || *a.Alive)
}

func boolEnv(b bool) string {
	if b {
		return "1"
	}
	return "0"
}
