package store

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/benlocal/team-worker/internal/model"
)

func TestScheduleRecoversLeaseAndCommitsLocalOccurrencesOnce(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "schedule.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	newTeam(t, s, "alice")
	now := time.Date(2025, 11, 1, 10, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	item, err := s.CreateSchedule(ctx, "demo", model.ScheduleSpec{
		Name: "check", Cron: "5 18 * * *", Timezone: "Asia/Shanghai",
		Action: model.ScheduleAction{Task: &model.ScheduleTask{Subject: "Inspect sample", Owner: "alice"}},
	})
	if err != nil || !item.NextRunAt.Equal(now.Add(5*time.Minute)) {
		t.Fatalf("next occurrence: %+v %v", item, err)
	}
	now = item.NextRunAt
	// Only one concurrent caller can lease the same slot.
	results := make(chan ScheduleClaim, 4)
	var wg sync.WaitGroup
	for range cap(results) {
		wg.Go(func() {
			claim, err := s.ClaimSchedule(ctx)
			if err != nil {
				t.Error(err)
			}
			results <- claim
		})
	}
	wg.Wait()
	close(results)
	var first ScheduleClaim
	for claim := range results {
		if claim.Schedule.Name != "" {
			if first.Schedule.Name != "" {
				t.Fatalf("same occurrence leased twice: %+v", claim.Schedule)
			}
			first = claim
		}
	}
	if first.Schedule.Attempts != 1 {
		t.Fatalf("first claim: %+v", first.Schedule)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	s.Now = func() time.Time { return now }
	if claim, err := s.ClaimSchedule(ctx); err != nil || claim.Schedule.Name != "" {
		t.Fatalf("active lease after restart: %+v, %v", claim.Schedule, err)
	}

	now = now.Add(ScheduleLease)
	second, err := s.ClaimSchedule(ctx)
	if err != nil || second.Schedule.Attempts != 2 || !second.Schedule.NextRunAt.Equal(first.Schedule.NextRunAt) {
		t.Fatalf("expired lease recovery: %+v, %v", second.Schedule, err)
	}
	if err := s.CompleteSchedule(ctx, first, "", nil); !errors.Is(err, errScheduleChanged) {
		t.Fatalf("expired worker committed: %v", err)
	}
	if err := s.CompleteSchedule(ctx, second, "", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteSchedule(ctx, second, "", nil); !errors.Is(err, errScheduleChanged) {
		t.Fatalf("same worker committed twice: %v", err)
	}
	tasks, err := s.ListTasks(ctx, "demo", TaskFilter{})
	if err != nil || len(tasks) != 1 || tasks[0].Subject != "Inspect sample" || tasks[0].Metadata["schedule"] != "check" {
		t.Fatalf("scheduled tasks: %+v, %v", tasks, err)
	}
	item, err = s.GetSchedule(ctx, "demo", "check")
	if err != nil || !item.NextRunAt.Equal(first.Schedule.NextRunAt.Add(24*time.Hour)) || item.LastRunAt == nil || item.Attempts != 0 {
		t.Fatalf("recorded outcome: %+v, %v", item, err)
	}
}

func TestScheduleRetryLimitAndTimeZone(t *testing.T) {
	s := newTestStore(t)
	newTeam(t, s)
	ctx := t.Context()
	now := time.Date(2025, 3, 8, 14, 1, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	spec := model.ScheduleSpec{
		Name: "daily", Cron: "0 9 * * *", Timezone: "America/New_York",
		Action: model.ScheduleAction{Message: &model.ScheduleMessage{To: "leader", Content: "Daily check"}},
	}
	item, err := s.CreateSchedule(ctx, "demo", spec)
	want := time.Date(2025, 3, 9, 13, 0, 0, 0, time.UTC)
	if err != nil || !item.NextRunAt.Equal(want) {
		t.Fatalf("next UTC occurrence across DST: %+v, %v", item, err)
	}
	now = want
	for attempt := 1; attempt <= scheduleMaxAttempts; attempt++ {
		claim, err := s.ClaimSchedule(ctx)
		if err != nil || claim.Schedule.Attempts != attempt {
			t.Fatalf("attempt %d: %+v, %v", attempt, claim.Schedule, err)
		}
		if err := s.CompleteSchedule(ctx, claim, "", errors.New("temporary action failure")); err != nil {
			t.Fatal(err)
		}
		item, err = s.GetSchedule(ctx, "demo", spec.Name)
		if err != nil || item.LastError != "temporary action failure" {
			t.Fatalf("recorded failure: %+v, %v", item, err)
		}
		if attempt < scheduleMaxAttempts {
			if idle, err := s.ClaimSchedule(ctx); err != nil || idle.Schedule.Name != "" {
				t.Fatalf("retried before backoff: %+v, %v", idle.Schedule, err)
			}
			if item.RetryAt == nil || !item.NextRunAt.Equal(want) {
				t.Fatalf("retry changed original occurrence: %+v", item)
			}
			now = *item.RetryAt
		}
	}
	if !item.NextRunAt.Equal(want.Add(24*time.Hour)) || item.Attempts != 0 || item.RetryAt != nil {
		t.Fatalf("after exhausting retries: %+v", item)
	}
	now = item.NextRunAt
	claim, err := s.ClaimSchedule(ctx)
	if err != nil || claim.Schedule.Name != spec.Name {
		t.Fatalf("next occurrence: %+v, %v", claim.Schedule, err)
	}
	if err := s.CompleteSchedule(ctx, claim, "", nil); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.Peek(ctx, "demo", "leader", "")
	if err != nil || len(msgs) != 1 || msgs[0].Content != "Daily check" {
		t.Fatalf("inbox: %+v, %v", msgs, err)
	}
}
