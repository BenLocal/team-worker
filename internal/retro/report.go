package retro

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/store"
)

type turnKey struct{ agent, run, turn string }

func Build(team, day, zone string, from, to time.Time, data store.RetroInputs, turns []model.RetroTurn, findings []model.RetroFinding, ended int) model.RetroReport {
	r := model.RetroReport{
		Team: team, Day: day, Timezone: zone, Metrics: map[string]model.RetroMetric{}, Findings: []model.RetroFinding{},
		Suggestions: []string{}, TaskUsage: map[string]model.RetroUsage{},
	}
	links := map[turnKey][]string{}
	tasks := map[string]model.Task{}
	for _, t := range data.Tasks {
		if t.Kind != "goal" {
			tasks[t.ID] = t
		}
	}
	for _, o := range data.Observations {
		key := turnKey{o.Agent, o.RunID, o.TurnID}
		if !slices.Contains(links[key], o.TaskID) {
			links[key] = append(links[key], o.TaskID)
		}
	}
	var total model.RetroUsage
	var observed, tools, steering, compactions, linkedTurns int
	var rawToolBytes int64
	firstTool := map[string]string{}
	taskTurns := map[string]int{}
	taskModels := map[string]string{}
	var longTurns []model.RetroFinding
	for _, turn := range turns {
		tools += turn.Tools
		steering += turn.Steers
		compactions += turn.Compacted
		rawToolBytes += turn.ToolBytes
		total.Add(turn.Usage)
		if turn.TurnID == "" {
			r.UnknownUsage.Add(turn.Usage)
			continue
		}
		observed++
		if seconds, ok := secondsBetween(turn.StartedAt, turn.EndedAt); ok && seconds >= 600 {
			longTurns = append(longTurns, model.RetroFinding{
				Kind: "long-turn", Detail: fmt.Sprintf("%.0f seconds elapsed", seconds), RunID: turn.RunID,
				TurnID: turn.TurnID, Agent: turn.Agent, Count: 1, Bytes: turn.ToolBytes,
			})
		}
		ids := links[turnKey{turn.Agent, turn.RunID, turn.TurnID}]
		switch len(ids) {
		case 0:
			r.UnknownUsage.Add(turn.Usage)
		case 1:
			linkedTurns++
			id := ids[0]
			taskTurns[id]++
			if _, ok := secondsBetween(tasks[id].StartedAt, turn.FirstTool); ok && (firstTool[id] == "" || turn.FirstTool < firstTool[id]) {
				firstTool[id] = turn.FirstTool
			}
			if turn.Usage.Turns != 0 {
				u := r.TaskUsage[id]
				u.Add(turn.Usage)
				r.TaskUsage[id] = u
				if prior, ok := taskModels[id]; !ok || prior == turn.Model {
					taskModels[id] = turn.Model
				} else {
					taskModels[id] = ""
				}
			}
		default:
			linkedTurns++
			r.SharedUsage.Add(turn.Usage)
		}
	}
	put := func(name string, n int) { r.Metrics[name] = model.RetroMetric{Value: float64(n), Samples: 1} }
	put("runs_ended", ended)
	put("turns", observed)
	put("linked_turns", linkedTurns)
	put("tool_calls", tools)
	put("steers", steering)
	put("compactions", compactions)
	r.Metrics["input_tokens"] = model.RetroMetric{Value: float64(total.Input), Samples: total.Turns}
	r.Metrics["output_tokens"] = model.RetroMetric{Value: float64(total.Output), Samples: total.Turns}
	r.Metrics["cached_input_tokens"] = model.RetroMetric{Value: float64(total.Cached), Samples: total.Turns}
	r.Metrics["tool_output_bytes"] = model.RetroMetric{Value: float64(rawToolBytes), Samples: tools}
	if len(r.TaskUsage) > 0 {
		var input int64
		for _, u := range r.TaskUsage {
			input += u.Input
		}
		r.Metrics["input_tokens_per_linked_task"] = model.RetroMetric{Value: float64(input) / float64(len(r.TaskUsage)), Samples: len(r.TaskUsage)}
	}
	completed := map[string]string{}
	claims := map[string]int{}
	var failures, nudges, escalations, crashes, reassigned int
	for _, event := range data.Events {
		var p struct {
			Type   string `json:"type"`
			TaskID string `json:"taskId"`
			Task   string `json:"task_id"`
			To     string `json:"to"`
			Kind   string `json:"kind"`
		}
		if json.Unmarshal([]byte(event.Body), &p) != nil {
			continue
		}
		switch {
		case event.Kind == "retro-task-status" && p.To == "in_progress":
			claims[p.TaskID]++
		case event.Kind == "retro-acceptance-failed":
			failures++
		case event.Kind == "retro-task-reassigned":
			reassigned++
		case event.Kind == "retro-nudge":
			nudges++
			if strings.Contains(p.Kind, "escalation") {
				escalations++
			}
		case p.Type == "TaskCompleted":
			completed[p.Task] = event.At
		case p.Type == "WorkerCrash":
			crashes++
		}
	}
	put("acceptance_failures", failures)
	put("nudges", nudges)
	put("nudge_escalations", escalations)
	put("worker_crashes", crashes)
	put("automatic_reassignments", reassigned)
	var lead, queue, execution, waited, first, turnsPerTask []float64
	var queueShare, waitShare, executionShare float64
	var shares int
	modelInputs := map[string][]float64{}
	var active, superseded, reached, reclaims int
	for _, t := range tasks {
		if t.Status == model.StatusInProgress {
			active++
		}
		if claims[t.ID] > 1 {
			reclaims++
		}
		if t.Status == model.StatusSuperseded && inWindow(t.UpdatedAt, from, to) {
			superseded++
		}
		done, ok := completed[t.ID]
		if !ok {
			continue
		}
		reached++
		if n, ok := taskTurns[t.ID]; ok {
			turnsPerTask = append(turnsPerTask, float64(n))
		}
		if name := taskModels[t.ID]; name != "" {
			modelInputs[name] = append(modelInputs[name], float64(r.TaskUsage[t.ID].Input))
		}
		if n, ok := secondsBetween(t.CreatedAt, done); ok {
			lead = append(lead, n)
		}
		if n, ok := secondsBetween(t.CreatedAt, t.StartedAt); ok {
			queue = append(queue, n)
		}
		if n, ok := secondsBetween(t.StartedAt, done); ok {
			wait := min(n, recordedWait(t.Progress, done))
			execution = append(execution, n-wait)
			waited = append(waited, wait)
			if q, ok := secondsBetween(t.CreatedAt, t.StartedAt); ok && q+n > 0 {
				shares++
				queueShare += q / (q + n)
				waitShare += wait / (q + n)
				executionShare += (n - wait) / (q + n)
			}
		}
		if n, ok := secondsBetween(t.StartedAt, firstTool[t.ID]); ok {
			first = append(first, n)
		}
	}
	put("completed_tasks", reached)
	put("in_progress_at_capture", active)
	put("superseded_tasks", superseded)
	put("tasks_claimed_more_than_once", reclaims)
	if shares > 0 {
		r.Metrics["task_queue_share"] = model.RetroMetric{Value: queueShare / float64(shares), Samples: shares}
		r.Metrics["task_recorded_wait_share"] = model.RetroMetric{Value: waitShare / float64(shares), Samples: shares}
		r.Metrics["task_execution_estimate_share"] = model.RetroMetric{Value: executionShare / float64(shares), Samples: shares}
	}
	if data.ChargeReports > 0 {
		r.Metrics["completed_tasks_per_reported_dollar"] = model.RetroMetric{Value: 100 * float64(reached) / data.ReportedCents, Samples: data.ChargeReports}
	}
	if n := superseded + reached; n > 0 {
		r.Metrics["superseded_share"] = model.RetroMetric{Value: float64(superseded) / float64(n), Samples: n}
	}
	quantiles(r.Metrics, "task_lead_seconds", lead)
	quantiles(r.Metrics, "task_queue_seconds", queue)
	quantiles(r.Metrics, "task_execution_estimate_seconds", execution)
	quantiles(r.Metrics, "task_recorded_wait_seconds", waited)
	quantiles(r.Metrics, "first_observed_tool_seconds", first)
	quantiles(r.Metrics, "observed_turns_per_task", turnsPerTask)

	var cpAlerts, cpEscalated, cpPassed, cpFailed, cpInconclusive int
	var ack []float64
	for _, cp := range data.Checkpoints {
		if inWindow(cp.LeaderAlertAt, from, to) {
			cpAlerts++
		}
		if inWindow(cp.OperatorAlertAt, from, to) {
			cpEscalated++
		}
		if inWindow(cp.CompletedAt, from, to) {
			switch cp.Outcome {
			case "passed":
				cpPassed++
			case "failed":
				cpFailed++
			case "inconclusive":
				cpInconclusive++
			}
		}
		if inWindow(cp.AcknowledgedAt, from, to) {
			if n, ok := secondsBetween(cp.NotifiedAt, cp.AcknowledgedAt); ok {
				ack = append(ack, n)
			}
		}
	}
	put("checkpoint_timeouts", cpAlerts)
	put("checkpoint_operator_alerts", cpEscalated)
	put("checkpoint_passed", cpPassed)
	put("checkpoint_failed", cpFailed)
	put("checkpoint_inconclusive", cpInconclusive)
	quantiles(r.Metrics, "checkpoint_ack_seconds", ack)

	if len(findings) > 0 {
		r.Suggestions = append(r.Suggestions, "Review the repeated command samples. Reuse verified paths or limit tool output when the extra calls add no evidence.")
	}
	if steering > 0 {
		r.Suggestions = append(r.Suggestions, "Review turns that received steer. Keep routine updates queued and reserve interruptions for time-sensitive work.")
	}
	if escalations+cpAlerts+reclaims > 0 {
		r.Suggestions = append(r.Suggestions, "Review timed-out checkpoints and repeatedly claimed tasks. Split independently verifiable work and name a fallback owner.")
	}
	if len(r.Suggestions) < 3 && len(longTurns) > 0 {
		r.Suggestions = append(r.Suggestions, "Review the long turns and test a smaller batch with the same acceptance checks.")
	}
	if len(r.Suggestions) < 3 {
		if recommendation := modelComparison(modelInputs); recommendation != "" {
			r.Suggestions = append(r.Suggestions, recommendation)
		}
	}
	r.Findings = append(r.Findings, findings...)
	r.Findings = append(r.Findings, longTurns...)
	r.Findings = r.Findings[:min(5, len(r.Findings))]
	return r
}

func modelComparison(samples map[string][]float64) string {
	type cohort struct {
		name   string
		median float64
		n      int
	}
	var cohorts []cohort
	for name, values := range samples {
		if len(values) < 5 {
			continue
		}
		slices.Sort(values)
		cohorts = append(cohorts, cohort{name, values[(len(values)-1)/2], len(values)})
	}
	slices.SortFunc(cohorts, func(a, b cohort) int {
		if a.median != b.median {
			if a.median < b.median {
				return -1
			}
			return 1
		}
		return strings.Compare(a.name, b.name)
	})
	if len(cohorts) < 2 || cohorts[0].median >= cohorts[len(cohorts)-1].median {
		return ""
	}
	a, b := cohorts[0], cohorts[len(cohorts)-1]
	return fmt.Sprintf("Compare profiles for %s and %s on the same task and acceptance criteria. Completed samples used a median %.0f input tokens (n=%d) and %.0f (n=%d), respectively.", a.name, b.name, a.median, a.n, b.median, b.n)
}

func quantiles(m map[string]model.RetroMetric, name string, samples []float64) {
	if len(samples) == 0 {
		return
	}
	slices.Sort(samples)
	for _, q := range []struct {
		suffix string
		value  float64
	}{{"_p50", .5}, {"_p90", .9}} {
		i := int(math.Ceil(float64(len(samples))*q.value)) - 1
		m[name+q.suffix] = model.RetroMetric{Value: samples[i], Samples: len(samples)}
	}
}

func secondsBetween(start, end string) (float64, bool) {
	x, e1 := time.Parse(time.RFC3339Nano, start)
	y, e2 := time.Parse(time.RFC3339Nano, end)
	return y.Sub(x).Seconds(), e1 == nil && e2 == nil && !y.Before(x)
}

func recordedWait(progress []model.TaskProgress, done string) float64 {
	var wait float64
	since := ""
	for _, p := range progress {
		if _, ok := secondsBetween(p.ReportedAt, done); !ok {
			continue
		}
		if p.State == "waiting" && since == "" {
			since = p.ReportedAt
		} else if p.State != "waiting" && since != "" {
			if n, ok := secondsBetween(since, p.ReportedAt); ok {
				wait += n
			}
			since = ""
		}
	}
	if n, ok := secondsBetween(since, done); ok {
		wait += n
	}
	return wait
}

func inWindow(raw string, from, to time.Time) bool {
	at, err := time.Parse(time.RFC3339Nano, raw)
	return err == nil && !at.Before(from) && at.Before(to)
}

func Markdown(r model.RetroReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Team retro %s · %s\n\nCalendar timezone: %s\n\n", r.Team, r.Day, r.Timezone)
	b.WriteString("## Metrics\n\n| Metric | Value | Samples | Previous day |\n|---|---:|---:|---:|\n")
	names := make([]string, 0, len(r.Metrics))
	for name := range r.Metrics {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		m := r.Metrics[name]
		previous := "—"
		if p, ok := r.Previous[name]; ok && p.Samples > 0 {
			previous = fmt.Sprintf("%.2f (n=%d)", p.Value, p.Samples)
		}
		fmt.Fprintf(&b, "| %s | %.2f | %d | %s |\n", name, m.Value, m.Samples, previous)
	}
	fmt.Fprintf(&b, "\nShared input tokens: %d. Unattributed input tokens: %d.\n", r.SharedUsage.Input, r.UnknownUsage.Input)
	if len(r.TaskUsage) > 0 {
		b.WriteString("\n## Task token usage\n\n| Task | Input | Output | Cached input | Observed turns |\n|---|---:|---:|---:|---:|\n")
		tasks := make([]string, 0, len(r.TaskUsage))
		for id := range r.TaskUsage {
			tasks = append(tasks, id)
		}
		slices.Sort(tasks)
		for _, id := range tasks {
			u := r.TaskUsage[id]
			fmt.Fprintf(&b, "| %s | %d | %d | %d | %d |\n", id, u.Input, u.Output, u.Cached, u.Turns)
		}
	}
	if len(r.Findings) > 0 {
		b.WriteString("\n## Observations\n")
		for _, f := range r.Findings {
			detail := strings.Map(func(c rune) rune {
				if unicode.IsControl(c) {
					return ' '
				}
				return c
			}, f.Detail)
			fmt.Fprintf(&b, "\n- %s by %s, run %s, turn %s, %d occurrence(s), %d output bytes\n\n      %s\n",
				f.Kind, f.Agent, f.RunID, f.TurnID, f.Count, f.Bytes, detail)
		}
	}
	if len(r.Suggestions) > 0 {
		b.WriteString("\n## Proposed changes\n\n")
		for _, s := range r.Suggestions {
			fmt.Fprintf(&b, "- %s\n", s)
		}
	}
	if len(r.Changes) > 0 {
		b.WriteString("\n## Change verification\n\n")
		for _, c := range r.Changes {
			fmt.Fprintf(&b, "- %s (%s) measured %.2f against a target of %.2f. %s.\n",
				c.ID, c.Metric, c.Result, c.Target, c.State)
			if c.State == "rollback_required" {
				fmt.Fprintf(&b, "  Rollback: %s\n", c.Rollback)
			}
		}
	}
	return b.String()
}
