package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/benlocal/team-worker/internal/config"
	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/profile"
	"github.com/benlocal/team-worker/internal/spawn"
)

// TestProfile runs one non-interactive command with the profile environment.
func TestProfile(ctx context.Context, name, prompt, cwd string) (model.ProfileTest, error) {
	cfg, err := profile.Load(config.FilePath())
	if err != nil {
		return model.ProfileTest{}, err
	}
	p, ok := cfg.Profiles[name]
	if !ok {
		return model.ProfileTest{}, fmt.Errorf("Profile '%s' not found", name)
	}
	caller := os.Environ()
	applied, err := profile.Apply(p, nil, profile.CallerEnv(caller))
	if err != nil {
		return model.ProfileTest{}, err
	}
	args, stdin := prepareBatchCommand(applied.Command, prompt, true, false)
	env, err := spawn.ComposeEnv(spawn.EnvSpec{Caller: caller,
		Layers: []spawn.EnvLayer{{Name: "profile " + name, Set: applied.Env}}})
	if err != nil {
		return model.ProfileTest{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	run := exec.CommandContext(ctx, args[0], args[1:]...)
	run.Dir = cwd
	for k, v := range env.Vars {
		run.Env = append(run.Env, k+"="+v)
	}
	if stdin != "" {
		run.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	run.Stdout, run.Stderr = &stdout, &stderr
	res := model.ProfileTest{Profile: name, Agent: applied.Agent, Command: HidePrompt(args, prompt)}
	err = run.Run()
	var exitErr *exec.ExitError
	switch {
	case errors.As(err, &exitErr):
		res.ReturnCode = exitErr.ExitCode()
	case err != nil:
		return model.ProfileTest{}, fmt.Errorf("run %s: %w", args[0], err)
	}
	res.Stdout, res.Stderr = stdout.String(), stderr.String()
	return res, nil
}
