package model

import "time"

type ScheduleSpec struct {
	Name     string         `json:"name"`
	Cron     string         `json:"cron"`
	Timezone string         `json:"timezone"`
	Action   ScheduleAction `json:"action"`
}

type Schedule struct {
	Team string `json:"team"`
	ScheduleSpec
	Enabled    bool       `json:"enabled"`
	NextRunAt  time.Time  `json:"nextRunAt"`
	Attempts   int        `json:"attempts"`
	RetryAt    *time.Time `json:"retryAt,omitempty"`
	LeaseUntil *time.Time `json:"leaseUntil,omitempty"`
	LastRunAt  *time.Time `json:"lastRunAt,omitempty"`
	LastError  string     `json:"lastError,omitempty"`
	LastResult string     `json:"lastResult,omitempty"`
}

type ScheduleAction struct {
	Task       *ScheduleTask       `json:"task,omitempty"`
	Message    *ScheduleMessage    `json:"message,omitempty"`
	Prompt     *SchedulePrompt     `json:"prompt,omitempty"`
	Reflection *ScheduleReflection `json:"reflection,omitempty"`
	Retro      *ScheduleRetro      `json:"retro,omitempty"`
}

type ScheduleRetro struct{}

type ScheduleTask struct {
	Subject     string `json:"subject"`
	Description string `json:"description,omitempty"`
	Owner       string `json:"owner,omitempty"`
}

type ScheduleMessage struct {
	To      string `json:"to"`
	Content string `json:"content"`
}

type SchedulePrompt struct {
	Profile string `json:"profile"`
	Text    string `json:"text"`
	Cwd     string `json:"cwd,omitempty"`
}

type ScheduleReflection struct {
	Member string `json:"member"`
	User   string `json:"user,omitempty"`
}
