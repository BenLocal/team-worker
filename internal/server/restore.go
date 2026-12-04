package server

import (
	"context"
	"net/http"
	"sync"

	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/runner"
)

// RestoreConcurrency caps how many agents Restore resumes in parallel so
// daemon startup finishes promptly without overloading the host or SQLite.
const RestoreConcurrency = 6

// Restore resumes, in every team, the agents a restart left behind: not
// asked to stop, recorded as running or as interrupted, with their process
// gone and a saved session. An agent stopped with agent stop or recorded
// as exited with its own exit code stays down. One restore
// runs at a time, so a caller that asks while the daemon's own restore runs
// waits for it and finds those agents alive.
func (s *Server) Restore(ctx context.Context) ([]model.RestoredAgent, error) {
	s.restoreMu.Lock()
	defer s.restoreMu.Unlock()
	agents, err := s.store.RestorableAgents(ctx)
	if err != nil {
		return nil, err
	}
	sessions, err := s.store.Sessions(ctx)
	if err != nil {
		return nil, err
	}
	candidates := make([]model.Agent, 0, len(agents))
	for _, a := range agents {
		if alive, known := s.store.Probe(a); !known || alive {
			continue
		}
		if sessions[a.Team+"/"+a.Name].SessionID == "" {
			continue
		}
		candidates = append(candidates, a)
	}
	if len(candidates) == 0 {
		return []model.RestoredAgent{}, nil
	}

	resumeFn := s.restoreResume
	if resumeFn == nil {
		resumeFn = runner.Resume
	}
	env := s.runEnv()
	out := make([]model.RestoredAgent, len(candidates))

	workers := min(RestoreConcurrency, len(candidates))
	jobs := make(chan int, len(candidates))
	for i := range candidates {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for idx := range jobs {
				a := candidates[idx]
				r := model.RestoredAgent{Team: a.Team, Agent: a.Name, Status: "resumed"}
				if err := ctx.Err(); err != nil {
					r.Status, r.Error = "failed", err.Error()
					out[idx] = r
					continue
				}
				if _, err := resumeFn(ctx, env, runner.ResumeRequest{Team: a.Team, Name: a.Name, Replace: true}); err != nil {
					r.Status, r.Error = "failed", err.Error()
					s.log.Warn("agent restore failed", "team", a.Team, "agent", a.Name, "err", err)
				} else {
					s.log.Info("agent restored", "team", a.Team, "agent", a.Name)
				}
				out[idx] = r
			}
		})
	}
	wg.Wait()
	return out, nil
}

func (s *Server) restoreAgents(w http.ResponseWriter, r *http.Request) {
	restored, err := s.Restore(r.Context())
	respond(w, restored, err)
}
