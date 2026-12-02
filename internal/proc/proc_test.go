package proc

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benlocal/team-worker/internal/model"
)

func TestProbe(t *testing.T) {
	self := os.Getpid()
	cases := []struct {
		name  string
		agent model.Agent
		alive bool
		known bool
	}{
		{"app-server alive", model.Agent{Backend: model.BackendAppServer, PID: self}, true, true},
		{"app-server no pid", model.Agent{Backend: model.BackendAppServer}, false, false},
		{"subprocess alive", model.Agent{Backend: "subprocess", PID: self}, true, true},
		{"tmux removed", model.Agent{Backend: "tmux", Target: "%0", PID: self}, false, true},
		{"unknown backend", model.Agent{Backend: "other", PID: self}, false, false},
	}
	for _, tc := range cases {
		alive, known := Probe(tc.agent)
		if alive != tc.alive || known != tc.known {
			t.Errorf("%s: Probe = (%v, %v), want (%v, %v)", tc.name, alive, known, tc.alive, tc.known)
		}
	}
}

func TestScreen(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "agent.log")
	var lines []string
	for i := 0; i < 80; i++ {
		lines = append(lines, "line")
	}
	lines[len(lines)-1] = "last-line"
	if err := os.WriteFile(logPath, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := Screen(model.Agent{Backend: model.BackendAppServer, Target: logPath}, 0)
	if err != nil {
		t.Fatalf("Screen failed: %v", err)
	}
	if !strings.HasSuffix(out, "last-line") {
		t.Fatalf("expected last-line at end of screen, got %q", out)
	}
}

func TestScreenNegativeHistory(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "agent.log")
	if err := os.WriteFile(logPath, []byte(strings.Repeat("line\n", 80)+"last-line"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := Screen(model.Agent{Backend: model.BackendAppServer, Target: logPath}, -100)
	if err != nil {
		t.Fatalf("Screen failed: %v", err)
	}
	if got := strings.Count(out, "\n") + 1; got != 50 || !strings.HasSuffix(out, "last-line") {
		t.Fatalf("Screen(-100) returned %d lines, want the default 50 ending in last-line", got)
	}
	// Very large history must not overflow 50+history into a negative slice index.
	out, err = Screen(model.Agent{Backend: model.BackendAppServer, Target: logPath}, math.MaxInt)
	if err != nil {
		t.Fatalf("Screen(MaxInt) failed: %v", err)
	}
	if got := strings.Count(out, "\n") + 1; got != 81 || !strings.HasSuffix(out, "last-line") {
		t.Fatalf("Screen(MaxInt) returned %d lines, want all 81 lines", got)
	}
}
