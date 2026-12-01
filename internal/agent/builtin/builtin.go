// Package builtin holds team-worker's built-in agent adapter for Codex. The
// agent package knows how adapters behave; this package says how Codex is
// started. Other CLIs can still be added as TOML adapters.
package builtin

import "github.com/benlocal/team-worker/internal/agent"

var arg = agent.PromptMode{Kind: "arg"}

// Defs lists the built-in adapters.
func Defs() []agent.Def {
	return []agent.Def{codex()}
}

// Registry returns a registry with only the built-in adapters.
func Registry() *agent.Registry { return agent.NewRegistry(Defs()) }

// Load reads every *.toml adapter in dir on top of the built-in adapters. A
// missing directory is not an error.
func Load(dir string) (*agent.Registry, error) { return agent.LoadDir(Defs(), dir) }
