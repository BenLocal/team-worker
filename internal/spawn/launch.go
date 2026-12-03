package spawn

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/benlocal/team-worker/internal/appserver"
	"github.com/benlocal/team-worker/internal/model"
)

type Options struct {
	Backend   string
	Command   []string
	EnvLayers []EnvLayer
	Identity  map[string]string
	WorkerBin string
}

// Built holds the command and environment of a prepared app-server launch.
type Built struct {
	Args []string
	Env  Env
}

// EnvList formats the composed environment as KEY=VALUE slices for exec.Cmd.
func (b Built) EnvList() []string {
	out := make([]string, 0, len(b.Env.Vars))
	for k, v := range b.Env.Vars {
		out = append(out, k+"="+v)
	}
	return out
}

// Build prepares the app-server command and environment without starting it.
func Build(opts Options) (Built, error) {
	if _, err := model.ValidateBackend(opts.Backend); err != nil {
		return Built{}, err
	}
	parsed, err := appserver.ParseCommand(opts.Command)
	if err != nil {
		return Built{}, err
	}
	env, err := ComposeEnv(EnvSpec{
		Caller:    os.Environ(),
		Layers:    opts.EnvLayers,
		Identity:  opts.Identity,
		WorkerBin: opts.WorkerBin,
	})
	if err != nil {
		return Built{}, err
	}
	if _, err := lookPath(parsed.Bin, env.Vars["PATH"]); err != nil {
		return Built{}, fmt.Errorf("agent command '%s' not found in PATH; check that it runs on its own first", parsed.Bin)
	}
	return Built{Args: append([]string{parsed.Bin}, parsed.ServerArgs...), Env: env}, nil
}

func lookPath(name, path string) (string, error) {
	if strings.Contains(name, "/") {
		return exec.LookPath(name)
	}
	for _, dir := range filepath.SplitList(path) {
		candidate := filepath.Join(dir, name)
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", exec.ErrNotFound
}
