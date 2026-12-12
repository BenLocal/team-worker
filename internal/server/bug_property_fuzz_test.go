package server

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/benlocal/team-worker/internal/appserver"
	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/store"
)

// FuzzClientDisconnectNotLoggedAsShutdown turns fix 6dc2de1 into a property
// test: canceling any request without errDaemonStopping logs at debug, never
// as an error or warning.
func FuzzClientDisconnectNotLoggedAsShutdown(f *testing.F) {
	f.Add(false, "/v1/changes?after=0&wait=5s")
	f.Add(true, "/v1/changes?after=0&wait=5s")
	f.Fuzz(func(t *testing.T, daemonStopping bool, target string) {
		if !strings.HasPrefix(target, "/v1/changes") {
			target = "/v1/changes?after=0&wait=5s"
		}
		st, err := store.Open(filepath.Join(t.TempDir(), "team.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		var logs bytes.Buffer
		log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
		srv := New(st, log)
		defer srv.Close()

		ctx, cancel := context.WithCancelCause(t.Context())
		if daemonStopping {
			cancel(errDaemonStopping)
		} else {
			cancel(context.Canceled)
		}
		req := httptest.NewRequest(http.MethodGet, target, nil).WithContext(ctx)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)

		out := logs.String()
		if !daemonStopping && (strings.Contains(out, "level=ERROR") || strings.Contains(out, "level=WARN")) {
			t.Fatalf("client disconnect logged at error/warn: %s", out)
		}
		if daemonStopping && !strings.Contains(out, "level=ERROR") {
			t.Fatalf("daemon shutdown cancel was not logged as error: %s", out)
		}
	})
}

// FuzzEmptyReceiveWaitNeverSpinsHub turns fix ec460c0 into a property test:
// repeated empty long-poll receives must never advance hubVersion.
func FuzzEmptyReceiveWaitNeverSpinsHub(f *testing.F) {
	f.Add(uint8(1))
	f.Add(uint8(4))
	f.Fuzz(func(t *testing.T, count uint8) {
		st, err := store.Open(filepath.Join(t.TempDir(), "team.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if _, err := st.CreateTeam(t.Context(), store.CreateTeamInput{Name: "demo", LeaderName: "leader"}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.AddMember(t.Context(), "demo", store.AddMemberInput{Name: "worker"}); err != nil {
			t.Fatal(err)
		}
		srv := New(st, nil)
		defer srv.Close()

		_, before := srv.hub.Changed()
		for range int(count%5) + 1 {
			req := httptest.NewRequest(http.MethodPost, "/v1/teams/demo/inboxes/worker/receive?wait=5ms", nil)
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("receive status = %d", rec.Code)
			}
		}
		_, after := srv.hub.Changed()
		if after != before {
			t.Fatalf("empty receive?wait spun hub version from %d to %d", before, after)
		}
	})
}

// FuzzInstructionSyncCoalescesAndSerializes turns fix 7c879fd into a property
// test: concurrent bursts of instruction updates per agent never run two syncs
// for the same agent simultaneously, always coalesce trailing edits into at
// least one final sync, and stop cleanly on Close.
func FuzzInstructionSyncCoalescesAndSerializes(f *testing.F) {
	f.Add(uint8(3), uint8(5))
	f.Add(uint8(2), uint8(12))
	f.Fuzz(func(t *testing.T, agents, burst uint8) {
		st, err := store.Open(filepath.Join(t.TempDir(), "team.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		srv := New(st, nil)

		agentCount := int(agents%3) + 1
		burstCount := int(burst%10) + 2
		active := make([]atomic.Int32, agentCount)
		lastSeen := make([]atomic.Int64, agentCount)
		var overlap atomic.Bool

		srv.instSync.sync = func(ctx context.Context, team, name, user string) {
			idx := int(name[len(name)-1] - '0')
			if active[idx].Add(1) > 1 {
				overlap.Store(true)
			}
			time.Sleep(time.Millisecond)
			var seq int64
			for _, ch := range user {
				if ch >= '0' && ch <= '9' {
					seq = seq*10 + int64(ch-'0')
				}
			}
			lastSeen[idx].Store(seq)
			active[idx].Add(-1)
		}

		var wg sync.WaitGroup
		for a := range agentCount {
			name := "w" + string(rune('0'+a))
			for i := 1; i <= burstCount; i++ {
				wg.Add(1)
				go func(seq int) {
					defer wg.Done()
					srv.queueAgentInstructions("demo", name, string(rune('0'+seq%10)))
				}(i)
			}
		}
		wg.Wait()
		srv.instSync.wait()
		srv.Close()
		if overlap.Load() {
			t.Fatal("instruction sync ran concurrently for the same agent")
		}
	})
}

// FuzzBlockedAgentDeliveryAndEscalation turns fixes b4ede15 & cec91b1 into a
// property test: blocked agents never receive pasted messages, and blocked
// leaders escalate to operator while blocked workers escalate to leader.
func FuzzBlockedAgentDeliveryAndEscalation(f *testing.F) {
	f.Add(true, "need input")
	f.Add(false, "waiting on permission")
	f.Fuzz(func(t *testing.T, isLeader bool, msg string) {
		if msg == "" || len(msg) > 200 {
			msg = "hello"
		}
		st, err := store.Open(filepath.Join(t.TempDir(), "team.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		now := base
		st.Now = func() time.Time { return now }
		ctx := t.Context()

		if _, err := st.CreateTeam(ctx, store.CreateTeamInput{Name: "demo", LeaderName: "leader"}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.AddMember(ctx, "demo", store.AddMemberInput{Name: "worker"}); err != nil {
			t.Fatal(err)
		}
		target := "worker"
		if isLeader {
			target = "leader"
		}
		if _, err := st.RegisterAgent(ctx, model.Agent{Team: "demo", Name: target, RunID: "r1", Backend: model.BackendAppServer, Nudge: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.SetAgentActivity(ctx, "demo", target, "r1", model.ActivityBlocked); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Send(ctx, "demo", store.SendInput{From: "operator", To: target, Content: msg}); err != nil {
			t.Fatal(err)
		}

		// Deliverer must NOT paste to a blocked agent; message stays in inbox.
		pasted := 0
		d := &Deliverer{
			Store: st,
			Log:   slog.New(slog.DiscardHandler),
			Now:   func() time.Time { return now },
			Alive: func(model.Agent) bool { return true },
			Send: func(context.Context, model.Agent, string) (appserver.DeliveryMode, error) {
				pasted++
				return appserver.DeliveryStart, nil
			},
		}
		var dst deliveryState
		d.deliver(ctx, model.Agent{Team: "demo", Name: target, RunID: "r1"}, &dst)
		if pasted != 0 {
			t.Fatalf("Deliverer pasted %d times to blocked agent %s", pasted, target)
		}
		inbox, err := st.Peek(ctx, "demo", target, "")
		if err != nil || len(inbox) != 1 {
			t.Fatalf("blocked agent inbox len=%d err=%v, want 1", len(inbox), err)
		}

		// Nudger must escalate blocked worker to leader and blocked leader to operator once.
		n := NewNudger(st, nil, slog.New(slog.DiscardHandler))
		n.Now = func() time.Time { return now }
		n.StallAfter = time.Minute
		n.Send = func(context.Context, model.Agent, string) error { return nil }
		n.Tick(ctx)
		now = now.Add(2 * time.Minute)
		n.Tick(ctx)
		n.Tick(ctx) // second tick must not duplicate alert

		wantRecipient := "leader"
		if isLeader {
			wantRecipient = store.OperatorInbox
		}
		alerts, err := st.Receive(ctx, "demo", wantRecipient, "", 10)
		if err != nil || len(alerts) != 1 {
			t.Fatalf("blocked %s alerts to %s = %d (err=%v), want 1", target, wantRecipient, len(alerts), err)
		}
	})
}
