package store

import (
	"strconv"
	"sync"
	"testing"

	"github.com/benlocal/team-worker/internal/model"
)

func TestConcurrentInboxClaimsDoNotOverlap(t *testing.T) {
	s := newTestStore(t)
	newTeam(t, s, "worker")
	ctx := t.Context()
	const total = 40
	for i := range total {
		if _, err := s.Send(ctx, "demo", SendInput{From: "leader", To: "worker", Content: strconv.Itoa(i)}); err != nil {
			t.Fatal(err)
		}
	}
	var results [6][][]model.Message
	var workers sync.WaitGroup
	for worker := range results {
		workers.Go(func() {
			for range total + 1 {
				var batch []model.Message
				var err error
				if worker%2 == 0 {
					batch, err = s.Receive(ctx, "demo", "worker", "", 3)
				} else {
					err = s.ReceiveWith(ctx, "demo", "worker", "", 3, func(msgs []model.Message) error {
						batch = msgs
						return nil
					})
				}
				if err != nil {
					t.Error(err)
					return
				}
				if len(batch) == 0 {
					return
				}
				results[worker] = append(results[worker], batch)
			}
			t.Errorf("worker %d did not drain the inbox", worker)
		})
	}
	workers.Wait()
	seen := make(map[int]bool)
	for _, batches := range results {
		for _, batch := range batches {
			last := -1
			for _, m := range batch {
				id, err := strconv.Atoi(m.Content)
				if err != nil || id < 0 || id >= total || id <= last || seen[id] {
					t.Fatalf("invalid, duplicate or out-of-order message %q after %d", m.Content, last)
				}
				seen[id] = true
				last = id
			}
		}
	}
	if len(seen) != total {
		t.Fatalf("received %d distinct messages, want %d", len(seen), total)
	}
}
