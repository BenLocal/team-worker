package cli

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/retro"
	"github.com/benlocal/team-worker/internal/store"
)

func (a *app) retroCmd() *cobra.Command {
	root := &cobra.Command{Use: "retro", Short: "Review team workflow and verify applied changes"}
	var day, zone string
	run := &cobra.Command{Use: "run TEAM", Short: "Write and deliver a report for a completed day", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out, err := a.client().RunRetro(cmd.Context(), args[0], day, zone)
			return a.emitRetro(out, err)
		}}
	run.Flags().StringVar(&day, "day", "", "Report day YYYY-MM-DD (default: yesterday)")
	run.Flags().StringVar(&zone, "timezone", "UTC", "IANA timezone for the report day")
	root.AddCommand(run, &cobra.Command{Use: "show TEAM DAY", Short: "Read an existing report", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			out, err := a.client().GetRetro(cmd.Context(), args[0], args[1])
			return a.emitRetro(out, err)
		}})
	root.AddCommand(&cobra.Command{Use: "changes TEAM", Short: "List registered workflow changes", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			out, err := a.client().RetroChanges(cmd.Context(), args[0])
			if err != nil {
				return a.fail(err)
			}
			a.emit(out, func(w io.Writer) {
				for _, c := range out {
					fmt.Fprintf(w, "%s %s %s %.2f → %.2f\n", c.ID, c.State, c.Metric, c.Baseline, c.Target)
				}
			})
			return nil
		}})
	root.AddCommand(a.retroRecordCmd())
	var evidence string
	rollback := &cobra.Command{Use: "rollback TEAM CHANGE", Short: "Record evidence of a completed rollback", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			out, err := a.client().RecordRetroRollback(cmd.Context(), args[0], args[1], checkpointCallerName(""), evidence)
			if err != nil {
				return a.fail(err)
			}
			a.emit(out, func(w io.Writer) { fmt.Fprintf(w, "Recorded rollback for change %s\n", out.ID) })
			return nil
		}}
	rollback.Flags().StringVar(&evidence, "evidence", "", "Evidence that the previous behavior was restored")
	root.AddCommand(rollback)
	return root
}

func (a *app) emitRetro(out model.RetroReport, err error) error {
	if err != nil {
		return a.fail(err)
	}
	a.emit(out, func(w io.Writer) { fmt.Fprint(w, retro.Markdown(out)) })
	return nil
}

func (a *app) retroRecordCmd() *cobra.Command {
	var in store.RetroChangeInput
	cmd := &cobra.Command{Use: "record TEAM", Short: "Register an approved, applied change for measurement", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			in.Caller = checkpointCallerName("")
			if !cmd.Flags().Changed("target") {
				return a.fail(fmt.Errorf("--target is required"))
			}
			out, err := a.client().RecordRetroChange(cmd.Context(), args[0], in)
			if err != nil {
				return a.fail(err)
			}
			a.emit(out, func(w io.Writer) { fmt.Fprintf(w, "Monitoring change %s (%s)\n", out.ID, out.Metric) })
			return nil
		}}
	f := cmd.Flags()
	f.StringVar(&in.PlanID, "plan", "", "Approved plan ID")
	f.StringVar(&in.BaselineDay, "baseline", "", "Date of the baseline report")
	f.StringVar(&in.AppliedDay, "applied", "", "Local date the change was applied")
	f.StringVar(&in.Metric, "metric", "", "Report metric to track")
	f.Float64Var(&in.Target, "target", 0, "Absolute target value for the metric")
	f.IntVar(&in.MinSamples, "min-samples", 1, "Minimum samples in both comparison periods")
	f.StringVar(&in.Change, "change", "", "What changed or its revision")
	f.StringVar(&in.Rollback, "rollback", "", "How to restore the previous behavior")
	return cmd
}
