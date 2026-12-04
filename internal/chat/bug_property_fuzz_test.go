package chat

import (
	"fmt"
	"strings"
	"testing"

	"github.com/benlocal/team-worker/internal/model"
)

// FuzzTeamStatusIncludesAllMembers turns fix d2464df into a property test:
// team status summaries with includeMembers=true must list every member's name.
func FuzzTeamStatusIncludesAllMembers(f *testing.F) {
	f.Add(uint8(1), uint8(0))
	f.Add(uint8(5), uint8(3))
	f.Fuzz(func(t *testing.T, memberCount, runningMask uint8) {
		n := int(memberCount%8) + 1
		board := model.Board{Team: model.Team{Name: "demo"}}
		for i := range n {
			name := fmt.Sprintf("member-%d", i)
			bm := model.BoardMember{Member: model.Member{Name: name}}
			if runningMask&(1<<i) != 0 {
				alive := true
				bm.Agent = &model.Agent{Name: name, Status: model.AgentRunning, Activity: model.ActivityWorking, Alive: &alive}
			}
			board.Members = append(board.Members, bm)
		}
		reply := summarizeTeamStatus(board, true)
		for _, bm := range board.Members {
			if !strings.Contains(reply, bm.Name) {
				t.Fatalf("team status reply missing member %q:\n%s", bm.Name, reply)
			}
		}
	})
}
