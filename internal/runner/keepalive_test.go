package runner

import (
	"testing"
	"time"
)

func TestKeepAliveRestartIsBounded(t *testing.T) {
	r := keepAliveRestart{maxRestarts: 3, delay: time.Second}
	var delays []time.Duration
	// Each run crashes within a minute; the agent must stop after 3 restarts.
	for range 10 {
		quick, delay, ok := r.next(time.Second)
		if !ok {
			break
		}
		delays = append(delays, delay)
		r.quickRestarts = quick + 1
	}
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}
	if len(delays) != len(want) {
		t.Fatalf("restarts = %v, want %v", delays, want)
	}
	for i := range want {
		if delays[i] != want[i] {
			t.Fatalf("restarts = %v, want %v", delays, want)
		}
	}
}

func TestKeepAliveStableRunResetsCount(t *testing.T) {
	r := keepAliveRestart{maxRestarts: 2, delay: 5 * time.Second, quickRestarts: 2}
	quick, delay, ok := r.next(2 * time.Minute)
	if !ok || quick != 0 || delay != 5*time.Second {
		t.Fatalf("next = %d %v %v, want 0 5s true", quick, delay, ok)
	}
	if _, _, ok := r.next(time.Second); ok {
		t.Fatal("quick crash after the limit must not restart")
	}
}
