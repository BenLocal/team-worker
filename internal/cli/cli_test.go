package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benlocal/team-worker/internal/client"
	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/proc"
	"github.com/benlocal/team-worker/internal/server"
	"github.com/benlocal/team-worker/internal/store"
)

type harness struct {
	t   *testing.T
	api *client.Client
}

func installMockCodex(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	command := filepath.Join(dir, "codex")
	const script = `#!/usr/bin/env python3
import json, os, sys

thread = "test-thread"
for line in sys.stdin:
    request = json.loads(line)
    if "id" not in request:
        continue
    method = request["method"]
    result = {}
    if method in ("thread/start", "thread/resume"):
        thread = request["params"].get("threadId", thread)
        if method == "thread/resume" and os.getenv("ATTEMPT_LOG"):
            with open(os.environ["ATTEMPT_LOG"], "a") as log:
                print(os.environ["TEAM_WORKER_AGENT_NAME"], thread, file=log)
        result = {"thread": {"id": thread}}
    elif method == "turn/start":
        result = {"turn": {"id": "turn", "status": "inProgress"}}
    print(json.dumps({"id": request["id"], "result": result}), flush=True)
    if method == "turn/start":
        print(json.dumps({"method": "turn/completed",
                          "params": {"threadId": thread, "turn": {"id": "turn", "status": "completed"}}}),
              flush=True)
`
	if err := os.WriteFile(command, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("codex", filepath.Join(dir, "codex-cli")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return command
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "cli.db"))
	if err != nil {
		t.Fatal(err)
	}
	srv := server.New(st, nil)
	ts := httptest.NewServer(srv)
	t.Cleanup(func() {
		ts.Close()
		srv.Close()
		st.Close()
	})
	installMockCodex(t)
	t.Setenv("TEAM_WORKER_AGENT_NAME", "leader")
	t.Setenv("TEAM_WORKER_USER", "")
	t.Setenv("TEAM_WORKER_DATA_DIR", t.TempDir())
	// Adapters and templates are read from $HOME/.team-worker; keep the user's out of tests.
	t.Setenv("HOME", t.TempDir())
	// Tests run inside this repository: spawn must not give agents worktrees of it.
	t.Setenv("TEAM_WORKER_WORKSPACE", "never")
	return &harness{t: t, api: client.NewHTTP(ts.URL, ts.Client())}
}

// run executes the CLI and returns stdout and the exit status.
func (h *harness) run(args ...string) (string, bool) {
	h.t.Helper()
	return h.runIn("", args...)
}

// runIn is run with the given stdin.
func (h *harness) runIn(stdin string, args ...string) (string, bool) {
	h.t.Helper()
	root := NewRoot(func() *client.Client { return h.api })
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(args)
	err := root.Execute()
	if err != nil && !errors.As(err, new(exitError)) {
		h.t.Fatalf("%v: unexpected error %v", args, err)
	}
	return out.String(), err == nil
}

func (h *harness) json(v any, args ...string) {
	h.t.Helper()
	out, ok := h.run(append([]string{"--json"}, args...)...)
	if !ok {
		h.t.Fatalf("%v failed: %s", args, out)
	}
	if err := json.Unmarshal([]byte(out), v); err != nil {
		h.t.Fatalf("%v: decode %q: %v", args, out, err)
	}
}

func TestTeamSpawnStartsLeader(t *testing.T) {
	h := newHarness(t)
	h.json(&map[string]any{}, "profile", "set", "test", "--command", "codex")

	var created map[string]string
	h.json(&created, "team", "spawn-team", "demo", "-n", "captain")
	t.Cleanup(func() { h.run("agent", "stop", "demo", "captain") })

	var agents []model.Agent
	h.json(&agents, "agent", "list", "demo")
	if created["status"] != "created" || created["leaderName"] != "captain" ||
		len(agents) != 1 || agents[0].Name != "captain" || agents[0].AgentID != created["leadAgentId"] {
		t.Fatalf("created=%v agents=%+v", created, agents)
	}
	if alive, known := proc.Probe(agents[0]); !known || !alive {
		t.Fatalf("leader process is not alive: %+v", agents[0])
	}
}

func TestTeamSpawnKeepsTeamOnLeaderStartFailure(t *testing.T) {
	h := newHarness(t)
	h.json(&map[string]any{}, "profile", "set", "test", "--command", "/missing-test-leader/codex")
	out, ok := h.run("--json", "team", "spawn-team", "demo")
	if ok || !strings.Contains(out, "was created") || !strings.Contains(out, "could not start") {
		t.Fatalf("expected a partial creation error, got %q", out)
	}

	var team model.Team
	h.json(&team, "team", "status", "demo")
	var agents []model.Agent
	h.json(&agents, "agent", "list", "demo")
	if len(team.Members) != 1 || team.Members[0].AgentID != team.LeadAgentID || len(agents) != 0 {
		t.Fatalf("team=%+v agents=%+v", team, agents)
	}
}

func TestSpawnRejectsRemovedBackendWithoutCreatingTeam(t *testing.T) {
	h := newHarness(t)
	if out, ok := h.run("--json", "spawn", "subprocess", "--team", "legacy", "--", "codex"); ok ||
		!strings.Contains(out, "subprocess backend has been removed") {
		t.Fatalf("removed backend: ok=%v %s", ok, out)
	}
	ctx := context.Background()
	if _, err := h.api.SpawnAgent(ctx, model.SpawnRequest{Team: "legacy", Name: "alice", Backend: "subprocess"}); err == nil ||
		!strings.Contains(err.Error(), "subprocess backend has been removed") {
		t.Fatalf("removed backend through the API: %v", err)
	}
	if _, err := h.api.GetTeam(ctx, "legacy"); !client.IsNotFound(err) {
		t.Fatalf("rejected launch should leave no team: %v", err)
	}
}

func TestTeamTaskInboxFlow(t *testing.T) {
	h := newHarness(t)

	var created map[string]string
	h.json(&created, "team", "spawn-team", "--no-start", "demo", "-d", "build auth")
	if created["status"] != "created" || created["leaderName"] != "leader" || created["leadAgentId"] == "" {
		t.Fatalf("spawn-team: %v", created)
	}
	var added struct {
		Status string       `json:"status"`
		Member model.Member `json:"member"`
	}
	h.json(&added, "team", "add-member", "demo", "alice")
	if added.Status != "added" || added.Member.Name != "alice" || added.Member.AgentType != "general-purpose" {
		t.Fatalf("add-member: %+v", added)
	}

	var a, b model.Task
	h.json(&a, "task", "create", "demo", "implement oauth", "-o", "alice", "-p", "high")
	h.json(&b, "task", "create", "demo", "write tests", "--agent", "alice", "--blocked-by", a.ID)
	if a.Owner != "alice" || a.Priority != model.PriorityHigh || b.Status != model.StatusBlocked {
		t.Fatalf("create: a=%+v b=%+v", a, b)
	}

	var mine []model.Task
	h.json(&mine, "task", "list", "demo", "--owner", "alice")
	if len(mine) != 2 || mine[1].BlockedBy[0] != a.ID {
		t.Fatalf("list: %+v", mine)
	}

	t.Setenv("TEAM_WORKER_AGENT_NAME", "alice")
	var started model.Task
	h.json(&started, "task", "update", "demo", a.ID, "--status", "in_progress")
	if started.LockedBy != "alice" {
		t.Fatalf("lock: %+v", started)
	}

	t.Setenv("TEAM_WORKER_AGENT_NAME", "bob")
	out, ok := h.run("--json", "task", "update", "demo", a.ID, "--status", "in_progress")
	if ok || !strings.Contains(out, "locked by 'alice'") {
		t.Fatalf("expected lock conflict, got ok=%v %s", ok, out)
	}

	t.Setenv("TEAM_WORKER_AGENT_NAME", "alice")
	h.json(&started, "task", "update", "demo", a.ID, "--status", "completed")
	var got model.Task
	h.json(&got, "task", "get", "demo", b.ID)
	if got.Status != model.StatusPending || len(got.BlockedBy) != 0 {
		t.Fatalf("dependent not unblocked: %+v", got)
	}

	var sent model.Message
	h.json(&sent, "inbox", "send", "demo", "leader", "oauth done")
	if sent.From != "alice" || sent.To != "leader" || sent.Type != "message" {
		t.Fatalf("send: %+v", sent)
	}
	t.Setenv("TEAM_WORKER_AGENT_NAME", "leader")
	var peek struct {
		Count int `json:"count"`
	}
	h.json(&peek, "inbox", "peek", "demo")
	var received []model.Message
	h.json(&received, "inbox", "receive", "demo")
	if peek.Count != 1 || len(received) != 1 || received[0].Content != "oauth done" {
		t.Fatalf("peek=%d receive=%+v", peek.Count, received)
	}
	h.json(&received, "inbox", "receive", "demo")
	if len(received) != 0 {
		t.Fatalf("message delivered twice: %+v", received)
	}

	var bc struct {
		Count      int      `json:"count"`
		Recipients []string `json:"recipients"`
	}
	h.json(&bc, "inbox", "broadcast", "demo", "standup")
	if bc.Count != 1 || bc.Recipients[0] != "alice" {
		t.Fatalf("broadcast: %+v", bc)
	}

	var cleaned map[string]string
	h.json(&cleaned, "team", "cleanup", "demo")
	if cleaned["status"] != "cleaned" {
		t.Fatalf("cleanup: %v", cleaned)
	}
	out, ok = h.run("--json", "team", "status", "demo")
	if ok || !strings.Contains(out, `"error": "Team 'demo' not found"`) {
		t.Fatalf("status after cleanup: ok=%v %s", ok, out)
	}
}

func TestReceiveWaitWakesOnSend(t *testing.T) {
	h := newHarness(t)
	h.run("team", "spawn-team", "--no-start", "demo")
	ctx := context.Background()

	go func() {
		time.Sleep(200 * time.Millisecond)
		h.api.Send(ctx, "demo", store.SendInput{From: "alice", To: "leader", Content: "ping"})
	}()
	start := time.Now()
	msgs, err := h.api.Receive(ctx, "demo", "leader", "", 10, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Content != "ping" {
		t.Fatalf("receive: %+v", msgs)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("long-poll did not wake on send: %v", elapsed)
	}

	start = time.Now()
	msgs, _ = h.api.Receive(ctx, "demo", "leader", "", 10, 300*time.Millisecond)
	if len(msgs) != 0 || time.Since(start) < 250*time.Millisecond {
		t.Fatalf("empty wait should time out: %+v after %v", msgs, time.Since(start))
	}
}

func TestTaskWaitTimeoutBeatsPollInterval(t *testing.T) {
	h := newHarness(t)
	h.run("team", "spawn-team", "--no-start", "demo")
	h.run("task", "create", "demo", "never done")
	start := time.Now()
	out, ok := h.run("--json", "task", "wait", "demo", "--timeout", "0.5", "--poll-interval", "5")
	if ok || !strings.Contains(out, `"status":"timeout"`) {
		t.Fatalf("want timeout, got ok=%v %s", ok, out)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("timeout waited a full poll interval: %v", elapsed)
	}
}

func TestTaskWaitCompletes(t *testing.T) {
	h := newHarness(t)
	h.run("team", "spawn-team", "--no-start", "demo")
	var task model.Task
	h.json(&task, "task", "create", "demo", "only task")

	go func() {
		time.Sleep(200 * time.Millisecond)
		ctx := context.Background()
		h.api.Send(ctx, "demo", store.SendInput{From: "alice", To: "leader", Content: "finished"})
		done := model.StatusCompleted
		h.api.UpdateTask(ctx, "demo", task.ID, store.UpdateTaskInput{Status: &done})
	}()
	out, ok := h.run("--json", "task", "wait", "demo", "--poll-interval", "0.2", "--timeout", "10")
	if !ok {
		t.Fatalf("wait failed: %s", out)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	var result map[string]any
	json.Unmarshal([]byte(lines[len(lines)-1]), &result)
	if result["status"] != "completed" || result["messages_received"] != 1.0 {
		t.Fatalf("wait result: %s", out)
	}
}

func TestSpawnDryRunChangesNothing(t *testing.T) {
	h := newHarness(t)
	t.Setenv("GATEWAY_KEY", "k1")
	var res model.SpawnResult
	h.json(&res, "spawn", "--team", "ghost", "-n", "alice", "--task", "do it", "--dry-run",
		"--env", "API_KEY=${GATEWAY_KEY}", "--", "codex", "-c", "true")
	if res.Status != "dry-run" || res.Adapter != "codex (app-server)" || !strings.Contains(res.Prompt, "do it") {
		t.Fatalf("dry run: %+v", res)
	}
	origins := map[string]string{}
	for _, e := range res.Env {
		origins[e.Name] = e.Origin
	}
	if origins["API_KEY"] != "--env" || origins["TEAM_WORKER_AGENT_NAME"] != "team-worker" {
		t.Fatalf("env origins: %v", origins)
	}
	out, _ := json.Marshal(res)
	if strings.Contains(string(out), "k1") {
		t.Fatal("dry run leaked an environment value")
	}
	if out, ok := h.run("--json", "team", "status", "ghost"); ok {
		t.Fatalf("dry run created the team: %s", out)
	}

	out2, ok := h.run("--json", "spawn", "--team", "ghost", "-n", "alice", "--dry-run",
		"--env", "TEAM_WORKER_AGENT_NAME=mallory", "--", "codex")
	if ok || !strings.Contains(out2, "team-worker manages") {
		t.Fatalf("identity override should fail: ok=%v %s", ok, out2)
	}
}

func TestLaunchValidatesBeforeCreatingTeam(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	tmpl := filepath.Join(dir, "t.toml")
	os.WriteFile(tmpl, []byte(`
[template]
command = ["codex"]
[template.env]
TOKEN = "${NOT_SET_ANYWHERE}"
[template.leader]
name = "lead"
`), 0o644)
	out, ok := h.run("--json", "launch", tmpl, "-t", "never")
	if ok || !strings.Contains(out, "NOT_SET_ANYWHERE") {
		t.Fatalf("missing env reference should fail launch: ok=%v %s", ok, out)
	}
	os.WriteFile(tmpl, []byte(`
[template]
command = ["/missing-test-agent/codex"]
[template.leader]
name = "lead"
`), 0o644)
	out, ok = h.run("--json", "launch", tmpl, "-t", "never")
	if ok || !strings.Contains(out, "not found in PATH") {
		t.Fatalf("missing command should fail launch: ok=%v %s", ok, out)
	}
	if out, ok := h.run("--json", "team", "status", "never"); ok {
		t.Fatalf("failed launch left a team behind: %s", out)
	}
}
