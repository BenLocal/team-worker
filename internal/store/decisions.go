package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/benlocal/team-worker/internal/model"
)

// OperatorInbox is the inbox decision requests are delivered to.
const OperatorInbox = "operator"

const (
	maxDecisionSummary = 500
	maxDecisionOptions = 20
	maxOptionKey       = 32
	maxOptionLabel     = 500
)

type CreateDecisionInput struct {
	From        string                 `json:"from"`
	Summary     string                 `json:"summary"`
	Body        string                 `json:"body"`
	Options     []model.DecisionOption `json:"options"`
	Recommended string                 `json:"recommended"`
	HumanOnly   bool                   `json:"humanOnly"`
}

// DecideInput is one decision on a request. Action is approve (with Choice
// when the request has options), reject (Reply is the reason) or answer
// (Reply is the answer).
type DecideInput struct {
	Action    string `json:"action"`
	Choice    string `json:"choice"`
	Reply     string `json:"reply"`
	DecidedBy string `json:"decidedBy"`
}

// The auto_reason, auto_note and auto_attempted columns belonged to the
// removed AI auto review; old databases keep them unused.
const decisionColumns = "id, team, from_name, summary, body, options, recommended, human_only, status, choice, reply, " +
	"decided_by, created_at, decided_at"

func scanDecision(row scanner) (model.DecisionRequest, error) {
	var r model.DecisionRequest
	var options string
	err := row.Scan(&r.ID, &r.Team, &r.From, &r.Summary, &r.Body, &options, &r.Recommended, &r.HumanOnly, &r.Status,
		&r.Choice, &r.Reply, &r.DecidedBy, &r.CreatedAt, &r.DecidedAt)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal([]byte(options), &r.Options); err != nil {
		return r, fmt.Errorf("decision request %s options: %w", r.ID, err)
	}
	if r.Options == nil {
		r.Options = []model.DecisionOption{}
	}
	return r, nil
}

func validateDecisionInput(in *CreateDecisionInput) error {
	if err := validate(in.From, "requester name"); err != nil {
		return err
	}
	in.Summary = strings.TrimSpace(in.Summary)
	if in.Summary == "" {
		return invalidf("Decision request summary must not be empty")
	}
	if strings.ContainsAny(in.Summary, "\r\n") || len(in.Summary) > maxDecisionSummary {
		return invalidf("Decision request summary must be one line of at most %d bytes; put details in the body", maxDecisionSummary)
	}
	if len(in.Body) > MaxPlanLength {
		return invalidf("Decision request body must be text of at most %d bytes", MaxPlanLength)
	}
	if len(in.Options) > maxDecisionOptions {
		return invalidf("A decision request takes at most %d options", maxDecisionOptions)
	}
	seen := map[string]bool{}
	for i := range in.Options {
		o := &in.Options[i]
		o.Key, o.Label = strings.TrimSpace(o.Key), strings.TrimSpace(o.Label)
		if o.Key == "" || len(o.Key) > maxOptionKey || strings.ContainsAny(o.Key, " \t\r\n=") {
			return invalidf("Option key '%s' must be 1-%d characters without spaces or '='", o.Key, maxOptionKey)
		}
		if o.Label == "" || len(o.Label) > maxOptionLabel {
			return invalidf("Option '%s' needs a label of at most %d bytes", o.Key, maxOptionLabel)
		}
		if seen[o.Key] {
			return invalidf("Option key '%s' is used twice", o.Key)
		}
		seen[o.Key] = true
	}
	in.Recommended = strings.TrimSpace(in.Recommended)
	if in.Recommended != "" && !seen[in.Recommended] {
		return invalidf("Recommended option '%s' is not one of the options", in.Recommended)
	}
	return nil
}

// CreateDecisionRequest stores a pending request and tells the operator in
// the same transaction.
func (s *Store) CreateDecisionRequest(ctx context.Context, team string, in CreateDecisionInput) (model.DecisionRequest, error) {
	if err := validateDecisionInput(&in); err != nil {
		return model.DecisionRequest{}, err
	}
	if in.Options == nil {
		in.Options = []model.DecisionOption{}
	}
	options, err := json.Marshal(in.Options)
	if err != nil {
		return model.DecisionRequest{}, err
	}
	r := model.DecisionRequest{ID: randomHex(12), Team: team, From: in.From, Summary: in.Summary, Body: in.Body,
		Options: in.Options, Recommended: in.Recommended, HumanOnly: in.HumanOnly, Status: model.DecisionPending,
		CreatedAt: s.timestamp()}
	err = s.write(ctx, func(tx *sql.Tx) error {
		if err := requireTeam(ctx, tx, team); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO decision_requests
			(team, id, from_name, summary, body, options, recommended, human_only, status, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			team, r.ID, r.From, r.Summary, r.Body, string(options), r.Recommended, r.HumanOnly, r.Status, r.CreatedAt); err != nil {
			return err
		}
		return deliver(ctx, tx, team, OperatorInbox, model.Message{Type: "decision_request", From: r.From, To: OperatorInbox,
			RequestID: r.ID, Timestamp: r.CreatedAt, Summary: r.Summary, Content: requestText(r)})
	})
	return r, err
}

// requestText is the operator's message for a new request.
func requestText(r model.DecisionRequest) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Decision request %s from %s: %s\n", r.ID, r.From, r.Summary)
	if r.HumanOnly {
		b.WriteString("(human decision only)\n")
	}
	if r.Body != "" {
		fmt.Fprintf(&b, "\n%s\n", strings.TrimRight(r.Body, "\n"))
	}
	if len(r.Options) > 0 {
		b.WriteString("\nOptions:\n")
		for _, o := range r.Options {
			mark := ""
			if o.Key == r.Recommended {
				mark = " (recommended)"
			}
			fmt.Fprintf(&b, "- %s: %s%s\n", o.Key, o.Label, mark)
		}
	}
	fmt.Fprintf(&b, "\nDecide with `team-worker request decide %s %s --choice <key> | --reject -m <reason> | --reply <text>`, or on the board.",
		r.Team, r.ID)
	return b.String()
}

// DecideRequest records the operator's decision and tells the requester in
// the same transaction. Only a pending request can be decided.
func (s *Store) DecideRequest(ctx context.Context, team, id string, in DecideInput) (model.DecisionRequest, error) {
	if err := validate(in.DecidedBy, "decider name"); err != nil {
		return model.DecisionRequest{}, err
	}
	if len(in.Reply) > MaxPlanLength {
		return model.DecisionRequest{}, invalidf("Reply must be text of at most %d bytes", MaxPlanLength)
	}
	in.Choice, in.Reply = strings.TrimSpace(in.Choice), strings.TrimSpace(in.Reply)
	var r model.DecisionRequest
	err := s.write(ctx, func(tx *sql.Tx) error {
		var err error
		if r, err = getDecision(ctx, tx, team, id); err != nil {
			return err
		}
		members, err := listMembers(ctx, tx, team)
		if err != nil {
			return err
		}
		for _, m := range members {
			if m.Name == in.DecidedBy {
				return conflictf("Decision requests are decided by the operator; '%s' is a member of team '%s'", in.DecidedBy, team)
			}
		}
		if r.Status != model.DecisionPending {
			return conflictf("Decision request '%s' is already %s by %s", id, r.Status, r.DecidedBy)
		}
		status, err := decisionStatus(r, in)
		if err != nil {
			return err
		}
		r.Status, r.Choice, r.Reply, r.DecidedBy, r.DecidedAt = status, in.Choice, in.Reply, in.DecidedBy, s.timestamp()
		if _, err := tx.ExecContext(ctx, `UPDATE decision_requests SET status = ?, choice = ?, reply = ?, decided_by = ?,
			decided_at = ? WHERE team = ? AND id = ?`,
			r.Status, r.Choice, r.Reply, r.DecidedBy, r.DecidedAt, team, id); err != nil {
			return err
		}
		inbox, err := resolveInbox(ctx, tx, team, r.From, "")
		if err != nil {
			return err
		}
		msg := model.Message{Type: "decision_result", From: r.DecidedBy, To: inbox, RequestID: r.ID, Timestamp: r.DecidedAt,
			Summary: r.Summary, Status: string(r.Status), Choice: r.Choice, Feedback: r.Reply, Content: resultText(r)}
		return deliver(ctx, tx, team, inbox, msg)
	})
	return r, err
}

// decisionStatus checks in against r and returns the status it leads to.
func decisionStatus(r model.DecisionRequest, in DecideInput) (model.DecisionStatus, error) {
	switch in.Action {
	case "approve":
		if len(r.Options) == 0 {
			if in.Choice != "" {
				return "", invalidf("Decision request '%s' has no options to choose from", r.ID)
			}
		} else if r.OptionLabel(in.Choice) == "" {
			keys := make([]string, len(r.Options))
			for i, o := range r.Options {
				keys[i] = o.Key
			}
			return "", invalidf("Choose one of the options: %s", strings.Join(keys, ", "))
		}
		return model.DecisionApproved, nil
	case "reject":
		if in.Choice != "" {
			return "", invalidf("A rejection takes no choice")
		}
		if in.Reply == "" {
			return "", invalidf("A rejection needs a reason")
		}
		return model.DecisionRejected, nil
	case "answer":
		if in.Choice != "" {
			return "", invalidf("An answer takes no choice; approve to choose an option")
		}
		if in.Reply == "" {
			return "", invalidf("An answer must not be empty")
		}
		return model.DecisionAnswered, nil
	}
	return "", invalidf("Invalid action '%s'; use approve, reject or answer", in.Action)
}

// resultText is the requester's message for a decision.
func resultText(r model.DecisionRequest) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Decision request %s (%s): %s by %s\n", r.ID, r.Summary, decisionLine(r), r.DecidedBy)
	if r.Reply != "" {
		label := "Note"
		switch r.Status {
		case model.DecisionRejected:
			label = "Reason"
		case model.DecisionAnswered:
			label = "Answer"
		}
		fmt.Fprintf(&b, "%s: %s\n", label, r.Reply)
	}
	return strings.TrimRight(b.String(), "\n")
}

func decisionLine(r model.DecisionRequest) string {
	if r.Status == model.DecisionApproved && r.Choice != "" {
		return fmt.Sprintf("approved %s (%s)", r.Choice, r.OptionLabel(r.Choice))
	}
	return string(r.Status)
}

func (s *Store) GetDecisionRequest(ctx context.Context, team, id string) (model.DecisionRequest, error) {
	if err := requireTeam(ctx, s.db, team); err != nil {
		return model.DecisionRequest{}, err
	}
	return getDecision(ctx, s.db, team, id)
}

func getDecision(ctx context.Context, q queryer, team, id string) (model.DecisionRequest, error) {
	r, err := scanDecision(q.QueryRowContext(ctx, "SELECT "+decisionColumns+" FROM decision_requests WHERE team = ? AND id = ?", team, id))
	if errors.Is(err, sql.ErrNoRows) {
		return r, notFoundf("Decision request '%s' not found in team '%s'", id, team)
	}
	return r, err
}

// ListDecisionRequests returns a team's requests, pending first, then newest
// first, optionally only one status.
func (s *Store) ListDecisionRequests(ctx context.Context, team string, status model.DecisionStatus) ([]model.DecisionRequest, error) {
	if status != "" && !model.ValidDecisionStatus(status) {
		return nil, invalidf("Invalid decision request status '%s'; use pending, approved, rejected or answered", status)
	}
	if err := requireTeam(ctx, s.db, team); err != nil {
		return nil, err
	}
	query := "SELECT " + decisionColumns + " FROM decision_requests WHERE team = ?"
	args := []any{team}
	if status != "" {
		query += " AND status = ?"
		args = append(args, status)
	}
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY status != 'pending', created_at DESC, id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.DecisionRequest{}
	for rows.Next() {
		r, err := scanDecision(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
