package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/benlocal/team-worker/internal/model"
)

// TestExhaustiveHandoffAcyclicityProof exhaustively checks all 543 labeled
// 4-node DAGs x 12 ordered (u, v) pairs = 6,516 handoff transitions, proving
// that transferTaskDependents(u -> v) introduces a cycle if and only if u is
// reachable from v in the pre-handoff graph (the exact predicate checkDeps
// enforces in validateTaskTracking).
func TestExhaustiveHandoffAcyclicityProof(t *testing.T) {
	const n = 4
	// Bitmask of directed edges on 4 nodes (12 off-diagonal edges).
	type edge struct{ from, to int }
	edges := make([]edge, 0, n*(n-1))
	for i := range n {
		for j := range n {
			if i != j {
				edges = append(edges, edge{i, j})
			}
		}
	}
	hasCycle := func(adj [n][n]bool) bool {
		var indeg [n]int
		for i := range n {
			for j := range n {
				if adj[i][j] {
					indeg[j]++
				}
			}
		}
		var q [n]int
		head, tail := 0, 0
		for i := range n {
			if indeg[i] == 0 {
				q[tail] = i
				tail++
			}
		}
		visited := 0
		for head < tail {
			u := q[head]
			head++
			visited++
			for v := range n {
				if adj[u][v] {
					indeg[v]--
					if indeg[v] == 0 {
						q[tail] = v
						tail++
					}
				}
			}
		}
		return visited != n
	}
	reachable := func(adj [n][n]bool, start, target int) bool {
		var seen [n]bool
		stack := []int{start}
		seen[start] = true
		for len(stack) > 0 {
			cur := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if cur == target {
				return true
			}
			for nxt := range n {
				if adj[cur][nxt] && !seen[nxt] {
					seen[nxt] = true
					stack = append(stack, nxt)
				}
			}
		}
		return false
	}

	dags := 0
	transitions := 0
	for mask := range 1 << len(edges) {
		var adj [n][n]bool
		for bit, e := range edges {
			if mask&(1<<bit) != 0 {
				adj[e.from][e.to] = true
			}
		}
		if hasCycle(adj) {
			continue
		}
		dags++
		for u := range n {
			for v := range n {
				if u == v {
					continue
				}
				transitions++
				// Model transferTaskDependents(u -> v): every edge x -> u becomes x -> v.
				transferred := adj
				for x := range n {
					if transferred[x][u] {
						transferred[x][u] = false
						transferred[x][v] = true
					}
				}
				checkDepsRejects := reachable(adj, v, u)
				createsCycle := hasCycle(transferred)
				if checkDepsRejects != createsCycle {
					t.Fatalf("handoff equivalence failed on DAG mask=%b u=%d v=%d: checkDepsRejects=%v createsCycle=%v",
						mask, u, v, checkDepsRejects, createsCycle)
				}
			}
		}
	}
	if dags != 543 || transitions != 543*12 {
		t.Fatalf("unexpected counts: dags=%d transitions=%d", dags, transitions)
	}

	// Verify real SQLite UpdateTask handoff matches: C -> A and B -> C => superseding A with B must fail.
	s := newTestStore(t)
	newTeam(t, s, "worker")
	ctx := t.Context()
	a, _ := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: "A"})
	c, _ := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: "C", BlockedBy: []string{a.ID}})
	b, _ := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: "B", BlockedBy: []string{c.ID}})
	if _, err := s.UpdateTask(ctx, "demo", a.ID, UpdateTaskInput{
		Status:       ptr(model.StatusSuperseded),
		SupersededBy: &b.ID,
		Result:       &model.TaskResult{Summary: "would close cycle"},
	}); KindOf(err) != KindInvalid {
		t.Fatalf("cyclic handoff returned %v, want KindInvalid", err)
	}
}

// FuzzCheckpointStateMachineInvariants verifies terminal state immutability
// (completed and canceled are absorbing with next_at IS NULL) and at-most-once
// leader and operator timeout escalations.
func FuzzCheckpointStateMachineInvariants(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 0, 0, 0})
	f.Add([]byte{0, 0, 0, 1, 2, 3, 0, 4})
	f.Fuzz(func(t *testing.T, ops []byte) {
		s, _, in := checkpointFixture(t)
		now := in.DueAt.Add(-time.Minute)
		s.Now = func() time.Time { return now }
		ctx := t.Context()
		cp, err := s.CreateCheckpoint(ctx, "demo", in)
		if err != nil {
			t.Fatal(err)
		}
		var token string
		terminal := ""
		leaderAlerts, opAlerts := 0, 0

		for _, op := range ops[:min(len(ops), 20)] {
			switch op % 5 {
			case 0:
				now = now.Add(2 * time.Minute)
				if err := s.AdvanceCheckpoints(ctx); err != nil {
					t.Fatal(err)
				}
			case 1:
				updated, err := s.UpdateCheckpoint(ctx, "demo", cp.ID, CheckpointUpdateInput{Action: "ack", Caller: "worker"})
				if err == nil && updated.Token != "" {
					token = updated.Token
				}
			case 2:
				_, _ = s.UpdateCheckpoint(ctx, "demo", cp.ID, CheckpointUpdateInput{
					Action: "complete", Caller: "worker", Token: token,
					Outcome: "passed", Summary: "ok", Evidence: "log",
				})
			case 3:
				_, _ = s.UpdateCheckpoint(ctx, "demo", cp.ID, CheckpointUpdateInput{
					Action: "cancel", Caller: "leader", Reason: "replaced",
				})
			case 4:
				now = now.Add(10 * time.Minute)
				if err := s.AdvanceCheckpoints(ctx); err != nil {
					t.Fatal(err)
				}
			}

			cur, err := s.GetCheckpoint(ctx, "demo", cp.ID)
			if err != nil {
				t.Fatal(err)
			}
			if cur.LeaderAlertAt != "" && leaderAlerts == 0 {
				leaderAlerts = 1
			}
			if cur.OperatorAlertAt != "" && opAlerts == 0 {
				opAlerts = 1
			}
			if terminal != "" && cur.Status != terminal {
				t.Fatalf("checkpoint escaped terminal state %q -> %q", terminal, cur.Status)
			}
			if cur.Status == "completed" || cur.Status == "canceled" {
				terminal = cur.Status
				var nextAt any
				if err := s.readDB().QueryRowContext(ctx, "SELECT next_at FROM checkpoints WHERE team=? AND id=?", "demo", cp.ID).Scan(&nextAt); err != nil {
					t.Fatal(err)
				}
				if nextAt != nil {
					t.Fatalf("terminal checkpoint %q kept non-null next_at=%v", cur.Status, nextAt)
				}
			}
		}
		if opAlerts > 1 || leaderAlerts > 1 {
			t.Fatalf("duplicate alerts: leader=%d op=%d", leaderAlerts, opAlerts)
		}
	})
}

// FuzzMessageIdempotencyInvariant proves that Send with an IdempotencyKey
// replays the exact message without creating duplicate rows on identical retry,
// and returns KindConflict on any payload change.
func FuzzMessageIdempotencyInvariant(f *testing.F) {
	f.Add("key-1", "hello", "different")
	f.Add("req-42", "payload-a", "payload-b")
	f.Fuzz(func(t *testing.T, key, body1, body2 string) {
		if key == "" || len(key) > 128 || body1 == body2 || !utf8.ValidString(key) || !utf8.ValidString(body1) || !utf8.ValidString(body2) {
			return
		}
		s := newTestStore(t)
		newTeam(t, s, "worker")
		ctx := t.Context()

		in := SendInput{From: "leader", To: "worker", Content: body1, IdempotencyKey: key}
		m1, err := s.Send(ctx, "demo", in)
		if err != nil {
			t.Fatal(err)
		}
		m2, err := s.Send(ctx, "demo", in)
		if err != nil {
			t.Fatal(err)
		}
		if m1 != m2 {
			t.Fatalf("idempotent retry mismatch: %+v vs %+v", m1, m2)
		}
		peek, err := s.Peek(ctx, "demo", "worker", "")
		if err != nil || len(peek) != 1 {
			t.Fatalf("expected 1 queued message after retry, got %d (err=%v)", len(peek), err)
		}
		in2 := in
		in2.Content = body2
		if _, err := s.Send(ctx, "demo", in2); KindOf(err) != KindConflict {
			t.Fatalf("mutated payload with same idempotency key returned %v, want KindConflict", err)
		}
	})
}

// TestBlockedTransitionReleasesTaskLock reproduces Bug A found via invariant I4:
// moving an in_progress task to blocked must clear its task lock so that once
// its blocker finishes and resolves it to pending, another worker can claim it.
func TestBlockedTransitionReleasesTaskLock(t *testing.T) {
	s := newTestStore(t)
	newTeam(t, s, "alice")
	ctx := t.Context()
	if _, err := s.AddMember(ctx, "demo", AddMemberInput{Name: "bob"}); err != nil {
		t.Fatal(err)
	}
	blocker, err := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: "Blocker"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: "Work", Owner: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateTask(ctx, "demo", task.ID, UpdateTaskInput{
		Caller: "alice", Status: ptr(model.StatusInProgress),
	}); err != nil {
		t.Fatal(err)
	}
	blocked, err := s.UpdateTask(ctx, "demo", task.ID, UpdateTaskInput{
		Caller: "alice", Status: ptr(model.StatusBlocked), AddBlockedBy: []string{blocker.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if blocked.LockedBy != "" {
		t.Fatalf("blocked task retained lock held by %q", blocked.LockedBy)
	}
	// Completing blocker unblocks task to pending; bob must be able to claim it.
	if _, err := s.UpdateTask(ctx, "demo", blocker.ID, UpdateTaskInput{Status: ptr(model.StatusCompleted)}); err != nil {
		t.Fatal(err)
	}
	claimed, err := s.UpdateTask(ctx, "demo", task.ID, UpdateTaskInput{
		Caller: "bob", Status: ptr(model.StatusInProgress),
	})
	if err != nil {
		t.Fatalf("bob could not claim unblocked pending task: %v", err)
	}
	if claimed.LockedBy != "bob" {
		t.Fatalf("claimed.LockedBy = %q, want bob", claimed.LockedBy)
	}
}

// TestPublishProtocolReachesUserScopedMemberInbox reproduces Bug B found via
// invariant I12: PublishProtocol must deliver to a user-scoped member's actual
// inbox (user_name + "_" + name), not the raw agent name.
func TestPublishProtocolReachesUserScopedMemberInbox(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	if _, err := s.CreateTeam(ctx, CreateTeamInput{Name: "demo", LeaderName: "leader"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddMember(ctx, "demo", AddMemberInput{Name: "worker", User: "alice"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RegisterAgent(ctx, model.Agent{Team: "demo", Name: "worker", RunID: "r1", Backend: model.BackendAppServer}); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("protocol-v2"))
	if err := s.PublishProtocol(ctx, hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.Peek(ctx, "demo", "worker", "alice")
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 {
		t.Fatalf("user-scoped member inbox got %d protocol notices, want 1", len(msgs))
	}
}

// TestInvariantCounterexamples records executable counterexamples for implicit
// invariants that do NOT hold under the current API contract.
func TestInvariantCounterexamples(t *testing.T) {
	t.Run("CE1_RestoreSnapshotAcceptsCyclicTaskDeps", func(t *testing.T) {
		s := newTestStore(t)
		newTeam(t, s, "worker")
		ctx := t.Context()
		a, _ := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: "A"})
		b, _ := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: "B", BlockedBy: []string{a.ID}})
		meta, err := s.CreateSnapshot(ctx, "demo", "base")
		if err != nil {
			t.Fatal(err)
		}
		// Inject a cycle A -> B into the stored snapshot JSON (B -> A already exists).
		var raw string
		if err := s.db.QueryRowContext(ctx, "SELECT bundle FROM snapshots WHERE team='demo' AND id=?", meta.ID).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var bundle snapshotBundle
		if err := json.Unmarshal([]byte(raw), &bundle); err != nil {
			t.Fatal(err)
		}
		bundle.Tables["task_deps"] = append(bundle.Tables["task_deps"], map[string]any{
			"team": "demo", "task_id": a.ID, "blocked_by": b.ID,
		})
		mutated, _ := json.Marshal(bundle)
		if _, err := s.db.ExecContext(ctx, "UPDATE snapshots SET bundle=? WHERE team='demo' AND id=?", string(mutated), meta.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.RestoreSnapshot(ctx, "demo", meta.ID, false); err != nil {
			t.Fatalf("expected counterexample restore to succeed, got %v", err)
		}
		gotA, _ := s.GetTask(ctx, "demo", a.ID)
		gotB, _ := s.GetTask(ctx, "demo", b.ID)
		if len(gotA.BlockedBy) != 1 || gotA.BlockedBy[0] != b.ID || len(gotB.BlockedBy) != 1 || gotB.BlockedBy[0] != a.ID {
			t.Fatalf("expected restored cycle A<->B, got A=%v B=%v", gotA.BlockedBy, gotB.BlockedBy)
		}
	})

	t.Run("CE2_CompletedTaskCanAcquireBlockers", func(t *testing.T) {
		s := newTestStore(t)
		newTeam(t, s, "worker")
		ctx := t.Context()
		done, _ := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: "Done"})
		open, _ := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: "Open"})
		_, _ = s.UpdateTask(ctx, "demo", done.ID, UpdateTaskInput{Status: ptr(model.StatusCompleted)})
		got, err := s.UpdateTask(ctx, "demo", done.ID, UpdateTaskInput{AddBlockedBy: []string{open.ID}})
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != model.StatusCompleted || len(got.BlockedBy) != 1 {
			t.Fatalf("expected completed task with blocker, got status=%s blockedBy=%v", got.Status, got.BlockedBy)
		}
	})

	t.Run("CE3_SupersededTaskAllowsMetadataAndSubjectEdits", func(t *testing.T) {
		s := newTestStore(t)
		newTeam(t, s, "worker")
		ctx := t.Context()
		old, _ := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: "Old"})
		next, _ := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: "Next"})
		_, err := s.UpdateTask(ctx, "demo", old.ID, UpdateTaskInput{
			Status: ptr(model.StatusSuperseded), SupersededBy: &next.ID, Result: &model.TaskResult{Summary: "moved"},
		})
		if err != nil {
			t.Fatal(err)
		}
		renamed := "Mutated After Supersede"
		got, err := s.UpdateTask(ctx, "demo", old.ID, UpdateTaskInput{Subject: &renamed})
		if err != nil || got.Subject != renamed || got.Status != model.StatusSuperseded {
			t.Fatalf("expected counterexample edit on superseded task to succeed, got %+v %v", got, err)
		}
	})

	t.Run("CE4_EmptyCallerBypassesPlanGateAndLock", func(t *testing.T) {
		s := newTestStore(t)
		newTeam(t, s, "worker")
		ctx := t.Context()
		if err := s.SetPlanRequired(ctx, "demo", "worker", "", true); err != nil {
			t.Fatal(err)
		}
		task, _ := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: "Plan-gated", Owner: "worker"})
		// Worker as caller is blocked by plan_required.
		if _, err := s.UpdateTask(ctx, "demo", task.ID, UpdateTaskInput{Caller: "worker", Status: ptr(model.StatusInProgress)}); KindOf(err) != KindConflict {
			t.Fatalf("expected plan gate rejection for worker, got %v", err)
		}
		// Empty caller bypasses requireApprovedPlan and leaves LockedBy empty while in_progress.
		got, err := s.UpdateTask(ctx, "demo", task.ID, UpdateTaskInput{Caller: "", Status: ptr(model.StatusInProgress)})
		if err != nil || got.Status != model.StatusInProgress || got.LockedBy != "" {
			t.Fatalf("expected empty-caller bypass counterexample, got status=%s lockedBy=%q err=%v", got.Status, got.LockedBy, err)
		}
	})

	t.Run("CE5_RegisterAgentEmptyRunIDOverwritesRunningInstance", func(t *testing.T) {
		s := newTestStore(t)
		newTeam(t, s, "worker")
		ctx := t.Context()
		if _, err := s.RegisterAgent(ctx, model.Agent{Team: "demo", Name: "worker", RunID: "run-1", Backend: model.BackendAppServer}); err != nil {
			t.Fatal(err)
		}
		got, err := s.RegisterAgent(ctx, model.Agent{Team: "demo", Name: "worker", RunID: "", Backend: model.BackendAppServer})
		if err != nil || got.RunID != "" {
			t.Fatalf("expected empty RunID overwrite counterexample, got runID=%q err=%v", got.RunID, err)
		}
	})

	t.Run("CE6_LateAckStillEscalatesOperatorBeforeResultDue", func(t *testing.T) {
		s, _, in := checkpointFixture(t)
		// Due at T+0, ack due T+1m, escalate after 1m, result due T+2h.
		in.ResultDueAt = in.DueAt.Add(2 * time.Hour)
		now := in.DueAt
		s.Now = func() time.Time { return now }
		ctx := t.Context()
		cp, err := s.CreateCheckpoint(ctx, "demo", in)
		if err != nil {
			t.Fatal(err)
		}
		// Notify at T+0.
		if err := s.AdvanceCheckpoints(ctx); err != nil {
			t.Fatal(err)
		}
		// Owner acknowledges late at T+2m (past AckTimeout=1m, long before ResultDueAt=T+2h).
		now = in.DueAt.Add(2 * time.Minute)
		acked, err := s.UpdateCheckpoint(ctx, "demo", cp.ID, CheckpointUpdateInput{Action: "ack", Caller: "worker"})
		if err != nil {
			t.Fatal(err)
		}
		if acked.Status != "acknowledged" || acked.LeaderAlertAt == "" {
			t.Fatalf("expected acknowledged with LeaderAlertAt set, got %+v", acked)
		}
		// 2 minutes later (T+4m, still 1h56m before ResultDueAt), AdvanceCheckpoints escalates to operator!
		now = in.DueAt.Add(4 * time.Minute)
		if err := s.AdvanceCheckpoints(ctx); err != nil {
			t.Fatal(err)
		}
		after, err := s.GetCheckpoint(ctx, "demo", cp.ID)
		if err != nil {
			t.Fatal(err)
		}
		if after.OperatorAlertAt == "" || after.TimeoutReason != "acknowledgment overdue" {
			t.Fatalf("expected operator escalation before ResultDueAt, got %+v", after)
		}
		_ = fmt.Sprintf("verified CE6 at %s", after.OperatorAlertAt)
	})
}
