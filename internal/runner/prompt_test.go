package runner

import (
	"strings"
	"testing"
)

func TestInitialTurnPrompt(t *testing.T) {
	fresh := initialTurnPrompt(Request{Team: "demo", Name: "alice"}, "rev123")
	if !strings.Contains(fresh, "Begin your work as alice in team demo") {
		t.Fatalf("unexpected fresh prompt: %q", fresh)
	}

	withTask := initialTurnPrompt(Request{Team: "demo", Name: "alice", Task: "fix bug"}, "rev123")
	if !strings.Contains(withTask, "fix bug") {
		t.Fatalf("unexpected task prompt: %q", withTask)
	}

	resumed := initialTurnPrompt(Request{Team: "demo", Name: "alice", RunID: "run-9", ResumeID: "thr-1"}, "rev123")
	for _, want := range []string{
		"run run-9",
		`team-worker agent protocol show demo alice --run-id "$TEAM_WORKER_RUN_ID"`,
		`team-worker agent protocol ack demo alice --run-id "$TEAM_WORKER_RUN_ID" --version rev123`,
		"team-worker inbox peek demo",
		"team-worker task list demo --owner alice",
	} {
		if !strings.Contains(resumed, want) {
			t.Fatalf("resume prompt missing %q:\n%s", want, resumed)
		}
	}

	resumedTask := initialTurnPrompt(Request{Team: "demo", Name: "alice", ResumeID: "thr-1", TaskSet: true, Task: "urgent"}, "rev123")
	if resumedTask != "urgent" {
		t.Fatalf("resume with explicit task = %q, want %q", resumedTask, "urgent")
	}
}
