package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/benlocal/team-worker/internal/appserver"
	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/store"
)

// deliverySink records what the Deliverer sends; goroutines write to it.
type deliverySink struct {
	mu    sync.Mutex
	texts []string
	dead  bool
}

func (p *deliverySink) sent() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.texts...)
}

func newDeliverFixture(t *testing.T) (*Deliverer, *store.Store, *deliverySink, *time.Time) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "d.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	hub := NewHub()
	st.OnChange = hub.Notify
	ctx := context.Background()
	if _, err := st.CreateTeam(ctx, store.CreateTeamInput{Name: "demo", LeaderName: "leader"}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alice", "bob"} {
		if _, err := st.AddMember(ctx, "demo", store.AddMemberInput{Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.RegisterAgent(ctx, model.Agent{Team: "demo", Name: "alice", Backend: model.BackendAppServer, Target: "/tmp/alice.log", Nudge: true,
		Command: []string{"codex"}}); err != nil {
		t.Fatal(err)
	}
	sink := &deliverySink{}
	now := time.Now().Add(time.Minute)
	d := NewDeliverer(st, hub, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	d.CoalesceWindow = 0
	d.Send = func(_ context.Context, a model.Agent, text string) (appserver.DeliveryMode, error) {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		sink.texts = append(sink.texts, text)
		if a.Activity == model.ActivityWorking {
			return appserver.DeliverySteer, nil
		}
		return appserver.DeliveryStart, nil
	}
	d.Alive = func(model.Agent) bool {
		sink.mu.Lock()
		defer sink.mu.Unlock()
		return !sink.dead
	}
	d.Now = func() time.Time { return now }
	return d, st, sink, &now
}

func alice(t *testing.T, st *store.Store) model.Agent {
	t.Helper()
	a, err := st.GetAgent(context.Background(), "demo", "alice")
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func sendMsg(t *testing.T, st *store.Store, from, content string) {
	t.Helper()
	sendMsgType(t, st, from, "message", content)
}

func sendMsgType(t *testing.T, st *store.Store, from string, msgType model.MessageType, content string) {
	t.Helper()
	if _, err := st.Send(context.Background(), "demo", store.SendInput{From: from, To: "alice", Type: msgType, Content: content}); err != nil {
		t.Fatal(err)
	}
}

func unread(t *testing.T, st *store.Store) int {
	t.Helper()
	msgs, err := st.Peek(context.Background(), "demo", "alice", "")
	if err != nil {
		t.Fatal(err)
	}
	return len(msgs)
}

func TestDeliverSendsMessagesImmediatelyWithoutStartupWait(t *testing.T) {
	d, st, sink, now := newDeliverFixture(t)
	started, err := time.Parse(time.RFC3339Nano, alice(t, st).StartedAt)
	if err != nil {
		t.Fatal(err)
	}
	// Right after start, ready app-server agents receive messages immediately.
	*now = started.Add(100 * time.Millisecond)
	sendMsg(t, st, "leader", "first task")
	sendMsg(t, st, "bob", "a question")
	var state deliveryState
	if retry := d.deliver(context.Background(), alice(t, st), &state); retry != 0 {
		t.Fatalf("nothing is held back, but retry in %s", retry)
	}
	got := sink.sent()
	if len(got) != 1 || !strings.Contains(got[0], "first task") || !strings.Contains(got[0], "a question") {
		t.Fatalf("want one delivery with both messages, got %q", got)
	}
	if n := unread(t, st); n != 0 {
		t.Fatalf("delivered messages must leave the inbox, %d left", n)
	}
}

func TestDeliverCoalescesBurstWithoutLongSenderThrottle(t *testing.T) {
	d, st, sink, now := newDeliverFixture(t)
	d.CoalesceWindow = 500 * time.Millisecond
	ctx := context.Background()
	var state deliveryState

	sendMsg(t, st, "leader", "part one")
	if retry := d.deliver(ctx, alice(t, st), &state); retry != 500*time.Millisecond {
		t.Fatalf("want 500ms coalesce wait, got %s", retry)
	}
	if len(sink.sent()) != 0 || unread(t, st) != 1 {
		t.Fatalf("message should wait inside coalesce window: sent %q", sink.sent())
	}

	*now = now.Add(200 * time.Millisecond)
	sendMsg(t, st, "leader", "part two")
	if retry := d.deliver(ctx, alice(t, st), &state); retry != 300*time.Millisecond {
		t.Fatalf("want 300ms remaining in coalesce window, got %s", retry)
	}

	*now = now.Add(300 * time.Millisecond)
	if retry := d.deliver(ctx, alice(t, st), &state); retry != 0 {
		t.Fatalf("want immediate flush after coalesce window, got retry %s", retry)
	}
	got := sink.sent()
	if len(got) != 1 || !strings.Contains(got[0], "part one") || !strings.Contains(got[0], "part two") || unread(t, st) != 0 {
		t.Fatalf("want coalesced delivery of both messages, got %q", got)
	}

	// Follow-up from the same sender 1s later is not blocked by a 30s throttle.
	*now = now.Add(time.Second)
	sendMsg(t, st, "leader", "follow up")
	if retry := d.deliver(ctx, alice(t, st), &state); retry != 500*time.Millisecond {
		t.Fatalf("want new 500ms coalesce window, got %s", retry)
	}
	*now = now.Add(500 * time.Millisecond)
	d.deliver(ctx, alice(t, st), &state)
	if got := sink.sent(); len(got) != 2 || !strings.Contains(got[1], "follow up") {
		t.Fatalf("same-sender follow-up was delayed: %q", got)
	}
}

func TestDeliverWaitsForLiveAppServer(t *testing.T) {
	d, st, sink, _ := newDeliverFixture(t)
	sendMsg(t, st, "leader", "hi")
	sink.dead = true
	var state deliveryState
	if retry := d.deliver(context.Background(), alice(t, st), &state); retry != time.Second || unread(t, st) != 1 {
		t.Fatalf("messages for an offline app-server stay in the inbox: retry %s, unread %d", retry, unread(t, st))
	}
}

func TestCheckpointWakesWaitingAgentOnce(t *testing.T) {
	d, st, sink, now := newDeliverFixture(t)
	st.Now = func() time.Time { return *now }
	ctx := context.Background()
	setActivity(t, st, "alice", model.ActivityWaiting)
	task := startTask(t, st, "alice")
	dueAt := now.Add(time.Minute)
	input := store.CreateCheckpointInput{
		Key: "sample", TaskID: task.ID, Caller: "alice", DueAt: dueAt,
		AckTimeoutSeconds: 60, ResultDueAt: dueAt.Add(5 * time.Minute), EscalateAfterSeconds: 60,
		Action: "Read sample", ExpectedEvidence: "Sample log",
	}
	cp, err := st.CreateCheckpoint(ctx, "demo", input)
	if err != nil {
		t.Fatal(err)
	}
	input.Key = "canceled-sample"
	canceled, err := st.CreateCheckpoint(ctx, "demo", input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateCheckpoint(ctx, "demo", canceled.ID, store.CheckpointUpdateInput{
		Action: "cancel", Caller: "alice", Reason: "Sample no longer needed",
	}); err != nil {
		t.Fatal(err)
	}
	progress := model.TaskProgress{
		Key: "wait", State: "waiting", Summary: "Baseline saved", Reason: "Scheduled observation",
		WaitScope: "Next observation", IndependentWork: "Baseline checks complete", NextAction: "Read sample", CheckpointID: cp.ID,
	}
	if _, err := st.UpdateTask(ctx, "demo", task.ID, store.UpdateTaskInput{Progress: &progress, Caller: "alice"}); err != nil {
		t.Fatal(err)
	}
	var state deliveryState
	*now = dueAt.Add(-time.Second)
	if err := st.AdvanceCheckpoints(ctx); err != nil {
		t.Fatal(err)
	}
	d.deliver(ctx, alice(t, st), &state)
	if got := sink.sent(); len(got) != 0 {
		t.Fatalf("waiting agent was woken before the checkpoint: %q", got)
	}
	*now = dueAt
	for range 2 {
		if err := st.AdvanceCheckpoints(ctx); err != nil {
			t.Fatal(err)
		}
		d.deliver(ctx, alice(t, st), &state)
	}
	if got := sink.sent(); len(got) != 1 || !strings.Contains(got[0], cp.ID) || strings.Contains(got[0], canceled.ID) {
		t.Fatalf("want one wake-up for checkpoint %s, got %q", cp.ID, got)
	}
}

func TestDeliverWatchesEachAgentAndSendsOnArrival(t *testing.T) {
	d, st, sink, _ := newDeliverFixture(t)
	d.CoalesceWindow = 20 * time.Millisecond
	d.Now = time.Now
	ctx := context.Background()
	// bob has Nudge=false, so he gets no goroutine.
	if _, err := st.RegisterAgent(ctx, model.Agent{Team: "demo", Name: "bob", Backend: model.BackendAppServer, Target: "/tmp/bob.log"}); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		d.Run(runCtx)
		close(done)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for len(d.workersSnapshot()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := d.workersSnapshot(); len(got) != 1 || !strings.HasPrefix(got[0], "demo/alice/") {
		t.Fatalf("want one goroutine, for alice: %v", got)
	}

	sendMsg(t, st, "leader", "new task")
	for len(sink.sent()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := sink.sent(); len(got) != 1 || !strings.Contains(got[0], "new task") {
		t.Fatalf("the message should be delivered on arrival: %q", got)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not wait for its goroutines and return")
	}
}

// workersSnapshot lists the agent runs that have a goroutine.
func (d *Deliverer) workersSnapshot() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var keys []string
	for key := range d.workers {
		keys = append(keys, key)
	}
	return keys
}

func TestDeliverSteersWorkingOnlyForUrgentMessagesAndSkipsBlocked(t *testing.T) {
	d, st, sink, _ := newDeliverFixture(t)
	ctx := context.Background()
	var state deliveryState

	// Ordinary peer message waits while alice is working.
	if _, err := st.SetAgentActivity(ctx, "demo", "alice", "", model.ActivityWorking); err != nil {
		t.Fatal(err)
	}
	sendMsg(t, st, "bob", "status update")
	d.deliver(ctx, alice(t, st), &state)
	if got := sink.sent(); len(got) != 0 || unread(t, st) != 1 {
		t.Fatalf("peer message should wait for working agent to finish: sent %q, unread %d", got, unread(t, st))
	}

	// Blocked agent never receives messages, even from leader.
	if _, err := st.SetAgentActivity(ctx, "demo", "alice", "", model.ActivityBlocked); err != nil {
		t.Fatal(err)
	}
	sendMsg(t, st, "leader", "urgent pivot")
	d.deliver(ctx, alice(t, st), &state)
	if got := sink.sent(); len(got) != 0 || unread(t, st) != 2 {
		t.Fatalf("blocked agent must not receive deliveries: sent %q, unread %d", got, unread(t, st))
	}

	// Working agent receives urgent messages (leader/operator/shutdown/system) via steer.
	if _, err := st.SetAgentActivity(ctx, "demo", "alice", "", model.ActivityWorking); err != nil {
		t.Fatal(err)
	}
	d.deliver(ctx, alice(t, st), &state)
	if got := sink.sent(); len(got) != 1 || !strings.Contains(got[0], "status update") || !strings.Contains(got[0], "urgent pivot") || unread(t, st) != 0 {
		t.Fatalf("urgent message should steer working agent with FIFO batch: sent %q, unread %d", got, unread(t, st))
	}

	// Shutdown requests from any sender also steer a working agent immediately.
	sendMsgType(t, st, "bob", "shutdown_request", "wrap up")
	d.deliver(ctx, alice(t, st), &state)
	if got := sink.sent(); len(got) != 2 || !strings.Contains(got[1], "wrap up") {
		t.Fatalf("shutdown_request should steer working agent: %q", got)
	}

	// Operator messages also steer a working agent immediately.
	sendMsg(t, st, store.OperatorInbox, "stop deployment")
	d.deliver(ctx, alice(t, st), &state)
	if got := sink.sent(); len(got) != 3 || !strings.Contains(got[2], "stop deployment") {
		t.Fatalf("operator message should steer working agent: %q", got)
	}
	if got := d.metrics(); got.TurnSteers != 3 || got.TurnStarts != 0 || got.MaxBatchSize != 2 {
		t.Fatalf("steering metrics: %+v", got)
	}
}

func TestDeliverBacksOffAndKeepsOrderWhenSendFails(t *testing.T) {
	d, st, sink, now := newDeliverFixture(t)
	ctx := context.Background()
	sendMsg(t, st, "leader", "first")
	sendMsg(t, st, "bob", "second")
	sendFn := d.Send
	d.Send = func(context.Context, model.Agent, string) (appserver.DeliveryMode, error) {
		return "", errors.New("app-server went away")
	}
	var state deliveryState

	if retry := d.deliver(ctx, alice(t, st), &state); retry != d.RetryBackoff {
		t.Fatalf("retry after failed delivery: %s, want %s", retry, d.RetryBackoff)
	}
	if n := unread(t, st); n != 2 {
		t.Fatalf("failed delivery must leave messages in the inbox, %d left", n)
	}
	sendMsg(t, st, "leader", "third")

	// Before RetryBackoff expires, do not hammer the failing agent.
	*now = now.Add(2 * time.Second)
	d.Send = sendFn
	if retry := d.deliver(ctx, alice(t, st), &state); retry != d.RetryBackoff-2*time.Second || len(sink.sent()) != 0 {
		t.Fatalf("expected remaining backoff %s, got %s (sent %q)", d.RetryBackoff-2*time.Second, retry, sink.sent())
	}

	*now = now.Add(d.RetryBackoff - 2*time.Second)
	d.deliver(ctx, alice(t, st), &state)
	got := sink.sent()
	if len(got) != 1 || unread(t, st) != 0 {
		t.Fatalf("want one delivery emptying the inbox, got %q", got)
	}
	first, second, third := strings.Index(got[0], "first"), strings.Index(got[0], "second"), strings.Index(got[0], "third")
	if first < 0 || first > second || second > third {
		t.Fatalf("messages out of order: %q", got[0])
	}
	if got := d.metrics(); got.Batches != 1 || got.Messages != 3 || got.Retries != 1 || got.Failures != 1 ||
		got.TurnStarts != 1 || got.TurnSteers != 0 || got.MaxBatchSize != 3 || got.LatencySamples != 3 ||
		got.LatencyMaxMs < 1000 || got.LatencyTotalMs < 3*got.LatencyMaxMs/2 {
		t.Fatalf("retry and delivery metrics: %+v", got)
	}
}
