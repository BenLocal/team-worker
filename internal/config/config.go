// Package config resolves file locations and the calling agent's identity.
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	envDataDir = "TEAM_WORKER_DATA_DIR"
	envSocket  = "TEAM_WORKER_SOCKET"
)

// MemoryOptions configures daemon-owned personal files.
type MemoryOptions struct {
	Root         string `json:"root,omitempty"`
	ContextBytes int    `json:"context_bytes,omitempty"`
	PollSeconds  int    `json:"poll_seconds,omitempty"`
}

// File is the optional ~/.team-worker/config.json.
type File struct {
	Memory MemoryOptions `json:"memory,omitempty"`

	DataDir   string `json:"data_dir"`
	User      string `json:"user"`
	ServerURL string `json:"server_url,omitempty"`
	// Workspace is the daemon's worktree mode for spawn: auto, always or never.
	Workspace string `json:"workspace,omitempty"`
	// Remotes are deployments the CLI reaches as an operator with --remote.
	Remotes map[string]Remote `json:"remotes,omitempty"`
}

// Remote is a named deployment: its API URL, including any reverse-proxy
// path, the API key, and the sender name used there.
type Remote struct {
	ServerURL string `json:"server_url"`
	APIKey    string `json:"api_key"`
	// As names the operator in messages and tasks (default "operator").
	As string `json:"as,omitempty"`
	// UseProxy sends requests through the environment's proxy, which is
	// bypassed by default since deployments are usually on the LAN.
	UseProxy bool `json:"use_proxy,omitempty"`
}

func homeDir() string {
	if h, err := os.UserHomeDir(); err == nil {
		return h
	}
	return "."
}

// FilePath is fixed and never moves with data_dir.
func FilePath() string { return filepath.Join(homeDir(), ".team-worker", "config.json") }

func Load() File {
	var f File
	if data, err := os.ReadFile(FilePath()); err == nil {
		_ = json.Unmarshal(data, &f)
	}
	return f
}

// ServerURL selects remote HTTP mode when set; otherwise the client uses its socket.
func ServerURL() string {
	if value, set := os.LookupEnv("TEAM_WORKER_SERVER_URL"); set {
		return value
	}
	return Load().ServerURL
}

// WorkspaceMode is whether spawn gives agents git worktrees: "auto" when a
// repository is known (the default), "always", or "never". It comes from
// TEAM_WORKER_WORKSPACE, then config workspace.
func WorkspaceMode() (string, error) {
	mode := os.Getenv("TEAM_WORKER_WORKSPACE")
	if mode == "" {
		mode = Load().Workspace
	}
	switch mode {
	case "":
		return "auto", nil
	case "auto", "always", "never":
		return mode, nil
	}
	return "", fmt.Errorf("invalid workspace mode %q: use auto, always or never", mode)
}

func APIKey() string { return os.Getenv("TEAM_WORKER_API_KEY") }

func HTTPAddr() string { return os.Getenv("TEAM_WORKER_HTTP_ADDR") }

func WebBasePath() string { return os.Getenv("TEAM_WORKER_WEB_BASE_PATH") }

func MagpieWebKeyPath() string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		dir = filepath.Join(homeDir(), ".config")
	}
	return filepath.Join(dir, "magpie", "web.key")
}

// MagpieSessionLogin reports whether the board session signs viewers in to
// Magpie (TEAM_WORKER_MAGPIE_SESSION_LOGIN=1).
func MagpieSessionLogin() bool { return os.Getenv("TEAM_WORKER_MAGPIE_SESSION_LOGIN") == "1" }

// OpenBaoSessionLogin reports whether the board session signs viewers in to
// the OpenBao UI (TEAM_WORKER_OPENBAO_SESSION_LOGIN=1).
func OpenBaoSessionLogin() bool { return os.Getenv("TEAM_WORKER_OPENBAO_SESSION_LOGIN") == "1" }

func OpenBaoInitPath() string { return filepath.Join(homeDir(), ".openbao", "init.json") }

// DataDir returns TEAM_WORKER_DATA_DIR, then config data_dir, then ~/.team-worker.
func DataDir() string {
	if d := os.Getenv(envDataDir); d != "" {
		return d
	}
	if d := Load().DataDir; d != "" {
		return d
	}
	return filepath.Join(homeDir(), ".team-worker")
}

func SocketPath(dataDir string) string {
	if s := os.Getenv(envSocket); s != "" {
		return s
	}
	return filepath.Join(dataDir, "team-workerd.sock")
}

func DBPath(dataDir string) string { return filepath.Join(dataDir, "team-worker.db") }
func TranscriptDBPath(dataDir string) string {
	return filepath.Join(dataDir, "transcripts.db")
}
func LockPath(dataDir string) string { return filepath.Join(dataDir, "team-workerd.lock") }
func LogPath(dataDir string) string  { return filepath.Join(dataDir, "team-workerd.log") }

// OutPath receives an autostarted daemon's stdout and stderr: startup
// errors and crashes, which rotation of the log file must not move away.
func OutPath(dataDir string) string { return filepath.Join(dataDir, "team-workerd.out") }

// WorkspaceDir is the directory a spawned agent works in unless --cwd is given.
func WorkspaceDir(dataDir, team, agent string) string {
	return filepath.Join(dataDir, "workspaces", team, agent)
}

// AgentLogPath holds the output of a subprocess-backend agent.
func AgentLogPath(dataDir, team, agent string) string {
	return filepath.Join(dataDir, "logs", team, agent+".log")
}

// AgentsDir holds TOML agent adapters that add or adjust agent CLIs.
func AgentsDir() string { return filepath.Join(homeDir(), ".team-worker", "agents") }

// StartBlockedFile optionally delays supervised children until a setup marker is removed.
func StartBlockedFile() string { return os.Getenv("TEAM_WORKER_START_BLOCKED_FILE") }

// TemplateDir holds launch templates.
func TemplateDir() string { return filepath.Join(homeDir(), ".team-worker", "templates") }

// Identity describes the agent running a CLI command, taken from the
// TEAM_WORKER_* variables that spawn sets for each agent.
type Identity struct {
	AgentID   string `json:"agentId"`
	AgentName string `json:"agentName"`
	User      string `json:"user"`
	AgentType string `json:"agentType"`
	TeamName  string `json:"teamName"`
	IsLeader  bool   `json:"isLeader"`
	// PlanModeRequired is set for agents spawned with --plan-required.
	PlanModeRequired bool `json:"planModeRequired"`
}

func IdentityFromEnv() Identity {
	user, userSet := os.LookupEnv("TEAM_WORKER_USER")
	if !userSet {
		user = Load().User
	}
	return Identity{
		AgentID:   os.Getenv("TEAM_WORKER_AGENT_ID"),
		AgentName: envOr("TEAM_WORKER_AGENT_NAME", "agent"),
		User:      user,
		AgentType: envOr("TEAM_WORKER_AGENT_TYPE", "general-purpose"),
		TeamName:  os.Getenv("TEAM_WORKER_TEAM_NAME"),
		IsLeader:  isTrue(os.Getenv("TEAM_WORKER_AGENT_LEADER")),

		PlanModeRequired: isTrue(os.Getenv("TEAM_WORKER_PLAN_MODE_REQUIRED")),
	}
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func isTrue(v string) bool {
	switch strings.ToLower(v) {
	case "1", "true", "yes":
		return true
	}
	return false
}

// PersonalMemory returns defaults for omitted or non-positive limits.
func PersonalMemory(dataDir string) MemoryOptions {
	c := Load().Memory
	if c.Root == "" {
		c.Root = filepath.Join(dataDir, "agent-data")
	}
	if c.ContextBytes < 1024 {
		c.ContextBytes = 24 << 10
	}
	if c.PollSeconds < 1 || c.PollSeconds > 86400 {
		c.PollSeconds = 10
	}
	return c
}

func MemoryPollInterval(dataDir string) time.Duration {
	return time.Duration(PersonalMemory(dataDir).PollSeconds) * time.Second
}
