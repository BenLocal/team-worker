package appserver

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/benlocal/team-worker/internal/transcript"
)

func TestRetroTokenUpdatesCountDeltasOnResumedThread(t *testing.T) {
	db, err := transcript.Open(filepath.Join(t.TempDir(), "transcripts.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	i := Instance{transcripts: db, team: "demo", agent: "alice", runID: "current"}
	report := func(turn string, totalIn, lastIn, totalOut, lastOut int) {
		i.handleNotification(rpcMessage{Method: "thread/tokenUsage/updated", Params: []byte(fmt.Sprintf(`{
			"threadId":"resumed","turnId":%q,"tokenUsage":{
			"total":{"inputTokens":%d,"outputTokens":%d},"last":{"inputTokens":%d,"outputTokens":%d}
			}}`, turn, totalIn, totalOut, lastIn, lastOut))})
	}
	report("historical", 1000, 8, 200, 3)
	i.setTurnStarted("a")
	report("a", 1005, 5, 207, 7)
	report("a", 1005, 5, 207, 7)
	report("a", 1014, 9, 210, 3)
	i.setTurnStarted("b")
	report("b", 1025, 11, 212, 2)
	now := time.Now()
	turns, _, _, err := db.RetroActivity(t.Context(), "demo", now.Add(-time.Hour), now.Add(time.Hour))
	if err != nil || len(turns) != 2 {
		t.Fatalf("turns: %+v %v", turns, err)
	}
	if u := turns[0].Usage; u.Input != 14 || u.Output != 10 || u.Turns != 1 {
		t.Fatalf("first turn usage: %+v", u)
	}
	if u := turns[1].Usage; u.Input != 11 || u.Output != 2 || u.Turns != 1 {
		t.Fatalf("second turn usage: %+v", u)
	}
}
