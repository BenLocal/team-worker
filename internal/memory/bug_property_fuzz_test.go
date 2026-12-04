package memory

import (
	"errors"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/benlocal/team-worker/internal/model"
)

var encodedProfileSegment = regexp.MustCompile(`k[0-9a-f]{4,}`)

// FuzzUninitializedMemoryHidesInternalPaths turns fix 0f4e354 into a property
// test: reading, checking status, or acknowledging uninitialized member memory
// returns ErrNotFound without exposing hex-encoded profile paths or root dirs.
func FuzzUninitializedMemoryHidesInternalPaths(f *testing.F) {
	f.Add("demo", "", "worker")
	f.Add("team-1", "alice", "reviewer")
	f.Add("中文团队", "用户", "成员")
	f.Fuzz(func(t *testing.T, team, user, name string) {
		if team == "" || name == "" || len(team) > 100 || len(user) > 100 || len(name) > 100 ||
			!utf8.ValidString(team) || !utf8.ValidString(user) || !utf8.ValidString(name) {
			return
		}
		root := t.TempDir()
		mgr := New(root)
		id := model.MemoryIdentity{Team: team, User: user, Name: name}

		checkErr := func(op string, err error) {
			t.Helper()
			if !errors.Is(err, ErrNotFound) {
				t.Fatalf("%s returned %v, want ErrNotFound", op, err)
			}
			msg := err.Error()
			if strings.Contains(msg, root) || encodedProfileSegment.MatchString(msg) {
				t.Fatalf("%s leaked internal path in error: %q", op, msg)
			}
		}

		_, err := mgr.Status(id)
		checkErr("Status", err)
		_, err = mgr.Read(id, "MEMORY.md")
		checkErr("Read", err)
		err = mgr.Acknowledge(id, "run-1", map[string]string{"MEMORY.md": "abc"})
		checkErr("Acknowledge", err)

		// Dry-run context must still succeed with an initialization notice.
		ctxRes, err := mgr.Context(id, "run-1", true)
		if err != nil {
			t.Fatalf("dry-run Context failed: %v", err)
		}
		if !strings.Contains(ctxRes, "will be initialized") {
			t.Fatalf("dry-run Context missing initialization hint: %q", ctxRes)
		}
	})
}

// FuzzMemoryBaseHashCAS verifies the optimistic concurrency invariant: writing
// with a stale base hash always fails with ErrConflict and leaves disk state
// intact.
func FuzzMemoryBaseHashCAS(f *testing.F) {
	f.Add("first line\n", "second line\n", "stale overwrite\n")
	f.Fuzz(func(t *testing.T, v1, v2, stale string) {
		if !utf8.ValidString(v1) || !utf8.ValidString(v2) || !utf8.ValidString(stale) ||
			len(v1) > 4096 || len(v2) > 4096 || len(stale) > 4096 || v1 == v2 {
			return
		}
		mgr := New(t.TempDir())
		id := model.MemoryIdentity{Team: "demo", Name: "worker"}
		if err := mgr.Ensure(id); err != nil {
			t.Fatal(err)
		}
		doc, err := mgr.Read(id, "MEMORY.md")
		if err != nil {
			t.Fatal(err)
		}
		res1, err := mgr.Write(id, "MEMORY.md", v1, doc.Hash, "test-v1")
		if err != nil {
			t.Fatal(err)
		}
		res2, err := mgr.Write(id, "MEMORY.md", v2, res1.Hash, "test-v2")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := mgr.Write(id, "MEMORY.md", stale, res1.Hash, "test-stale"); !errors.Is(err, ErrConflict) {
			t.Fatalf("stale write returned %v, want ErrConflict", err)
		}
		final, err := mgr.Read(id, "MEMORY.md")
		if err != nil {
			t.Fatal(err)
		}
		if final.Content != v2 || final.Hash != res2.Hash {
			t.Fatalf("stale write modified stored content")
		}
	})
}
