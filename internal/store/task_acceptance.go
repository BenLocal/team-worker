package store

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/benlocal/team-worker/internal/model"
)

type TaskAcceptanceUpdate struct {
	Reviewer string                     `json:"reviewer,omitempty"`
	Required []string                   `json:"required,omitempty"`
	Report   *TaskAcceptanceReportInput `json:"report,omitempty"`
}

type TaskAcceptanceReportInput struct {
	Check    string `json:"check"`
	Outcome  string `json:"outcome"`
	Evidence string `json:"evidence,omitempty"`
	NextAt   string `json:"nextAt,omitempty"`
}

func updateTaskAcceptance(ctx context.Context, q queryer, team string, t model.Task, in TaskAcceptanceUpdate, caller, now string) (*model.TaskAcceptance, error) {
	if t.Status == model.StatusSuperseded {
		return nil, conflictf("Update the acceptance of the replacement task")
	}
	actor, err := taskActor(ctx, q, team, caller)
	if err != nil {
		return nil, err
	}
	var next *model.TaskAcceptance
	if in.Report == nil {
		next, err = setTaskAcceptance(ctx, q, team, t, in, actor, now)
	} else {
		if in.Reviewer != "" || len(in.Required) != 0 {
			return nil, invalidf("Submit the acceptance requirements and a check report separately")
		}
		next, err = reportTaskAcceptance(t, *in.Report, actor, now)
	}
	if err != nil {
		return nil, err
	}
	if err := checkAcceptanceReviewer(ctx, q, team, t, next.Reviewer); err != nil {
		return nil, err
	}
	next.Outcome = acceptanceOutcome(next.Checks)
	if t.Acceptance != nil && t.Acceptance.Outcome == "passed" && next.Outcome != "passed" {
		next.OpenedAt = now
	}
	return next, nil
}

func setTaskAcceptance(ctx context.Context, q queryer, team string, t model.Task, in TaskAcceptanceUpdate, actor, now string) (*model.TaskAcceptance, error) {
	leader, err := leaderInbox(ctx, q, team)
	if err != nil {
		return nil, err
	}
	if actor != OperatorInbox && actor != leader {
		return nil, conflictf("Only the leader or operator may set acceptance requirements")
	}
	if strings.TrimSpace(in.Reviewer) == "" || len(in.Required) == 0 {
		return nil, invalidf("A reviewer and at least one required check are required")
	}
	reviewer, err := taskActor(ctx, q, team, strings.TrimSpace(in.Reviewer))
	if err != nil {
		return nil, err
	}
	previous := map[string]model.TaskAcceptanceCheck{}
	next := &model.TaskAcceptance{Reviewer: reviewer, OpenedAt: now}
	if t.Acceptance != nil {
		next.OpenedAt = t.Acceptance.OpenedAt
		for _, check := range t.Acceptance.Checks {
			previous[check.Name] = check
		}
	}
	seen := map[string]bool{}
	for _, name := range in.Required {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			return nil, invalidf("Required checks must be non-empty and unique")
		}
		seen[name] = true
		check, ok := previous[name]
		if !ok {
			check = model.TaskAcceptanceCheck{Name: name, Outcome: "pending"}
		}
		next.Checks = append(next.Checks, check)
	}
	return next, nil
}

func reportTaskAcceptance(t model.Task, in TaskAcceptanceReportInput, actor, now string) (*model.TaskAcceptance, error) {
	if t.Acceptance == nil {
		return nil, conflictf("Set acceptance requirements before reporting a check")
	}
	if actor != t.Acceptance.Reviewer {
		return nil, conflictf("Only the assigned reviewer may report an acceptance check")
	}
	name := strings.TrimSpace(in.Check)
	index := slices.IndexFunc(t.Acceptance.Checks, func(check model.TaskAcceptanceCheck) bool { return check.Name == name })
	if index < 0 {
		return nil, invalidf("No required acceptance check %q", name)
	}
	if in.Outcome != "pending" && in.Outcome != "passed" && in.Outcome != "failed" {
		return nil, invalidf("Acceptance outcome must be pending, passed or failed")
	}
	evidence := strings.TrimSpace(in.Evidence)
	if in.Outcome != "pending" && evidence == "" {
		return nil, invalidf("A passed or failed check requires evidence")
	}
	nextAt := ""
	if in.NextAt != "" {
		at, err := time.Parse(time.RFC3339, in.NextAt)
		if err != nil || in.Outcome == "passed" {
			return nil, invalidf("Next check must be an RFC3339 time for a pending or failed check")
		}
		nextAt = at.UTC().Format(time.RFC3339)
	}
	current := t.Acceptance.Checks[index]
	if current.Outcome == in.Outcome && current.Evidence == evidence && current.NextAt == nextAt && current.ReportedBy == actor {
		result := *t.Acceptance
		return &result, nil
	}
	result := *t.Acceptance
	result.Checks = slices.Clone(result.Checks)
	result.Checks[index] = model.TaskAcceptanceCheck{
		Name: name, Outcome: in.Outcome, Evidence: evidence, NextAt: nextAt, ReportedBy: actor, ReportedAt: now,
	}
	return &result, nil
}

func checkAcceptanceReviewer(ctx context.Context, q queryer, team string, t model.Task, reviewer string) error {
	if t.Owner == reviewer || t.LockedBy == reviewer {
		return conflictf("The task executor cannot be its acceptance reviewer")
	}
	if t.Owner == "" || reviewer == OperatorInbox {
		return nil
	}
	members, err := listMembers(ctx, q, team)
	if err != nil {
		return err
	}
	for _, member := range members {
		if member.InboxName() == reviewer && (member.Name == t.Owner || member.Name == t.LockedBy) {
			return conflictf("The task executor cannot be its acceptance reviewer")
		}
	}
	return nil
}

func acceptanceOutcome(checks []model.TaskAcceptanceCheck) string {
	outcome := "passed"
	for _, check := range checks {
		if check.Outcome == "failed" {
			return "failed"
		}
		if check.Outcome != "passed" {
			outcome = "pending"
		}
	}
	return outcome
}
