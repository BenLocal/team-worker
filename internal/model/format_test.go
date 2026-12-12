package model

import (
	"strings"
	"testing"
)

func TestDeliveryClock(t *testing.T) {
	text := FormatMessages("demo", []Message{{From: "leader", Timestamp: "2026-01-01T12:00:00+08:00", Content: "report 09:00Z"}})
	if !strings.Contains(text, "2026-01-01T04:00:00Z") || !strings.Contains(text, "Daemon time") || !strings.Contains(text, "report 09:00Z") {
		t.Fatal(text)
	}
}
