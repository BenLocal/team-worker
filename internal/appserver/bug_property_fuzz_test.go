package appserver

import (
	"math"
	"strings"
	"testing"
	"unicode/utf8"
)

// FuzzAppServerScreenAndUTF8Truncate turns fixes f2304ac & f698be0 into
// property tests: Screen never overflows/panics for any historyLines value, and
// truncateForLog always preserves valid UTF-8 for valid UTF-8 inputs.
func FuzzAppServerScreenAndUTF8Truncate(f *testing.F) {
	f.Add("hello\nworld\n你好世界", 10, math.MinInt)
	f.Add(strings.Repeat("行\n", 80), 7, math.MaxInt)
	f.Add("😀😁😂😃😄", 5, -100)
	f.Fuzz(func(t *testing.T, text string, maxLen, historyLines int) {
		if utf8.ValidString(text) && maxLen >= 0 && maxLen <= 4096 {
			out := truncateForLog(text, maxLen)
			if !utf8.ValidString(out) {
				t.Fatalf("truncateForLog produced invalid UTF-8 for maxLen=%d", maxLen)
			}
			if len(text) <= maxLen && out != text {
				t.Fatalf("truncateForLog modified short string")
			}
		}
		inst := &Instance{buf: []byte(text)}
		got := inst.Screen(historyLines)
		if !strings.HasSuffix(text, got) {
			t.Fatalf("Instance.Screen(%d) is not a suffix of buffer", historyLines)
		}
	})
}
