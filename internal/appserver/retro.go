package appserver

import (
	"encoding/json"

	"github.com/benlocal/team-worker/internal/transcript"
)

type usageCounts struct {
	Input  int64 `json:"inputTokens"`
	Output int64 `json:"outputTokens"`
	Cached int64 `json:"cachedInputTokens"`
}

func (i *Instance) recordTurnUsage(raw json.RawMessage) {
	var p struct {
		Thread string `json:"threadId"`
		Turn   string `json:"turnId"`
		Usage  struct {
			Total *usageCounts `json:"total"`
			Last  *usageCounts `json:"last"`
		} `json:"tokenUsage"`
	}
	if json.Unmarshal(raw, &p) != nil || p.Turn == "" || p.Usage.Total == nil || p.Usage.Last == nil {
		return
	}
	total, last := *p.Usage.Total, *p.Usage.Last
	i.mu.Lock()
	_, completed := i.completedTurns[p.Turn]
	current := i.activeTurnID == p.Turn
	i.mu.Unlock()
	if !current && !completed {
		// A resumed thread can publish its existing totals before a new turn.
		if i.previousUsage == nil {
			i.previousUsage = &total
		}
		return
	}
	delta := last
	if prev := i.previousUsage; prev != nil && total.Input >= prev.Input && total.Output >= prev.Output && total.Cached >= prev.Cached {
		delta = usageCounts{total.Input - prev.Input, total.Output - prev.Output, total.Cached - prev.Cached}
	}
	i.previousUsage = &total
	delta.Input, delta.Output = max(0, delta.Input), max(0, delta.Output)
	delta.Cached = min(delta.Input, max(0, delta.Cached))
	// Keep the first event even for zero usage so a sampled turn is identifiable.
	i.recordMessage(transcript.Message{ThreadID: p.Thread, TurnID: p.Turn, Role: "system", Kind: "turnUsage",
		Metadata: marshalMeta(map[string]any{"inputTokens": delta.Input, "outputTokens": delta.Output, "cachedInputTokens": delta.Cached})})
}
