package spawn

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/benlocal/team-worker/internal/model"
)

// EnvLayer is model's, so spawn requests can carry layers over the API.
type EnvLayer = model.EnvLayer

type EnvSpec struct {
	// Caller is the environment team-worker runs in, as from os.Environ.
	Caller []string
	// Layers apply in order: profile, template, template agent, --env.
	Layers []EnvLayer
	// Identity holds the TEAM_WORKER_* variables; no layer may override them.
	Identity map[string]string
	// WorkerBin's directory goes first on PATH so agents find team-worker.
	WorkerBin string
}

// Env is the composed environment and, for each variable, the layer that set it.
type Env struct {
	Vars   map[string]string
	Origin map[string]string
}

var refRE = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// ComposeEnv builds an agent's environment from the caller's environment,
// the configured layers and the team-worker identity, in that order.
func ComposeEnv(spec EnvSpec) (Env, error) {
	caller := map[string]string{}
	for _, kv := range spec.Caller {
		if k, v, ok := strings.Cut(kv, "="); ok {
			caller[k] = v
		}
	}
	e := Env{Vars: map[string]string{}, Origin: map[string]string{}}
	set := func(k, v, origin string) { e.Vars[k], e.Origin[k] = v, origin }
	unset := func(k string) { delete(e.Vars, k); delete(e.Origin, k) }

	for k, v := range caller {
		set(k, v, "caller")
	}
	// Interactive CLIs such as Codex refuse TERM=dumb, which non-interactive shells pass down.
	if t := e.Vars["TERM"]; t == "" || strings.EqualFold(t, "dumb") {
		set("TERM", "xterm-256color", "team-worker")
	}
	// Clear caller terminal multiplexer variables so spawned agents do not attach to it.
	unset("TMUX")
	unset("TMUX_PANE")

	for _, l := range spec.Layers {
		for _, k := range l.Unset {
			unset(k)
		}
		for k, v := range l.Set {
			if _, ok := spec.Identity[k]; ok {
				return Env{}, fmt.Errorf("%s sets %s, which team-worker manages", l.Name, k)
			}
			expanded, err := expand(v, caller)
			if err != nil {
				return Env{}, fmt.Errorf("%s: %s: %w", l.Name, k, err)
			}
			set(k, expanded, l.Name)
		}
	}
	for k, v := range spec.Identity {
		set(k, v, "team-worker")
	}
	if spec.WorkerBin != "" {
		path := filepath.Dir(spec.WorkerBin)
		if p := e.Vars["PATH"]; p != "" {
			path += string(os.PathListSeparator) + p
		}
		set("PATH", path, e.Origin["PATH"]+" + team-worker")
	}
	return e, nil
}

// expand replaces ${NAME} with the caller's variable; a missing one is an
// error, so a typo never becomes an empty credential.
func expand(v string, caller map[string]string) (string, error) {
	var missing string
	out := refRE.ReplaceAllStringFunc(v, func(ref string) string {
		name := refRE.FindStringSubmatch(ref)[1]
		val, ok := caller[name]
		if !ok && missing == "" {
			missing = name
		}
		return val
	})
	if missing != "" {
		return "", fmt.Errorf("${%s} is not set in the environment", missing)
	}
	return out, nil
}
