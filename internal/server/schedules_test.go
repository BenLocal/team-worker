package server

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/benlocal/team-worker/internal/config"
	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/profile"
	"github.com/benlocal/team-worker/internal/store"
)

func TestScheduleWorkerRunsProfileAndMemberReflection(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	srv := New(st, nil)
	srv.SetRunner(dir, "")
	t.Cleanup(srv.Close)
	ctx := t.Context()
	if _, err := st.CreateTeam(ctx, store.CreateTeamInput{Name: "demo", LeaderName: "leader"}); err != nil {
		t.Fatal(err)
	}

	var clock atomic.Int64
	clock.Store(time.Date(2025, 11, 1, 10, 0, 59, 0, time.UTC).Unix())
	st.Now = func() time.Time { return time.Unix(clock.Load(), 0) }
	// The real profile executor reads stdin and uses the configured environment.
	err = profile.Save(config.FilePath(), profile.Config{Profiles: map[string]profile.Profile{
		"sample": {Command: []string{"sh", "-c", `printf '%s:' "$GREETING"; cat`}, Env: map[string]string{"GREETING": "checked"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateSchedule(ctx, "demo", model.ScheduleSpec{Name: "sample", Cron: "* * * * *",
		Action: model.ScheduleAction{Prompt: &model.SchedulePrompt{Profile: "sample", Text: "input", Cwd: dir}},
	}); err != nil {
		t.Fatal(err)
	}

	id := model.MemoryIdentity{Team: "demo", Name: "leader"}
	files := srv.memoryFiles()
	if err := files.Ensure(id); err != nil {
		t.Fatal(err)
	}
	if _, err := files.Write(id, "notes/sample.md", "One verified observation.", "", "test"); err != nil {
		t.Fatal(err)
	}
	command := filepath.Join(dir, "reflect")
	if err := os.WriteFile(command, []byte("#!/bin/sh\nprintf '%s' '{\"edits\":[]}'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := model.ReflectionConfig{Timezone: "UTC", Command: []string{command}, Targets: []string{"MEMORY.md"}, TimeoutSeconds: 5}
	if _, err := files.ReflectionState(id, &cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateSchedule(ctx, "demo", model.ScheduleSpec{Name: "reflect", Cron: "* * * * *",
		Action: model.ScheduleAction{Reflection: &model.ScheduleReflection{Member: "leader"}},
	}); err != nil {
		t.Fatal(err)
	}

	clock.Add(1)
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.runSchedules(runCtx)
	}()
	t.Cleanup(func() { cancel(); <-done })
	wait, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		a, err := st.GetSchedule(ctx, "demo", "sample")
		if err != nil {
			t.Fatal(err)
		}
		b, err := st.GetSchedule(ctx, "demo", "reflect")
		if err != nil {
			t.Fatal(err)
		}
		if a.LastError != "" || b.LastError != "" {
			t.Fatalf("schedule errors: profile %q, reflection %q", a.LastError, b.LastError)
		}
		if a.LastRunAt != nil && b.LastRunAt != nil {
			if a.LastResult != "checked:input" || b.LastResult != "unchanged" {
				t.Fatalf("scheduled results: profile %q, reflection %q", a.LastResult, b.LastResult)
			}
			return
		}
		select {
		case <-tick.C:
		case <-wait.Done():
			t.Fatalf("scheduled actions did not finish: %+v %+v", a, b)
		}
	}
}
