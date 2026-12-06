package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

// defaultConfigDir holds the container-mounted Magpie/team-worker config files.
var defaultConfigDir = "/etc/team-worker"

var unifiedTopKeys = []string{
	"providers", "groups", "codex", "claude",
	"skills", "mcp", "env", "plugins", "instructions",
}

func applyCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "apply",
		Short: "Apply plugins, masking, env, skills, MCP and instructions from config.yaml or legacy YAML files",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			err := applyConfig(magpieWebBase, cmd.OutOrStdout(), cmd.ErrOrStderr())
			if errors.Is(err, errYAML) {
				return exitError{code: 1, msg: "config setup failed; check the YAML syntax in /etc/team-worker."}
			}
			return failWith("config setup failed: ", err)
		},
	}
}

func isUnifiedConfigPath(path string) bool {
	clean := filepath.Clean(path)
	if filepath.Base(clean) == "config.yaml" {
		return true
	}
	if explicit := strings.TrimSpace(os.Getenv("TEAM_WORKER_CONFIG_FILE")); explicit != "" {
		return clean == filepath.Clean(explicit)
	}
	return false
}

func loadUnifiedConfig(path string) (map[string]any, error) {
	v, err := loadYAML(path)
	if err != nil {
		return nil, err
	}
	if v == nil {
		return map[string]any{}, nil
	}
	m, ok := asMap(v)
	if !ok || !keysWithin(m, unifiedTopKeys...) {
		return nil, errors.New("config.yaml must be a YAML object with known top-level sections")
	}
	return m, nil
}

func extractProviderSection(unified map[string]any) map[string]any {
	out := map[string]any{}
	for _, key := range []string{"providers", "groups", "codex", "claude"} {
		if v, ok := unified[key]; ok {
			out[key] = v
		}
	}
	return out
}

func resolveSectionFile(envVar, legacyName string) (string, bool, error) {
	legacyDefault := filepath.Join(defaultConfigDir, legacyName)
	if v := strings.TrimSpace(os.Getenv(envVar)); v != "" {
		clean := filepath.Clean(v)
		// Treat an explicit default path (e.g. from an older base image ENV) as
		// non-binding so config.yaml can still serve as fallback when absent.
		if clean != filepath.Clean(legacyDefault) {
			if _, err := os.Stat(clean); err != nil {
				return "", false, err
			}
			return clean, true, nil
		}
	}
	if _, err := os.Stat(legacyDefault); err == nil {
		return legacyDefault, true, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", false, err
	}
	return "", false, nil
}

func resolveUnifiedConfigPath() (string, error) {
	if v := strings.TrimSpace(os.Getenv("TEAM_WORKER_CONFIG_FILE")); v != "" {
		clean := filepath.Clean(v)
		if _, err := os.Stat(clean); err != nil {
			return "", err
		}
		return clean, nil
	}
	def := filepath.Join(defaultConfigDir, "config.yaml")
	if _, err := os.Stat(def); err == nil {
		return def, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return "", nil
}

func loadOptionalUnifiedConfig() (map[string]any, error) {
	cfgPath, err := resolveUnifiedConfigPath()
	if err != nil || cfgPath == "" {
		return nil, err
	}
	return loadUnifiedConfig(cfgPath)
}

func resolveProvidersRaw() (any, error) {
	path, found, err := resolveSectionFile("TEAM_WORKER_PROVIDERS_FILE", "providers.yaml")
	if err != nil {
		return nil, err
	}
	if found {
		return loadYAML(path)
	}
	unified, err := loadOptionalUnifiedConfig()
	if err != nil {
		return nil, err
	}
	if unified != nil {
		return extractProviderSection(unified), nil
	}
	return nil, errors.New("no providers configuration found")
}

func resolveSection[T any](
	envVar, legacyName string,
	readFile func(string) (T, error),
	unified map[string]any, unifiedKey string,
	parseValue func(any) (T, error),
) (T, error) {
	var zero T
	path, found, err := resolveSectionFile(envVar, legacyName)
	if err != nil {
		return zero, err
	}
	if found {
		return readFile(path)
	}
	if unified != nil {
		if v, ok := unified[unifiedKey]; ok && v != nil {
			return parseValue(v)
		}
	}
	return zero, nil
}

func resolveSkillsSources() ([]skillSource, error) {
	unified, err := loadOptionalUnifiedConfig()
	if err != nil {
		return nil, err
	}
	return resolveSection("TEAM_WORKER_SKILLS_FILE", "skills.yaml", readSkillSources, unified, "skills", parseSkillSources)
}

func applyConfig(base string, out, errOut io.Writer) error {
	unified, err := loadOptionalUnifiedConfig()
	if err != nil {
		return err
	}
	// Validate every section before touching disk or calling Magpie.
	plugins, err := resolveSection("TEAM_WORKER_PLUGIN_FILE", "plugin.yaml", readPlugins, unified, "plugins", parsePluginSpecs)
	if err != nil {
		return err
	}
	envCfg, err := resolveSection("TEAM_WORKER_ENV_CONFIG_FILE", "env.yaml", readEnvConfig, unified, "env", parseEnvConfig)
	if err != nil {
		return err
	}
	skillSources, err := resolveSection("TEAM_WORKER_SKILLS_FILE", "skills.yaml", readSkillSources, unified, "skills", parseSkillSources)
	if err != nil {
		return err
	}
	mcpServers, err := resolveSection("TEAM_WORKER_MCP_FILE", "mcp.yaml", readMCPServers, unified, "mcp", parseMCPServers)
	if err != nil {
		return err
	}
	instructions, err := resolveSection("TEAM_WORKER_PROMPT_FILE", "prompt.yaml", readInstructions, unified, "instructions", parseInstructions)
	if err != nil {
		return err
	}

	lib := &lazyLibrary{base: base}
	if _, err := configurePluginList(plugins, out, errOut); err != nil {
		return fmt.Errorf("plugin setup failed: %w", err)
	}
	if os.Getenv("TEAM_WORKER_MASKING") != "0" {
		if err := enableMaskingWithLib(lib.get, out); err != nil {
			fmt.Fprintln(errOut, "Magpie privacy masking could not be turned on; retrying on the next start.")
		}
	}
	// Apply env before skills so private Git credentials are written first.
	if err := configureEnvWithLib(lib.get, envCfg, out); err != nil {
		return fmt.Errorf("env setup failed: %w", err)
	}
	if err := configureSkillSources(lib.get, skillSources, false, out); err != nil {
		return fmt.Errorf("skills setup failed: %w", err)
	}
	if err := configureMCPServers(lib.get, mcpServers, out); err != nil {
		return fmt.Errorf("MCP setup failed: %w", err)
	}
	if err := configureInstructions(lib.get, instructions, out); err != nil {
		return fmt.Errorf("prompt setup failed: %w", err)
	}
	return nil
}
