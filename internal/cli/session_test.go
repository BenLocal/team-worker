package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/benlocal/team-worker/internal/client"
	"github.com/benlocal/team-worker/internal/model"
)

func TestSessionClearForgetsSavedSessions(t *testing.T) {
	h := newHarness(t)
	h.run("team", "spawn-team", "--no-start", "demo")
	h.run("team", "add-member", "demo", "alice")
	command := []string{"codex"}
	ctx := context.Background()
	if _, err := h.api.RegisterAgent(ctx, model.Agent{Team: "demo", Name: "alice", RunID: "initial", Backend: model.BackendAppServer, Command: command}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.api.SaveSession(ctx, model.Session{Team: "demo", Agent: "alice", RunID: "initial", Client: "codex", SessionID: "exact-id", Command: command, Backend: model.BackendAppServer}); err != nil {
		t.Fatal(err)
	}

	out, ok := h.run("--json", "session", "clear", "demo", "-a", "alice")
	if !ok || !strings.Contains(out, `"cleared"`) || !strings.Contains(out, `"alice"`) {
		t.Fatalf("%v %s", ok, out)
	}
	if _, err := h.api.GetSession(ctx, "demo", "alice", ""); !client.IsNotFound(err) {
		t.Fatalf("session still saved: %v", err)
	}
	if out, ok := h.run("agent", "resume", "demo", "alice", "--dry-run"); ok {
		t.Fatalf("resumed a cleared session: %s", out)
	}
	if out, ok := h.run("--json", "session", "clear", "demo", "--agent", "alice"); !ok || !strings.Contains(out, `"not_found"`) {
		t.Fatalf("%v %s", ok, out)
	}

	// Without --agent every session in the team goes.
	h.run("team", "add-member", "demo", "bob")
	if _, err := h.api.RegisterAgent(ctx, model.Agent{Team: "demo", Name: "bob", RunID: "bob-run", Backend: model.BackendAppServer, Command: command}); err != nil {
		t.Fatal(err)
	}
	for name, run := range map[string]string{"alice": "initial", "bob": "bob-run"} {
		if _, err := h.api.SaveSession(ctx, model.Session{Team: "demo", Agent: name, RunID: run, Client: "codex", SessionID: name + "-session", Command: command}); err != nil {
			t.Fatal(err)
		}
	}
	if out, ok := h.run("--json", "session", "clear", "demo"); !ok || !strings.Contains(out, `"count": 2`) {
		t.Fatalf("%v %s", ok, out)
	}
	if out, ok := h.run("session", "clear", "missing"); ok {
		t.Fatalf("cleared sessions of a missing team: %s", out)
	}
}
