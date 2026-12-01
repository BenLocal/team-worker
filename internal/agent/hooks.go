package agent

import (
	"fmt"
	"strings"
)

// Hook timing. The Stop hook waits for new work this long before letting
// the agent go idle; the CLI's hook timeout must exceed it.
const (
	WorkerStopWait = 300
	LeaderStopWait = 600
)

// hookCommands are the team-worker hook commands for one agent, by event.
func hookCommands(workerBin, team, agentName string, leader bool) (cmds map[string]string, stopTimeout int) {
	role, wait := "worker", WorkerStopWait
	if leader {
		role, wait = "leader", LeaderStopWait
	}
	cmds = map[string]string{}
	for _, event := range []string{"stop", "post-tool-use", "session-start"} {
		cmds[event] = strings.Join([]string{shellQuote(workerBin), "hook", event, "--team", shellQuote(team),
			"--agent", shellQuote(agentName), "--role", role}, " ")
	}
	return cmds, wait + 60
}

// CodexHookOverrides are `-c` arguments declaring the team-worker hooks for
// Codex.
func CodexHookOverrides(workerBin, team, agentName string, leader bool) []string {
	cmds, stopTimeout := hookCommands(workerBin, team, agentName, leader)
	entry := func(matcher, cmd string, timeout int) string {
		m := ""
		if matcher != "" {
			m = "matcher=" + tomlString(matcher) + ","
		}
		return fmt.Sprintf("[{%shooks=[{type=\"command\",command=%s,timeout=%d}]}]", m, tomlString(cmd), timeout)
	}
	return []string{
		"-c", "hooks.Stop=" + entry("", cmds["stop"], stopTimeout),
		"-c", "hooks.PostToolUse=" + entry("*", cmds["post-tool-use"], 15),
		"-c", "hooks.SessionStart=" + entry("startup|resume|clear|compact", cmds["session-start"], 15),
	}
}

// tomlString writes s as a TOML basic string.
func tomlString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
