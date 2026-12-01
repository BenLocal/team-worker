package agent

import (
	"reflect"
	"testing"
)

func TestResumeUsesExactSessionAndKeepsModel(t *testing.T) {
	for _, tt := range []struct {
		command, want []string
		interactive   bool
	}{
		{[]string{"codex", "--model", "chosen"}, []string{"codex", "resume", "exact", "--model", "chosen"}, true},
		{[]string{"codex", "--model", "chosen"}, []string{"codex", "exec", "resume", "exact", "--model", "chosen"}, false},
		{[]string{"codex", "-c", "model=exec"}, []string{"codex", "resume", "exact", "-c", "model=exec"}, true},
		{[]string{"codex", "exec", "resume", "old", "--last", "--model", "m"}, []string{"codex", "exec", "resume", "exact", "--model", "m"}, false},
	} {
		got, err := ResumeCommand(tt.command, "exact", tt.interactive)
		if err != nil || !reflect.DeepEqual(got, tt.want) {
			t.Fatalf("%v: %v %v", tt.command, got, err)
		}
	}
	for _, unsupported := range []string{"custom", "claude", "dsh"} {
		if _, err := ResumeCommand([]string{unsupported}, "exact", true); err == nil {
			t.Fatalf("%s: unsupported CLI silently started a new session", unsupported)
		}
	}
	if _, err := ResumeCommand([]string{"codex"}, "", true); err == nil {
		t.Fatal("missing session silently resumed latest")
	}
}

func TestStartSessionKnowsOnlyAnExplicitCodexResume(t *testing.T) {
	if _, client, id, err := StartSessionCommand([]string{"codex", "resume", "abc", "--model", "m"}); err != nil || client != "codex" || id != "abc" {
		t.Fatalf("explicit resume: %s %s %v", client, id, err)
	}
	if _, client, id, err := StartSessionCommand([]string{"codex"}); err != nil || client != "codex" || id != "" {
		t.Fatalf("new codex session: %s %q %v", client, id, err)
	}
}
