package cli

import (
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/benlocal/team-worker/internal/model"
)

func (a *app) scheduleCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "schedule", Short: "Manage recurring team actions"}
	cmd.AddCommand(a.scheduleCreateCmd())
	cmd.AddCommand(&cobra.Command{Use: "list TEAM", Short: "List recurring schedules", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			items, err := a.client().ListSchedules(cmd.Context(), args[0])
			if err != nil {
				return a.fail(err)
			}
			a.emit(items, func(w io.Writer) {
				tw := newTable(w, "NAME", "ENABLED", "CRON", "TIME ZONE", "NEXT RUN", "LAST ERROR")
				for _, item := range items {
					row(tw, item.Name, fmt.Sprint(item.Enabled), item.Cron, item.Timezone, item.NextRunAt.Format(time.RFC3339), item.LastError)
				}
				tw.Flush()
			})
			return nil
		}})
	for _, command := range []string{"show", "pause", "resume", "delete"} {
		cmd.AddCommand(&cobra.Command{Use: command + " TEAM NAME", Args: cobra.ExactArgs(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				ctx, c := cmd.Context(), a.client()
				var item model.Schedule
				var err error
				switch command {
				case "show":
					item, err = c.GetSchedule(ctx, args[0], args[1])
				case "pause", "resume":
					item, err = c.SetScheduleEnabled(ctx, args[0], args[1], command == "resume")
				case "delete":
					out, err := c.DeleteSchedule(ctx, args[0], args[1])
					if err != nil {
						return a.fail(err)
					}
					a.emit(out, func(w io.Writer) { fmt.Fprintf(w, "Deleted schedule %s\n", args[1]) })
					return nil
				}
				if err != nil {
					return a.fail(err)
				}
				a.emitSchedule(item)
				return nil
			}})
	}
	return cmd
}

func (a *app) scheduleCreateCmd() *cobra.Command {
	var spec model.ScheduleSpec
	var action, subject, description, owner, to, text, profile, cwd, member, user string
	cmd := &cobra.Command{Use: "create TEAM NAME", Short: "Register a recurring action", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			spec.Name = args[1]
			switch action {
			case "task":
				spec.Action.Task = &model.ScheduleTask{Subject: subject, Description: description, Owner: owner}
			case "message":
				spec.Action.Message = &model.ScheduleMessage{To: to, Content: text}
			case "prompt":
				spec.Action.Prompt = &model.SchedulePrompt{Profile: profile, Text: text, Cwd: cwd}
			case "reflection":
				spec.Action.Reflection = &model.ScheduleReflection{Member: member, User: user}
			case "retro":
				spec.Action.Retro = &model.ScheduleRetro{}
			default:
				return a.fail(fmt.Errorf("--action must be task, message, prompt, reflection or retro"))
			}
			item, err := a.client().CreateSchedule(cmd.Context(), args[0], spec)
			if err != nil {
				return a.fail(err)
			}
			a.emitSchedule(item)
			return nil
		}}
	flags := cmd.Flags()
	flags.StringVar(&spec.Cron, "cron", "", "Five-field cron expression")
	flags.StringVar(&spec.Timezone, "timezone", "UTC", "IANA timezone or UTC")
	flags.StringVar(&action, "action", "", "Action to run: task, message, prompt, reflection or retro")
	flags.StringVar(&subject, "subject", "", "Subject for a task action")
	flags.StringVar(&description, "description", "", "Description for a task action")
	flags.StringVar(&owner, "owner", "", "Owner for a task action")
	flags.StringVar(&to, "to", "", "Inbox recipient for a message action")
	flags.StringVar(&text, "text", "", "Message or prompt text")
	flags.StringVar(&profile, "profile", "", "Daemon profile for a prompt action")
	flags.StringVar(&cwd, "cwd", "", "Daemon working directory for a prompt action")
	flags.StringVar(&member, "member", "", "Member for a reflection action")
	flags.StringVar(&user, "user", "", "User associated with the member for a reflection action")
	return cmd
}

func (a *app) emitSchedule(item model.Schedule) {
	a.emit(item, func(w io.Writer) {
		fmt.Fprintf(w, "Schedule %s/%s\nEnabled: %t\nCron: %s (%s)\nNext run: %s\n",
			item.Team, item.Name, item.Enabled, item.Cron, item.Timezone, item.NextRunAt.Format(time.RFC3339))
		if item.LastRunAt != nil {
			fmt.Fprintf(w, "Last run: %s\n", item.LastRunAt.Format(time.RFC3339))
		}
		if item.Attempts > 0 {
			fmt.Fprintf(w, "Attempts this occurrence: %d\n", item.Attempts)
		}
		if item.RetryAt != nil {
			fmt.Fprintf(w, "Retry at: %s\n", item.RetryAt.Format(time.RFC3339))
		}
		if item.LastError != "" {
			fmt.Fprintf(w, "Last error: %s\n", item.LastError)
		}
		if item.LastResult != "" {
			fmt.Fprintln(w, item.LastResult)
		}
	})
}
