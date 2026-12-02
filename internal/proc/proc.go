// Package proc checks and stops agent processes.
package proc

import (
	"os"
	"strings"

	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/sysproc"
)

// Probe reports whether an agent's process is alive. known is false when
// the backend cannot be checked, for example an unknown backend.
func Probe(a model.Agent) (alive, known bool) {
	switch a.Backend {
	case model.BackendAppServer, "subprocess":
		if a.PID <= 0 {
			return false, false
		}
		return pidAlive(a.PID), true
	case "tmux":
		// The tmux backend has been removed, so legacy tmux records are never alive.
		return false, true
	}
	return false, false
}

func pidAlive(pid int) bool { return sysproc.Alive(pid) }

// Stop ends an agent's process group.
func Stop(a model.Agent) error {
	switch a.Backend {
	case model.BackendAppServer, "subprocess":
		if a.PID <= 1 {
			return nil
		}
		return sysproc.TerminateGroup(a.PID)
	}
	return nil
}

// Screen returns the tail of an agent's output log. history adds that many
// earlier lines.
func Screen(a model.Agent, history int) (string, error) {
	data, err := os.ReadFile(a.Target)
	if err != nil {
		return "", err
	}
	lines := strings.Split(string(data), "\n")
	h := max(history, 0)
	if len(lines) > 50 && len(lines)-50 > h {
		lines = lines[len(lines)-50-h:]
	}
	return strings.Join(lines, "\n"), nil
}
