package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func setupConfigTestEnv(t *testing.T) (home, cfgDir string) {
	t.Helper()
	root := t.TempDir()
	home = filepath.Join(root, "home")
	cfgDir = filepath.Join(root, "etc")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("MAGPIE_WEB_KEY", "test-key")
	for _, envVar := range []string{
		"TEAM_WORKER_CONFIG_FILE",
		"TEAM_WORKER_PROVIDERS_FILE",
		"TEAM_WORKER_SKILLS_FILE",
		"TEAM_WORKER_MCP_FILE",
		"TEAM_WORKER_ENV_CONFIG_FILE",
		"TEAM_WORKER_PLUGIN_FILE",
		"TEAM_WORKER_PROMPT_FILE",
		"TEAM_WORKER_MASKING",
	} {
		t.Setenv(envVar, "")
	}
	oldDir := defaultConfigDir
	defaultConfigDir = cfgDir
	t.Cleanup(func() { defaultConfigDir = oldDir })
	return home, cfgDir
}

func TestUnifiedConfigEndToEndSingleLogin(t *testing.T) {
	home, cfgDir := setupConfigTestEnv(t)
	log := fakeMagpie(t)
	bin := filepath.Dir(log)
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	secretFile := filepath.Join(home, ".config/team-worker/git-credentials")
	configYAML := `
providers:
  - id: internal
    api: openai
    url_env: LLM_API_BASE
    key: ""
    models: [deepseek-v4.1-flash]
groups: []
codex:
  model: internal/deepseek-v4.1-flash
skills:
  sources:
    - source: /opt/team-worker/skills
      agents: [codex]
mcp:
  servers:
    - name: magpie-memory
      transport: http
      url: http://127.0.0.1:3425/mcp/magpie/memory
      agents: [codex]
env:
  agents: [codex]
  vars:
    API_TOKEN: s3cr3t
  files:
    - path: ` + secretFile + `
      content: "https://user:token@git.example.com\n"
plugins: []
instructions:
  shared: "Be concise."
  agents: [codex]
`
	writeFile(t, cfgDir, "config.yaml", configYAML)

	raw, err := resolveProvidersRaw()
	if err != nil {
		t.Fatal(err)
	}
	if err := configureMagpieRaw(raw, map[string]string{"LLM_API_BASE": "http://gateway:8000/v1"}, runMagpie); err != nil {
		t.Fatal(err)
	}
	calls := magpieCalls(t, log)
	if !slices.ContainsFunc(calls, func(c []string) bool { return slices.Equal(c, []string{"codex", "internal/deepseek-v4.1-flash"}) }) {
		t.Fatalf("codex model was not configured: %v", calls)
	}

	lib := newFakeLibrary(t)
	lib.respond("GET /api/settings", `{"theme":"dark"}`)
	lib.respond("POST /api/settings", `{"theme":"dark","redact":true}`)
	lib.respond("GET /api/library", `{
		"agents": [{"id": "codex"}],
		"envAgents": [{"id": "codex"}],
		"env": [],
		"servers": [],
		"instructions": {"agents": [{"agent": "codex"}]}
	}`)
	lib.respond("POST /api/library/env/save", `{"result": {}}`)
	lib.respond("POST /api/library/skills/probe", `{"kind": "local", "candidates": [{"name": "how", "path": "how", "have": false}]}`)
	lib.respond("POST /api/library/skills/install", `{"result": {"installed": ["how"]}}`)
	lib.respond("POST /api/library/all/sync", `{"result": {}}`)
	lib.respond("POST /api/library/servers/save", `{"result": {}}`)
	lib.respond("POST /api/library/instructions/save", `{"result": {"problems": []}}`)

	var out, errOut bytes.Buffer
	if err := applyConfig(lib.server.URL, &out, &errOut); err != nil {
		t.Fatalf("applyConfig failed: %v (stderr=%s)", err, errOut.String())
	}
	// Login GET /?k=... runs once, shared across masking, env, skills, mcp, prompt.
	if lib.key != "test-key" {
		t.Fatalf("lib.key = %q, want test-key", lib.key)
	}
	wantPosts := []string{
		"/api/settings",
		"/api/library/env/save",
		"/api/library/skills/probe",
		"/api/library/skills/install",
		"/api/library/all/sync",
		"/api/library/servers/save",
		"/api/library/instructions/save",
	}
	if !slices.Equal(lib.posts, wantPosts) {
		t.Fatalf("posts = %v, want %v", lib.posts, wantPosts)
	}
	// Verify only a single login occurred: 1 GET /?k= + 1 redirected GET / +
	// 1 GET/1 POST settings + 4 GET /api/library + 5 POSTs = 14 total requests.
	if got := lib.requestCount(); got != 14 {
		t.Fatalf("requestCount = %d, want 14 (single login across all steps)", got)
	}
	if _, err := os.Stat(secretFile); err != nil {
		t.Fatalf("secret file not written: %v", err)
	}
}

func TestLegacyFilesOverrideUnifiedConfigAndMissingOptionalsAreSkipped(t *testing.T) {
	_, cfgDir := setupConfigTestEnv(t)
	writeFile(t, cfgDir, "config.yaml", `
providers:
  - id: from-unified
    url: http://unified:8000/v1
    key: ""
    models: [m1]
skills:
  sources:
    - source: /from-unified
      agents: [codex]
`)
	writeFile(t, cfgDir, "providers.yaml", `
providers:
  - id: from-legacy
    url: http://legacy:8000/v1
    key: ""
    models: [m2]
`)
	writeFile(t, cfgDir, "skills.yaml", `
sources:
  - source: /from-legacy
    agents: [codex]
`)

	raw, err := resolveProvidersRaw()
	if err != nil {
		t.Fatal(err)
	}
	m, ok := asMap(raw)
	if !ok {
		t.Fatalf("providers raw = %T", raw)
	}
	providers := m["providers"].([]any)
	if id := providers[0].(map[string]any)["id"]; id != "from-legacy" {
		t.Fatalf("provider id = %v, want from-legacy", id)
	}

	sources, err := resolveSkillsSources()
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 1 || sources[0].Source != "/from-legacy" {
		t.Fatalf("skills sources = %+v, want /from-legacy", sources)
	}

	// Missing optional files (env, mcp, plugin, prompt) are skipped cleanly.
	t.Setenv("TEAM_WORKER_MASKING", "0")
	lib := newFakeLibrary(t)
	lib.respond("GET /api/library", `{"agents": [{"id": "codex"}]}`)
	lib.respond("POST /api/library/skills/probe", `{"kind": "local", "candidates": [{"name": "s", "path": "s", "have": true}]}`)
	lib.respond("POST /api/library/all/sync", `{"result": {}}`)
	if err := applyConfig(lib.server.URL, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
}

func TestExplicitEnvOverridesAndLegacyDefaultFallback(t *testing.T) {
	_, cfgDir := setupConfigTestEnv(t)
	writeFile(t, cfgDir, "config.yaml", `
providers:
  - id: from-unified
    url: http://unified:8000/v1
    key: ""
    models: [m1]
`)

	// Legacy Dockerfile ENV TEAM_WORKER_PROVIDERS_FILE=/etc/team-worker/providers.yaml
	// still falls back to config.yaml when providers.yaml does not exist.
	t.Setenv("TEAM_WORKER_PROVIDERS_FILE", filepath.Join(cfgDir, "providers.yaml"))
	raw, err := resolveProvidersRaw()
	if err != nil {
		t.Fatalf("fallback from absent default providers.yaml failed: %v", err)
	}
	if id := raw.(map[string]any)["providers"].([]any)[0].(map[string]any)["id"]; id != "from-unified" {
		t.Fatalf("provider id = %v, want from-unified", id)
	}

	// Custom missing explicit path must fail.
	t.Setenv("TEAM_WORKER_PROVIDERS_FILE", filepath.Join(cfgDir, "custom-missing.yaml"))
	if _, err := resolveProvidersRaw(); err == nil {
		t.Fatal("expected error for missing explicit TEAM_WORKER_PROVIDERS_FILE")
	}

	// Custom valid explicit path overrides both config.yaml and default providers.yaml.
	custom := writeFile(t, t.TempDir(), "custom-providers.yaml", `
providers:
  - id: from-explicit
    url: http://explicit:8000/v1
    key: ""
    models: [m3]
`)
	t.Setenv("TEAM_WORKER_PROVIDERS_FILE", custom)
	raw, err = resolveProvidersRaw()
	if err != nil {
		t.Fatal(err)
	}
	if id := raw.(map[string]any)["providers"].([]any)[0].(map[string]any)["id"]; id != "from-explicit" {
		t.Fatalf("provider id = %v, want from-explicit", id)
	}

	// Missing explicit TEAM_WORKER_MCP_FILE must fail applyConfig.
	t.Setenv("TEAM_WORKER_MCP_FILE", filepath.Join(cfgDir, "missing-mcp.yaml"))
	lib := newFakeLibrary(t)
	if err := applyConfig(lib.server.URL, io.Discard, io.Discard); err == nil {
		t.Fatal("expected error for missing explicit TEAM_WORKER_MCP_FILE")
	}
}

func TestUnifiedConfigValidationPreventsSideEffects(t *testing.T) {
	home, cfgDir := setupConfigTestEnv(t)

	// Unknown top-level key in config.yaml must fail before any Magpie call.
	writeFile(t, cfgDir, "config.yaml", "unknown_section: 1\n")
	if _, err := resolveProvidersRaw(); err == nil {
		t.Fatal("expected error for unknown top-level key")
	}
	lib := newFakeLibrary(t)
	if err := applyConfig(lib.server.URL, io.Discard, io.Discard); err == nil {
		t.Fatal("expected error in applyConfig for unknown top-level key")
	}
	if lib.requestCount() != 0 {
		t.Fatalf("requests = %d, want 0", lib.requestCount())
	}

	// Invalid mcp section must abort before env writes secret files or calls Magpie.
	secretFile := filepath.Join(home, "should-not-exist")
	writeFile(t, cfgDir, "config.yaml", `
env:
  files:
    - path: `+secretFile+`
      content: "secret"
mcp:
  servers:
    - name: bad
      transport: grpc
      agents: [codex]
`)
	if err := applyConfig(lib.server.URL, io.Discard, io.Discard); err == nil {
		t.Fatal("expected validation error for invalid mcp transport")
	}
	if _, err := os.Stat(secretFile); !os.IsNotExist(err) {
		t.Fatalf("secret file written despite mcp validation error: %v", err)
	}
	if lib.requestCount() != 0 {
		t.Fatalf("requests = %d, want 0", lib.requestCount())
	}
}

func TestApplyMaskingFailureIsNonFatal(t *testing.T) {
	home, cfgDir := setupConfigTestEnv(t)
	secretFile := filepath.Join(home, "written-secret")
	writeFile(t, cfgDir, "config.yaml", `
env:
  files:
    - path: `+secretFile+`
      content: "ok"
`)
	lib := newFakeLibrary(t)
	lib.respond("GET /api/settings", `500|boom`)

	var errOut bytes.Buffer
	if err := applyConfig(lib.server.URL, io.Discard, &errOut); err != nil {
		t.Fatalf("applyConfig failed when masking failed: %v", err)
	}
	if !strings.Contains(errOut.String(), "Magpie privacy masking could not be turned on") {
		t.Fatalf("stderr = %q, want masking warning", errOut.String())
	}
	if _, err := os.Stat(secretFile); err != nil {
		t.Fatalf("env file not written after masking warning: %v", err)
	}
}

func TestSkillsUpdateWorksWithUnifiedConfig(t *testing.T) {
	_, cfgDir := setupConfigTestEnv(t)
	writeFile(t, cfgDir, "config.yaml", `
skills:
  sources:
    - source: https://git.example/team/wanted.git
      agents: [codex]
`)
	sources, err := resolveSkillsSources()
	if err != nil {
		t.Fatal(err)
	}
	lib := newFakeLibrary(t)
	lib.respond("GET /api/library",
		`{"agents": [{"id": "codex"}]}`,
		`{"skills": [{"name": "wanted", "kind": "git", "repo": "git.example/team/wanted"}]}`)
	lib.respond("POST /api/library/skills/probe",
		`{"kind": "git", "candidates": [{"name": "wanted", "path": "skills/wanted", "have": true}]}`)
	lib.respond("POST /api/library/skills/update-some", `{"result": {"updated": ["wanted"]}}`)
	lib.respond("POST /api/library/all/sync", `{"result": {}}`)

	if err := configureSkillSources(func() (*Library, error) { return openLibrary(lib.server.URL) }, sources, true, io.Discard); err != nil {
		t.Fatal(err)
	}
	want := []string{"/api/library/skills/probe", "/api/library/skills/update-some", "/api/library/all/sync"}
	if !slices.Equal(lib.posts, want) {
		t.Fatalf("posts = %v, want %v", lib.posts, want)
	}
}
