// Package model holds the data types shared by the daemon, the store and the CLI.
// JSON field names follow ClawTeam so agent prompts and scripts keep working.
package model

import (
	"fmt"
	"regexp"
)

type TaskStatus string

const (
	StatusPending    TaskStatus = "pending"
	StatusInProgress TaskStatus = "in_progress"
	StatusCompleted  TaskStatus = "completed"
	StatusBlocked    TaskStatus = "blocked"
	StatusSuperseded TaskStatus = "superseded"
)

func ParseTaskStatus(s string) (TaskStatus, error) {
	switch v := TaskStatus(s); v {
	case StatusPending, StatusInProgress, StatusCompleted, StatusBlocked, StatusSuperseded:
		return v, nil
	}
	return "", fmt.Errorf("invalid status %q: use pending, in_progress, completed, blocked or superseded", s)
}

type Priority string

const (
	PriorityLow    Priority = "low"
	PriorityMedium Priority = "medium"
	PriorityHigh   Priority = "high"
	PriorityUrgent Priority = "urgent"
)

func ParsePriority(s string) (Priority, error) {
	switch v := Priority(s); v {
	case PriorityLow, PriorityMedium, PriorityHigh, PriorityUrgent:
		return v, nil
	}
	return "", fmt.Errorf("invalid priority %q: use low, medium, high or urgent", s)
}

// PriorityRank orders priorities with urgent first.
func PriorityRank(p Priority) int {
	switch p {
	case PriorityUrgent:
		return 0
	case PriorityHigh:
		return 1
	case PriorityLow:
		return 3
	}
	return 2
}

type MessageType string

var messageTypes = map[MessageType]bool{
	"message": true, "join_request": true, "join_approved": true, "join_rejected": true,
	"plan_approval_request": true, "plan_approved": true, "plan_rejected": true,
	"shutdown_request": true, "shutdown_approved": true, "shutdown_rejected": true,
	"operator_question": true, "operator_reply": true,
	"idle": true, "broadcast": true,
}

func ParseMessageType(s string) (MessageType, error) {
	if messageTypes[MessageType(s)] {
		return MessageType(s), nil
	}
	return "", fmt.Errorf("invalid message type %q", s)
}

type Member struct {
	Name      string `json:"name"`
	User      string `json:"user"`
	AgentID   string `json:"agentId"`
	AgentType string `json:"agentType"`
	JoinedAt  string `json:"joinedAt"`
	// PlanRequired members need an approved plan before they start or finish tasks.
	PlanRequired bool `json:"planRequired,omitempty"`
}

// InboxName is the inbox key for a member: "<user>_<name>" when scoped by user.
func (m Member) InboxName() string {
	if m.User != "" {
		return m.User + "_" + m.Name
	}
	return m.Name
}

type Team struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	LeadAgentID string   `json:"leadAgentId"`
	CreatedAt   string   `json:"createdAt"`
	Members     []Member `json:"members"`
	// Repos are the repositories spawn gives agents worktrees of when it
	// is given none.
	Repos []string `json:"repos,omitempty"`
}

type TeamSummary struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	LeadAgentID string `json:"leadAgentId"`
	MemberCount int    `json:"memberCount"`
}

// TeamOverview is one row of `board overview`; field names follow ClawTeam.
type TeamOverview struct {
	Name            string `json:"name"`
	Description     string `json:"description"`
	Leader          string `json:"leader"`
	Members         int    `json:"members"`
	Tasks           int    `json:"tasks"`
	PendingMessages int    `json:"pendingMessages"`
}

type Task struct {
	TaskTracking
	WaitVersion      string         `json:"waitVersion,omitempty"`
	WaitReviewNeeded bool           `json:"waitReviewNeeded"`
	ExecutionState   string         `json:"executionState,omitempty"`
	NextCheckpoint   *Checkpoint    `json:"nextCheckpoint,omitempty"`
	WaitCheckpoint   *Checkpoint    `json:"waitCheckpoint,omitempty"`
	Result           *TaskResult    `json:"result,omitempty"`
	ID               string         `json:"id"`
	Subject          string         `json:"subject"`
	Description      string         `json:"description"`
	Status           TaskStatus     `json:"status"`
	Priority         Priority       `json:"priority"`
	Owner            string         `json:"owner"`
	LockedBy         string         `json:"lockedBy"`
	LockedAt         string         `json:"lockedAt"`
	Blocks           []string       `json:"blocks"`
	BlockedBy        []string       `json:"blockedBy"`
	StartedAt        string         `json:"startedAt"`
	CreatedAt        string         `json:"createdAt"`
	UpdatedAt        string         `json:"updatedAt"`
	Metadata         map[string]any `json:"metadata"`
}

type TaskResult struct {
	Summary      string   `json:"summary"`
	Artifacts    []string `json:"artifacts"`
	Verification string   `json:"verification"`
	ReportedAt   string   `json:"reportedAt"`
}

type TaskStats struct {
	Total              int     `json:"total"`
	Goals              int     `json:"goals"`
	Waiting            int     `json:"waiting"`
	Superseded         int     `json:"superseded"`
	Completed          int     `json:"completed"`
	InProgress         int     `json:"in_progress"`
	Pending            int     `json:"pending"`
	Blocked            int     `json:"blocked"`
	TimedCompleted     int     `json:"timed_completed"`
	AvgDurationSeconds float64 `json:"avg_duration_seconds"`
}

type Message struct {
	Type         MessageType `json:"type"`
	From         string      `json:"from"`
	To           string      `json:"to,omitempty"`
	Content      string      `json:"content"`
	RequestID    string      `json:"requestId,omitempty"`
	Timestamp    string      `json:"timestamp"`
	Key          string      `json:"key,omitempty"`
	ProposedName string      `json:"proposedName,omitempty"`
	Capabilities string      `json:"capabilities,omitempty"`
	AssignedName string      `json:"assignedName,omitempty"`
	AgentID      string      `json:"agentId,omitempty"`
	TeamName     string      `json:"teamName,omitempty"`
	PlanFile     string      `json:"planFile,omitempty"`
	Summary      string      `json:"summary,omitempty"`
	Plan         string      `json:"plan,omitempty"`
	Feedback     string      `json:"feedback,omitempty"`
	Reason       string      `json:"reason,omitempty"`
	LastTask     string      `json:"lastTask,omitempty"`
	Status       string      `json:"status,omitempty"`
	Choice       string      `json:"choice,omitempty"`
}

type AgentStatus string

const (
	AgentRunning AgentStatus = "running"
	AgentExited  AgentStatus = "exited"
)

// AgentActivity is what a running app-server agent is doing.
type AgentActivity string

const (
	// ActivityWorking: a turn is in progress.
	ActivityWorking AgentActivity = "working"
	// ActivityWaiting: the turn ended and the agent is idle waiting for the next turn.
	ActivityWaiting AgentActivity = "waiting"
	// ActivityBlocked: the agent is waiting for user approval or input.
	ActivityBlocked AgentActivity = "blocked"
)

// Valid reports whether a is one of the known activities.
func (a AgentActivity) Valid() bool {
	return a == ActivityWorking || a == ActivityWaiting || a == ActivityBlocked
}

// Agent is a spawned agent process. Target is the log path for app-server
// agents; PID is the running process ID.
type Agent struct {
	Protocol      *ProtocolState `json:"protocol,omitempty"`
	PreviousRunID string         `json:"previousRunId,omitempty"`
	RunID         string         `json:"runId,omitempty"`
	StopRequested bool           `json:"stopRequested,omitempty"`
	ExitCode      int            `json:"exitCode,omitempty"`
	Team          string         `json:"team"`
	Name          string         `json:"name"`
	AgentID       string         `json:"agentId"`
	Backend       string         `json:"backend"`
	Target        string         `json:"target"`
	PID           int            `json:"pid"`
	Command       []string       `json:"command"`
	Cwd           string         `json:"cwd"`
	Status        AgentStatus    `json:"status"`
	StartedAt     string         `json:"startedAt"`
	ExitedAt      string         `json:"exitedAt"`
	// Host is no longer written or read: every agent runs beside the daemon
	// that started it. Older records keep the hostname they were started on.
	Host string `json:"host,omitempty"`
	// Nudge lets the daemon automatically deliver inbox messages and stall
	// reminders to the agent over app-server.
	Nudge bool `json:"nudge"`
	// Activity is the last state reported by app-server for this run,
	// and ActivityAt when.
	Activity   AgentActivity `json:"activity,omitempty"`
	ActivityAt string        `json:"activityAt,omitempty"`
	// Action is a short live description of what a working app-server agent
	// is doing right now (e.g. "thinking", "running: go test", "replying").
	Action string `json:"action,omitempty"`
	// Alive is filled in by the daemon from a live process probe.
	Alive *bool `json:"alive,omitempty"`
}

// Session is the resumable CLI session, independent of its current process.
// Environment values are deliberately excluded; callers supply them again.
type Session struct {
	Team               string   `json:"team"`
	Agent              string   `json:"agent"`
	User               string   `json:"user,omitempty"`
	RunID              string   `json:"runId,omitempty"`
	Client             string   `json:"client"`
	SessionID          string   `json:"sessionId"`
	Source             string   `json:"source,omitempty"`
	Cwd                string   `json:"cwd"`
	Command            []string `json:"command"`
	Backend            string   `json:"backend"`
	SkipPermissions    bool     `json:"skipPermissions"`
	KeepAlive          bool     `json:"keepalive"`
	MaxRestarts        int      `json:"maxRestarts"`
	RestartDelayMillis int64    `json:"restartDelayMillis"`
	EnvKeys            []string `json:"envKeys,omitempty"`
	UpdatedAt          string   `json:"updatedAt"`
}

// AgentExit is the outcome of recording an agent's exit.
type AgentExit struct {
	Agent string `json:"agent"`
	// Changed is false when the agent was already recorded as exited.
	Changed  bool   `json:"changed"`
	Released []Task `json:"released"`
}

// BoardMember is one row of the team board.
type BoardMember struct {
	Member
	Work       MemberWork `json:"work"`
	InboxCount int        `json:"inboxCount"`
	Agent      *Agent     `json:"agent,omitempty"`
}

type OperatorQuestion struct {
	Key      string `json:"key"`
	From     string `json:"from"`
	Content  string `json:"content"`
	OpenedAt string `json:"openedAt"`
	Reminded bool   `json:"reminded"`
}

type Board struct {
	OperatorQuestions []OperatorQuestion `json:"operatorQuestions,omitempty"`
	Team              Team               `json:"team"`
	Members           []BoardMember      `json:"members"`
	Tasks             []Task             `json:"tasks"`
	Stats             TaskStats          `json:"taskSummary"`
	Messages          []Message          `json:"messages"`
}

var identifierRE = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// ValidateIdentifier checks names used as team, agent and user keys.
func ValidateIdentifier(value, kind string, allowEmpty bool) error {
	if value == "" {
		if allowEmpty {
			return nil
		}
		return fmt.Errorf("invalid %s: value must not be empty", kind)
	}
	if value == "." || value == ".." {
		return fmt.Errorf("invalid %s: '.' and '..' are not allowed", kind)
	}
	if !identifierRE.MatchString(value) {
		return fmt.Errorf("invalid %s: only letters, digits, '.', '_' and '-' are allowed", kind)
	}
	return nil
}
