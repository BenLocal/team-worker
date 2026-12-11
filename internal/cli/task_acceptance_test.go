package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/benlocal/team-worker/internal/model"
)

func TestTaskAcceptanceUsesEvidenceAfterDelivery(t *testing.T) {
	h := newHarness(t)
	h.run("team", "spawn-team", "--no-start", "demo")
	h.run("team", "add-member", "demo", "alice")
	h.run("team", "add-member", "demo", "reviewer")
	var task model.Task
	h.json(&task, "task", "create", "demo", "Live captions", "--owner", "alice")

	view := func(status, outcome string) {
		t.Helper()
		var got struct {
			Status     string
			Acceptance struct{ Outcome string }
		}
		h.json(&got, "task", "get", "demo", task.ID)
		if got.Status != status || got.Acceptance.Outcome != outcome {
			t.Fatalf("got status %q and acceptance %q, want %q and %q", got.Status, got.Acceptance.Outcome, status, outcome)
		}
	}
	ok := func(args ...string) {
		t.Helper()
		if out, success := h.run(args...); !success {
			t.Fatalf("%v: %s", args, out)
		}
	}
	reject := func(want string, args ...string) {
		t.Helper()
		out, success := h.run(append([]string{"--json"}, args...)...)
		if success || !strings.Contains(out, want) {
			t.Fatalf("%v: expected %q, got %s", args, want, out)
		}
	}
	view("pending", "")
	set := []string{"task", "acceptance", "set", "demo", task.ID, "--reviewer", "reviewer", "--require", "Captions appear", "--require", "Captions are in sync"}
	ok(set...)
	ok("task", "update", "demo", task.ID, "--status", "completed", "--result", "Test window finished")
	view("completed", "pending")

	report := []string{"task", "acceptance", "report", "demo", task.ID, "--check", "Captions appear", "--outcome", "passed"}
	t.Setenv("TEAM_WORKER_AGENT_NAME", "alice")
	reject("reviewer", append(report, "--evidence", "reports/captions.log")...)
	t.Setenv("TEAM_WORKER_AGENT_NAME", "reviewer")
	reject("evidence", report...)
	ok(append(report, "--evidence", "reports/captions.log")...)
	view("completed", "pending")
	ok("task", "acceptance", "report", "demo", task.ID, "--check", "Captions are in sync", "--outcome", "failed", "--evidence", "Measured 4 seconds")
	view("completed", "failed")
	ok("task", "acceptance", "report", "demo", task.ID, "--check", "Captions are in sync", "--outcome", "passed", "--evidence", "Measured 0.8 seconds")
	view("completed", "passed")

	t.Setenv("TEAM_WORKER_AGENT_NAME", "leader")
	ok(set...)
	view("completed", "passed")
	out, success := h.run("--json", "board", "show", "demo")
	if !success || !json.Valid([]byte(out)) || !strings.Contains(out, "Measured 0.8 seconds") {
		t.Fatalf("board did not expose the acceptance evidence: %s", out)
	}
}
