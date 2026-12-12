package server

import (
	"context"
	"net/http"
	"strconv"

	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/proc"
	"github.com/benlocal/team-worker/internal/store"
	"github.com/benlocal/team-worker/internal/transcript"
	"github.com/benlocal/team-worker/internal/usage"
)

// The daemon owns the agents' processes and their CLIs' session files: the
// operations here run on its machine, so the CLI is the same client whether
// it reaches the daemon over the socket or over HTTP.

// memberUser returns the user a member's sessions are saved under.
func (s *Server) memberUser(ctx context.Context, team, name string) string {
	t, err := s.store.GetTeam(ctx, team)
	if err != nil {
		return ""
	}
	for _, m := range t.Members {
		if m.Name == name {
			return m.User
		}
	}
	return ""
}

// terminate stops an agent: it records the stop as intended so keepalive
// does not restart it, ends the process and releases the agent's tasks.
func (s *Server) terminate(ctx context.Context, team, name string) (model.AgentExit, error) {
	a, err := s.store.GetAgent(ctx, team, name)
	if err != nil {
		return model.AgentExit{}, err
	}
	if _, err := s.store.RequestAgentStop(ctx, team, name, a.RunID); err != nil {
		return model.AgentExit{}, err
	}
	if a.Status == model.AgentRunning {
		if err := s.stopAgent(a); err != nil {
			return model.AgentExit{}, err
		}
	}
	return s.store.AgentExitedRun(ctx, team, name, a.RunID, 0)
}

func (s *Server) terminateAgent(w http.ResponseWriter, r *http.Request) {
	out, err := s.terminate(r.Context(), r.PathValue("team"), r.PathValue("name"))
	if err == nil {
		s.log.Info("agent stopped", "team", r.PathValue("team"), "agent", r.PathValue("name"), "released", len(out.Released))
	}
	respond(w, out, err)
}

func (s *Server) agentScreen(w http.ResponseWriter, r *http.Request) {
	a, err := s.store.GetAgent(r.Context(), r.PathValue("team"), r.PathValue("name"))
	if err != nil {
		respond(w, nil, err)
		return
	}
	lines, _ := strconv.Atoi(r.URL.Query().Get("lines"))
	if a.Backend == model.BackendAppServer && s.appServer != nil {
		if text, ok := s.appServer.Screen(a.Team+"/"+a.Name, lines); ok {
			respond(w, map[string]string{"agent": a.Name, "screen": text}, nil)
			return
		}
	}
	text, err := proc.Screen(a, lines)
	respond(w, map[string]string{"agent": a.Name, "screen": text}, err)
}

func (s *Server) agentTranscript(w http.ResponseWriter, r *http.Request) {
	team, name := r.PathValue("team"), r.PathValue("name")
	query := r.URL.Query()
	filter := transcript.MessageFilter{ThreadID: query.Get("thread_id"), RunID: query.Get("run_id")}
	if raw := query.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			writeError(w, http.StatusBadRequest, "limit must be a non-negative integer")
			return
		}
		filter.Limit = n
	}
	if raw := query.Get("before_id"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n <= 0 {
			writeError(w, http.StatusBadRequest, "before_id must be a positive integer")
			return
		}
		filter.BeforeID = n
	}
	if s.transcripts == nil {
		respond(w, map[string]any{"team": team, "agent": name, "sessions": []transcript.Session{}, "messages": []transcript.Message{}}, nil)
		return
	}
	sessions, err := s.transcripts.ListSessionSummaries(r.Context(), team, name, 20)
	if err != nil {
		respond(w, nil, err)
		return
	}
	messages, cursor, err := s.transcripts.ReadMessages(r.Context(), team, name, filter)
	if err != nil {
		respond(w, nil, err)
		return
	}
	out := map[string]any{"team": team, "agent": name, "sessions": sessions, "messages": messages}
	if filter.RunID != "" {
		turns, err := s.transcripts.TurnTimings(r.Context(), team, name, filter.RunID, messages)
		if err != nil {
			respond(w, nil, err)
			return
		}
		out["turns"] = turns
	}
	if cursor > 0 && (filter.RunID != "" || filter.BeforeID > 0) {
		out["nextBeforeId"] = cursor
	}
	respond(w, out, nil)
}

// syncCosts records the token totals of the team's agents' native sessions,
// or of one agent's, read from this machine's session files.
func (s *Server) syncCosts(w http.ResponseWriter, r *http.Request) {
	team, only := r.PathValue("team"), r.URL.Query().Get("agent")
	recorded, err := s.syncTeamCosts(r.Context(), team, only)
	if err != nil {
		respond(w, nil, err)
		return
	}
	respond(w, map[string]any{"team": team, "recorded": recorded}, nil)
}

func (s *Server) syncTeamCosts(ctx context.Context, team, only string) ([]model.CostEvent, error) {
	agents, err := s.store.ListAgents(ctx, team)
	if err != nil {
		return nil, err
	}
	recorded := []model.CostEvent{}
	for _, a := range agents {
		if only != "" && a.Name != only {
			continue
		}
		session, err := s.store.GetSession(ctx, team, a.Name, s.memberUser(ctx, team, a.Name))
		if store.KindOf(err) == store.KindNotFound {
			continue
		}
		if err != nil {
			return nil, err
		}
		if session.SessionID == "" {
			continue
		}
		t, ok, err := usage.Session(session.Client, session.SessionID)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		e, err := s.store.RecordSessionUsage(ctx, team, model.CostEvent{
			AgentName: a.Name, Provider: t.Provider, Model: t.Model, SessionID: session.SessionID,
			InputTokens: t.Input, OutputTokens: t.Output,
		})
		if err != nil {
			return nil, err
		}
		recorded = append(recorded, e)
	}
	return recorded, nil
}
