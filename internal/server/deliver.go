package server

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/benlocal/team-worker/internal/appserver"
	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/store"
)

// Deliverer runs one goroutine per running app-server agent on this machine.
// Each delivers unread inbox messages to the agent's Codex app-server thread:
// idle agents receive messages after a short CoalesceWindow burst debounce,
// while working agents receive urgent messages (shutdown requests, leader,
// operator, or system alerts) immediately via turn/steer and wait for turn
// completion before delivering ordinary peer messages. Blocked agents wait
// until they leave the blocked state.
type Deliverer struct {
	Store *store.Store
	Hub   *Hub
	Log   *slog.Logger
	// Send and Alive reach the agent's app-server; tests replace them.
	Send  func(ctx context.Context, a model.Agent, text string) (appserver.DeliveryMode, error)
	Alive func(a model.Agent) bool
	Now   func() time.Time
	// CoalesceWindow batches messages arriving in a short burst into one
	// delivery. RetryBackoff separates retries after a failed Send call.
	CoalesceWindow time.Duration
	RetryBackoff   time.Duration

	mu      sync.Mutex
	workers map[string]context.CancelFunc
	wg      sync.WaitGroup
	statsMu sync.Mutex
	stats   deliveryMetrics
}

type deliveryMetrics struct {
	Batches        uint64  `json:"batches"`
	Messages       uint64  `json:"messages"`
	AvgBatchSize   float64 `json:"avgBatchSize"`
	MaxBatchSize   int     `json:"maxBatchSize"`
	Retries        uint64  `json:"retries"`
	Failures       uint64  `json:"failures"`
	TurnStarts     uint64  `json:"turnStarts"`
	TurnSteers     uint64  `json:"turnSteers"`
	SteerShare     float64 `json:"steerShare"`
	LatencySamples uint64  `json:"latencySamples"`
	LatencyAvgMs   float64 `json:"latencyAvgMs"`
	LatencyTotalMs float64 `json:"latencyTotalMs"`
	LatencyMaxMs   float64 `json:"latencyMaxMs"`
}

func (d *Deliverer) metrics() deliveryMetrics {
	d.statsMu.Lock()
	defer d.statsMu.Unlock()
	out := d.stats
	if out.Batches > 0 {
		out.AvgBatchSize = float64(out.Messages) / float64(out.Batches)
	}
	if total := out.TurnStarts + out.TurnSteers; total > 0 {
		out.SteerShare = float64(out.TurnSteers) / float64(total)
	}
	if out.LatencySamples > 0 {
		out.LatencyAvgMs = out.LatencyTotalMs / float64(out.LatencySamples)
	}
	return out
}

func (d *Deliverer) recordDelivery(msgs []model.Message, mode appserver.DeliveryMode, retry bool, err error) {
	now := d.Now()
	d.statsMu.Lock()
	defer d.statsMu.Unlock()
	if retry {
		d.stats.Retries++
	}
	if err != nil {
		d.stats.Failures++
		return
	}
	d.stats.Batches++
	d.stats.Messages += uint64(len(msgs))
	d.stats.MaxBatchSize = max(d.stats.MaxBatchSize, len(msgs))
	switch mode {
	case appserver.DeliveryStart:
		d.stats.TurnStarts++
	case appserver.DeliverySteer:
		d.stats.TurnSteers++
	}
	for _, msg := range msgs {
		sent, err := time.Parse(time.RFC3339Nano, msg.Timestamp)
		if err == nil && !now.Before(sent) {
			ms := float64(now.Sub(sent)) / float64(time.Millisecond)
			d.stats.LatencySamples++
			d.stats.LatencyTotalMs += ms
			d.stats.LatencyMaxMs = max(d.stats.LatencyMaxMs, ms)
		}
	}
}

type deliveryState struct {
	batchSince time.Time
	retryAfter time.Time
}

func NewDeliverer(st *store.Store, hub *Hub, mgr *appserver.Manager, log *slog.Logger) *Deliverer {
	return &Deliverer{
		Store: st,
		Hub:   hub,
		Log:   log,
		Send: func(ctx context.Context, a model.Agent, text string) (appserver.DeliveryMode, error) {
			if mgr == nil {
				return "", fmt.Errorf("app-server manager is not configured")
			}
			return mgr.SendMessageWithMode(ctx, a.Team+"/"+a.Name, a.RunID, text)
		},
		Alive: func(a model.Agent) bool {
			return mgr != nil && mgr.Alive(a.Team+"/"+a.Name, a.RunID)
		},
		Now:            time.Now,
		CoalesceWindow: 500 * time.Millisecond,
		RetryBackoff:   5 * time.Second,
		workers:        map[string]context.CancelFunc{},
	}
}

// DeliverInterval is how often the daemon looks for agents that started or
// stopped when no Hub is attached.
const DeliverInterval = 2 * time.Second

// DeliverFallbackInterval is the safety poll interval when Hub wakeups are active.
const DeliverFallbackInterval = 30 * time.Second

// Run keeps one goroutine per agent run until ctx ends, then waits for them.
func (d *Deliverer) Run(ctx context.Context) {
	defer d.wg.Wait()
	if d.Hub != nil {
		ticker := time.NewTicker(DeliverFallbackInterval)
		defer ticker.Stop()
		for {
			changed, _ := d.Hub.Changed()
			d.Sync(ctx)
			select {
			case <-ctx.Done():
				return
			case <-changed:
			case <-ticker.C:
			}
		}
	}
	ticker := time.NewTicker(DeliverInterval)
	defer ticker.Stop()
	for {
		d.Sync(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Sync starts a goroutine for each new agent run and stops those of runs
// that ended.
func (d *Deliverer) Sync(ctx context.Context) {
	agents, err := d.Store.RunningAgents(ctx)
	if err != nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	want := map[string]model.Agent{}
	for _, a := range agents {
		if a.Nudge && a.Backend == model.BackendAppServer {
			want[a.Team+"/"+a.Name+"/"+a.RunID] = a
		}
	}
	for key, cancel := range d.workers {
		if _, ok := want[key]; !ok {
			cancel()
			delete(d.workers, key)
		}
	}
	for key, a := range want {
		if _, ok := d.workers[key]; ok {
			continue
		}
		wctx, cancel := context.WithCancel(ctx)
		d.workers[key] = cancel
		d.wg.Go(func() { d.watch(wctx, a) })
	}
}

// watch delivers one agent run's messages whenever the store changes, and
// again when a coalesce window or retry backoff expires.
func (d *Deliverer) watch(ctx context.Context, a model.Agent) {
	var st deliveryState
	for {
		// Taken before reading the inbox, so a message sent meanwhile wakes us.
		var changed <-chan struct{}
		if d.Hub != nil {
			changed, _ = d.Hub.Changed()
		}
		retry := d.deliver(ctx, a, &st)
		if d.Hub == nil && retry == 0 {
			retry = DeliverInterval
		}
		var timer *time.Timer
		var due <-chan time.Time
		if retry > 0 {
			timer = time.NewTimer(retry)
			due = timer.C
		}
		select {
		case <-ctx.Done():
		case <-changed:
		case <-due:
		}
		if timer != nil {
			timer.Stop()
		}
		if ctx.Err() != nil {
			return
		}
	}
}

// hasUrgentMessage reports whether waiting contains any message that should
// interrupt a working agent via turn/steer rather than waiting for turn end.
func (d *Deliverer) hasUrgentMessage(ctx context.Context, a model.Agent, waiting []model.Message) bool {
	for _, m := range waiting {
		if m.Type == "shutdown_request" || m.From == store.OperatorInbox || m.From == "team-worker" {
			return true
		}
	}
	leader, err := d.Store.Leader(ctx, a.Team)
	if err != nil || leader.Name == "" || leader.Name == a.Name {
		return false
	}
	for _, m := range waiting {
		if m.From == leader.Name {
			return true
		}
	}
	return false
}

// deliver sends a's due messages and returns when to look again for messages
// held back by coalescing, retry backoff, or offline state; 0 means on the
// next change only.
func (d *Deliverer) deliver(ctx context.Context, run model.Agent, st *deliveryState) time.Duration {
	a, err := d.Store.GetAgent(ctx, run.Team, run.Name)
	if err != nil || a.RunID != run.RunID {
		return 0
	}
	if a.Activity == model.ActivityBlocked {
		st.batchSince = time.Time{}
		return 0
	}
	waiting, err := d.Store.Peek(ctx, a.Team, a.Name, "")
	if err != nil || len(waiting) == 0 {
		st.batchSince = time.Time{}
		return 0
	}
	if a.Activity == model.ActivityWorking && !d.hasUrgentMessage(ctx, a, waiting) {
		st.batchSince = time.Time{}
		return 0
	}
	now := d.Now()
	if !st.retryAfter.IsZero() {
		if left := st.retryAfter.Sub(now); left > 0 {
			return left
		}
	}
	if d.CoalesceWindow > 0 {
		if st.batchSince.IsZero() {
			st.batchSince = now
			return d.CoalesceWindow
		}
		if left := d.CoalesceWindow - now.Sub(st.batchSince); left > 0 {
			return left
		}
	}
	if !d.Alive(a) {
		return time.Second
	}
	var retry time.Duration
	err = d.Store.ReceiveWith(ctx, a.Team, a.Name, "", 50, func(msgs []model.Message) error {
		mode, err := d.Send(ctx, a, model.FormatMessages(a.Team, msgs))
		d.recordDelivery(msgs, mode, !st.retryAfter.IsZero(), err)
		if err != nil {
			backoff := d.RetryBackoff
			if backoff <= 0 {
				backoff = time.Second
			}
			st.retryAfter = d.Now().Add(backoff)
			st.batchSince = time.Time{}
			retry = backoff
			return fmt.Errorf("deliver %d message(s): %w", len(msgs), err)
		}
		st.batchSince = time.Time{}
		st.retryAfter = time.Time{}
		d.Log.Info("delivered messages", "team", a.Team, "agent", a.Name, "messages", len(msgs))
		return nil
	})
	if err != nil {
		d.Log.Warn("message delivery failed", "team", a.Team, "agent", a.Name, "err", err)
	}
	return retry
}
