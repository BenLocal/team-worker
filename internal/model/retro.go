package model

type RetroMetric struct {
	Value   float64 `json:"value"`
	Samples int     `json:"samples"`
}

type RetroFinding struct {
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
	RunID  string `json:"runId,omitempty"`
	TurnID string `json:"turnId,omitempty"`
	Agent  string `json:"agent,omitempty"`
	Count  int    `json:"count"`
	Bytes  int64  `json:"bytes,omitempty"`
}

type RetroUsage struct {
	Input  int64 `json:"inputTokens"`
	Output int64 `json:"outputTokens"`
	Cached int64 `json:"cachedInputTokens"`
	Turns  int   `json:"turns"`
}

func (u *RetroUsage) Add(other RetroUsage) {
	u.Input += other.Input
	u.Output += other.Output
	u.Cached += other.Cached
	u.Turns += other.Turns
}

type RetroTurn struct {
	Agent     string     `json:"agent"`
	Model     string     `json:"model,omitempty"`
	RunID     string     `json:"runId"`
	TurnID    string     `json:"turnId"`
	StartedAt string     `json:"startedAt,omitempty"`
	EndedAt   string     `json:"endedAt,omitempty"`
	FirstTool string     `json:"firstTool,omitempty"`
	Tools     int        `json:"tools"`
	ToolBytes int64      `json:"toolBytes"`
	Steers    int        `json:"steers"`
	Compacted int        `json:"compactions"`
	Usage     RetroUsage `json:"usage"`
}

type RetroTaskTurn struct {
	TaskID     string `json:"taskId"`
	Agent      string `json:"agent"`
	RunID      string `json:"runId"`
	TurnID     string `json:"turnId"`
	ObservedAt string `json:"observedAt"`
}

type RetroReport struct {
	Team         string                 `json:"team"`
	Day          string                 `json:"day"`
	Timezone     string                 `json:"timezone"`
	Metrics      map[string]RetroMetric `json:"metrics"`
	Previous     map[string]RetroMetric `json:"previous,omitempty"`
	Findings     []RetroFinding         `json:"findings"`
	Suggestions  []string               `json:"suggestions"`
	TaskUsage    map[string]RetroUsage  `json:"taskUsage"`
	SharedUsage  RetroUsage             `json:"sharedUsage"`
	UnknownUsage RetroUsage             `json:"unattributedUsage"`
	Changes      []RetroChange          `json:"changes"`
	Path         string                 `json:"path"`
}

type RetroChange struct {
	ID               string  `json:"id"`
	PlanID           string  `json:"planId"`
	Timezone         string  `json:"timezone"`
	Metric           string  `json:"metric"`
	AppliedDay       string  `json:"appliedDay"`
	Baseline         float64 `json:"baseline"`
	Target           float64 `json:"target"`
	MinSamples       int     `json:"minSamples"`
	Change           string  `json:"change"`
	Rollback         string  `json:"rollback"`
	State            string  `json:"state"`
	Result           float64 `json:"result,omitempty"`
	CheckedDay       string  `json:"checkedDay,omitempty"`
	RollbackEvidence string  `json:"rollbackEvidence,omitempty"`
}
