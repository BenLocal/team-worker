package cli

import (
	"testing"

	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/store"
)

func TestScheduleCLI(t *testing.T) {
	h := newHarness(t)
	if _, err := h.api.CreateTeam(t.Context(), store.CreateTeamInput{Name: "demo", LeaderName: "leader"}); err != nil {
		t.Fatal(err)
	}
	var got model.Schedule
	cmd := []string{"schedule", "create", "demo", "daily", "--cron", "0 9 * * *", "--timezone", "Asia/Shanghai",
		"--action", "message", "--to", "leader", "--text", "Check the queue"}
	h.json(&got, cmd...)
	if !got.Enabled || got.Timezone != "Asia/Shanghai" || got.Action.Message == nil || got.Action.Message.Content != "Check the queue" {
		t.Fatalf("created: %+v", got)
	}
	if _, ok := h.run(cmd...); ok {
		t.Fatal("duplicate schedule accepted")
	}
	var all []model.Schedule
	h.json(&all, "schedule", "list", "demo")
	if len(all) != 1 || all[0].Name != "daily" {
		t.Fatalf("listed: %+v", all)
	}
	h.json(&got, "schedule", "pause", "demo", "daily")
	if got.Enabled {
		t.Fatalf("paused: %+v", got)
	}
	h.json(&got, "schedule", "resume", "demo", "daily")
	if !got.Enabled {
		t.Fatalf("resumed: %+v", got)
	}
	if _, ok := h.run("schedule", "delete", "demo", "daily"); !ok {
		t.Fatal("schedule delete failed")
	}
	if _, ok := h.run("schedule", "show", "demo", "daily"); ok {
		t.Fatal("deleted schedule still accessible")
	}
}
