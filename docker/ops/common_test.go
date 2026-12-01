package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteAtomicLeavesNoTempFileOnFailure(t *testing.T) {
	// A directory at the target makes the final rename fail after the
	// temporary copy, which may hold a credential, was written.
	path := filepath.Join(t.TempDir(), "credentials")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "keep"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(path, []byte("secret"), 0o600); err == nil {
		t.Fatal("writeAtomic over a non-empty directory succeeded")
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("temporary file left behind: %v", err)
	}
}
