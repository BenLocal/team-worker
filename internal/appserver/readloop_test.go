package appserver

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func TestReadLinesDropsOversizedLines(t *testing.T) {
	long := strings.Repeat("x", 200<<10) // longer than the 64 KiB reader buffer
	input := "first\n" + long + "\r\nsecond\nlast-without-newline"
	var got []string
	var dropped []int
	err := readLines(strings.NewReader(input), 100<<10, func(b []byte) {
		got = append(got, string(b))
	}, func(n int) { dropped = append(dropped, n) })
	if err != nil {
		t.Fatalf("readLines: %v", err)
	}
	want := []string{"first", "second", "last-without-newline"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("lines = %q, want %q", got, want)
	}
	if len(dropped) != 1 || dropped[0] != len(long)+2 {
		t.Fatalf("dropped = %v, want [%d]", dropped, len(long)+2)
	}
}

// TestOutputDrainedAfterExit checks that output written right before the
// process exits still reaches the instance, and that responses racing the
// exit do not panic.
func TestOutputDrainedAfterExit(t *testing.T) {
	mock := writeMockCodex(t)
	mgr := NewManager()
	defer mgr.Close()
	inst, err := mgr.Start(context.Background(), StartConfig{
		Key: "demo/drain", RunID: "run-1", Command: []string{mock},
		Cwd: t.TempDir(), Env: os.Environ(), SkipPermissions: true,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	_ = mgr.SendMessage(context.Background(), "demo/drain", "run-1", "exit-after-burst")
	select {
	case <-inst.done:
	case <-time.After(5 * time.Second):
		t.Fatal("instance did not exit")
	}
	if screen := inst.Screen(1000); !strings.Contains(screen, "final-marker") {
		t.Fatalf("output written before exit was lost; tail: %q", screen[max(0, len(screen)-200):])
	}
}

// TestEventMetadataNotSharedWithItemState must run under -race: subscribers
// marshal item_start metadata while item/completed fills in the stored map.
func TestEventMetadataNotSharedWithItemState(t *testing.T) {
	mock := writeMockCodex(t)
	mgr := NewManager()
	defer mgr.Close()
	if _, err := mgr.Start(context.Background(), StartConfig{
		Key: "demo/meta", RunID: "run-1", Command: []string{mock},
		Cwd: t.TempDir(), Env: os.Environ(), SkipPermissions: true,
	}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	_, _, ch, cancel, ok := mgr.Subscribe("demo/meta")
	if !ok {
		t.Fatal("Subscribe failed")
	}
	defer cancel()
	var wg sync.WaitGroup
	done := make(chan struct{})
	starts := 0
	wg.Add(1)
	go func() {
		defer wg.Done()
		for ev := range ch {
			time.Sleep(5 * time.Millisecond) // let item/completed run first
			if _, err := json.Marshal(ev); err != nil {
				t.Errorf("marshal: %v", err)
			}
			if ev.Type == "item_start" && ev.Kind == "commandExecution" {
				starts++
				if _, has := ev.Metadata["exitCode"]; has {
					t.Errorf("item_start metadata was mutated by item/completed: %v", ev.Metadata)
				}
			}
			if ev.Type == "status" && ev.Activity == ActivityWaiting && starts > 0 {
				close(done)
				return
			}
		}
	}()
	if err := mgr.SendMessage(context.Background(), "demo/meta", "run-1", "hello"); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("turn did not complete")
	}
	cancel()
	wg.Wait()
}

func TestSendMessageTimesOutOnHungServer(t *testing.T) {
	old := rpcTimeout
	rpcTimeout = 2 * time.Second
	t.Cleanup(func() { rpcTimeout = old })
	mock := writeMockCodex(t)
	mgr := NewManager()
	defer mgr.Close()
	if _, err := mgr.Start(context.Background(), StartConfig{
		Key: "demo/hang", RunID: "run-1", Command: []string{mock},
		Cwd: t.TempDir(), Env: os.Environ(), SkipPermissions: true,
	}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	start := time.Now()
	err := mgr.SendMessage(context.Background(), "demo/hang", "run-1", "hang-turn")
	if err == nil {
		t.Fatal("SendMessage to a hung app-server succeeded")
	}
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("SendMessage took %v; want it bounded by rpcTimeout", elapsed)
	}
}

// TestCrashDuringStartIsNotReportedAsExit checks that a process dying in the
// handshake only fails Start: OnExit would make keepalive restart an agent
// whose start the caller already treats as failed.
func TestCrashDuringStartIsNotReportedAsExit(t *testing.T) {
	mock := writeMockCodex(t)
	mgr := NewManager()
	defer mgr.Close()
	exits := make(chan bool, 1)
	_, err := mgr.Start(context.Background(), StartConfig{
		Key: "demo/crash", RunID: "run-1", Command: []string{mock},
		Cwd: t.TempDir(), Env: append(os.Environ(), "MOCK_EXIT_ON_INIT=1"), SkipPermissions: true,
		OnExit: func(_ int, intentional bool) { exits <- intentional },
	})
	if err == nil {
		t.Fatal("Start succeeded although the process exited in the handshake")
	}
	select {
	case intentional := <-exits:
		t.Fatalf("OnExit called for a failed start (intentional=%v)", intentional)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestTruncateForLogKeepsWholeCharacters(t *testing.T) {
	got := truncateForLog("你好世界", 4) // 4 bytes falls inside the second character
	if got != "你..." {
		t.Fatalf("truncateForLog = %q", got)
	}
	if !utf8.ValidString(truncateForLog(strings.Repeat("界", 200), 401)) {
		t.Fatal("truncated text is not valid UTF-8")
	}
}

// TestInstructionsWaitForTheTurnAndNewestWins checks that updates during a
// turn are not applied mid-turn, and that the newest one is applied after it.
func TestInstructionsWaitForTheTurnAndNewestWins(t *testing.T) {
	mock := writeMockCodex(t)
	mgr := NewManager()
	defer mgr.Close()
	inst, err := mgr.Start(context.Background(), StartConfig{
		Key: "demo/inst", RunID: "run-1", Command: []string{mock},
		Cwd: t.TempDir(), Env: os.Environ(), SkipPermissions: true, DeveloperInstructions: "v0",
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := mgr.SendMessage(context.Background(), "demo/inst", "run-1", "stay-busy"); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitFor(t, func() bool { return inst.Status().Activity == ActivityWorking })
	for _, v := range []string{"v1", "v2"} {
		if err := mgr.UpdateInstructions(context.Background(), "demo/inst", v); err != nil {
			t.Fatalf("UpdateInstructions %s: %v", v, err)
		}
	}
	if err := inst.applyInstructions(context.Background()); err != nil {
		t.Fatal(err)
	}
	inst.mu.Lock()
	during := inst.instructions
	inst.mu.Unlock()
	if during != "v0" {
		t.Fatalf("instructions changed during the turn: %q", during)
	}
	if err := mgr.Interrupt(context.Background(), "demo/inst", "run-1"); err != nil {
		t.Fatalf("Interrupt: %v", err)
	}
	waitFor(t, func() bool {
		inst.mu.Lock()
		defer inst.mu.Unlock()
		return inst.instructions == "v2" && !inst.hasPendingInst
	})
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
