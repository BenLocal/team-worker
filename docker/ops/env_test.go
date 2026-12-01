package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestEnvMissingOrEmptyFileIsNoOp(t *testing.T) {
	lib := newFakeLibrary(t)
	if err := configureEnv(lib.server.URL, filepath.Join(t.TempDir(), "missing.yaml"), io.Discard); err != nil {
		t.Fatalf("missing file failed: %v", err)
	}
	empty := writeFile(t, t.TempDir(), "env.yaml", "agents: [codex]\nvars: {}\nfiles: []\n")
	if err := configureEnv(lib.server.URL, empty, io.Discard); err != nil {
		t.Fatalf("empty config failed: %v", err)
	}
	if n := lib.requestCount(); n != 0 {
		t.Fatalf("requests = %d, want 0", n)
	}
}

func TestEnvValidatesBeforeNetworkOrWrites(t *testing.T) {
	t.Setenv("MAGPIE_WEB_KEY", "test")
	for _, invalid := range []string{
		"unknown: 1\n",
		"agents: []\nvars:\n  FOO: bar\n",
		"vars:\n  BAD-NAME: bar\n",
		"vars:\n  FOO: 123\n",
		"files:\n  - path: relative/file\n    content: hi\n",
		"files:\n  - path: /tmp/a\n    content: hi\n  - path: /tmp/a\n    content: dup\n",
	} {
		lib := newFakeLibrary(t)
		path := writeFile(t, t.TempDir(), "env.yaml", invalid)
		if err := configureEnv(lib.server.URL, path, io.Discard); err == nil {
			t.Errorf("%q: accepted", invalid)
		}
		if n := lib.requestCount(); n != 0 {
			t.Errorf("%q: %d requests before validation finished", invalid, n)
		}
	}
}

func TestEnvUpsertsVariablesAndWritesFiles(t *testing.T) {
	lib := newFakeLibrary(t)
	lib.respond("GET /api/library", `{
		"envAgents": [
			{"id": "codex", "file": "/home/node/.codex/config.toml"},
			{"id": "other-agent", "no": "unsupported"}
		],
		"env": [{"name": "EXISTING_VAR", "value": "old", "agents": ["codex"]}]
	}`)
	lib.respond("POST /api/library/env/save", `{"result": {}}`)
	t.Setenv("MAGPIE_WEB_KEY", "test")

	secretPath := filepath.Join(t.TempDir(), "sub", "git-credentials")
	yamlText := "agents: [codex]\nvars:\n  EXISTING_VAR: new-secret\n  NEW_VAR: top-secret\nfiles:\n  - path: " + secretPath + "\n    content: \"https://user:pass@git.example.internal\\n\"\n"
	path := writeFile(t, t.TempDir(), "env.yaml", yamlText)

	var out bytes.Buffer
	if err := configureEnv(lib.server.URL, path, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "new-secret") || strings.Contains(out.String(), "top-secret") || strings.Contains(out.String(), "pass") {
		t.Fatalf("output leaked secret: %q", out.String())
	}
	if !strings.Contains(out.String(), "2 variable(s) and 1 file(s)") {
		t.Fatalf("unexpected summary: %q", out.String())
	}
	if len(lib.posts) != 2 || lib.posts[0] != "/api/library/env/save" || lib.posts[1] != "/api/library/env/save" {
		t.Fatalf("posts = %v, want two env/save calls", lib.posts)
	}
	// Last post is sorted second: NEW_VAR with old="".
	var want any
	json.Unmarshal([]byte(`{"old": "", "env": {"name": "NEW_VAR", "value": "top-secret", "agents": ["codex"]}}`), &want)
	if got := lib.bodies["/api/library/env/save"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("last body = %v, want %v", got, want)
	}
	info, err := os.Stat(secretPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 0600", info.Mode().Perm())
	}
	data, err := os.ReadFile(secretPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "https://user:pass@git.example.internal\n" {
		t.Fatalf("file content = %q", string(data))
	}
}

func TestEnvRejectsUnsupportedAgent(t *testing.T) {
	lib := newFakeLibrary(t)
	lib.respond("GET /api/library", `{
		"envAgents": [
			{"id": "codex", "file": "/home/node/.codex/config.toml"},
			{"id": "other-agent", "no": "unsupported"}
		],
		"env": []
	}`)
	t.Setenv("MAGPIE_WEB_KEY", "test")
	secretPath := filepath.Join(t.TempDir(), "git-credentials")
	path := writeFile(t, t.TempDir(), "env.yaml", "agents: [other-agent]\nvars:\n  FOO: bar\nfiles:\n  - path: "+secretPath+"\n    content: secret\n")
	if err := configureEnv(lib.server.URL, path, io.Discard); err == nil {
		t.Fatal("expected error for unsupported agent")
	}
	if _, err := os.Stat(secretPath); !os.IsNotExist(err) {
		t.Fatalf("a rejected env.yaml still wrote its secret file: %v", err)
	}
}
