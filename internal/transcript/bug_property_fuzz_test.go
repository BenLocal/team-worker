package transcript

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// FuzzTruncateContentUTF8AndBounds turns fix f698be0 / transcript capping into
// a property test: valid UTF-8 input always yields valid UTF-8 output without
// panicking across all byte budgets.
func FuzzTruncateContentUTF8AndBounds(f *testing.F) {
	f.Add("hello world", 5)
	f.Add("你好世界这是一个很长的中文消息用于测试截断边界", 20)
	f.Add("😀😁😂😃😄😅😆😇", 10)
	f.Add(strings.Repeat("中", 200), 64)
	f.Fuzz(func(t *testing.T, s string, maxBytes int) {
		if !utf8.ValidString(s) {
			return
		}
		if maxBytes < -10 {
			maxBytes = -10
		}
		if maxBytes > 1024 {
			maxBytes = 1024
		}
		out := truncateContent(s, maxBytes)
		if !utf8.ValidString(out) {
			t.Fatalf("truncateContent produced invalid UTF-8 for maxBytes=%d", maxBytes)
		}
		if maxBytes <= 0 || len(s) <= maxBytes {
			if out != s {
				t.Fatalf("unexpected change when len=%d maxBytes=%d", len(s), maxBytes)
			}
		}
	})
}

// FuzzTranscriptOpenPermissionsAndLiteralPath turns fixes ec460c0 & f8aef53
// into a property test: literal paths with URI metacharacters always create the
// exact file with mode 0600.
func FuzzTranscriptOpenPermissionsAndLiteralPath(f *testing.F) {
	f.Add("dir#1")
	f.Add("q?a=1")
	f.Add("pct%20dir")
	f.Fuzz(func(t *testing.T, segment string) {
		if segment == "" || segment == "." || segment == ".." || strings.ContainsAny(segment, "/\\\x00") || len(segment) > 64 {
			return
		}
		p := filepath.Join(t.TempDir(), segment, "transcripts#?.db")
		st, err := Open(p)
		if err != nil {
			t.Fatalf("Open(%q): %v", p, err)
		}
		defer st.Close()
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("stat(%q): %v", p, err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("transcript db mode = %o, want 0600", perm)
		}
	})
}
