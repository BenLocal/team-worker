package model

// DecisionStatus is where a decision request stands.
type DecisionStatus string

const (
	DecisionPending  DecisionStatus = "pending"
	DecisionApproved DecisionStatus = "approved"
	DecisionRejected DecisionStatus = "rejected"
	DecisionAnswered DecisionStatus = "answered"
)

// ValidDecisionStatus reports whether s names a decision request status.
func ValidDecisionStatus(s DecisionStatus) bool {
	return s == DecisionPending || s == DecisionApproved || s == DecisionRejected || s == DecisionAnswered
}

// DecisionOption is one choice a decision request offers, e.g. A.
type DecisionOption struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

// DecisionRequest is a member's request for the operator to decide
// something, and the decision. HumanOnly marks a request the requester wants
// a person to decide.
type DecisionRequest struct {
	ID          string           `json:"id"`
	Team        string           `json:"team"`
	From        string           `json:"from"`
	Summary     string           `json:"summary"`
	Body        string           `json:"body,omitempty"`
	Options     []DecisionOption `json:"options"`
	Recommended string           `json:"recommended,omitempty"`
	HumanOnly   bool             `json:"humanOnly,omitempty"`
	Status      DecisionStatus   `json:"status"`
	Choice      string           `json:"choice,omitempty"`
	Reply       string           `json:"reply,omitempty"`
	DecidedBy   string           `json:"decidedBy,omitempty"`
	CreatedAt   string           `json:"createdAt"`
	DecidedAt   string           `json:"decidedAt,omitempty"`
}

// OptionLabel returns the label of the option with key, or "".
func (r DecisionRequest) OptionLabel(key string) string {
	for _, o := range r.Options {
		if o.Key == key {
			return o.Label
		}
	}
	return ""
}
