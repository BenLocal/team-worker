package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

// Registry picks the adapter for a command: user adapters first, then
// built-ins, then the generic fallback.
type Registry struct {
	agents []Agent
}

// Def describes a built-in adapter. The agent/builtin package holds one per
// CLI; this package knows no CLI itself, only how adapters behave.
type Def struct {
	Name  string
	Names []string
	// SkipArgs and SkipEnv turn off the CLI's tool approvals.
	SkipArgs []string
	SkipEnv  map[string]string
	Prompt   PromptMode
	Env      EnvPlan
	// Adjust rewrites the arguments, e.g. Codex's exec subcommand.
	Adjust func(args []string, s Session) []string
	// Hooks adds the arguments that install team-worker hooks; HooksOn says
	// whether they are installed by default.
	Hooks   func(args []string, s Session, p *Plan) []string
	HooksOn bool
}

func (d Def) cli() *cli {
	c := &cli{name: d.Name, source: "builtin", prompt: d.Prompt, env: d.Env, adjust: d.Adjust, hooks: d.Hooks,
		hooksOn: d.HooksOn, names: d.Names, skipArgs: d.SkipArgs, skipEnv: d.SkipEnv}
	// clone gives the adapter its own slices and maps, so changing one
	// adapter never reaches the definition or another adapter.
	return c.clone()
}

// NewRegistry returns a registry with only the given built-in adapters.
func NewRegistry(defs []Def) *Registry {
	r := &Registry{}
	for _, d := range defs {
		r.agents = append(r.agents, d.cli())
	}
	return r
}

// LoadDir reads every *.toml adapter in dir on top of the built-in adapters
// defs; an adapter file can extend one of them. A missing directory is not an
// error.
func LoadDir(defs []Def, dir string) (*Registry, error) {
	base := NewRegistry(defs)
	paths, _ := filepath.Glob(filepath.Join(dir, "*.toml"))
	sort.Strings(paths)
	var user []Agent
	for _, p := range paths {
		a, err := loadFile(p, defs)
		if err != nil {
			return nil, err
		}
		user = append(user, a)
	}
	return &Registry{agents: append(user, base.agents...)}, nil
}

// For returns the first adapter that matches the command.
func (r *Registry) For(command []string) Agent {
	for _, a := range r.agents {
		if a.Match(command) {
			return a
		}
	}
	return generic()
}

// file is the TOML form of an adapter.
type file struct {
	Name               string            `toml:"name"`
	Extends            string            `toml:"extends"`
	Match              []string          `toml:"match"`
	SkipPermissions    []string          `toml:"skip_permissions"`
	SkipPermissionsEnv map[string]string `toml:"skip_permissions_env"`
	Prompt             string            `toml:"prompt"`
	PromptSubprocess   string            `toml:"prompt_subprocess"`
	Inherit            *bool             `toml:"inherit"`
	Pass               []string          `toml:"pass"`
	Unset              []string          `toml:"unset"`
	Env                map[string]string `toml:"env"`
	// Hooks switches a built-in adapter's team-worker hooks on or off.
	Hooks *bool `toml:"hooks"`
	// These keys only applied to the removed tmux backend. Older adapter
	// files keep loading; the values are ignored.
	PromptTmux string           `toml:"prompt_tmux"`
	Startup    []map[string]any `toml:"startup"`
	Nudge      *bool            `toml:"nudge"`
	AskUser    *bool            `toml:"ask_user"`
}

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func loadFile(path string, defs []Def) (Agent, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f file
	md, err := toml.Decode(string(data), &f)
	if err != nil {
		return nil, fmt.Errorf("agent adapter %s: %w", path, err)
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		return nil, fmt.Errorf("agent adapter %s: unknown key %s", path, undecoded[0])
	}
	c, err := f.build(path, defs)
	if err != nil {
		return nil, fmt.Errorf("agent adapter %s: %w", path, err)
	}
	return c, nil
}

func (f file) build(path string, defs []Def) (*cli, error) {
	var c *cli
	if f.Extends != "" {
		for _, d := range defs {
			if d.Name == f.Extends {
				c = d.cli()
			}
		}
		if c == nil {
			return nil, fmt.Errorf("extends unknown built-in adapter %q", f.Extends)
		}
	} else {
		c = generic()
	}
	c.source = path
	c.name = f.Name
	if c.name == "" {
		c.name = strings.TrimSuffix(filepath.Base(path), ".toml")
	}
	if f.Match != nil {
		c.names = nil
		for _, m := range f.Match {
			c.names = append(c.names, strings.ToLower(m))
		}
	}
	if len(c.names) == 0 {
		return nil, fmt.Errorf("set match to the executable names this adapter handles")
	}
	if f.SkipPermissions != nil {
		c.skipArgs = f.SkipPermissions
	}
	if f.SkipPermissionsEnv != nil {
		c.skipEnv = f.SkipPermissionsEnv
	}
	// prompt_subprocess is the older name of prompt and wins when both are set.
	// Resolve the winning value before parsing so an older file with
	// prompt = "paste" and prompt_subprocess = "stdin" still loads.
	promptValue := f.Prompt
	if f.PromptSubprocess != "" {
		promptValue = f.PromptSubprocess
	}
	if promptValue != "" {
		mode, err := ParsePromptMode(promptValue)
		if err != nil {
			return nil, err
		}
		c.prompt = mode
	}
	if f.Hooks != nil {
		if *f.Hooks && c.hooks == nil {
			return nil, fmt.Errorf("hooks = true needs extends with a built-in adapter that has hooks (codex)")
		}
		c.hooksOn = *f.Hooks
	}
	if f.Inherit != nil {
		c.env.NoInherit = !*f.Inherit
	}
	c.env.Pass = append(c.env.Pass, f.Pass...)
	c.env.Unset = append(c.env.Unset, f.Unset...)
	if c.env.Set == nil {
		c.env.Set = map[string]string{}
	}
	for k, v := range f.Env {
		c.env.Set[k] = v
	}
	for _, names := range [][]string{c.env.Pass, c.env.Unset, keys(c.env.Set), keys(c.skipEnv)} {
		for _, k := range names {
			if !envNameRE.MatchString(k) {
				return nil, fmt.Errorf("invalid environment variable name %q", k)
			}
		}
	}
	return c, nil
}

func keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// generic handles any other CLI: no permission flags, prompt fed on stdin.
func generic() *cli {
	return &cli{name: "generic", source: "builtin", prompt: PromptMode{Kind: "stdin"}}
}
