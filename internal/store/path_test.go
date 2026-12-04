package store

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOpenKeepsLiteralDatabasePaths(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"db#first", "db#second", "db?current", "db%23backup"} {
		path := filepath.Join(root, dir, "state.db")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := s.Close(); err != nil {
				t.Error(err)
			}
		})
		if _, err := s.CreateTeam(t.Context(), CreateTeamInput{Name: "demo", LeaderName: "leader"}); err != nil {
			t.Errorf("create team in %s: %v", dir, err)
		}
		if _, err := os.Stat(path); err != nil {
			t.Errorf("database was not opened at the literal path %s: %v", dir, err)
		}
	}
}
