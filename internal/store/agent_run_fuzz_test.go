package store

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/benlocal/team-worker/internal/model"
)

func FuzzReplacedAgentRunRejectsLateWrites(f *testing.F) {
	f.Add(uint8(0), []byte{0, 1, 2, 3, 4})
	f.Add(uint8(3), []byte{4, 2, 3, 0, 1, 0, 4})
	f.Fuzz(func(t *testing.T, replacements uint8, callbacks []byte) {
		s := newTestStore(t)
		newTeam(t, s, "worker")
		ctx := t.Context()
		run := model.Agent{Team: "demo", Name: "worker", RunID: "run-0", Backend: model.BackendAppServer}
		if _, err := s.RegisterAgent(ctx, run); err != nil {
			t.Fatal(err)
		}
		task, err := s.CreateTask(ctx, run.Team, CreateTaskInput{Owner: run.Name, Subject: "Current work"})
		if err != nil {
			t.Fatal(err)
		}
		for step := 1; step <= int(replacements%4)+1; step++ {
			old := run.RunID
			if _, err := s.AgentExitedRun(ctx, run.Team, run.Name, old, 3); err != nil {
				t.Fatal(err)
			}
			run.PreviousRunID, run.RunID = old, fmt.Sprintf("run-%d", step)
			if _, err := s.RegisterAgent(ctx, run); err != nil {
				t.Fatalf("reserve new run: %v", err)
			}
			run.PID = step
			if _, err := s.RegisterAgent(ctx, run); err != nil {
				t.Fatalf("publish reserved run: %v", err)
			}
			before, err := s.SetAgentActivity(ctx, run.Team, run.Name, run.RunID, model.ActivityWaiting)
			if err != nil || before.PID != step || before.Activity != model.ActivityWaiting {
				t.Fatalf("activity of published run: %+v %v", before, err)
			}
			session := model.Session{Team: run.Team, Agent: run.Name, RunID: run.RunID, Client: "codex", SessionID: run.RunID}
			saved, err := s.SaveSession(ctx, session)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.UpdateTask(ctx, run.Team, task.ID, UpdateTaskInput{Caller: run.Name, Status: ptr(model.StatusInProgress)}); err != nil {
				t.Fatal(err)
			}

			for _, callback := range callbacks[:min(len(callbacks), 16)] {
				switch callback % 5 {
				case 0:
					result, err := s.AgentExitedRun(ctx, run.Team, run.Name, old, 9)
					if err != nil || result.Changed || len(result.Released) != 0 {
						t.Fatalf("stale exit modified current run: %+v %v", result, err)
					}
				case 1:
					if _, err := s.SetAgentActivity(ctx, run.Team, run.Name, old, model.ActivityBlocked); err != nil {
						t.Fatal(err)
					}
				case 2:
					stale := session
					stale.RunID, stale.SessionID = old, "stale-thread"
					if _, err := s.SaveSession(ctx, stale); KindOf(err) != KindConflict {
						t.Fatalf("stale capture returned %v", err)
					}
				case 3:
					if _, err := s.RequestAgentStop(ctx, run.Team, run.Name, old); KindOf(err) != KindConflict {
						t.Fatalf("stale stop returned %v", err)
					}
				case 4:
					stale := run
					stale.RunID = "stale-retry"
					if _, err := s.RegisterAgent(ctx, stale); KindOf(err) != KindConflict {
						t.Fatalf("stale restart returned %v", err)
					}
				}
			}

			got, err := s.GetAgent(ctx, run.Team, run.Name)
			if err != nil || !reflect.DeepEqual(got, before) {
				t.Fatalf("current run changed after stale callbacks: %+v %v, want %+v", got, err, before)
			}
			gotSession, err := s.GetSession(ctx, run.Team, run.Name, "")
			if err != nil || gotSession.SessionID != saved.SessionID {
				t.Fatalf("current session changed after stale callbacks: %+v %v", gotSession, err)
			}
			gotTask, err := s.GetTask(ctx, run.Team, task.ID)
			if err != nil || gotTask.Status != model.StatusInProgress || gotTask.LockedBy != run.Name {
				t.Fatalf("current task was released by a stale exit: %+v %v", gotTask, err)
			}
		}
		if _, err := s.RequestAgentStop(ctx, run.Team, run.Name, run.RunID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AgentExitedRun(ctx, run.Team, run.Name, run.RunID, InterruptedExit); err != nil {
			t.Fatal(err)
		}
		if _, err := s.RegisterAgent(ctx, run); err != nil {
			t.Fatal(err)
		}
		run.PreviousRunID, run.RunID = run.RunID, "cannot-resume"
		if _, err := s.RegisterAgent(ctx, run); KindOf(err) != KindConflict {
			t.Fatalf("a stopped run was replaced after publication replay: %v", err)
		}
	})
}

func FuzzRestorableAgentEligibility(f *testing.F) {
	f.Add(false, false, InterruptedExit)
	f.Add(false, true, InterruptedExit)
	f.Add(false, false, 139)
	f.Add(true, false, 0)
	f.Fuzz(func(t *testing.T, running, stopRequested bool, exitCode int) {
		s := newTestStore(t)
		newTeam(t, s, "worker")
		ctx := t.Context()
		run := model.Agent{Team: "demo", Name: "worker", RunID: "run", Backend: model.BackendAppServer}
		if _, err := s.RegisterAgent(ctx, run); err != nil {
			t.Fatal(err)
		}
		if stopRequested {
			if _, err := s.RequestAgentStop(ctx, run.Team, run.Name, run.RunID); err != nil {
				t.Fatal(err)
			}
		}
		if !running {
			if _, err := s.AgentExitedRun(ctx, run.Team, run.Name, run.RunID, exitCode); err != nil {
				t.Fatal(err)
			}
		}
		candidates, err := s.RestorableAgents(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if stopRequested || (!running && exitCode != InterruptedExit) {
			if len(candidates) != 0 {
				t.Fatalf("unexpected restore candidates: %+v", candidates)
			}
		} else if len(candidates) != 1 || candidates[0].RunID != run.RunID {
			t.Fatalf("missing restore candidate: %+v", candidates)
		}
	})
}
