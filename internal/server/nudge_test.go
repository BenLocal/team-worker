package server

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/store"
)

type fakePane struct {
	screen string
	typed  []string
}

// claudeIdle is Claude Code waiting at its input box.
const claudeIdle = "● done\n\n✻ Cooked for 7s\n" +
	"────────────────────────────────────────\n❯\n────────────────────────────────────────\n" +
	"  ⏵⏵ auto mode on (shift+tab to cycle)\n"

func newNudgeFixture(t *testing.T, nudge bool) (*Nudger, *store.Store, *fakePane, *time.Time) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "n.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	st.CreateTeam(ctx, store.CreateTeamInput{Name: "demo", LeaderName: "leader"})
	st.AddMember(ctx, "demo", store.AddMemberInput{Name: "alice"})
	st.RegisterAgent(ctx, model.Agent{Team: "demo", Name: "alice", Backend: model.BackendAppServer, Target: "/tmp/alice.log", Nudge: nudge,
		Command: []string{"codex"}})

	pane := &fakePane{screen: claudeIdle}
	now := time.Date(2026, 10, 29, 9, 0, 0, 0, time.UTC)
	n := NewNudger(st, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	n.Send = func(_ context.Context, _ model.Agent, text string) error {
		pane.typed = append(pane.typed, text)
		return nil
	}
	n.Now = func() time.Time { return now }
	return n, st, pane, &now
}

// advance runs ticks over d, two seconds apart, like the daemon loop.
func advance(n *Nudger, now *time.Time, d time.Duration) {
	for end := now.Add(d); now.Before(end); {
		*now = now.Add(2 * time.Second)
		n.Tick(context.Background())
	}
}

// setActivity records what the agent's hooks would report.
func setActivity(t *testing.T, st *store.Store, name string, act model.AgentActivity) {
	t.Helper()
	if _, err := st.SetAgentActivity(context.Background(), "demo", name, "", act); err != nil {
		t.Fatal(err)
	}
}

// startTask gives alice an in-progress task.
func startTask(t *testing.T, st *store.Store, owner string) model.Task {
	t.Helper()
	ctx := context.Background()
	task, err := st.CreateTask(ctx, "demo", store.CreateTaskInput{Subject: "run the checks", Owner: owner})
	if err != nil {
		t.Fatal(err)
	}
	status := model.StatusInProgress
	if task, err = st.UpdateTask(ctx, "demo", task.ID, store.UpdateTaskInput{Status: &status, Caller: owner}); err != nil {
		t.Fatal(err)
	}
	return task
}

// leaderMessages returns what the daemon told the leader.
func leaderMessages(t *testing.T, st *store.Store) []model.Message {
	t.Helper()
	log, err := st.MessageLog(context.Background(), "demo", 50, "")
	if err != nil {
		t.Fatal(err)
	}
	var out []model.Message
	for _, m := range log {
		if m.From == "team-worker" && m.To == "leader" {
			out = append(out, m)
		}
	}
	return out
}

func TestStalledWorkerIsRemindedThenReported(t *testing.T) {
	n, st, pane, now := newNudgeFixture(t, true)
	task := startTask(t, st, "alice")
	// A model error ended the turn without the Stop hook; idle_prompt then
	// reported waiting.
	setActivity(t, st, "alice", model.ActivityWaiting)

	advance(n, now, 9*time.Minute)
	if len(pane.typed) != 0 {
		t.Fatalf("reminded before StallAfter: %q", pane.typed)
	}
	advance(n, now, 2*time.Minute)
	if len(pane.typed) != 1 || !strings.Contains(pane.typed[0], task.ID) {
		t.Fatalf("want one reminder naming %s, got %q", task.ID, pane.typed)
	}
	advance(n, now, 25*time.Minute)
	if len(pane.typed) != 1 {
		t.Fatalf("reminded again before StallRepeat: %q", pane.typed)
	}
	advance(n, now, 6*time.Minute)
	if len(pane.typed) != 2 {
		t.Fatalf("want a second reminder after StallRepeat: %q", pane.typed)
	}
	if got := leaderMessages(t, st); len(got) != 0 {
		t.Fatalf("leader told before the reminders ran out: %+v", got)
	}
	advance(n, now, 31*time.Minute)
	got := leaderMessages(t, st)
	if len(got) != 1 || !strings.Contains(got[0].Content, "alice") || !strings.Contains(got[0].Content, task.ID) {
		t.Fatalf("want one report to the leader about alice and %s, got %+v", task.ID, got)
	}
	advance(n, now, 3*time.Hour)
	if len(pane.typed) != 2 || len(leaderMessages(t, st)) != 1 {
		t.Fatalf("a stall is reported once: typed %q, leader %+v", pane.typed, leaderMessages(t, st))
	}
}

func TestNoStallReminderWhenWorkingOrWithoutTask(t *testing.T) {
	n, st, pane, now := newNudgeFixture(t, true)
	setActivity(t, st, "alice", model.ActivityWaiting)
	advance(n, now, 15*time.Minute)
	if len(pane.typed) != 0 {
		t.Fatalf("an idle worker without in-progress tasks is not stalled: %q", pane.typed)
	}

	startTask(t, st, "alice")
	setActivity(t, st, "alice", model.ActivityWorking)
	advance(n, now, 15*time.Minute)
	if len(pane.typed) != 0 {
		t.Fatalf("a working agent is not stalled: %q", pane.typed)
	}
	// Waiting starts the clock over.
	setActivity(t, st, "alice", model.ActivityWaiting)
	advance(n, now, 9*time.Minute)
	if len(pane.typed) != 0 {
		t.Fatalf("time spent working counted as idle: %q", pane.typed)
	}
}

func TestLeaderMayWaitForWorkingMembers(t *testing.T) {
	n, st, pane, now := newNudgeFixture(t, true)
	ctx := context.Background()
	if _, err := st.RegisterAgent(ctx, model.Agent{Team: "demo", Name: "leader", Backend: model.BackendAppServer, Target: "%2", Nudge: true,
		Command: []string{"claude"}}); err != nil {
		t.Fatal(err)
	}
	startTask(t, st, "leader")
	setActivity(t, st, "alice", model.ActivityWorking)
	setActivity(t, st, "leader", model.ActivityWaiting)
	advance(n, now, 2*time.Hour)
	if len(pane.typed) != 0 {
		t.Fatalf("the leader waits for its workers; it is not stalled: %q", pane.typed)
	}
}

func TestStallReminderByScreen(t *testing.T) {
	n, st, pane, now := newNudgeFixture(t, true)
	// Claude without hook reports is judged by its unchanged idle screen.
	startTask(t, st, "alice")
	advance(n, now, 11*time.Minute)
	if len(pane.typed) != 1 {
		t.Fatalf("want one reminder for an idle screen, got %q", pane.typed)
	}
}

func TestNoStallReminderWhileMessagesAreUnread(t *testing.T) {
	n, st, pane, now := newNudgeFixture(t, true)
	ctx := context.Background()
	startTask(t, st, "alice")
	setActivity(t, st, "alice", model.ActivityWaiting)
	// The Deliverer pastes these; the paste is what wakes alice.
	st.Send(ctx, "demo", store.SendInput{From: "leader", To: "alice", Content: "hi"})
	advance(n, now, 15*time.Minute)
	if len(pane.typed) != 0 {
		t.Fatalf("unread messages are not a stall: %q", pane.typed)
	}
}

func TestAgentStuckOnAPromptIsReportedOnce(t *testing.T) {
	n, st, pane, now := newNudgeFixture(t, true)
	setActivity(t, st, "alice", model.ActivityBlocked)
	advance(n, now, 9*time.Minute)
	if got := leaderMessages(t, st); len(got) != 0 {
		t.Fatalf("reported before StallAfter: %+v", got)
	}
	advance(n, now, 2*time.Minute)
	got := leaderMessages(t, st)
	if len(got) != 1 || !strings.Contains(got[0].Content, "alice") {
		t.Fatalf("want one report about alice, got %+v", got)
	}
	advance(n, now, time.Hour)
	if len(leaderMessages(t, st)) != 1 || len(pane.typed) != 0 {
		t.Fatalf("reported more than once or typed into the prompt: %+v, %q", leaderMessages(t, st), pane.typed)
	}

	// Answering the prompt ends the episode; the next one is reported again.
	setActivity(t, st, "alice", model.ActivityWorking)
	advance(n, now, time.Minute)
	setActivity(t, st, "alice", model.ActivityBlocked)
	advance(n, now, 11*time.Minute)
	if len(leaderMessages(t, st)) != 2 {
		t.Fatalf("a new prompt is reported again: %+v", leaderMessages(t, st))
	}
}

func TestLeaderStuckOnAPromptIsNotReportedToItself(t *testing.T) {
	n, st, _, now := newNudgeFixture(t, true)
	if _, err := st.RegisterAgent(context.Background(), model.Agent{Team: "demo", Name: "leader", Backend: model.BackendAppServer,
		Target: "%2", Nudge: true, Command: []string{"claude"}}); err != nil {
		t.Fatal(err)
	}
	setActivity(t, st, "leader", model.ActivityBlocked)
	advance(n, now, time.Hour)
	if got := leaderMessages(t, st); len(got) != 0 {
		t.Fatalf("told the leader about itself: %+v", got)
	}
	opMsgs, err := st.Peek(context.Background(), "demo", store.OperatorInbox, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(opMsgs) != 1 || !strings.Contains(opMsgs[0].Content, "leader") || !strings.Contains(opMsgs[0].Content, "team leader") {
		t.Fatalf("want 1 operator escalation about blocked leader, got %+v", opMsgs)
	}
	advance(n, now, time.Hour)
	opMsgs, err = st.Peek(context.Background(), "demo", store.OperatorInbox, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(opMsgs) != 1 {
		t.Fatalf("blocked leader reported to operator more than once: %+v", opMsgs)
	}
}

func TestRegisteredWaitAndGoalDoNotCauseStallReminder(t *testing.T) {
	n, st, pane, now := newNudgeFixture(t, true)
	ctx := context.Background()
	st.Now = func() time.Time { return *now }
	task := startTask(t, st, "alice")
	goal, err := st.CreateTask(ctx, "demo", store.CreateTaskInput{Subject: "Continuous coverage", Kind: "goal", Owner: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	status := model.StatusInProgress
	if _, err = st.UpdateTask(ctx, "demo", goal.ID, store.UpdateTaskInput{Status: &status, Caller: "alice"}); err != nil {
		t.Fatal(err)
	}
	cp, err := st.CreateCheckpoint(ctx, "demo", store.CreateCheckpointInput{TaskID: task.ID, Key: "observation", Caller: "alice", DueAt: now.Add(time.Hour), ResultDueAt: now.Add(2 * time.Hour), AckTimeoutSeconds: 300, EscalateAfterSeconds: 600, Action: "Read sample", ExpectedEvidence: "Sample report"})
	if err != nil {
		t.Fatal(err)
	}
	p := model.TaskProgress{Key: "waiting", State: "waiting", Summary: "Ready", Reason: "Observation window", NextAction: "Read sample", CheckpointID: cp.ID}
	if _, err = st.UpdateTask(ctx, "demo", task.ID, store.UpdateTaskInput{Progress: &p}); err != nil {
		t.Fatal(err)
	}
	setActivity(t, st, "alice", model.ActivityWaiting)
	advance(n, now, 11*time.Minute)
	if len(pane.typed) != 0 || len(leaderMessages(t, st)) != 0 {
		t.Fatalf("registered wait was treated as a stall: %q", pane.typed)
	}
	if _, err = st.UpdateCheckpoint(ctx, "demo", cp.ID, store.CheckpointUpdateInput{Action: "cancel", Caller: "alice", Reason: "Window changed"}); err != nil {
		t.Fatal(err)
	}
	if _, err = st.Receive(ctx, "demo", "alice", "", 50); err != nil {
		t.Fatal(err)
	}
	advance(n, now, 2*time.Minute)
	if len(pane.typed) != 1 || !strings.Contains(pane.typed[0], task.ID) || strings.Contains(pane.typed[0], goal.ID) {
		t.Fatalf("closed trigger did not restore follow-up: %q", pane.typed)
	}
}

func TestIdleLeaderReviewsUnreportedWorkOnceThenEscalates(t *testing.T) {
	n, st, pane, now := newNudgeFixture(t, true)
	ctx := context.Background()
	if _, err := st.RegisterAgent(ctx, model.Agent{Team: "demo", Name: "leader", Backend: model.BackendAppServer, Target: "%2", Nudge: true, Command: []string{"codex"}}); err != nil {
		t.Fatal(err)
	}
	task := startTask(t, st, "leader")
	setActivity(t, st, "leader", model.ActivityWaiting)
	n.Tick(ctx)
	*now = now.Add(11 * time.Minute)
	n.Tick(ctx)
	if len(pane.typed) != 1 || !strings.Contains(pane.typed[0], "coordination") || !strings.Contains(pane.typed[0], task.ID) {
		t.Fatalf("idle leader left unexplained work open: %q", pane.typed)
	}
	*now = now.Add(2 * time.Hour)
	n.Tick(ctx)
	*now = now.Add(time.Hour)
	n.Tick(ctx)
	if len(pane.typed) != 1 {
		t.Fatalf("coordinator was repeatedly prompted: %q", pane.typed)
	}
	msgs, err := st.Peek(ctx, "demo", store.OperatorInbox, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || !strings.Contains(msgs[0].Content, "coordination") {
		t.Fatalf("unresolved coordination was not escalated: %+v", msgs)
	}
}

func TestIdleTeamMayWaitForRegisteredFutureWindows(t *testing.T) {
	n, st, pane, now := newNudgeFixture(t, true)
	ctx := context.Background()
	st.Now = func() time.Time { return *now }
	if _, err := st.RegisterAgent(ctx, model.Agent{Team: "demo", Name: "leader", Backend: model.BackendAppServer, Target: "%2", Nudge: true, Command: []string{"codex"}}); err != nil {
		t.Fatal(err)
	}
	task := startTask(t, st, "alice")
	cp, err := st.CreateCheckpoint(ctx, "demo", store.CreateCheckpointInput{TaskID: task.ID, Key: "future", Caller: "alice", DueAt: now.Add(3 * time.Hour), ResultDueAt: now.Add(4 * time.Hour), AckTimeoutSeconds: 300, EscalateAfterSeconds: 600, Action: "Read scheduled sample", ExpectedEvidence: "Report"})
	if err != nil {
		t.Fatal(err)
	}
	p := model.TaskProgress{Key: "wait", State: "waiting", Summary: "Prepared", Reason: "Scheduled window", NextAction: "Read sample", CheckpointID: cp.ID, WaitScope: "Scheduled sample", IndependentWork: "Offline checks passed in reports/offline.txt"}
	if _, err = st.UpdateTask(ctx, "demo", task.ID, store.UpdateTaskInput{Progress: &p}); err != nil {
		t.Fatal(err)
	}
	current, err := st.GetTask(ctx, "demo", task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateTask(ctx, "demo", task.ID, store.UpdateTaskInput{Caller: "leader", WaitReview: &model.TaskWaitReview{Version: current.WaitVersion, Summary: "Checked offline report; only scheduled sample remains"}}); err != nil {
		t.Fatal(err)
	}
	setActivity(t, st, "leader", model.ActivityWaiting)
	setActivity(t, st, "alice", model.ActivityWaiting)
	n.Tick(ctx)
	*now = now.Add(time.Hour)
	n.Tick(ctx)
	msgs, err := st.Peek(ctx, "demo", store.OperatorInbox, "")
	if err != nil || len(msgs) != 0 || len(pane.typed) != 0 {
		t.Fatalf("legitimate team waiting was disturbed: %q %+v %v", pane.typed, msgs, err)
	}
}

func TestUnreviewedWaitRequiresLeaderReview(t *testing.T) {
	n, st, pane, now := newNudgeFixture(t, true)
	ctx := context.Background()
	st.Now = func() time.Time { return *now }
	if _, err := st.RegisterAgent(ctx, model.Agent{Team: "demo", Name: "leader", Backend: model.BackendAppServer, Target: "%2", Nudge: true, Command: []string{"codex"}}); err != nil {
		t.Fatal(err)
	}
	task := startTask(t, st, "alice")
	cp, err := st.CreateCheckpoint(ctx, "demo", store.CreateCheckpointInput{TaskID: task.ID, Key: "future", Caller: "alice", DueAt: now.Add(3 * time.Hour), ResultDueAt: now.Add(4 * time.Hour), AckTimeoutSeconds: 300, EscalateAfterSeconds: 600, Action: "Read scheduled sample", ExpectedEvidence: "Report"})
	if err != nil {
		t.Fatal(err)
	}
	p := model.TaskProgress{Key: "wait", State: "waiting", Summary: "Prepared", Reason: "Scheduled window", NextAction: "Read sample", CheckpointID: cp.ID}
	if _, err = st.UpdateTask(ctx, "demo", task.ID, store.UpdateTaskInput{Progress: &p}); err != nil {
		t.Fatal(err)
	}
	setActivity(t, st, "leader", model.ActivityWaiting)
	setActivity(t, st, "alice", model.ActivityWaiting)
	n.Tick(ctx)
	*now = now.Add(time.Hour)
	n.Tick(ctx)
	msgs, err := st.Peek(ctx, "demo", store.OperatorInbox, "")
	if err != nil || len(msgs) != 0 || len(pane.typed) != 1 || !strings.Contains(pane.typed[0], "waiting scope") {
		t.Fatalf("unreviewed waiting scope was ignored: %q %+v %v", pane.typed, msgs, err)
	}
}

func TestReviewedWaitDoesNotSuppressIndependentTask(t *testing.T) {
	n, st, pane, now := newNudgeFixture(t, true)
	ctx := context.Background()
	st.Now = func() time.Time { return *now }
	if _, err := st.RegisterAgent(ctx, model.Agent{Team: "demo", Name: "leader", Backend: model.BackendAppServer, Target: "%2", Nudge: true, Command: []string{"codex"}}); err != nil {
		t.Fatal(err)
	}
	task := startTask(t, st, "alice")
	cp, err := st.CreateCheckpoint(ctx, "demo", store.CreateCheckpointInput{TaskID: task.ID, Key: "future", Caller: "alice", DueAt: now.Add(3 * time.Hour), ResultDueAt: now.Add(4 * time.Hour), AckTimeoutSeconds: 300, EscalateAfterSeconds: 600, Action: "Read scheduled sample", ExpectedEvidence: "Report"})
	if err != nil {
		t.Fatal(err)
	}
	p := model.TaskProgress{Key: "wait", State: "waiting", Summary: "Prepared", Reason: "Scheduled window", NextAction: "Read sample", CheckpointID: cp.ID, WaitScope: "Scheduled sample", IndependentWork: "Offline checks passed in reports/offline.txt"}
	if _, err = st.UpdateTask(ctx, "demo", task.ID, store.UpdateTaskInput{Progress: &p}); err != nil {
		t.Fatal(err)
	}
	current, err := st.GetTask(ctx, "demo", task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateTask(ctx, "demo", task.ID, store.UpdateTaskInput{Caller: "leader", WaitReview: &model.TaskWaitReview{Version: current.WaitVersion, Summary: "Checked offline report; only scheduled sample remains"}}); err != nil {
		t.Fatal(err)
	}
	offline := startTask(t, st, "alice")
	setActivity(t, st, "leader", model.ActivityWaiting)
	setActivity(t, st, "alice", model.ActivityWaiting)
	n.Tick(ctx)
	*now = now.Add(time.Hour)
	n.Tick(ctx)
	msgs, err := st.Peek(ctx, "demo", store.OperatorInbox, "")
	if err != nil || len(msgs) != 0 || len(pane.typed) == 0 || !strings.Contains(strings.Join(pane.typed, "\n"), offline.ID) || strings.Contains(strings.Join(pane.typed, "\n"), task.ID) {
		t.Fatalf("independent work was suppressed by reviewed wait: %q %+v %v", pane.typed, msgs, err)
	}
}
