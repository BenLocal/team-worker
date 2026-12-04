package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// FuzzWriteAtomicLeavesNoTempOnFailure turns fix 9612b1a into a property test:
// when rename fails (e.g., target path is an existing directory), writeAtomic
// returns an error and leaves no .tmp secret file behind on disk.
func FuzzWriteAtomicLeavesNoTempOnFailure(f *testing.F) {
	f.Add("secret-token", []byte("sk-test-value"))
	f.Add("env.cfg", []byte("API_KEY=123"))
	f.Fuzz(func(t *testing.T, name string, data []byte) {
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") || len(name) > 48 {
			return
		}
		dir := t.TempDir()
		target := filepath.Join(dir, name)
		// Making target a directory guarantees os.Rename(tmp, target) fails.
		if err := os.Mkdir(target, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := writeAtomic(target, data, 0o600); err == nil {
			t.Fatalf("writeAtomic over directory %q unexpectedly succeeded", target)
		}
		if _, err := os.Stat(target + ".tmp"); !os.IsNotExist(err) {
			t.Fatalf("temporary file %q was left on disk after error", target+".tmp")
		}
	})
}
