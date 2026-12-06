package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"
)

// envCmd applies env.yaml: it upserts environment variables into Magpie
// Library (which writes them into each agent's config, e.g. Codex config.toml)
// and writes any optional 0600 secret files.
func envCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "env FILE",
		Short: "Apply env.yaml variables to Magpie Library and write optional secret files",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			err := configureEnv(magpieWebBase, args[0], cmd.OutOrStdout())
			if errors.Is(err, errYAML) {
				return exitError{code: 1, msg: "env setup failed; check the format of env.yaml."}
			}
			return failWith("env setup failed: ", err)
		},
	}
}

type envFileSpec struct {
	path    string
	content string
}

type envConfig struct {
	agents []string
	vars   map[string]string
	files  []envFileSpec
}

func readEnvConfig(path string) (envConfig, error) {
	v, err := loadYAML(path)
	if errors.Is(err, os.ErrNotExist) {
		return envConfig{}, nil
	}
	if err != nil {
		return envConfig{}, err
	}
	return parseEnvConfig(v)
}

func parseEnvConfig(v any) (envConfig, error) {
	if v == nil {
		return envConfig{}, nil
	}
	cfgMap, ok := asMap(v)
	if !ok || !keysWithin(cfgMap, "agents", "vars", "files") {
		return envConfig{}, errors.New("env.yaml only supports agents, vars and files")
	}
	out := envConfig{
		agents: []string{"codex"},
		vars:   map[string]string{},
	}
	if rawAgents, present := cfgMap["agents"]; present && rawAgents != nil {
		agents, ok := stringList(rawAgents)
		if !ok || len(agents) == 0 {
			return envConfig{}, errors.New("env.yaml agents must be a non-empty list of strings")
		}
		out.agents = agents
	}
	if rawVars, present := cfgMap["vars"]; present && rawVars != nil {
		vars, ok := stringMap(rawVars)
		if !ok {
			return envConfig{}, errors.New("env.yaml vars must map environment variable names to strings")
		}
		for name := range vars {
			if !environmentName.MatchString(name) {
				return envConfig{}, fmt.Errorf("invalid environment variable name %q", name)
			}
		}
		out.vars = vars
	}
	if rawFiles, present := cfgMap["files"]; present && rawFiles != nil {
		items, ok := rawFiles.([]any)
		if !ok {
			return envConfig{}, errors.New("env.yaml files must be a list")
		}
		seen := map[string]bool{}
		for _, item := range items {
			m, ok := asMap(item)
			if !ok || !keysExactly(m, "path", "content") {
				return envConfig{}, errors.New("each env.yaml file must have only path and content")
			}
			p, okP := m["path"].(string)
			c, okC := m["content"].(string)
			if !okP || strings.TrimSpace(p) == "" || !filepath.IsAbs(p) {
				return envConfig{}, errors.New("env.yaml file path must be an absolute path")
			}
			if !okC {
				return envConfig{}, errors.New("env.yaml file content must be a string")
			}
			clean := filepath.Clean(p)
			if seen[clean] {
				return envConfig{}, errors.New("env.yaml file paths must be unique")
			}
			seen[clean] = true
			out.files = append(out.files, envFileSpec{path: clean, content: c})
		}
	}
	return out, nil
}

// supportedEnvAgents returns the agent IDs from /api/library envAgents that
// support Magpie-managed environment variables (no "no" restriction field).
func supportedEnvAgents(list any) map[string]bool {
	out := map[string]bool{}
	items, _ := list.([]any)
	for _, item := range items {
		m, ok := asMap(item)
		if !ok {
			continue
		}
		id, _ := m["id"].(string)
		no, _ := m["no"].(string)
		if id != "" && strings.TrimSpace(no) == "" {
			out[id] = true
		}
	}
	return out
}

func configureEnv(base, path string, out io.Writer) error {
	cfg, err := readEnvConfig(path)
	if err != nil {
		return err
	}
	return configureEnvWithLib(func() (*Library, error) { return openLibrary(base) }, cfg, out)
}

func configureEnvWithLib(getLib func() (*Library, error), cfg envConfig, out io.Writer) error {
	if len(cfg.vars) == 0 && len(cfg.files) == 0 {
		return nil
	}
	// Check the agents against Magpie before writing any secret file, so a
	// rejected config leaves nothing behind.
	var lib *Library
	var view map[string]any
	if len(cfg.vars) > 0 {
		var err error
		if lib, err = getLib(); err != nil {
			return err
		}
		if view, err = lib.View("/api/library", nil); err != nil {
			return err
		}
		known := supportedEnvAgents(view["envAgents"])
		for _, agent := range cfg.agents {
			if !known[agent] {
				return fmt.Errorf("env.yaml names agent %q that Magpie Library env does not support", agent)
			}
		}
	}
	for _, f := range cfg.files {
		if err := writeAtomic(f.path, []byte(f.content), 0o600); err != nil {
			return fmt.Errorf("write %s: %w", f.path, err)
		}
	}
	if len(cfg.vars) > 0 {
		existing := agentIDs(view["env"], "name")
		names := make([]string, 0, len(cfg.vars))
		for name := range cfg.vars {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			old := ""
			if existing[name] {
				old = name
			}
			entry := map[string]any{
				"name":   name,
				"value":  cfg.vars[name],
				"agents": cfg.agents,
			}
			if _, err := lib.Change("env/save", map[string]any{"old": old, "env": entry}); err != nil {
				return err
			}
			existing[name] = true
		}
	}
	fmt.Fprintf(out, "env: configured %d variable(s) and %d file(s).\n", len(cfg.vars), len(cfg.files))
	return nil
}
