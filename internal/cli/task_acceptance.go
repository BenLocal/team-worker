package cli

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/benlocal/team-worker/internal/config"
	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/store"
)

func (a *app) taskAcceptanceCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "acceptance", Short: "Configure and report business acceptance checks"}
	run := func(in *store.TaskAcceptanceUpdate) func(*cobra.Command, []string) error {
		return func(cmd *cobra.Command, args []string) error {
			task, err := a.client().UpdateTask(cmd.Context(), args[0], args[1], store.UpdateTaskInput{
				Acceptance: in,
				Caller:     config.IdentityFromEnv().AgentName,
			})
			if err != nil {
				return a.fail(err)
			}
			a.emit(task, func(w io.Writer) {
				fmt.Fprintf(w, "OK Acceptance updated for %s\n", task.ID)
				printTaskAcceptance(w, task.Acceptance)
			})
			return nil
		}
	}

	var spec store.TaskAcceptanceUpdate
	set := &cobra.Command{Use: "set TEAM TASK_ID", Short: "Set the reviewer and required checks", Args: cobra.ExactArgs(2), RunE: run(&spec)}
	set.Flags().StringVar(&spec.Reviewer, "reviewer", "", "Reviewer member or operator")
	set.Flags().StringArrayVar(&spec.Required, "require", nil, "Required check (repeatable)")

	var report store.TaskAcceptanceReportInput
	reportCmd := &cobra.Command{Use: "report TEAM TASK_ID", Short: "Report the outcome of a required check", Args: cobra.ExactArgs(2), RunE: run(&store.TaskAcceptanceUpdate{Report: &report})}
	reportCmd.Flags().StringVar(&report.Check, "check", "", "Exact name of the required check")
	reportCmd.Flags().StringVar(&report.Outcome, "outcome", "", "Check outcome: pending, passed or failed")
	reportCmd.Flags().StringVar(&report.Evidence, "evidence", "", "Evidence location or reason the check is pending")
	reportCmd.Flags().StringVar(&report.NextAt, "next-at", "", "Next time to check in RFC3339")
	cmd.AddCommand(set, reportCmd)
	return cmd
}

func printTaskAcceptance(w io.Writer, acceptance *model.TaskAcceptance) {
	if acceptance == nil {
		return
	}
	fmt.Fprintf(w, "  Acceptance: %s · reviewer %s\n", acceptance.Outcome, acceptance.Reviewer)
	for _, check := range acceptance.Checks {
		fmt.Fprintf(w, "    [%s] %s\n", check.Outcome, check.Name)
		if check.Evidence != "" {
			fmt.Fprintf(w, "      Evidence: %s\n", check.Evidence)
		}
		if check.NextAt != "" {
			fmt.Fprintf(w, "      Next check: %s\n", check.NextAt)
		}
	}
}
