// Package agent knows how an agent CLI is started on the subprocess backend:
// its permission flags, how it takes the first prompt and the environment it
// needs. The built-in adapter covers Codex; TOML files in ~/.team-worker/agents
// add other CLIs or adjust the built-in one.
package agent

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// Session describes one agent start.
type Session struct {
	// Command is the agent command as given; Command[0] is the executable.
	Command         []string
	Prompt          string
	SkipPermissions bool
	// Team, AgentName and Leader identify the agent for adapters that install
	// team-worker hooks; WorkerBin is the team-worker binary those hooks run.
	Team      string
	AgentName string
	Leader    bool
	WorkerBin string
	// StateDir is where an adapter may ask spawn to write support files.
	StateDir string
}

// Plan is how to run one session.
type Plan struct {
	Args []string
	// Stdin is fed to the agent.
	Stdin string
	Env   EnvPlan
	// Files are written before the agent starts, e.g. an extension the CLI loads.
	Files []File
}

// File is a support file an adapter needs on disk.
type File struct {
	Path    string
	Content []byte
}

// EnvPlan is an adapter's contribution to the agent environment.
type EnvPlan struct {
	// NoInherit starts from an empty environment holding only Pass.
	NoInherit bool
	Pass      []string
	Set       map[string]string
	Unset     []string
}

// Agent prepares sessions for one kind of agent CLI.
type Agent interface {
	Name() string
	// Source says where the adapter came from: "builtin" or a file path.
	Source() string
	Match(command []string) bool
	Prepare(s Session) Plan
}

// PromptMode is how a CLI takes its first prompt.
type PromptMode struct {
	Kind  string   // "arg", "flag" or "stdin"
	Flags []string // for "flag": the arguments before the prompt, e.g. ["--print", "-p"]
}

// ParsePromptMode reads "arg", "flag:<flags>" or "stdin"; <flags> may hold
// several space-separated arguments.
func ParsePromptMode(s string) (PromptMode, error) {
	switch {
	case s == "arg" || s == "stdin":
		return PromptMode{Kind: s}, nil
	case s == "paste":
		return PromptMode{}, fmt.Errorf("prompt mode paste needed the removed tmux backend; use stdin")
	case strings.HasPrefix(s, "flag:") && strings.TrimSpace(s[len("flag:"):]) != "":
		return PromptMode{Kind: "flag", Flags: strings.Fields(s[len("flag:"):])}, nil
	}
	return PromptMode{}, fmt.Errorf("invalid prompt mode %q: use arg, flag:<name> or stdin", s)
}

// cli is the adapter both built-in definitions and TOML files describe.
type cli struct {
	name     string
	source   string
	names    []string // executable basenames this adapter handles
	skipArgs []string
	skipEnv  map[string]string
	prompt   PromptMode
	env      EnvPlan
	// adjust lets a built-in adapter rewrite the arguments, e.g. Codex's exec subcommand.
	adjust func(args []string, s Session) []string
	// hooks adds the arguments that install team-worker hooks; nil when the
	// CLI has none. hooksOn says whether they are installed by default; a TOML
	// adapter can switch them on or off.
	hooks   func(args []string, s Session, p *Plan) []string
	hooksOn bool
}

func (c *cli) Name() string   { return c.name }
func (c *cli) Source() string { return c.source }

func (c *cli) Match(command []string) bool {
	return len(command) > 0 && slices.Contains(c.names, strings.ToLower(filepath.Base(command[0])))
}

func (c *cli) Prepare(s Session) Plan {
	args := slices.Clone(s.Command)
	env := EnvPlan{NoInherit: c.env.NoInherit, Pass: slices.Clone(c.env.Pass), Unset: slices.Clone(c.env.Unset),
		Set: map[string]string{}}
	for k, v := range c.env.Set {
		env.Set[k] = v
	}
	if s.SkipPermissions {
		args = append(args, c.skipArgs...)
		for k, v := range c.skipEnv {
			env.Set[k] = v
		}
	}
	if c.adjust != nil {
		args = c.adjust(args, s)
	}
	p := Plan{Env: env}
	if c.hooks != nil && c.hooksOn && s.WorkerBin != "" && s.Team != "" && s.AgentName != "" {
		args = c.hooks(args, s, &p)
	}
	if s.Prompt != "" {
		switch c.prompt.Kind {
		case "arg":
			args = append(args, s.Prompt)
		case "flag":
			args = append(append(args, c.prompt.Flags...), s.Prompt)
		case "stdin":
			p.Stdin = s.Prompt
		}
	}
	p.Args = args
	return p
}

// clone copies an adapter so a TOML file can extend it without changing the original.
func (c *cli) clone() *cli {
	cp := *c
	cp.names = slices.Clone(c.names)
	cp.skipArgs = slices.Clone(c.skipArgs)
	cp.skipEnv = map[string]string{}
	for k, v := range c.skipEnv {
		cp.skipEnv[k] = v
	}
	cp.env = EnvPlan{NoInherit: c.env.NoInherit, Pass: slices.Clone(c.env.Pass),
		Unset: slices.Clone(c.env.Unset), Set: map[string]string{}}
	for k, v := range c.env.Set {
		cp.env.Set[k] = v
	}
	return &cp
}
