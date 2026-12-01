package cli

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/benlocal/team-worker/internal/client"
	"github.com/benlocal/team-worker/internal/config"
	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/store"
)

func (a *app) lifecycleCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "lifecycle", Short: "Agent exit, idle and shutdown signals"}
	cmd.AddCommand(a.onExitCmd(), a.idleCmd(), a.requestShutdownCmd(), a.superviseCmd(), a.checkZombiesCmd(),
		a.shutdownReplyCmd("approve-shutdown", "shutdown_approved", "Approve a shutdown request, then exit"),
		a.shutdownReplyCmd("reject-shutdown", "shutdown_rejected", "Reject a shutdown request and keep working"))
	return cmd
}

func (a *app) onExitCmd() *cobra.Command {
	var team, agent, runID string
	var code int
	cmd := &cobra.Command{
		Use:   "on-exit",
		Short: "Record an agent's exit (run automatically by spawn)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// The daemon reads the session files: it saves a Codex session id
			// and records the session's token usage before the exit.
			if _, err := a.client().SyncCosts(cmd.Context(), team, agent); err != nil {
				fmt.Fprintf(a.errOut, "record session usage: %v\n", err)
			}
			// Retried while team-workerd restarts: a lost exit leaves the
			// agent recorded as running until the reaper calls it interrupted.
			var res model.AgentExit
			if err := a.retryDaemon(cmd.Context(), "record exit", func() (err error) {
				res, err = a.client().AgentExitedRun(cmd.Context(), team, agent, runID, code)
				return err
			}); err != nil {
				return a.fail(err)
			}
			a.emit(res, func(w io.Writer) {
				fmt.Fprintf(w, "Agent '%s' exited; %d task(s) returned to pending\n", agent, len(res.Released))
			})
			return nil
		},
	}
	cmd.Flags().StringVarP(&team, "team", "t", "", "Team name")
	cmd.Flags().StringVarP(&agent, "agent", "n", "", "Agent name")
	cmd.Flags().StringVar(&runID, "run-id", os.Getenv("TEAM_WORKER_RUN_ID"), "Agent run id")
	cmd.Flags().IntVar(&code, "code", 0, "Agent exit code")
	cmd.MarkFlagRequired("team")
	cmd.MarkFlagRequired("agent")
	return cmd
}

// sendToLeader sends a message from the calling agent to its team leader.
func (a *app) sendToLeader(cmd *cobra.Command, team string, in store.SendInput) (model.Message, error) {
	leader, err := a.client().Leader(cmd.Context(), team)
	if err != nil {
		return model.Message{}, err
	}
	in.From = config.IdentityFromEnv().AgentName
	in.To = leader.Name
	return a.client().Send(cmd.Context(), team, in)
}

func (a *app) idleCmd() *cobra.Command {
	var lastTask, taskStatus string
	cmd := &cobra.Command{
		Use:   "idle TEAM",
		Short: "Tell the leader this agent has no work",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			content := config.IdentityFromEnv().AgentName + " is idle"
			if lastTask != "" {
				content += fmt.Sprintf(" (last task %s: %s)", lastTask, strings.TrimSpace(taskStatus))
			}
			msg, err := a.sendToLeader(cmd, args[0], store.SendInput{Type: "idle", Content: content})
			if err != nil {
				return a.fail(err)
			}
			a.emit(msg, func(w io.Writer) { fmt.Fprintf(w, "OK Idle notice sent to '%s'\n", msg.To) })
			return nil
		},
	}
	cmd.Flags().StringVar(&lastTask, "last-task", "", "ID of the last task worked on")
	cmd.Flags().StringVar(&taskStatus, "task-status", "", "Status of the last task")
	return cmd
}

func (a *app) requestShutdownCmd() *cobra.Command {
	var reason string
	cmd := &cobra.Command{
		Use:   "request-shutdown TEAM AGENT",
		Short: "Ask an agent to finish up and exit",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			content := "Please finish or hand back your current task, then approve this shutdown and exit."
			if reason != "" {
				content = reason + "\n" + content
			}
			msg, err := a.client().Send(cmd.Context(), args[0], store.SendInput{
				From: config.IdentityFromEnv().AgentName, To: args[1], Type: "shutdown_request", Content: content})
			if err != nil {
				return a.fail(err)
			}
			a.emit(msg, func(w io.Writer) {
				fmt.Fprintf(w, "OK Shutdown requested from '%s' (request: %s)\n", args[1], msg.RequestID)
			})
			return nil
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "Why the agent should stop")
	return cmd
}

func (a *app) shutdownReplyCmd(use string, msgType model.MessageType, short string) *cobra.Command {
	var reason string
	cmd := &cobra.Command{
		Use:   use + " TEAM REQUEST_ID",
		Short: short,
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if msgType == "shutdown_approved" {
				name := config.IdentityFromEnv().AgentName
				ag, err := a.client().GetAgent(cmd.Context(), args[0], name)
				if err == nil {
					_, err = a.client().RequestAgentStop(cmd.Context(), args[0], name, ag.RunID)
				}
				if err != nil && !client.IsNotFound(err) {
					return a.fail(err)
				}
			}
			content := fmt.Sprintf("%s for request %s", strings.ReplaceAll(string(msgType), "_", " "), args[1])
			if reason != "" {
				content += ": " + reason
			}
			msg, err := a.sendToLeader(cmd, args[0], store.SendInput{Type: msgType, Content: content})
			if err != nil {
				return a.fail(err)
			}
			a.emit(msg, func(w io.Writer) { fmt.Fprintf(w, "OK Sent %s to '%s'\n", msgType, msg.To) })
			return nil
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "Optional explanation")
	return cmd
}

func (a *app) agentCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "agent", Short: "Spawned agent processes"}
	cmd.AddCommand(a.agentListCmd(), a.agentStopCmd(), a.agentScreenCmd(), a.agentTranscriptCmd(), a.agentPromptCmd(), a.agentResumeCmd(), a.agentRestoreCmd(), a.agentProtocolCmd())
	return cmd
}

func aliveLabel(ag model.Agent) string {
	switch {
	case ag.Status == model.AgentExited:
		return "exited"
	case ag.Alive == nil:
		return "unknown"
	case *ag.Alive:
		return "alive"
	}
	return "dead"
}

// activityLabel is what a running agent's hooks last reported, or "-".
func activityLabel(ag model.Agent) string {
	if ag.Status == model.AgentExited || ag.Activity == "" {
		return "-"
	}
	return string(ag.Activity)
}

func (a *app) agentListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list TEAM",
		Short: "List spawned agents and whether their process is alive",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			agents, err := a.client().ListAgents(cmd.Context(), args[0])
			if err != nil {
				return a.fail(err)
			}
			a.emit(agents, func(w io.Writer) {
				if len(agents) == 0 {
					fmt.Fprintln(w, "No agents spawned")
					return
				}
				tw := newTable(w, "NAME", "STATE", "ACTIVITY", "BACKEND", "TARGET", "PID", "STARTED", "WORKSPACE")
				for _, ag := range agents {
					row(tw, ag.Name, aliveLabel(ag), activityLabel(ag), ag.Backend, ag.Target, fmt.Sprint(ag.PID),
						formatTimestamp(ag.StartedAt), ag.Cwd)
				}
				tw.Flush()
			})
			return nil
		},
	}
}

func (a *app) agentStopCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "stop TEAM NAME",
		Short: "Stop an agent's process and return its tasks to pending",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			res, err := a.client().TerminateAgent(cmd.Context(), args[0], args[1])
			if err != nil {
				return a.fail(err)
			}
			a.emit(res, func(w io.Writer) {
				fmt.Fprintf(w, "OK Stopped '%s'; %d task(s) returned to pending\n", args[1], len(res.Released))
			})
			return nil
		},
	}
}

func (a *app) agentScreenCmd() *cobra.Command {
	var lines int
	cmd := &cobra.Command{
		Use:   "screen TEAM NAME",
		Short: "Print what an agent's output stream (or log) currently shows",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			text, err := a.client().AgentScreen(cmd.Context(), args[0], args[1], lines)
			if err != nil {
				return a.fail(err)
			}
			a.emit(map[string]string{"agent": args[1], "screen": text}, func(w io.Writer) { fmt.Fprint(w, text) })
			return nil
		},
	}
	cmd.Flags().IntVarP(&lines, "lines", "l", 0, "Extra scrollback lines to include")
	return cmd
}

func (a *app) agentTranscriptCmd() *cobra.Command {
	var limit int
	var threadID string
	cmd := &cobra.Command{
		Use:   "transcript TEAM NAME",
		Short: "Print saved conversation history from the transcript database",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			out, err := a.client().AgentTranscript(cmd.Context(), args[0], args[1], threadID, limit)
			if err != nil {
				return a.fail(err)
			}
			a.emit(out, func(w io.Writer) {
				if len(out.Messages) == 0 {
					fmt.Fprintln(w, "No transcript messages recorded.")
					return
				}
				for _, m := range out.Messages {
					fmt.Fprintf(w, "[%s] %s (%s): %s\n", m.CreatedAt, m.Role, m.Kind, strings.TrimSpace(m.Content))
				}
			})
			return nil
		},
	}
	cmd.Flags().IntVarP(&limit, "limit", "n", 50, "Maximum number of messages to show")
	cmd.Flags().StringVar(&threadID, "thread", "", "Filter by Codex thread ID")
	return cmd
}

// zombie is an agent that has run longer than --max-hours; field names
// follow ClawTeam, with the activity its hooks last reported added.
type zombie struct {
	AgentName    string  `json:"agent_name"`
	PID          int     `json:"pid"`
	Backend      string  `json:"backend"`
	SpawnedAt    float64 `json:"spawned_at"`
	RunningHours float64 `json:"running_hours"`
	Activity     string  `json:"activity,omitempty"`
	ActivityAt   string  `json:"activityAt,omitempty"`
}

func (a *app) checkZombiesCmd() *cobra.Command {
	var team string
	var maxHours float64
	cmd := &cobra.Command{
		Use:   "check-zombies [TEAM]",
		Short: "Warn about agents whose current run has lasted longer than --max-hours",
		Long: "Lists agents whose process is alive and whose current run started more than --max-hours\n" +
			"ago, with the activity their hooks last reported. Exits 1 when it finds any. Agents\n" +
			"that sit at their prompt with a task in progress are handled by the daemon's stuck\n" +
			"check; this catches agents that keep running without finishing.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				team = args[0]
			}
			if team == "" {
				return a.fail(errors.New("Give the team as TEAM or --team"))
			}
			if maxHours <= 0 {
				return a.fail(errors.New("--max-hours must be positive"))
			}
			agents, err := a.client().ListAgents(cmd.Context(), team)
			if err != nil {
				return a.fail(err)
			}
			zombies := findZombies(agents, maxHours, time.Now())
			a.emit(map[string]any{"team": team, "zombies": zombies}, func(w io.Writer) {
				dash := func(s string) string {
					if s == "" {
						return "-"
					}
					return s
				}
				if len(zombies) == 0 {
					fmt.Fprintf(w, "OK No zombie agents detected for team '%s'\n", team)
					return
				}
				fmt.Fprintf(w, "%d agent(s) in team '%s' have run longer than %gh:\n", len(zombies), team, maxHours)
				for _, z := range zombies {
					fmt.Fprintf(w, "  %s  pid=%d  backend=%s  running=%gh  activity=%s\n",
						z.AgentName, z.PID, z.Backend, z.RunningHours, dash(z.Activity))
				}
				fmt.Fprintln(w, "\nCheck them with `agent screen` and stop the stuck ones with `agent stop`.")
			})
			if len(zombies) > 0 {
				return exitError{}
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&team, "team", "t", "", "Team name (same as TEAM)")
	cmd.Flags().Float64Var(&maxHours, "max-hours", 2, "Warn when the current run has lasted longer than this many hours")
	return cmd
}

// findZombies keeps the running agents whose process is alive and whose
// run started more than maxHours before now.
func findZombies(agents []model.Agent, maxHours float64, now time.Time) []zombie {
	out := []zombie{}
	for _, ag := range agents {
		if ag.Status == model.AgentExited || ag.Alive == nil || !*ag.Alive {
			continue
		}
		started, err := time.Parse(time.RFC3339Nano, ag.StartedAt)
		if err != nil {
			continue
		}
		running := now.Sub(started).Hours()
		if running <= maxHours {
			continue
		}
		out = append(out, zombie{
			AgentName:    ag.Name,
			PID:          ag.PID,
			Backend:      ag.Backend,
			SpawnedAt:    float64(started.UnixMilli()) / 1000,
			RunningHours: math.Round(running*10) / 10,
			Activity:     string(ag.Activity),
			ActivityAt:   ag.ActivityAt,
		})
	}
	return out
}
