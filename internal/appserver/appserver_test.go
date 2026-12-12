package appserver

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/benlocal/team-worker/internal/transcript"
)

func writeMockCodex(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "mock-codex")
	script := `#!/usr/bin/env python3
import json, os, sys

thread_id = "thr-test-001"
turn_seq = 0
active_turn = None

def emit(obj):
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()

for raw in sys.stdin:
    raw = raw.strip()
    if not raw:
        continue
    msg = json.loads(raw)
    mid = msg.get("id")
    method = msg.get("method", "")
    params = msg.get("params") or {}

    if method == "initialize":
        if os.environ.get("MOCK_EXIT_ON_INIT"):
            sys.exit(3)
        name = params.get("clientInfo", {}).get("name")
        if name != "codex":
            emit({"id": mid, "error": {"code": -32602, "message": "expected Codex client name, got %r" % name}})
            continue
        emit({"id": mid, "result": {"userAgent": "mock-codex/1"}})
    elif method == "initialized":
        pass
    elif method == "thread/start":
        emit({"id": mid, "result": {"thread": {"id": thread_id}}})
    elif method == "thread/resume":
        thread_id = params.get("threadId", thread_id)
        emit({"id": mid, "result": {"thread": {"id": thread_id}}})
    elif method == "turn/start":
        turn_seq += 1
        active_turn = f"turn-{turn_seq}"
        text = ""
        for item in params.get("input", []):
            if item.get("type") == "text":
                text += item.get("text", "")
        if "hang-turn" in text:
            continue
        emit({"id": mid, "result": {"turn": {"id": active_turn, "status": "inProgress"}}})
        emit({"method": "turn/started", "params": {"threadId": thread_id, "turn": {"id": active_turn, "status": "inProgress"}}})
        if "exit-after-burst" in text:
            for n in range(500):
                emit({"method": "item/agentMessage/delta", "params": {"threadId": thread_id, "turnId": active_turn, "itemId": "mb", "delta": "burst line %d\n" % n}})
            emit({"method": "item/agentMessage/delta", "params": {"threadId": thread_id, "turnId": active_turn, "itemId": "mb", "delta": "final-marker"}})
            sys.exit(0)
        if "stay-busy" in text:
            emit({"method": "item/agentMessage/delta", "params": {"threadId": thread_id, "turnId": active_turn, "itemId": "m1", "delta": "working..."}})
        else:
            emit({"method": "item/started", "params": {"threadId": thread_id, "turnId": active_turn, "item": {"id": "r1", "type": "reasoning"}}})
            emit({"method": "item/reasoning/summaryTextDelta", "params": {"threadId": thread_id, "turnId": active_turn, "itemId": "r1", "delta": "thinking about " + text}})
            emit({"method": "item/completed", "params": {"threadId": thread_id, "turnId": active_turn, "item": {"id": "r1", "type": "reasoning", "summary": ["thinking about " + text]}}})
            emit({"method": "item/started", "params": {"threadId": thread_id, "turnId": active_turn, "item": {"id": "c1", "type": "commandExecution", "command": "echo hi"}}})
            emit({"method": "item/commandExecution/outputDelta", "params": {"threadId": thread_id, "turnId": active_turn, "itemId": "c1", "delta": "hi\n"}})
            emit({"method": "item/completed", "params": {"threadId": thread_id, "turnId": active_turn, "item": {"id": "c1", "type": "commandExecution", "exitCode": 0}}})
            emit({"method": "item/agentMessage/delta", "params": {"threadId": thread_id, "turnId": active_turn, "itemId": "m2", "delta": "echo:" + text}})
            emit({"method": "item/completed", "params": {"threadId": thread_id, "turnId": active_turn, "item": {"id": "m2", "type": "agentMessage"}}})
            emit({"method": "turn/completed", "params": {"threadId": thread_id, "turn": {"id": active_turn, "status": "completed"}}})
            active_turn = None
    elif method == "turn/steer":
        text = ""
        for item in params.get("input", []):
            if item.get("type") == "text":
                text += item.get("text", "")
        emit({"id": mid, "result": {"turnId": active_turn}})
        emit({"method": "item/agentMessage/delta", "params": {"threadId": thread_id, "turnId": active_turn, "itemId": "m3", "delta": "steered:" + text}})
        emit({"method": "turn/completed", "params": {"threadId": thread_id, "turn": {"id": active_turn, "status": "completed"}}})
        active_turn = None
    elif method == "turn/interrupt":
        emit({"id": mid, "result": {}})
        if active_turn:
            emit({"method": "turn/completed", "params": {"threadId": thread_id, "turn": {"id": active_turn, "status": "interrupted"}}})
            active_turn = None
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestParseCommand(t *testing.T) {
	parsed, err := ParseCommand([]string{"codex", "--no-daemon", "--model", "gpt-5", "-c", "foo=1", "--enable", "bar"})
	if err != nil {
		t.Fatalf("ParseCommand failed: %v", err)
	}
	if parsed.Bin != "codex" || parsed.Model != "gpt-5" {
		t.Fatalf("unexpected parsed: %+v", parsed)
	}
	want := []string{"app-server", "--listen", "stdio://", "-c", "foo=1", "--enable", "bar"}
	if !slices.Equal(parsed.ServerArgs, want) {
		t.Fatalf("ServerArgs = %v, want %v", parsed.ServerArgs, want)
	}

	if _, err := ParseCommand([]string{"claude"}); err == nil {
		t.Fatal("expected error for non-codex command")
	}
}

func TestManagerLifecycleAndStreaming(t *testing.T) {
	mock := writeMockCodex(t)
	mgr := NewManager()
	defer mgr.Close()

	logPath := filepath.Join(t.TempDir(), "agent.log")
	var mu sync.Mutex
	var threadID string
	var activities []string
	exitCh := make(chan bool, 1)

	inst, err := mgr.Start(context.Background(), StartConfig{
		Key:             "demo/alice",
		RunID:           "run-1",
		Command:         []string{mock},
		Cwd:             t.TempDir(),
		Env:             os.Environ(),
		Prompt:          "hello world",
		SkipPermissions: true,
		LogPath:         logPath,
		OnThread: func(id string) {
			mu.Lock()
			threadID = id
			mu.Unlock()
		},
		OnActivity: func(act string) {
			mu.Lock()
			activities = append(activities, act)
			mu.Unlock()
		},
		OnExit: func(_ int, intentional bool) {
			exitCh <- intentional
		},
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	if !mgr.Alive("demo/alice", "run-1") {
		t.Fatal("expected instance to be alive")
	}
	if mgr.Alive("demo/alice", "wrong-run") {
		t.Fatal("expected wrong runID to report not alive")
	}

	// Wait for the first turn to complete.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(inst.Screen(100), "echo:hello world") && inst.Status().Activity == ActivityWaiting {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	mu.Lock()
	gotThread := threadID
	mu.Unlock()
	if gotThread != "thr-test-001" {
		t.Fatalf("threadID = %q, want thr-test-001", gotThread)
	}
	screen, ok := mgr.Screen("demo/alice", 100)
	if !ok || !strings.Contains(screen, "$ echo hi") || !strings.Contains(screen, "echo:hello world") {
		t.Fatalf("unexpected screen: %q", screen)
	}

	// Subscribe and test turn/steer on a busy turn.
	_, _, ch, cancel, ok := mgr.Subscribe("demo/alice")
	if !ok {
		t.Fatal("Subscribe failed")
	}
	defer cancel()

	if mode, err := mgr.SendMessageWithMode(context.Background(), "demo/alice", "run-1", "stay-busy"); err != nil || mode != DeliveryStart {
		t.Fatalf("SendMessage to idle turn: %q, %v", mode, err)
	}
	// Wait for working state.
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if inst.Status().Activity == ActivityWorking {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if mode, err := mgr.SendMessageWithMode(context.Background(), "demo/alice", "run-1", "nudge-now"); err != nil || mode != DeliverySteer {
		t.Fatalf("SendMessage to busy turn: %q, %v", mode, err)
	}

	var gotSteered bool
	timeout := time.After(3 * time.Second)
	for !gotSteered {
		select {
		case ev := <-ch:
			if ev.Type == "output" && strings.Contains(ev.Data, "steered:nudge-now") {
				gotSteered = true
			}
		case <-timeout:
			t.Fatal("timed out waiting for steered output event")
		}
	}

	// Test interrupt on a busy turn.
	if err := mgr.SendMessage(context.Background(), "demo/alice", "run-1", "stay-busy"); err != nil {
		t.Fatalf("SendMessage busy 2 failed: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if inst.Status().Activity == ActivityWorking {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := mgr.Interrupt(context.Background(), "demo/alice", "run-1"); err != nil {
		t.Fatalf("Interrupt failed: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if inst.Status().Activity == ActivityWaiting {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if inst.Status().Activity != ActivityWaiting {
		t.Fatalf("expected ActivityWaiting after interrupt, got %q", inst.Status().Activity)
	}

	if err := mgr.Stop("demo/alice", "run-1"); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	select {
	case intentional := <-exitCh:
		if !intentional {
			t.Fatal("expected intentional=true on Stop")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for OnExit")
	}

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	if !strings.Contains(string(data), "echo:hello world") {
		t.Fatalf("log file missing expected output: %q", string(data))
	}
}

func TestManagerResumeThread(t *testing.T) {
	mock := writeMockCodex(t)
	mgr := NewManager()
	defer mgr.Close()

	inst, err := mgr.Start(context.Background(), StartConfig{
		Key:            "demo/bob",
		RunID:          "run-2",
		Command:        []string{mock},
		Cwd:            t.TempDir(),
		Env:            os.Environ(),
		ResumeThreadID: "thr-existing-999",
	})
	if err != nil {
		t.Fatalf("Start resume failed: %v", err)
	}
	if inst.ThreadID() != "thr-existing-999" {
		t.Fatalf("ThreadID = %q, want thr-existing-999", inst.ThreadID())
	}
	_ = mgr.Stop("demo/bob", "run-2")
}

func TestTranscriptPersistenceAndInstructionsSync(t *testing.T) {
	mock := writeMockCodex(t)
	ts, err := transcript.Open(filepath.Join(t.TempDir(), "transcripts.db"))
	if err != nil {
		t.Fatalf("open transcripts: %v", err)
	}
	defer ts.Close()

	mgr := NewManager()
	defer mgr.Close()

	inst, err := mgr.Start(context.Background(), StartConfig{
		Team:                  "demo",
		Agent:                 "carol",
		Key:                   "demo/carol",
		RunID:                 "run-3",
		Command:               []string{mock},
		Cwd:                   t.TempDir(),
		Env:                   os.Environ(),
		DeveloperInstructions: "initial session instructions",
		Prompt:                "first task",
		SkipPermissions:       true,
		Transcripts:           ts,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Wait for first turn to complete.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(inst.Screen(100), "echo:first task") && inst.Status().Activity == ActivityWaiting {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Sync updated instructions while idle.
	if err := mgr.UpdateInstructions(context.Background(), "demo/carol", "updated session instructions"); err != nil {
		t.Fatalf("UpdateInstructions: %v", err)
	}

	if err := mgr.Stop("demo/carol", "run-3"); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	sessions, err := ts.ListSessions(context.Background(), "demo", "carol", 10)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("ListSessions: err=%v len=%d", err, len(sessions))
	}
	if sessions[0].Instructions != "updated session instructions" {
		t.Fatalf("session instructions = %q, want updated", sessions[0].Instructions)
	}
	if sessions[0].EndedAt == "" {
		t.Fatal("expected endedAt to be set after Stop")
	}

	msgs, err := ts.ListMessages(context.Background(), "demo", "carol", "", 50)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	var hasUser, hasReasoning, hasTool, hasAssistant, hasSync bool
	for _, m := range msgs {
		switch {
		case m.Role == "user" && m.Kind == "prompt" && m.Content == "first task":
			hasUser = true
		case m.Role == "assistant" && m.Kind == "reasoning" && m.Content == "thinking about first task":
			hasReasoning = true
		case m.Role == "tool" && m.Kind == "commandExecution":
			hasTool = true
		case m.Role == "assistant" && m.Kind == "agentMessage" && m.Content == "echo:first task":
			hasAssistant = true
		case m.Role == "system" && m.Kind == "instructionsSync" && m.Content == "updated session instructions":
			hasSync = true
		}
	}
	if !hasUser || !hasReasoning || !hasTool || !hasAssistant || !hasSync {
		t.Fatalf("missing expected transcript records: user=%v reasoning=%v tool=%v assistant=%v sync=%v (msgs=%+v)", hasUser, hasReasoning, hasTool, hasAssistant, hasSync, msgs)
	}
}

func TestDescribeItemActionAndClearOnTurnComplete(t *testing.T) {
	if got := describeItemAction("commandExecution", "git   status\n--short", ""); got != "running: git status --short" {
		t.Fatalf("commandExecution action = %q", got)
	}
	if got := describeItemAction("mcpToolCall", "", "memory_search"); got != "tool: memory_search" {
		t.Fatalf("mcpToolCall action = %q", got)
	}
	if got := describeItemAction("reasoning", "", ""); got != "thinking" {
		t.Fatalf("reasoning action = %q", got)
	}
	if got := describeItemAction("agentMessage", "", ""); got != "replying" {
		t.Fatalf("agentMessage action = %q", got)
	}
	inst := &Instance{activity: ActivityWorking, subs: map[chan Event]struct{}{}, itemText: map[string]*strings.Builder{}, itemMeta: map[string]map[string]any{}}
	_, _, ch, unsub := inst.Subscribe()
	defer unsub()

	inst.setAction("thinking")
	if got := inst.Status().Action; got != "thinking" {
		t.Fatalf("Status().Action = %q, want thinking", got)
	}
	select {
	case ev := <-ch:
		if ev.Type != "status" || ev.Action != "thinking" {
			t.Fatalf("unexpected status event: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for status action event")
	}

	inst.setTurnCompleted("turn-1", "completed")
	if got := inst.Status().Action; got != "" {
		t.Fatalf("Status().Action after turn complete = %q, want empty", got)
	}
}
