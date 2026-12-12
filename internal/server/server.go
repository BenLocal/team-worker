// Package server exposes the store as a JSON API for the team-worker CLI.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/benlocal/team-worker/internal/appserver"
	"github.com/benlocal/team-worker/internal/config"
	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/proc"
	"github.com/benlocal/team-worker/internal/runner"
	"github.com/benlocal/team-worker/internal/store"
	"github.com/benlocal/team-worker/internal/transcript"
)

// MaxWait caps how long a long-poll request may block.
const MaxWait = 60 * time.Second

// MaxRequestBodyBytes bounds JSON payloads accepted by /v1/ endpoints.
const MaxRequestBodyBytes = 8 << 20

// Hub wakes long-poll requests whenever the store commits a write and
// counts writes, so clients can ask whether anything changed since a version.
type Hub struct {
	mu      sync.Mutex
	ch      chan struct{}
	version uint64
}

func NewHub() *Hub { return &Hub{ch: make(chan struct{})} }

// Changed returns a channel that closes on the next write, and the current
// version. Take it before reading state so a write in between is not missed.
func (h *Hub) Changed() (<-chan struct{}, uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ch, h.version
}

func (h *Hub) Notify() {
	h.mu.Lock()
	h.version++
	close(h.ch)
	h.ch = make(chan struct{})
	h.mu.Unlock()
}

// errDaemonStopping is the cancel cause of request contexts when the daemon
// stops, so it can be told apart from a client hanging up.
var errDaemonStopping = errors.New("team-workerd is stopping")

type Server struct {
	store       *store.Store
	hub         *Hub
	mux         *http.ServeMux
	log         *slog.Logger
	appServer   *appserver.Manager
	transcripts *transcript.Store
	deliverer   *Deliverer
	// runDataDir and workerBin configure the agents it starts (SetRunner).
	runDataDir, workerBin string
	startedAt             time.Time
	conduct               conductors
	memory                memberMemory
	// restoreMu keeps restores from resuming the same agent twice.
	restoreMu sync.Mutex
	// restoreResume overrides runner.Resume in unit tests.
	restoreResume     func(context.Context, runner.Env, runner.ResumeRequest) (runner.Result, error)
	vikunjaSettingsMu sync.Mutex
	instSync          instructionSync
	bgMu              sync.Mutex
	bgCtx             context.Context
	bgCancel          context.CancelFunc
	bgWG              sync.WaitGroup
}

// New wires the store's change notifications into a hub and registers
// routes. A nil logger discards logs.
func New(s *store.Store, log *slog.Logger) *Server {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	srv := &Server{store: s, hub: NewHub(), mux: http.NewServeMux(), log: log, appServer: appserver.NewManager(), startedAt: time.Now(),
		conduct: conductors{running: map[string]context.CancelFunc{}}, instSync: newInstructionSync(),
		bgCtx: bgCtx, bgCancel: bgCancel}
	srv.instSync.sync = srv.syncAgentInstructions
	srv.deliverer = NewDeliverer(s, srv.hub, srv.appServer, log)
	s.OnChange = srv.hub.Notify
	srv.routes()
	return srv
}

// AppServer returns the daemon's Codex app-server runtime manager.
func (s *Server) AppServer() *appserver.Manager { return s.appServer }

func (s *Server) probeAgent(a model.Agent) (bool, bool) {
	if a.Backend == model.BackendAppServer && s.appServer != nil {
		return s.appServer.Alive(a.Team+"/"+a.Name, a.RunID), true
	}
	return proc.Probe(a)
}

func (s *Server) stopAgent(a model.Agent) error {
	if a.Backend == model.BackendAppServer && s.appServer != nil {
		if err := s.appServer.Stop(a.Team+"/"+a.Name, a.RunID); err != nil {
			return err
		}
	}
	return proc.Stop(a)
}

// SlowRequest is the duration after which a request that is not a long poll
// is logged as slow.
var SlowRequest = 2 * time.Second

// ServeHTTP logs every request: failures and slow requests as warnings
// (server errors as errors), the rest at debug level. Bodies are never logged.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
	s.mux.ServeHTTP(rec, r)
	elapsed := time.Since(start)
	attrs := []any{"method", r.Method, "path", r.URL.Path, "status", rec.status,
		"ms", elapsed.Milliseconds()}
	if rec.errMsg != "" {
		attrs = append(attrs, "error", rec.errMsg)
	}
	// Long polls wait on purpose; only their failures matter.
	longPoll := r.URL.Query().Get("wait") != ""
	// A client that hangs up cancels its request too; only a daemon stop
	// carries errDaemonStopping as the cause.
	clientGone := r.Context().Err() != nil && !errors.Is(context.Cause(r.Context()), errDaemonStopping)
	switch {
	case clientGone:
		s.log.Debug("request canceled by client", attrs...)
	case rec.status >= 500:
		s.log.Error("request failed", attrs...)
	case rec.status == http.StatusNotFound && r.Method == http.MethodGet:
		// Existence checks, e.g. spawn looking for a running agent, are routine.
		s.log.Debug("request", attrs...)
	case rec.status >= 400:
		s.log.Warn("request rejected", attrs...)
	case !longPoll && elapsed > SlowRequest:
		s.log.Warn("slow request", attrs...)
	default:
		s.log.Debug("request", attrs...)
	}
}

// statusRecorder keeps the response status and, for errors, the message.
type statusRecorder struct {
	http.ResponseWriter
	status int
	errMsg string
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status >= 400 && r.errMsg == "" {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(b, &e) == nil {
			r.errMsg = e.Error
		}
	}
	return r.ResponseWriter.Write(b)
}

func (s *Server) routes() {
	m := s.mux
	m.HandleFunc("POST /v1/teams/{team}/members/{name}/memory/{action}", s.memoryOperation)
	m.HandleFunc("GET /v1/access-key", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if allowed, _ := r.Context().Value(localAccess{}).(bool); !allowed {
			writeError(w, http.StatusForbidden, "Access key is available only over the local Unix socket")
			return
		}
		key, err := s.store.AccessKey(r.Context())
		respond(w, map[string]string{"key": key}, err)
	})
	m.HandleFunc("GET /v1/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	m.HandleFunc("GET /v1/metrics", s.metrics)

	m.HandleFunc("GET /v1/changes", s.changes)

	m.HandleFunc("GET /v1/teams", handleQuery(func(r *http.Request) (any, error) { return s.store.ListTeams(r.Context()) }))
	m.HandleFunc("GET /v1/overview", handleQuery(func(r *http.Request) (any, error) { return s.store.Overview(r.Context()) }))
	m.HandleFunc("POST /v1/teams", s.createTeam)
	m.HandleFunc("GET /v1/teams/{team}", handleQuery(func(r *http.Request) (any, error) { return s.store.GetTeam(r.Context(), r.PathValue("team")) }))
	m.HandleFunc("DELETE /v1/teams/{team}", s.deleteTeam)
	m.HandleFunc("PUT /v1/teams/{team}/repos", s.setTeamRepos)
	m.HandleFunc("POST /v1/teams/{team}/members", s.addMember)
	m.HandleFunc("DELETE /v1/teams/{team}/members/{name}", s.removeMember)
	m.HandleFunc("GET /v1/teams/{team}/leader", handleQuery(func(r *http.Request) (any, error) { return s.store.Leader(r.Context(), r.PathValue("team")) }))

	m.HandleFunc("GET /v1/teams/{team}/tasks", s.listTasks)
	m.HandleFunc("POST /v1/teams/{team}/tasks", s.createTask)
	m.HandleFunc("GET /v1/teams/{team}/tasks/stats", handleQuery(func(r *http.Request) (any, error) { return s.store.TaskStats(r.Context(), r.PathValue("team")) }))
	m.HandleFunc("GET /v1/teams/{team}/tasks/{id}", handleQuery(func(r *http.Request) (any, error) {
		return s.store.GetTask(r.Context(), r.PathValue("team"), r.PathValue("id"))
	}))
	m.HandleFunc("PATCH /v1/teams/{team}/tasks/{id}", s.updateTask)

	m.HandleFunc("GET /v1/teams/{team}/prompt", handleQuery(func(r *http.Request) (any, error) {
		p, err := s.store.TeamPrompt(r.Context(), r.PathValue("team"))
		return map[string]string{"prompt": p}, err
	}))
	m.HandleFunc("PUT /v1/teams/{team}/prompt", s.setPrompt)
	m.HandleFunc("GET /v1/teams/{team}/members/{name}/prompt", handleQuery(func(r *http.Request) (any, error) {
		p, err := s.store.AgentPrompt(r.Context(), r.PathValue("team"), r.PathValue("name"), r.URL.Query().Get("user"))
		return map[string]string{"prompt": p}, err
	}))
	m.HandleFunc("PUT /v1/teams/{team}/members/{name}/prompt", s.setAgentPrompt)
	m.HandleFunc("GET /v1/teams/{team}/board", s.board)

	m.HandleFunc("GET /v1/teams/{team}/agents", s.listAgents)
	m.HandleFunc("POST /v1/teams/{team}/agents", s.registerAgent)
	m.HandleFunc("POST /v1/teams/{team}/agents/stop", handleQuery(func(r *http.Request) (any, error) { return s.store.StopTeamAgents(r.Context(), r.PathValue("team")) }))
	m.HandleFunc("GET /v1/teams/{team}/agents/{name}", s.getAgent)
	m.HandleFunc("GET /v1/teams/{team}/agents/{name}/protocol", s.agentProtocol)
	m.HandleFunc("POST /v1/teams/{team}/agents/{name}/protocol", s.agentProtocol)
	m.HandleFunc("POST /v1/teams/{team}/agents/{name}/exit", s.agentExited)
	m.HandleFunc("POST /v1/teams/{team}/agents/{name}/stop", handleQuery(func(r *http.Request) (any, error) {
		return s.store.RequestAgentStop(r.Context(), r.PathValue("team"), r.PathValue("name"), r.URL.Query().Get("run_id"))
	}))
	m.HandleFunc("POST /v1/teams/{team}/agents/{name}/terminate", s.terminateAgent)
	m.HandleFunc("GET /v1/teams/{team}/agents/{name}/screen", s.agentScreen)
	m.HandleFunc("GET /v1/teams/{team}/agents/{name}/transcript", s.agentTranscript)
	m.HandleFunc("POST /v1/teams/{team}/costs/sync", s.syncCosts)
	m.HandleFunc("POST /v1/teams/{team}/agents/{name}/spawn", s.spawnAgent)
	m.HandleFunc("POST /v1/teams/{team}/agents/{name}/resume", s.resumeAgent)
	m.HandleFunc("POST /v1/agents/restore", s.restoreAgents)
	m.HandleFunc("POST /v1/launch", s.launchTeam)
	m.HandleFunc("GET /v1/profiles", s.getProfiles)
	m.HandleFunc("PUT /v1/profiles", s.saveProfiles)
	m.HandleFunc("POST /v1/profiles/{name}/test", s.testProfile)
	m.HandleFunc("POST /v1/teams/{team}/harness/conduct", s.startConducting)
	m.HandleFunc("DELETE /v1/teams/{team}/harness/conduct", s.stopConducting)
	m.HandleFunc("POST /v1/teams/{team}/agents/{name}/activity", handleJSON(func(r *http.Request, in struct {
		RunID    string              `json:"runId"`
		Activity model.AgentActivity `json:"activity"`
	}) (any, error) {
		return s.store.SetAgentActivity(r.Context(), r.PathValue("team"), r.PathValue("name"), in.RunID, in.Activity)
	}))
	m.HandleFunc("GET /v1/teams/{team}/context/diff/{agent}", s.contextDiff)
	m.HandleFunc("GET /v1/teams/{team}/context/files", s.contextFiles)
	m.HandleFunc("GET /v1/teams/{team}/context/conflicts", s.contextConflicts)
	m.HandleFunc("GET /v1/teams/{team}/context/log", s.contextLog)
	m.HandleFunc("GET /v1/teams/{team}/context/inject/{agent}", s.contextInject)
	m.HandleFunc("GET /v1/teams/{team}/workspaces", s.listWorkspaces)
	m.HandleFunc("PUT /v1/teams/{team}/workspaces", s.saveWorkspace)
	m.HandleFunc("POST /v1/teams/{team}/workspaces/cleanup", s.cleanupWorkspaces)
	m.HandleFunc("POST /v1/teams/{team}/workspaces/import", s.importWorkspaces)
	m.HandleFunc("DELETE /v1/teams/{team}/workspaces/{agent}", s.deleteWorkspace)
	m.HandleFunc("GET /v1/teams/{team}/workspaces/{agent}/status", s.workspaceStatus)
	m.HandleFunc("POST /v1/teams/{team}/workspaces/{agent}/checkpoint", s.checkpointWorkspace)
	m.HandleFunc("POST /v1/teams/{team}/workspaces/{agent}/merge", s.mergeWorkspace)
	m.HandleFunc("GET /v1/teams/{team}/sessions/{name}", handleQuery(func(r *http.Request) (any, error) {
		return s.store.GetSession(r.Context(), r.PathValue("team"), r.PathValue("name"), r.URL.Query().Get("user"))
	}))
	m.HandleFunc("PUT /v1/teams/{team}/sessions/{name}", s.saveSession)
	m.HandleFunc("DELETE /v1/teams/{team}/sessions/{name}", s.clearSessions)
	m.HandleFunc("DELETE /v1/teams/{team}/sessions", s.clearSessions)
	m.HandleFunc("POST /v1/teams/{team}/snapshots", s.createSnapshot)
	m.HandleFunc("GET /v1/teams/{team}/snapshots", handleQuery(func(r *http.Request) (any, error) { return s.store.ListSnapshots(r.Context(), r.PathValue("team")) }))
	m.HandleFunc("POST /v1/teams/{team}/snapshots/{id}/restore", s.restoreSnapshot)
	m.HandleFunc("DELETE /v1/teams/{team}/snapshots/{id}", handleQuery(func(r *http.Request) (any, error) {
		id := r.PathValue("id")
		return map[string]string{"status": "deleted", "id": id}, s.store.DeleteSnapshot(r.Context(), r.PathValue("team"), id)
	}))
	m.HandleFunc("GET /v1/event-hooks", s.listEventHooks)
	m.HandleFunc("POST /v1/event-hooks", s.addEventHook)
	m.HandleFunc("DELETE /v1/event-hooks", s.removeEventHooks)
	m.HandleFunc("POST /v1/event-hooks/test", s.testEventHook)

	m.HandleFunc("POST /v1/teams/{team}/messages", s.send)
	m.HandleFunc("POST /v1/teams/{team}/broadcast", s.broadcast)
	m.HandleFunc("GET /v1/teams/{team}/messages/log", s.messageLog)
	m.HandleFunc("GET /v1/teams/{team}/inboxes/{agent}", handleQuery(func(r *http.Request) (any, error) {
		return s.store.Peek(r.Context(), r.PathValue("team"), r.PathValue("agent"), r.URL.Query().Get("user"))
	}))
	m.HandleFunc("POST /v1/teams/{team}/inboxes/{agent}/receive", s.receive)
	s.joinRoutes(m)
	s.planRoutes()
	s.checkpointRoutes()
	s.scheduleRoutes()
	s.retroRoutes()
	s.costRoutes(m)
	s.chatRoutes()
	s.vikunjaSettingsRoutes()
	s.harnessRoutes(m)
}

// changes returns the current write version, waiting up to wait for it to
// pass after. Hooks use it to sleep until anything in the store changes.
func (s *Server) changes(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	after, _ := strconv.ParseUint(q.Get("after"), 10, 64)
	var wait time.Duration
	if v := q.Get("wait"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 {
			writeError(w, http.StatusBadRequest, "invalid wait duration")
			return
		}
		wait = min(d, MaxWait)
	}
	if wait == 0 {
		_, version := s.hub.Changed()
		respond(w, map[string]uint64{"version": version}, nil)
		return
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		changed, version := s.hub.Changed()
		if version > after || wait == 0 {
			respond(w, map[string]uint64{"version": version}, nil)
			return
		}
		select {
		case <-changed:
		case <-timer.C:
			respond(w, map[string]uint64{"version": version}, nil)
			return
		case <-r.Context().Done():
			respond(w, nil, r.Context().Err())
			return
		}
	}
}

func (s *Server) createTeam(w http.ResponseWriter, r *http.Request) {
	var in store.CreateTeamInput
	if !decode(w, r, &in) {
		return
	}
	repos, err := repoRoots(r.Context(), in.Repos)
	if err != nil {
		respond(w, nil, err)
		return
	}
	in.Repos = repos
	team, err := s.store.CreateTeam(r.Context(), in)
	if err == nil {
		s.log.Info("team created", "team", team.Name, "leader", in.LeaderName)
	}
	respond(w, team, err)
}

func (s *Server) deleteTeam(w http.ResponseWriter, r *http.Request) {
	// Stop the team's agents first; the stop requests keep keepalive from
	// bringing any of them back while the team goes.
	agents, err := s.store.StopTeamAgents(r.Context(), r.PathValue("team"))
	if err != nil && store.KindOf(err) != store.KindNotFound {
		respond(w, nil, err)
		return
	}
	for _, a := range agents {
		if a.Status != model.AgentRunning {
			continue
		}
		if err := s.stopAgent(a); err != nil {
			respond(w, nil, err)
			return
		}
	}
	// Worktrees go before their records do; branches with unmerged work stay.
	s.cleanupTeamWorkspaces(r.Context(), r.PathValue("team"))
	deleted, err := s.store.DeleteTeam(r.Context(), r.PathValue("team"))
	if deleted {
		s.log.Info("team deleted", "team", r.PathValue("team"))
	}
	respond(w, map[string]bool{"deleted": deleted}, err)
}

func (s *Server) addMember(w http.ResponseWriter, r *http.Request) {
	var in store.AddMemberInput
	if !decode(w, r, &in) {
		return
	}
	member, err := s.store.AddMember(r.Context(), r.PathValue("team"), in)
	if err == nil {
		s.log.Info("member added", "team", r.PathValue("team"), "member", member.Name, "type", member.AgentType)
	}
	respond(w, member, err)
}

func (s *Server) removeMember(w http.ResponseWriter, r *http.Request) {
	removed, err := s.store.RemoveMember(r.Context(), r.PathValue("team"), r.PathValue("name"))
	if removed {
		s.log.Info("member removed", "team", r.PathValue("team"), "member", r.PathValue("name"))
	}
	respond(w, map[string]bool{"removed": removed}, err)
}

func (s *Server) listTasks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := store.TaskFilter{
		Status:       model.TaskStatus(q.Get("status")),
		Owner:        q.Get("owner"),
		Priority:     model.Priority(q.Get("priority")),
		SortPriority: q.Get("sort") == "priority",
	}
	tasks, err := s.store.ListTasks(r.Context(), r.PathValue("team"), f)
	respond(w, tasks, err)
}

func (s *Server) createTask(w http.ResponseWriter, r *http.Request) {
	var in store.CreateTaskInput
	if !decode(w, r, &in) {
		return
	}
	task, err := s.store.CreateTask(r.Context(), r.PathValue("team"), in)
	if err == nil {
		s.log.Info("task created", "team", r.PathValue("team"), "task", task.ID, "subject", task.Subject,
			"owner", task.Owner, "status", task.Status, "blockedBy", task.BlockedBy)
	}
	respond(w, task, err)
}

func (s *Server) updateTask(w http.ResponseWriter, r *http.Request) {
	var in store.UpdateTaskInput
	if !decode(w, r, &in) {
		return
	}
	team, id := r.PathValue("team"), r.PathValue("id")
	if in.ReporterRunID != "" && in.Caller != "" && in.Caller != store.OperatorInbox {
		if inst, ok := s.appServer.Get(team + "/" + in.Caller); ok && inst.RunID() == in.ReporterRunID {
			in = in.WithTurn(inst.ActiveTurn())
		}
	}
	var before model.Task
	logEnabled := s.log.Enabled(r.Context(), slog.LevelInfo)
	if logEnabled {
		before, _ = s.store.GetTask(r.Context(), team, id)
	}
	task, err := s.store.UpdateTask(r.Context(), team, id, in)
	if err == nil && logEnabled {
		s.logTaskUpdate(team, before, task, in.Caller)
	}
	respond(w, task, err)
}

// logTaskUpdate records what an update changed: status, owner, lock or blockers.
func (s *Server) logTaskUpdate(team string, before, after model.Task, caller string) {
	attrs := []any{"team", team, "task", after.ID, "subject", after.Subject}
	if caller != "" {
		attrs = append(attrs, "by", caller)
	}
	changed := false
	if before.Status != after.Status {
		attrs = append(attrs, "status", string(before.Status)+" -> "+string(after.Status))
		changed = true
	}
	if before.Owner != after.Owner {
		attrs = append(attrs, "owner", before.Owner+" -> "+after.Owner)
		changed = true
	}
	if before.LockedBy != after.LockedBy {
		attrs = append(attrs, "lock", before.LockedBy+" -> "+after.LockedBy)
		changed = true
	}
	if len(before.BlockedBy) != len(after.BlockedBy) {
		attrs = append(attrs, "blockedBy", after.BlockedBy)
		changed = true
	}
	if changed {
		s.log.Info("task updated", attrs...)
	} else {
		s.log.Debug("task updated", attrs...)
	}
}

func (s *Server) setAgentPrompt(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Prompt string `json:"prompt"`
	}
	if !decode(w, r, &in) {
		return
	}
	team, name, user := r.PathValue("team"), r.PathValue("name"), r.URL.Query().Get("user")
	changed, err := s.store.SetAgentPrompt(r.Context(), team, name, user, in.Prompt)
	if err == nil && changed {
		s.queueAgentInstructions(team, name, user)
	}
	respond(w, map[string]bool{"changed": changed}, err)
}

func (s *Server) setPrompt(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Prompt string `json:"prompt"`
	}
	if !decode(w, r, &in) {
		return
	}
	team := r.PathValue("team")
	changed, err := s.store.SetTeamPrompt(r.Context(), team, in.Prompt)
	if changed {
		s.log.Info("team instructions updated", "team", team, "chars", len(in.Prompt))
		s.queueTeamInstructions(team)
	}
	respond(w, map[string]bool{"changed": changed}, err)
}

// withAlive fills Alive (and for app-server instances, live Activity and
// Action) from a live probe for agents recorded as running.
func (s *Server) withAlive(a model.Agent) model.Agent {
	alive := false
	if a.Status == model.AgentRunning {
		if a.Backend == model.BackendAppServer && s.appServer != nil {
			if inst, ok := s.appServer.Get(a.Team + "/" + a.Name); ok && (a.RunID == "" || inst.RunID() == a.RunID) {
				snap := inst.Status()
				alive = snap.Alive
				if snap.Activity != "" {
					a.Activity = model.AgentActivity(snap.Activity)
				}
				a.Action = snap.Action
				a.Alive = &alive
				return a
			}
		}
		var known bool
		if alive, known = s.store.Probe(a); !known {
			return a
		}
	}
	a.Alive = &alive
	return a
}

func (s *Server) board(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("messages"))
	if limit <= 0 {
		limit = 50
	}
	b, err := s.store.Board(r.Context(), r.PathValue("team"), limit)
	if err == nil {
		for i := range b.Members {
			if a := b.Members[i].Agent; a != nil {
				probed := s.withAlive(*a)
				b.Members[i].Agent = &probed
			}
		}
	}
	respond(w, b, err)
}

func (s *Server) listAgents(w http.ResponseWriter, r *http.Request) {
	agents, err := s.store.ListAgents(r.Context(), r.PathValue("team"))
	for i := range agents {
		agents[i] = s.withAlive(agents[i])
	}
	respond(w, agents, err)
}

func (s *Server) registerAgent(w http.ResponseWriter, r *http.Request) {
	var in model.Agent
	if !decode(w, r, &in) {
		return
	}
	in.Team = r.PathValue("team")
	a, err := s.store.RegisterAgent(r.Context(), in)
	if err == nil {
		s.log.Info("agent registered", "team", a.Team, "agent", a.Name, "backend", a.Backend,
			"target", a.Target, "pid", a.PID, "nudge", a.Nudge, "cwd", a.Cwd)
	}
	respond(w, a, err)
}

func (s *Server) getAgent(w http.ResponseWriter, r *http.Request) {
	a, err := s.store.GetAgent(r.Context(), r.PathValue("team"), r.PathValue("name"))
	if err == nil {
		a = s.withAlive(a)
	}
	respond(w, a, err)
}

func (s *Server) agentExited(w http.ResponseWriter, r *http.Request) {
	code := 0
	if value := r.URL.Query().Get("code"); value != "" {
		var err error
		code, err = strconv.Atoi(value)
		if err != nil {
			respond(w, nil, &store.Error{Kind: store.KindInvalid, Msg: "invalid exit code"})
			return
		}
	}
	res, err := s.store.AgentExitedRun(r.Context(), r.PathValue("team"), r.PathValue("name"), r.URL.Query().Get("run_id"), code)
	if err == nil && res.Changed {
		s.log.Info("agent exited", "team", r.PathValue("team"), "agent", res.Agent, "released", len(res.Released))
	}
	respond(w, res, err)
}

func (s *Server) send(w http.ResponseWriter, r *http.Request) {
	var in store.SendInput
	if !decode(w, r, &in) {
		return
	}
	msg, err := s.store.Send(r.Context(), r.PathValue("team"), in)
	if err == nil {
		s.log.Info("message sent", "team", r.PathValue("team"), "from", msg.From, "to", msg.To,
			"type", msg.Type, "chars", len(msg.Content))
	}
	respond(w, msg, err)
}

func (s *Server) broadcast(w http.ResponseWriter, r *http.Request) {
	var in store.BroadcastInput
	if !decode(w, r, &in) {
		return
	}
	msgs, err := s.store.Broadcast(r.Context(), r.PathValue("team"), in)
	if err == nil {
		s.log.Info("message broadcast", "team", r.PathValue("team"), "from", in.From, "type", in.Type,
			"recipients", len(msgs), "chars", len(in.Content))
	}
	respond(w, msgs, err)
}

func (s *Server) messageLog(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if q.Has("cursor") {
		if q.Get("from") != "" {
			writeError(w, http.StatusBadRequest, "The from filter is unavailable in cursor mode")
			return
		}
		page, err := s.store.MessageLogAfter(r.Context(), r.PathValue("team"), q.Get("cursor"), limit, q.Get("includeChatEvents") == "true")
		respond(w, page, err)
		return
	}
	msgs, err := s.store.MessageLog(r.Context(), r.PathValue("team"), limit, q.Get("from"))
	respond(w, msgs, err)
}

// receive consumes messages. With wait=<duration> it blocks until a message
// arrives or the wait elapses, so watchers do not need to poll.
func (s *Server) receive(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	team, agent, user := r.PathValue("team"), r.PathValue("agent"), q.Get("user")
	limit, _ := strconv.Atoi(q.Get("limit"))
	var wait time.Duration
	if v := q.Get("wait"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 {
			writeError(w, http.StatusBadRequest, "invalid wait duration")
			return
		}
		wait = min(d, MaxWait)
	}
	ctx, cancel := context.WithTimeout(r.Context(), wait)
	defer cancel()
	for {
		changed, _ := s.hub.Changed()
		msgs, err := s.store.Receive(r.Context(), team, agent, user, limit)
		if err != nil || len(msgs) > 0 || wait == 0 {
			respond(w, msgs, err)
			return
		}
		select {
		case <-changed:
		case <-ctx.Done():
			respond(w, []model.Message{}, r.Context().Err())
			return
		}
	}
}

func (s *Server) metrics(w http.ResponseWriter, r *http.Request) {
	_, hubVersion := s.hub.Changed()
	runningCount := 0
	if agents, err := s.store.RunningAgents(r.Context()); err == nil {
		runningCount = len(agents)
	}
	var dbBytes, walBytes int64
	if s.runDataDir != "" {
		dbPath := config.DBPath(s.runDataDir)
		if info, err := os.Stat(dbPath); err == nil {
			dbBytes = info.Size()
		}
		if info, err := os.Stat(dbPath + "-wal"); err == nil {
			walBytes = info.Size()
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"uptimeSeconds": int64(time.Since(s.startedAt).Seconds()),
		"goroutines":    runtime.NumGoroutine(),
		"hubVersion":    hubVersion,
		"runningAgents": runningCount,
		"dbBytes":       dbBytes,
		"walBytes":      walBytes,
		"delivery":      s.deliverer.metrics(),
	})
}

func handleQuery(fn func(*http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		out, err := fn(r)
		respond(w, out, err)
	}
}

func handleJSON[In any](fn func(*http.Request, In) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in In
		if !decode(w, r, &in) {
			return
		}
		out, err := fn(r, in)
		respond(w, out, err)
	}
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, MaxRequestBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return false
		}
		writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return false
	}
	return true
}

func respond(w http.ResponseWriter, v any, err error) {
	if err == nil {
		writeJSON(w, http.StatusOK, v)
		return
	}
	// Request contexts end when the daemon shuts down (clients retry on 503) or
	// when the client hangs up, in which case nobody reads the reply.
	if errors.Is(err, context.Canceled) {
		writeError(w, http.StatusServiceUnavailable, "team-workerd is shutting down")
		return
	}
	status := http.StatusInternalServerError
	switch store.KindOf(err) {
	case store.KindInvalid:
		status = http.StatusBadRequest
	case store.KindNotFound:
		status = http.StatusNotFound
	case store.KindConflict:
		status = http.StatusConflict
	}
	writeError(w, status, err.Error())
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
