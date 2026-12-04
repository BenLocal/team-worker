package store

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/benlocal/team-worker/internal/model"
)

func FuzzInboxDeliveryOrder(f *testing.F) {
	f.Add([]byte{0, 0, 2, 1, 3})
	f.Add([]byte{2, 3, 0, 0, 0, 8, 5})
	f.Fuzz(func(t *testing.T, actions []byte) {
		s := newTestStore(t)
		newTeam(t, s, "worker")
		ctx := t.Context()
		deliveryErr := errors.New("delivery failed")
		var pending []string
		sent, changes := 0, 0
		s.OnChange = func() { changes++ }
		enqueue := func() {
			t.Helper()
			sent++
			body := fmt.Sprintf("message-%d", sent)
			if _, err := s.Send(ctx, "demo", SendInput{From: "leader", To: "worker", Content: body}); err != nil {
				t.Fatal(err)
			}
			pending = append(pending, body)
		}
		assertContents := func(msgs []model.Message, want []string) {
			t.Helper()
			got := make([]string, 0, len(msgs))
			for _, m := range msgs {
				got = append(got, m.Content)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("inbox contents = %v, want %v", got, want)
			}
		}

		for _, action := range actions[:min(len(actions), 20)] {
			limit := int(action/4)%4 + 1
			n := min(len(pending), limit)
			switch action % 4 {
			case 0:
				enqueue()
			case 1:
				msgs, err := s.Receive(ctx, "demo", "worker", "", limit)
				if err != nil {
					t.Fatal(err)
				}
				assertContents(msgs, pending[:n])
				pending = pending[n:]
			case 2, 3:
				claimCtx, cancel := context.WithCancel(ctx)
				before := changes
				err := s.ReceiveWith(claimCtx, "demo", "worker", "", limit, func(msgs []model.Message) error {
					assertContents(msgs, pending[:n])
					enqueue()
					cancel()
					return deliveryErr
				})
				cancel()
				if n == 0 {
					if err != nil || changes != before {
						t.Fatalf("empty delivery emitted a store change or error: %v", err)
					}
				} else if !errors.Is(err, deliveryErr) {
					t.Fatalf("failed delivery returned %v, want %v", err, deliveryErr)
				}
			}
			peek, err := s.Peek(ctx, "demo", "worker", "")
			if err != nil {
				t.Fatal(err)
			}
			assertContents(peek, pending)
		}
		msgs, err := s.Receive(ctx, "demo", "worker", "", len(pending)+1)
		if err != nil {
			t.Fatal(err)
		}
		assertContents(msgs, pending)
		before := changes
		msgs, err = s.Receive(ctx, "demo", "worker", "", 1)
		if err != nil || len(msgs) != 0 || changes != before {
			t.Fatalf("empty receive: %v, %v, changes=%d (was %d)", msgs, err, changes, before)
		}
	})
}

func FuzzTaskBlockerResolution(f *testing.F) {
	f.Add(uint8(0), uint64(1), uint8(0))
	f.Add(uint8(3), uint64(42), uint8(5))
	f.Fuzz(func(t *testing.T, count uint8, seed uint64, removeMask uint8) {
		s := newTestStore(t)
		newTeam(t, s, "worker")
		ctx := t.Context()
		create := func(in CreateTaskInput) model.Task {
			t.Helper()
			task, err := s.CreateTask(ctx, "demo", in)
			if err != nil {
				t.Fatal(err)
			}
			return task
		}
		update := func(id string, in UpdateTaskInput) {
			t.Helper()
			if _, err := s.UpdateTask(ctx, "demo", id, in); err != nil {
				t.Fatal(err)
			}
		}
		completed := UpdateTaskInput{Status: ptr(model.StatusCompleted)}
		finished := create(CreateTaskInput{Subject: "Already done"})
		update(finished.ID, completed)
		blockers := make([]string, int(count%6)+1)
		for i := range blockers {
			blockers[i] = create(CreateTaskInput{Subject: fmt.Sprintf("Blocker %d", i)}).ID
		}
		target := create(CreateTaskInput{Subject: "Dependent", Owner: "worker", BlockedBy: append(slices.Clone(blockers), finished.ID)})
		if target.Status != model.StatusBlocked || !slices.Equal(target.BlockedBy, blockers) {
			t.Fatalf("unexpected initial blockers: %s, %v", target.Status, target.BlockedBy)
		}
		missing := []string{"missing"}
		if _, err := s.CreateTask(ctx, "demo", CreateTaskInput{Subject: "Unknown blocker", BlockedBy: missing}); KindOf(err) != KindInvalid {
			t.Fatalf("create with unknown blocker returned %v", err)
		}
		if _, err := s.UpdateTask(ctx, "demo", target.ID, UpdateTaskInput{AddBlockedBy: missing}); KindOf(err) != KindInvalid {
			t.Fatalf("update with unknown blocker returned %v", err)
		}

		order := slices.Clone(blockers)
		rng := rand.New(rand.NewPCG(seed, 0))
		rng.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
		for i, id := range order {
			if removeMask&(1<<i) == 0 {
				update(id, completed)
			} else {
				update(target.ID, UpdateTaskInput{RemoveBlockedBy: []string{id}, Caller: "leader"})
			}
			blockers = slices.DeleteFunc(blockers, func(b string) bool { return b == id })
			wantStatus := model.StatusBlocked
			if len(blockers) == 0 {
				wantStatus = model.StatusPending
			}
			got, err := s.GetTask(ctx, "demo", target.ID)
			if err != nil || got.Status != wantStatus || !slices.Equal(got.BlockedBy, blockers) {
				t.Fatalf("after releasing blocker: status=%s blockers=%v err=%v, want %s %v", got.Status, got.BlockedBy, err, wantStatus, blockers)
			}
			messages, err := s.Receive(ctx, "demo", "worker", "", 10)
			if err != nil {
				t.Fatal(err)
			}
			if len(blockers) > 0 && len(messages) != 0 {
				t.Fatal("owner notified before the last blocker was released")
			}
			if len(blockers) == 0 && (len(messages) != 1 || messages[0].From != "team-worker" || !strings.Contains(messages[0].Content, target.ID)) {
				t.Fatalf("missing or repeated unblocked notice: %+v", messages)
			}
		}
	})
}
