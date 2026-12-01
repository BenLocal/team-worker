package profile

import (
	"fmt"
	"sort"
	"strings"
)

// Source says where a preset comes from.
const (
	SourceBuiltin = "builtin"
	SourceLocal   = "local"
)

// Builtin returns the built-in preset catalog.
func Builtin() map[string]Preset {
	presets := map[string]Preset{
		"openai-official": {Description: "Official Codex setup using OpenAI auth.",
			AuthEnv: "OPENAI_API_KEY", ClientOverrides: map[string]Profile{
				"codex": {Agent: "codex", Model: "gpt-5.4"}}},
		"openrouter": {Description: "Codex through OpenRouter.",
			AuthEnv: "OPENROUTER_API_KEY", ClientOverrides: map[string]Profile{
				"codex": {Agent: "codex", Model: "openai/gpt-5.4", BaseURL: "https://openrouter.ai/api/v1"}}},
	}
	for k, v := range presets {
		presets[k] = v.normalized()
	}
	return presets
}

// Listed is a preset with its source.
type Listed struct {
	Preset Preset `json:"preset"`
	Source string `json:"source"`
}

// List combines the built-ins with local presets; a local preset replaces
// a built-in of the same name.
func List(c Config) map[string]Listed {
	out := map[string]Listed{}
	for name, p := range Builtin() {
		out[name] = Listed{Preset: p, Source: SourceBuiltin}
	}
	for name, p := range c.Presets {
		out[name] = Listed{Preset: p.normalized(), Source: SourceLocal}
	}
	return out
}

// Find returns a preset by name, local first.
func Find(c Config, name string) (Listed, error) {
	l, ok := List(c)[name]
	if !ok {
		return Listed{}, fmt.Errorf("Unknown preset '%s'", name)
	}
	return l, nil
}

// Editable returns a copy of the local preset, else of the built-in, else an
// empty one, so editing a built-in name creates a local override.
func Editable(c Config, name string) Preset {
	if p, ok := c.Presets[name]; ok {
		return p.Clone()
	}
	if p, ok := Builtin()[name]; ok {
		return p.Clone()
	}
	return Preset{}.normalized()
}

// NormalizeClient lower-cases a client name and maps aliases.
func NormalizeClient(client string) string {
	c := strings.ToLower(strings.TrimSpace(client))
	if c == "codex-cli" {
		return "codex"
	}
	return c
}

// Clients lists a preset's client names in order.
func Clients(p Preset) []string {
	out := make([]string, 0, len(p.ClientOverrides))
	for k := range p.ClientOverrides {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Generate derives a client profile from a preset: the client override, with
// the preset's description, endpoint and auth variable filling empty fields
// and the preset's env under the override's. The default name is <client>-<preset>.
func Generate(c Config, presetName, client, name string) (string, Profile, error) {
	l, err := Find(c, presetName)
	if err != nil {
		return "", Profile{}, err
	}
	client = NormalizeClient(client)
	override, ok := l.Preset.ClientOverrides[client]
	if !ok {
		return "", Profile{}, fmt.Errorf("Preset '%s' does not define a client override for '%s'", presetName, client)
	}
	p := override.Clone()
	if len(p.Command) == 0 && p.Agent == "" {
		p.Agent = client
	}
	if p.Description == "" {
		p.Description = l.Preset.Description
	}
	if p.BaseURL == "" {
		p.BaseURL = l.Preset.BaseURL
	}
	if p.APIKeyEnv == "" {
		p.APIKeyEnv = l.Preset.AuthEnv
	}
	if len(l.Preset.Env) > 0 {
		env := map[string]string{}
		for k, v := range l.Preset.Env {
			env[k] = v
		}
		for k, v := range p.Env {
			env[k] = v
		}
		p.Env = env
	}
	if name == "" {
		name = client + "-" + presetName
	}
	return name, p, nil
}
