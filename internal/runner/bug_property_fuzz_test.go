package runner

import (
	"strings"
	"testing"
	"time"
)

// FuzzKeepAliveRestartBounds turns fix 92ccdad into a property test: rapid
// crashes never exceed maxRestarts, backoff is capped at 1m, a run lasting at
// least 1m resets quickRestarts, and configured limits are never mutated.
func FuzzKeepAliveRestartBounds(f *testing.F) {
	f.Add(uint8(3), uint16(1000), []byte{1, 1, 1, 1, 1})
	f.Add(uint8(2), uint16(30000), []byte{1, 200, 1, 1, 1})
	f.Fuzz(func(t *testing.T, maxR uint8, delayMs uint16, durations []byte) {
		limit := int(maxR%6) + 1
		baseDelay := time.Duration(delayMs%60000+1) * time.Millisecond
		r := keepAliveRestart{maxRestarts: limit, delay: baseDelay}
		consec := 0
		for _, d := range durations[:min(len(durations), 20)] {
			// d >= 128 means a stable run (>= 1 minute); otherwise a quick crash.
			var ran time.Duration
			if d >= 128 {
				ran = time.Minute + time.Duration(d)*time.Second
			} else {
				ran = time.Duration(d%59) * time.Second
			}
			quick, delay, ok := r.next(ran)
			if r.maxRestarts != limit || r.delay != baseDelay {
				t.Fatalf("keepAliveRestart mutated config: max=%d delay=%v", r.maxRestarts, r.delay)
			}
			if ran >= time.Minute {
				consec = 0
			}
			if consec >= limit {
				if ok {
					t.Fatalf("restarted after %d >= limit %d quick crashes", consec, limit)
				}
				break
			}
			if !ok {
				t.Fatalf("stopped early at %d < limit %d", consec, limit)
			}
			if quick != consec {
				t.Fatalf("quick=%d, want %d", quick, consec)
			}
			if delay <= 0 || delay > time.Minute {
				t.Fatalf("delay %v out of bounds (0, 1m]", delay)
			}
			consec++
			r.quickRestarts = quick + 1
		}
	})
}

// FuzzResumePromptRequiresProtocolAck turns fix 0382250 into a property test:
// resumed runs without an explicit replacement task must always instruct the
// agent to run `agent protocol show` and `agent protocol ack --version <rev>`.
func FuzzResumePromptRequiresProtocolAck(f *testing.F) {
	f.Add("demo", "worker", "run-1", "thread-1", "deadbeef")
	f.Add("prod-team", "analyst", "run-99", "thr-abc", "0123456789abcdef")
	f.Fuzz(func(t *testing.T, team, name, runID, resumeID, version string) {
		if team == "" || name == "" || resumeID == "" || version == "" {
			return
		}
		prompt := initialTurnPrompt(Request{Team: team, Name: name, RunID: runID, ResumeID: resumeID}, version)
		if !strings.Contains(prompt, "agent protocol show "+team+" "+name) {
			t.Fatalf("resume prompt missing protocol show: %q", prompt)
		}
		if !strings.Contains(prompt, "agent protocol ack "+team+" "+name) || !strings.Contains(prompt, "--version "+version) {
			t.Fatalf("resume prompt missing protocol ack/version: %q", prompt)
		}
	})
}
