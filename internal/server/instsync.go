package server

import (
	"context"
	"sync"
	"time"

	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/runner"
)

// instructionSync runs the background updates of running sessions'
// instructions: at most one per agent at a time, and one more after an edit
// that arrived meanwhile, so the last update applied reads the newest state.
type instructionSync struct {
	mu     sync.Mutex
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	// running holds the agents with a sync in progress; rerun the user to
	// sync them with again once it ends.
	running map[string]bool
	rerun   map[string]string
	// sync does one update; it is Server.syncAgentInstructions outside tests.
	sync func(ctx context.Context, team, name, user string)
}

func newInstructionSync() instructionSync {
	ctx, cancel := context.WithCancel(context.Background())
	return instructionSync{ctx: ctx, cancel: cancel, running: map[string]bool{}, rerun: map[string]string{}}
}

// stop cancels in-flight syncs and prevents new ones from starting.
func (q *instructionSync) stop() {
	// Cancel under the lock: a queue call then either added to wg before
	// this or sees the cancellation, so no Add races the Wait.
	q.mu.Lock()
	q.cancel()
	q.mu.Unlock()
}

// wait blocks until all queued instruction sync goroutines exit.
func (q *instructionSync) wait() {
	q.wg.Wait()
}

// close cancels the syncs in progress and waits for them.
func (q *instructionSync) close() {
	q.stop()
	q.wait()
}

// queueAgentInstructions syncs one agent's session instructions in the
// background.
func (s *Server) queueAgentInstructions(team, name, user string) {
	if s.appServer == nil {
		return
	}
	q := &s.instSync
	key := team + "/" + name
	q.mu.Lock()
	if q.ctx.Err() != nil {
		q.mu.Unlock()
		return
	}
	if q.running[key] {
		q.rerun[key] = user
		q.mu.Unlock()
		return
	}
	q.running[key] = true
	q.wg.Add(1)
	q.mu.Unlock()
	go func() {
		defer q.wg.Done()
		for {
			q.sync(q.ctx, team, name, user)
			q.mu.Lock()
			next, again := q.rerun[key]
			delete(q.rerun, key)
			if !again || q.ctx.Err() != nil {
				delete(q.running, key)
				q.mu.Unlock()
				return
			}
			q.mu.Unlock()
			user = next
		}
	}()
}

// queueTeamInstructions syncs every running app-server member of a team in the
// background, tracked by instSync.wg so Server.Close waits for it.
func (s *Server) queueTeamInstructions(team string) {
	if s.appServer == nil {
		return
	}
	q := &s.instSync
	q.mu.Lock()
	if q.ctx.Err() != nil {
		q.mu.Unlock()
		return
	}
	q.wg.Add(1)
	q.mu.Unlock()
	go func() {
		defer q.wg.Done()
		ctx, cancel := context.WithTimeout(q.ctx, 30*time.Second)
		defer cancel()
		agents, err := s.store.ListAgents(ctx, team)
		if err != nil {
			s.log.Warn("list agents to sync instructions", "team", team, "err", err)
			return
		}
		t, err := s.store.GetTeam(ctx, team)
		if err != nil {
			s.log.Warn("read team to sync instructions", "team", team, "err", err)
			return
		}
		users := map[string]string{}
		for _, m := range t.Members {
			users[m.Name] = m.User
		}
		for _, a := range agents {
			if a.Status == model.AgentRunning && a.Backend == model.BackendAppServer {
				s.queueAgentInstructions(team, a.Name, users[a.Name])
			}
		}
	}()
}

// syncAgentInstructions rebuilds a running session's instructions and hands
// them to its app-server.
func (s *Server) syncAgentInstructions(parent context.Context, team, name, user string) {
	key := team + "/" + name
	if _, ok := s.appServer.Get(key); !ok {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	a, err := s.store.GetAgent(ctx, team, name)
	if err != nil || a.Status != model.AgentRunning || a.Backend != model.BackendAppServer {
		return
	}
	if user == "" {
		user = s.memberUser(ctx, team, name)
	}
	instructions, err := runner.BuildMemberInstructions(ctx, LocalClient(s), team, name, user, a.Cwd)
	if err != nil {
		s.log.Warn("build updated instructions", "team", team, "agent", name, "err", err)
		return
	}
	if err := s.appServer.UpdateInstructions(ctx, key, instructions); err != nil {
		s.log.Warn("sync session instructions", "team", team, "agent", name, "err", err)
	}
}
