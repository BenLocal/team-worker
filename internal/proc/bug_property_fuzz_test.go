package proc

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/benlocal/team-worker/internal/model"
)

// FuzzScreenHistoryClampNeverPanics turns fixes 6f29df5 & f2304ac into a
// property test: Screen never panics or integer-overflows for any history value
// (including MinInt, negative values, and MaxInt) and always returns a suffix.
func FuzzScreenHistoryClampNeverPanics(f *testing.F) {
	f.Add(uint8(0), math.MinInt)
	f.Add(uint8(10), -100)
	f.Add(uint8(120), 0)
	f.Add(uint8(120), math.MaxInt)
	f.Fuzz(func(t *testing.T, lineCount uint8, history int) {
		n := int(lineCount)
		lines := make([]string, n)
		for i := range n {
			lines[i] = "line"
		}
		full := strings.Join(lines, "\n")
		p := filepath.Join(t.TempDir(), "agent.log")
		if err := os.WriteFile(p, []byte(full), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := Screen(model.Agent{Target: p}, history)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(full, got) {
			t.Fatalf("Screen output is not a suffix of log")
		}
	})
}

// FuzzStopNeverSignalsInvalidPID turns fix f2304ac into a property test: Stop
// with pid <= 1 must return nil without signaling the current process group or init.
func FuzzStopNeverSignalsInvalidPID(f *testing.F) {
	f.Add(0)
	f.Add(1)
	f.Add(-1)
	f.Add(math.MinInt)
	f.Fuzz(func(t *testing.T, pid int) {
		if pid > 1 {
			return
		}
		if err := Stop(model.Agent{Backend: model.BackendAppServer, PID: pid}); err != nil {
			t.Fatalf("Stop(pid=%d) returned %v, want nil", pid, err)
		}
	})
}
