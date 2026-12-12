package server

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/benlocal/team-worker/internal/appserver"
	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/store"
)

// Nudger reminds a worker that has stalled: it sits idle with no unread
// messages but an open execution task. It sends stallReminders reminders to
// the agent's app-server thread, then notifies the leader once.
type Nudger struct {
	Store *store.Store
	Log   *slog.Logger
	// Send delivers a reminder turn to the agent's app-server; tests replace it.
	Send func(ctx context.Context, a model.Agent, text string) error
	Now  func() time.Time
	// WorkerStallAfter is how long a worker with an open, non-waiting execution
	// task must sit idle before receiving its first reminder. StallAfter is the
	// threshold for idle leader coordination checks and blocked-agent alerts;
	// StallRepeat separates repeated reminders and the final escalation.
	WorkerStallAfter time.Duration
	StallAfter       time.Duration
	StallRepeat      time.Duration

	mu    sync.Mutex
	state map[string]*nudgeState
}

type nudgeState struct {
	idleSince       time.Time
	stallTasks      string
	stallNudges     int
	stallAt         time.Time
	firstStallNudge time.Time
	stallReported   bool
	blockedSince    time.Time
	blockedReported bool
}

// stallReminders is how many reminders a stalled worker gets before the
// leader is told.
const stallReminders = 2

func NewNudger(st *store.Store, mgr *appserver.Manager, log *slog.Logger) *Nudger {
	return &Nudger{
		Store: st,
		Log:   log,
		Send: func(ctx context.Context, a model.Agent, text string) error {
			if mgr == nil {
				return fmt.Errorf("app-server manager is not configured")
			}
			sendCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			return mgr.SendMessage(sendCtx, a.Team+"/"+a.Name, a.RunID, text)
		},
		Now:              time.Now,
		WorkerStallAfter: time.Minute,
		StallAfter:       10 * time.Minute,
		StallRepeat:      30 * time.Minute,
		state:            map[string]*nudgeState{},
	}
}

// NudgeInterval is how often the daemon checks idle agents.
const NudgeInterval = 15 * time.Second

func (n *Nudger) Run(ctx context.Context) {
	ticker := time.NewTicker(NudgeInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			n.Tick(ctx)
		}
	}
}

// Tick checks every running app-server agent once.
func (n *Nudger) Tick(ctx context.Context) {
	agents, err := n.Store.RunningAgents(ctx)
	if err != nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	seen := map[string]bool{}
	for _, a := range agents {
		if !a.Nudge || a.Backend != model.BackendAppServer {
			continue
		}
		key := a.Team + "/" + a.Name
		seen[key] = true
		n.check(ctx, a, key)
	}
	for key := range n.state {
		if !seen[key] {
			delete(n.state, key)
		}
	}
}

func (n *Nudger) check(ctx context.Context, a model.Agent, key string) {
	st := n.state[key]
	if st == nil {
		st = &nudgeState{}
		n.state[key] = st
	}
	now := n.Now()
	if a.Activity != model.ActivityBlocked {
		st.blockedSince, st.blockedReported = time.Time{}, false
	}
	if a.Activity == model.ActivityBlocked {
		st.idleSince = time.Time{}
		n.checkBlocked(ctx, a, st, now)
		return
	}
	if a.Activity != model.ActivityWaiting && a.Activity != "" {
		st.idleSince = time.Time{}
		return
	}
	if st.idleSince.IsZero() {
		st.idleSince = now
	}
	idle := now.Sub(st.idleSince)
	// Unread messages are the Deliverer's to send; they wake the agent.
	if count, _, err := n.Store.InboxStats(ctx, a.Team, a.Name); err != nil || count > 0 {
		return
	}
	n.checkStall(ctx, a, st, idle, now)
}

func (n *Nudger) checkStall(ctx context.Context, a model.Agent, st *nudgeState, idle time.Duration, now time.Time) {
	leader, err := n.Store.Leader(ctx, a.Team)
	if err != nil {
		return
	}
	if leader.Name == a.Name {
		if idle < n.StallAfter {
			return
		}
		n.checkCoordination(ctx, a, st, now)
		return
	}
	after := n.WorkerStallAfter
	if after <= 0 {
		after = n.StallAfter
	}
	if idle < after {
		return
	}
	tasks, err := n.Store.ListTasks(ctx, a.Team, store.TaskFilter{Owner: a.Name})
	if err != nil {
		return
	}
	executions := tasks[:0]
	for _, task := range tasks {
		if task.Kind != "goal" && task.Status != model.StatusCompleted && task.Status != model.StatusSuperseded && task.ExecutionState != "waiting" && !(task.Status == model.StatusBlocked && len(task.BlockedBy) > 0) {
			executions = append(executions, task)
		}
	}
	tasks = executions
	ids := make([]string, len(tasks))
	lines := make([]string, len(tasks))
	for i, task := range tasks {
		ids[i] = task.ID
		lines[i] = fmt.Sprintf("%s %q", task.ID, task.Subject)
	}
	if set := strings.Join(ids, ","); set != st.stallTasks {
		st.stallTasks, st.stallNudges, st.stallAt, st.stallReported = set, 0, time.Time{}, false
	}
	if len(tasks) == 0 || st.stallReported || (st.stallNudges > 0 && now.Sub(st.stallAt) < n.StallRepeat) {
		return
	}

	taskList := strings.Join(lines, "; ")
	if st.stallNudges < stallReminders {
		text := fmt.Sprintf("Your open execution task(s) in team %s need follow-up: %s. Continue them; if you are waiting "+
			"on someone or a future event, record `task progress --state waiting --reason ... --next-action ...` with its registered checkpoint; otherwise report the current stage and continue authorized work. Tell the leader with "+
			"`team-worker inbox send %s %s \"...\"`.", a.Team, taskList, a.Team, leader.Name)
		n.mu.Unlock()
		err := n.Send(ctx, a, text)
		n.mu.Lock()
		if err != nil {
			n.Log.Warn("stall reminder failed", "team", a.Team, "agent", a.Name, "err", err)
			return
		}
		n.Log.Info("reminded stalled agent", "team", a.Team, "agent", a.Name, "tasks", st.stallTasks)
		if st.stallNudges == 0 {
			st.firstStallNudge = now
		}
		st.stallNudges, st.stallAt = st.stallNudges+1, now
		n.recordNudge(ctx, a, "stall_reminder", ids)
		return
	}
	var eligible []string
	for _, task := range tasks {
		if fallback, ok := task.Metadata["fallback_owner"].(string); ok && fallback != "" {
			eligible = append(eligible, task.ID)
		}
	}
	if len(eligible) > 0 && !st.firstStallNudge.IsZero() {
		reassigned, err := n.Store.ReassignStalledPending(ctx, a, eligible, st.firstStallNudge)
		if err != nil {
			n.Log.Warn("reassign stalled pending task", "team", a.Team, "agent", a.Name, "err", err)
		} else if len(reassigned) > 0 {
			taskList += ". Reassigned to configured fallback owners: " + strings.Join(reassigned, ", ")
		}
	}
	content := fmt.Sprintf("%s has sat idle for %s with open execution task(s) %s and did not react "+
		"to %d reminders. Check it with `team-worker agent screen %s %s`, then message it or reassign the task.",
		a.Name, idle.Round(time.Minute), taskList, stallReminders, a.Team, a.Name)
	if _, err := n.Store.Send(ctx, a.Team, store.SendInput{From: "team-worker", To: leader.Name, Content: content}); err != nil {
		n.Log.Warn("stall report failed", "team", a.Team, "agent", a.Name, "err", err)
		return
	}
	n.Log.Info("reported stalled agent to the leader", "team", a.Team, "agent", a.Name, "tasks", st.stallTasks)
	st.stallReported = true
	n.recordNudge(ctx, a, "stall_escalation", ids)
}

func (n *Nudger) checkCoordination(ctx context.Context, a model.Agent, st *nudgeState, now time.Time) {
	agents, err := n.Store.ListAgents(ctx, a.Team)
	if err != nil {
		return
	}
	for _, peer := range agents {
		if peer.Name != a.Name && peer.Status == model.AgentRunning && peer.Activity == model.ActivityWorking {
			return
		}
	}
	tasks, err := n.Store.ListTasks(ctx, a.Team, store.TaskFilter{})
	if err != nil {
		return
	}
	owners := map[string]bool{}
	issues := []string{}
	for _, task := range tasks {
		if task.Kind == "goal" || task.Status == model.StatusCompleted || task.Status == model.StatusSuperseded {
			continue
		}
		if task.NeedsWaitReview() {
			issues = append(issues, task.ID+" @"+task.Owner+" waiting scope needs review (version "+model.TaskWaitVersion(task)+")")
		}
		if task.Owner == "" && task.Status == model.StatusPending {
			issues = append(issues, task.ID+" unassigned")
		} else {
			owners[task.Owner] = true
		}
	}
	for owner := range owners {
		work := model.SummarizeMemberWork(tasks, owner, now)
		if work.State != "needs_review" && work.State != "assigned" {
			continue
		}
		for _, task := range tasks {
			if task.Owner == owner && task.Kind != "goal" && task.Status != model.StatusCompleted && task.Status != model.StatusSuperseded && !(task.Status == model.StatusBlocked && len(task.BlockedBy) > 0) && task.ExecutionState != "waiting" {
				issues = append(issues, task.ID+" @"+owner)
			}
		}
	}
	sort.Strings(issues)
	signature := "coord:" + strings.Join(issues, ",")
	if len(issues) == 0 {
		st.stallTasks = ""
		st.stallNudges = 0
		st.stallReported = false
		return
	}
	if signature != st.stallTasks {
		st.stallTasks = signature
		st.stallNudges = 0
		st.stallAt = time.Time{}
		st.stallReported = false
	}
	if st.stallReported {
		return
	}
	if st.stallNudges == 0 {
		text := fmt.Sprintf("Idle coordination review for team %s: %s. For each waiting scope, inspect the remaining deliverables and evidence, split out independent authorized work, then use `team-worker task review-wait` with the current wait version and review evidence only if the remaining work truly needs the trigger. Merely filling in waiting fields does not complete this review. Check whether authorized independent work can proceed. Before ending the turn, record each open task's stage or waiting reason, next action and registered checkpoint with `team-worker task progress`. Respect scheduled windows; do not run future observations early. Members with completed batches may remain on standby.", a.Team, strings.Join(issues, "; "))
		n.mu.Unlock()
		err := n.Send(ctx, a, text)
		n.mu.Lock()
		if err != nil {
			n.Log.Warn("coordination reminder failed", "team", a.Team, "err", err)
			return
		}
		st.stallNudges = 1
		st.stallAt = now
		n.recordNudge(ctx, a, "coordination_reminder", nil)
		return
	}
	if now.Sub(st.stallAt) < n.StallRepeat {
		return
	}
	content := fmt.Sprintf("Idle coordination remains unresolved in team %s after a reminder: %s. The leader has not accounted for these open assignments; inspect progress and waiting records before changing execution.", a.Team, strings.Join(issues, "; "))
	if _, err := n.Store.Send(ctx, a.Team, store.SendInput{From: "team-worker", To: store.OperatorInbox, Content: content}); err != nil {
		n.Log.Warn("coordination escalation failed", "team", a.Team, "err", err)
		return
	}
	st.stallReported = true
	n.recordNudge(ctx, a, "coordination_escalation", nil)
}

func (n *Nudger) checkBlocked(ctx context.Context, a model.Agent, st *nudgeState, now time.Time) {
	if st.blockedSince.IsZero() {
		st.blockedSince = now
	}
	if st.blockedReported || now.Sub(st.blockedSince) < n.StallAfter {
		return
	}
	leader, err := n.Store.Leader(ctx, a.Team)
	if err != nil {
		return
	}
	if leader.Name == a.Name {
		content := fmt.Sprintf("%s (team leader) has been blocked on a question or permission request for %s. Look at it with "+
			"`team-worker agent screen %s %s` or restart it.",
			a.Name, now.Sub(st.blockedSince).Round(time.Minute), a.Team, a.Name)
		if _, err := n.Store.Send(ctx, a.Team, store.SendInput{From: "team-worker", To: store.OperatorInbox, Content: content}); err != nil {
			n.Log.Warn("blocked leader report failed", "team", a.Team, "agent", a.Name, "err", err)
			return
		}
		n.Log.Info("reported blocked leader to operator", "team", a.Team, "agent", a.Name)
		st.blockedReported = true
		n.recordNudge(ctx, a, "blocked_escalation", nil)
		return
	}
	content := fmt.Sprintf("%s has been blocked on a question or permission request for %s. Look at it with "+
		"`team-worker agent screen %s %s` or restart it.",
		a.Name, now.Sub(st.blockedSince).Round(time.Minute), a.Team, a.Name)
	if _, err := n.Store.Send(ctx, a.Team, store.SendInput{From: "team-worker", To: leader.Name, Content: content}); err != nil {
		n.Log.Warn("blocked report failed", "team", a.Team, "agent", a.Name, "err", err)
		return
	}
	n.Log.Info("reported blocked agent to the leader", "team", a.Team, "agent", a.Name)
	st.blockedReported = true
	n.recordNudge(ctx, a, "blocked_escalation", nil)
}

func (n *Nudger) recordNudge(ctx context.Context, a model.Agent, kind string, tasks []string) {
	if err := n.Store.RecordNudge(ctx, a, kind, tasks); err != nil {
		n.Log.Warn("record nudge for retro", "team", a.Team, "agent", a.Name, "err", err)
	}
}
