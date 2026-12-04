package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/store"
)

func BenchmarkTaskDetail(b *testing.B) {
	for _, fixture := range []struct {
		name        string
		historySize int
		sameTask    bool
	}{
		{"history=100", 100, false},
		{"history=5000", 5000, false},
		{"same-task-history=5000", 5000, true},
	} {
		b.Run(fixture.name, func(b *testing.B) {
			st, err := store.Open(filepath.Join(b.TempDir(), "team.db"))
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() {
				if err := st.Close(); err != nil {
					b.Error(err)
				}
			})
			ctx := b.Context()
			const team, owner = "demo", "leader"
			if _, err := st.CreateTeam(ctx, store.CreateTeamInput{Name: team, LeaderName: owner}); err != nil {
				b.Fatal(err)
			}
			target, err := st.CreateTask(ctx, team, store.CreateTaskInput{Subject: "Current work", Owner: owner})
			if err != nil {
				b.Fatal(err)
			}
			history, err := st.CreateTask(ctx, team, store.CreateTaskInput{Subject: "Past work", Owner: owner})
			if err != nil {
				b.Fatal(err)
			}
			if fixture.sameTask {
				history = target
			}
			in := store.CreateCheckpointInput{
				TaskID: history.ID, Caller: owner, Action: "Read the sample", ExpectedEvidence: "Sample log",
				DueAt: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), AckTimeoutSeconds: 60, EscalateAfterSeconds: 60,
			}
			in.ResultDueAt = in.DueAt.Add(5 * time.Minute)
			for i := range fixture.historySize {
				in.Key = fmt.Sprintf("old-%d", i)
				if _, err := st.CreateCheckpoint(ctx, team, in); err != nil {
					b.Fatal(err)
				}
			}
			completed := model.StatusCompleted
			if _, err := st.UpdateTask(ctx, team, history.ID, store.UpdateTaskInput{Status: &completed}); err != nil {
				b.Fatal(err)
			}
			if fixture.sameTask {
				pending := model.StatusPending
				if _, err := st.UpdateTask(ctx, team, target.ID, store.UpdateTaskInput{Status: &pending}); err != nil {
					b.Fatal(err)
				}
			}
			in.TaskID, in.Key = target.ID, "current"
			cp, err := st.CreateCheckpoint(ctx, team, in)
			if err != nil {
				b.Fatal(err)
			}

			ts := httptest.NewServer(New(st, nil))
			b.Cleanup(ts.Close)
			client := ts.Client()
			client.Timeout = 5 * time.Second
			endpoint := ts.URL + "/v1/teams/demo/tasks/" + target.ID
			b.ReportAllocs()
			for b.Loop() {
				resp, err := client.Get(endpoint)
				if err != nil {
					b.Fatal(err)
				}
				var got model.Task
				decodeErr := json.NewDecoder(resp.Body).Decode(&got)
				closeErr := resp.Body.Close()
				if resp.StatusCode != http.StatusOK || decodeErr != nil || closeErr != nil ||
					got.ID != target.ID || got.Subject != target.Subject || got.NextCheckpoint == nil || got.NextCheckpoint.ID != cp.ID {
					b.Fatalf("invalid task detail: status=%d, decode=%v, close=%v, task=%+v", resp.StatusCode, decodeErr, closeErr, got)
				}
			}
		})
	}
}
