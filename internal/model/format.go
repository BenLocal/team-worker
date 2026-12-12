package model

import (
	"fmt"
	"strings"
	"time"
)

// FormatMessages renders an agent's new messages as one block of text for
// delivery into the agent's Codex app-server turn.
func FormatMessages(team string, msgs []Message) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You have %d new team message(s) in team %s:\n", len(msgs), team)
	fmt.Fprintf(&b, "Daemon time at delivery: %s. Message headers show server send times. Do not invent timestamps or add clock labels to reports. Check the clock again before timed work.\n", time.Now().UTC().Format(time.RFC3339))
	shutdown := false
	for _, m := range msgs {
		kind := string(m.Type)
		if m.Type == "operator_reply" {
			kind += ", key " + m.Key
		}
		if m.Type == "shutdown_request" {
			kind += ", request " + m.RequestID
			shutdown = true
		}
		fmt.Fprintf(&b, "\n[%s] from %s (%s):\n%s\n", messageTime(m.Timestamp), m.From, kind, m.Content)
	}
	b.WriteString("\nHandle these messages now, then continue with your work.")
	if shutdown {
		fmt.Fprintf(&b, " For a shutdown request: finish or hand back your current task, run "+
			"`team-worker lifecycle approve-shutdown %s <request-id>`, then exit.", team)
	}
	return b.String()
}

// messageTime shows a stored timestamp in UTC.
func messageTime(ts string) string {
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return ts
	}
	return t.UTC().Format(time.RFC3339)
}
