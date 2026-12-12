package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/store"
	"github.com/benlocal/team-worker/internal/transcript"
)

func TestRetroScheduledReportVerifiesApprovedChangeAndNotifiesOnce(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "main.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	srv := New(st, nil)
	srv.SetRunner(dir, "")
	t.Cleanup(srv.Close)
	ctx := t.Context()
	now := time.Date(2025, 12, 1, 12, 0, 0, 0, time.UTC)
	st.Now = func() time.Time { return now }
	if _, err := st.CreateTeam(ctx, store.CreateTeamInput{Name: "demo", LeaderName: "leader"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddMember(ctx, "demo", store.AddMemberInput{Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RegisterAgent(ctx, model.Agent{Team: "demo", Name: "alice", Backend: model.BackendAppServer, RunID: "run-1"}); err != nil {
		t.Fatal(err)
	}
	task, err := st.CreateTask(ctx, "demo", store.CreateTaskInput{Subject: "Measure", Owner: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	status := model.StatusInProgress
	if _, err := st.UpdateTask(ctx, "demo", task.ID,
		(store.UpdateTaskInput{Caller: "alice", ReporterRunID: "stale-run", Status: &status}).WithTurn("turn-1")); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	status = model.StatusCompleted
	if _, err := st.UpdateTask(ctx, "demo", task.ID,
		(store.UpdateTaskInput{Caller: "alice", ReporterRunID: "run-1", Status: &status}).WithTurn("turn-1")); err != nil {
		t.Fatal(err)
	}
	appendMessage := func(at, role, kind, meta string) {
		t.Helper()
		if err := srv.transcripts.AppendMessage(ctx, transcript.Message{
			Team: "demo", Agent: "alice", RunID: "run-1", ThreadID: "thread", TurnID: "turn-1",
			Role: role, Kind: kind, Metadata: meta, Content: "sample", CreatedAt: at,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		appendMessage("2025-12-01T12:00:15Z", "tool", "commandExecution", `{"command":"rg sample"}`)
	}
	appendMessage("2025-12-01T12:00:40Z", "system", "turnUsage", `{"inputTokens":30,"outputTokens":5}`)
	for range 3 {
		appendMessage("2025-12-03T11:00:15Z", "tool", "commandExecution", `{"command":"rg sample"}`)
	}
	now = time.Date(2025, 12, 4, 4, 0, 0, 0, time.UTC)
	baseline, err := srv.generateRetro(ctx, "demo", "2025-12-01", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if u := baseline.TaskUsage[task.ID]; u.Input != 30 || u.Output != 5 || len(baseline.Findings) == 0 || baseline.Findings[0].Count != 2 {
		t.Fatalf("baseline attribution: %+v", baseline)
	}
	plan, err := st.SubmitPlan(ctx, "demo", store.SubmitPlanInput{Agent: "alice", Plan: "Shorten repeated search context"})
	if err != nil {
		t.Fatal(err)
	}
	in := store.RetroChangeInput{Caller: store.OperatorInbox, PlanID: plan.ID, BaselineDay: baseline.Day,
		AppliedDay: "2025-12-02", Metric: "tool_calls", Target: 1, MinSamples: 1,
		Change: "Limit search context", Rollback: "Restore previous settings"}
	if _, err := st.RecordRetroChange(ctx, "demo", in); store.KindOf(err) != store.KindConflict {
		t.Fatalf("pending plan allowed a recorded change: %v", err)
	}
	if _, err := st.DecidePlan(ctx, "demo", plan.ID, true, store.DecidePlanInput{Agent: "alice", Caller: "leader"}); err != nil {
		t.Fatal(err)
	}
	change, err := st.RecordRetroChange(ctx, "demo", in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.generateRetro(ctx, "demo", in.AppliedDay, "UTC"); err != nil {
		t.Fatal(err)
	}
	scheduled := model.Schedule{Team: "demo", ScheduleSpec: model.ScheduleSpec{Timezone: "UTC",
		Action: model.ScheduleAction{Retro: &model.ScheduleRetro{}}}, NextRunAt: now}
	path, err := srv.runExternalSchedule(ctx, scheduled)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.runExternalSchedule(ctx, scheduled); err != nil {
		t.Fatal(err)
	}
	report, err := st.GetRetroReport(ctx, "demo", "2025-12-03")
	if err != nil || len(report.Changes) != 1 || report.Changes[0].ID != change.ID || report.Changes[0].State != "rollback_required" ||
		report.Previous["tool_calls"].Samples != 1 {
		t.Fatalf("evaluation: %+v %v", report, err)
	}
	items, err := st.Peek(ctx, "demo", "leader", "")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, msg := range items {
		if strings.Contains(msg.Content, "Team retro 2025-12-03") {
			n++
			if !strings.Contains(msg.Content, change.ID) {
				t.Fatalf("missing rollback notification: %s", msg.Content)
			}
		}
	}
	body, err := os.ReadFile(filepath.Join(dir, path))
	if n != 1 || err != nil || !strings.Contains(string(body), "rollback_required") {
		t.Fatalf("notifications=%d, report=%s, read error=%v", n, body, err)
	}
	rolled, err := st.RecordRetroRollback(ctx, "demo", change.ID, store.OperatorInbox, "Previous settings restored")
	if err != nil || rolled.State != "rolled_back" {
		t.Fatalf("rollback confirmation: %+v %v", rolled, err)
	}
}
