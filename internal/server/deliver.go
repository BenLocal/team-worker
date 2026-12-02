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
// Each takes the agent's new messages as soon as they reach its inbox and
// delivers them to the agent's Codex app-server thread. An agent currently
// working or blocked waits until its turn finishes (which updates activity to
// waiting and wakes this watcher).
type Deliverer struct {
	Store *store.Store
	Hub   *Hub
	Log   *slog.Logger
	// Send and Alive reach the agent's app-server; tests replace them.
	Send  func(ctx context.Context, a model.Agent, text string) error
	Alive func(a model.Agent) bool
	Now   func() time.Time
	// Throttle separates deliveries of one sender's messages. StartupGrace
	// keeps deliveries away from an agent still running its initial prompt.
	Throttle     time.Duration
	StartupGrace time.Duration

	mu      sync.Mutex
	workers map[string]context.CancelFunc
	wg      sync.WaitGroup
}

func NewDeliverer(st *store.Store, hub *Hub, mgr *appserver.Manager, log *slog.Logger) *Deliverer {
	return &Deliverer{
		Store: st,
		Hub:   hub,
		Log:   log,
		Send: func(ctx context.Context, a model.Agent, text string) error {
			if mgr == nil {
				return fmt.Errorf("app-server manager is not configured")
			}
			return mgr.SendMessage(ctx, a.Team+"/"+a.Name, a.RunID, text)
		},
		Alive: func(a model.Agent) bool {
			return mgr != nil && mgr.Alive(a.Team+"/"+a.Name, a.RunID)
		},
		Now:          time.Now,
		Throttle:     30 * time.Second,
		StartupGrace: 15 * time.Second,
		workers:      map[string]context.CancelFunc{},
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
// again when messages held back by the throttle or the startup grace are due.
func (d *Deliverer) watch(ctx context.Context, a model.Agent) {
	last := map[string]time.Time{}
	for {
		// Taken before reading the inbox, so a message sent meanwhile wakes us.
		var changed <-chan struct{}
		if d.Hub != nil {
			changed, _ = d.Hub.Changed()
		}
		retry := d.deliver(ctx, a, last)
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

// deliver sends a's due messages and returns when to look again for messages
// it held back; 0 means on the next change only.
func (d *Deliverer) deliver(ctx context.Context, run model.Agent, last map[string]time.Time) time.Duration {
	a, err := d.Store.GetAgent(ctx, run.Team, run.Name)
	if err != nil || a.RunID != run.RunID {
		return 0
	}
	if a.Activity == model.ActivityWorking || a.Activity == model.ActivityBlocked {
		return 0
	}
	now := d.Now()
	if started, err := time.Parse(time.RFC3339Nano, a.StartedAt); err == nil {
		if wait := d.StartupGrace - now.Sub(started); wait > 0 {
			return wait
		}
	}
	waiting, err := d.Store.Peek(ctx, a.Team, a.Name, "")
	if err != nil || len(waiting) == 0 {
		return 0
	}
	var next time.Duration
	due := false
	for _, m := range waiting {
		if left := d.Throttle - now.Sub(last[m.From]); left <= 0 {
			due = true
		} else if next == 0 || left < next {
			next = left
		}
	}
	if !due {
		return next
	}
	if !d.Alive(a) {
		return time.Second
	}
	var retry time.Duration
	err = d.Store.ReceiveWith(ctx, a.Team, a.Name, "", 50, func(msgs []model.Message) error {
		for _, m := range msgs {
			last[m.From] = now
		}
		if err := d.Send(ctx, a, model.FormatMessages(a.Team, msgs)); err != nil {
			retry = d.Throttle
			return fmt.Errorf("deliver %d message(s): %w", len(msgs), err)
		}
		d.Log.Info("delivered messages", "team", a.Team, "agent", a.Name, "messages", len(msgs))
		return nil
	})
	if err != nil {
		d.Log.Warn("message delivery failed", "team", a.Team, "agent", a.Name, "err", err)
	}
	return retry
}
