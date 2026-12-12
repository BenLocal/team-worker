package server

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/runner"
	"github.com/benlocal/team-worker/internal/store"
)

func (s *Server) scheduleRoutes() {
	s.mux.HandleFunc("GET /v1/teams/{team}/schedules", handleQuery(func(r *http.Request) (any, error) {
		return s.store.ListSchedules(r.Context(), r.PathValue("team"))
	}))
	s.mux.HandleFunc("POST /v1/teams/{team}/schedules", handleJSON(func(r *http.Request, in model.ScheduleSpec) (any, error) {
		return s.store.CreateSchedule(r.Context(), r.PathValue("team"), in)
	}))
	s.mux.HandleFunc("GET /v1/teams/{team}/schedules/{name}", handleQuery(func(r *http.Request) (any, error) {
		return s.store.GetSchedule(r.Context(), r.PathValue("team"), r.PathValue("name"))
	}))
	s.mux.HandleFunc("PATCH /v1/teams/{team}/schedules/{name}", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Enabled *bool `json:"enabled"`
		}
		if !decode(w, r, &in) {
			return
		}
		if in.Enabled == nil {
			writeError(w, http.StatusBadRequest, "Specify whether the schedule is enabled")
			return
		}
		out, err := s.store.SetScheduleEnabled(r.Context(), r.PathValue("team"), r.PathValue("name"), *in.Enabled)
		respond(w, out, err)
	})
	s.mux.HandleFunc("DELETE /v1/teams/{team}/schedules/{name}", handleQuery(func(r *http.Request) (any, error) {
		err := s.store.DeleteSchedule(r.Context(), r.PathValue("team"), r.PathValue("name"))
		return map[string]bool{"deleted": err == nil}, err
	}))
}

// runSchedules scans for ready occurrences at startup and once per second.
// It uses bounded workers independently of the checkpoint loop.
func (s *Server) runSchedules(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var wg sync.WaitGroup
	defer wg.Wait()
	slots := make(chan struct{}, 4)
	for {
		for len(slots) < cap(slots) && ctx.Err() == nil {
			claim, err := s.store.ClaimSchedule(ctx)
			if err != nil {
				if ctx.Err() == nil {
					s.log.Warn("claim scheduled occurrence", "err", err)
				}
				break
			}
			if claim.Schedule.Name == "" {
				break
			}
			slots <- struct{}{}
			wg.Go(func() {
				defer func() { <-slots }()
				s.runSchedule(ctx, claim)
			})
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) runSchedule(ctx context.Context, claim store.ScheduleClaim) {
	out := claim.Schedule
	var result string
	var runErr error
	external := out.Action.Prompt != nil || out.Action.Reflection != nil || out.Action.Retro != nil
	if external {
		workCtx, stop := context.WithCancel(ctx)
		heartbeat := make(chan error, 1)
		go func() { heartbeat <- s.maintainScheduleLease(workCtx, claim, stop) }()
		result, runErr = s.runExternalSchedule(workCtx, out)
		stop()
		if err := <-heartbeat; err != nil {
			s.log.Warn("renew schedule lease", "team", out.Team, "schedule", out.Name, "err", err)
			return
		}
	}
	if ctx.Err() != nil {
		return
	}
	err := s.store.CompleteSchedule(ctx, claim, result, runErr)
	if err != nil && !external && ctx.Err() == nil {
		// A local action error rolled back its side effects and its transition.
		err = s.store.CompleteSchedule(ctx, claim, "", err)
	}
	if err != nil && ctx.Err() == nil {
		s.log.Warn("complete scheduled occurrence", "team", out.Team, "schedule", out.Name, "err", err)
	}
}

func (s *Server) maintainScheduleLease(ctx context.Context, claim store.ScheduleClaim, cancel context.CancelFunc) error {
	ticker := time.NewTicker(store.ScheduleLease / 3)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := s.store.RenewSchedule(ctx, claim); err != nil && ctx.Err() == nil {
				cancel()
				return err
			}
		}
	}
}

func (s *Server) runExternalSchedule(ctx context.Context, out model.Schedule) (string, error) {
	if out.Action.Retro != nil {
		loc, err := time.LoadLocation(out.Timezone)
		if err != nil {
			return "", err
		}
		day := out.NextRunAt.In(loc).AddDate(0, 0, -1).Format(time.DateOnly)
		report, err := s.generateRetro(ctx, out.Team, day, out.Timezone)
		return report.Path, err
	}
	if p := out.Action.Prompt; p != nil {
		return runner.RunScheduledPrompt(ctx, p.Profile, p.Text, p.Cwd)
	}
	r := out.Action.Reflection
	team, err := s.store.GetTeam(ctx, out.Team)
	if err != nil {
		return "", err
	}
	for _, member := range team.Members {
		if member.Name == r.Member && member.User == r.User {
			id := model.MemoryIdentity{Team: out.Team, Name: r.Member, User: r.User}
			res, err := s.reflectionOperation(ctx, id, "reflect", model.MemoryRequest{})
			if err != nil {
				return "", err
			}
			return res.Reflection.Status, nil
		}
	}
	return "", fmt.Errorf("Reflection member %q no longer exists", r.Member)
}
