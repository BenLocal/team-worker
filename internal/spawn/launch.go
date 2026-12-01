package spawn

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/benlocal/team-worker/internal/agent"
	"github.com/benlocal/team-worker/internal/agent/builtin"
	"github.com/benlocal/team-worker/internal/appserver"
	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/sysproc"
)

type Options struct {
	RunID           string
	KeepAlive       bool
	Backend         string
	Command         []string
	Adapter         agent.Agent
	Team            string
	Agent           string
	Prompt          string
	Cwd             string
	SkipPermissions bool
	IsLeader        bool
	// EnvLayers apply after the adapter's environment; Identity comes last.
	EnvLayers []EnvLayer
	Identity  map[string]string
	// WorkerBin is the team-worker binary the exit hook runs.
	WorkerBin string
	// RunDir holds short-lived env files; LogPath receives agent output.
	RunDir  string
	LogPath string
}

// Built is a prepared agent start: the final command and environment.
type Built struct {
	opts Options
	Plan agent.Plan
	Env  Env
}

type Result struct {
	Backend string   `json:"backend"`
	Target  string   `json:"target"`
	PID     int      `json:"pid"`
	Command []string `json:"command"`
}

// EnvList formats the composed environment as KEY=VALUE slices for exec.Cmd.
func (b Built) EnvList() []string {
	out := make([]string, 0, len(b.Env.Vars))
	for k, v := range b.Env.Vars {
		out = append(out, k+"="+v)
	}
	return out
}

// Build prepares the command and environment without starting anything.
func Build(opts Options) (Built, error) {
	if len(opts.Command) == 0 {
		return Built{}, errors.New("no agent command given")
	}
	backend, err := model.ValidateBackend(opts.Backend)
	if err != nil {
		return Built{}, err
	}
	opts.Backend = backend
	if opts.Adapter == nil {
		opts.Adapter = builtin.Registry().For(opts.Command)
	}

	if opts.Backend == model.BackendAppServer {
		parsed, err := appserver.ParseCommand(opts.Command)
		if err != nil {
			return Built{}, err
		}
		env, err := ComposeEnv(EnvSpec{
			Caller:      os.Environ(),
			AdapterName: "codex (app-server)",
			Layers:      opts.EnvLayers,
			Identity:    opts.Identity,
			WorkerBin:   opts.WorkerBin,
		})
		if err != nil {
			return Built{}, err
		}
		if _, err := lookPath(parsed.Bin, env.Vars["PATH"]); err != nil {
			return Built{}, fmt.Errorf("agent command '%s' not found in PATH; check that it runs on its own first", parsed.Bin)
		}
		args := append([]string{parsed.Bin}, parsed.ServerArgs...)
		return Built{
			opts: opts,
			Plan: agent.Plan{Args: args},
			Env:  env,
		}, nil
	}

	plan := opts.Adapter.Prepare(agent.Session{
		Command: opts.Command, Prompt: opts.Prompt,
		Interactive: false, SkipPermissions: opts.SkipPermissions,
		Team: opts.Team, AgentName: opts.Agent, Leader: opts.IsLeader,
		WorkerBin: opts.WorkerBin, StateDir: opts.RunDir,
	})
	env, err := ComposeEnv(EnvSpec{
		Caller: os.Environ(), Adapter: plan.Env,
		AdapterName: opts.Adapter.Name() + " (" + opts.Adapter.Source() + ")",
		Layers:      opts.EnvLayers, Identity: opts.Identity, WorkerBin: opts.WorkerBin,
	})
	if err != nil {
		return Built{}, err
	}
	if _, err := lookPath(plan.Args[0], env.Vars["PATH"]); err != nil {
		return Built{}, fmt.Errorf("agent command '%s' not found in PATH; check that it runs on its own first", plan.Args[0])
	}
	return Built{opts: opts, Plan: plan, Env: env}, nil
}

// Start writes the adapter's support files and runs a subprocess agent.
// app-server agents are started by the daemon's appserver.Manager.
func (b Built) Start() (Result, error) {
	if b.opts.Backend == model.BackendAppServer {
		return Result{}, errors.New("app-server agents must be started through the daemon's app-server manager")
	}
	for _, f := range b.Plan.Files {
		if err := os.MkdirAll(filepath.Dir(f.Path), 0o700); err != nil {
			return Result{}, err
		}
		if err := os.WriteFile(f.Path, f.Content, 0o600); err != nil {
			return Result{}, err
		}
	}
	return b.startSubprocess()
}

// Launch builds and starts a subprocess agent.
func Launch(opts Options) (Result, error) {
	b, err := Build(opts)
	if err != nil {
		return Result{}, err
	}
	return b.Start()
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

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func shellJoin(args []string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = shellQuote(a)
	}
	return strings.Join(quoted, " ")
}

// wrapCommand runs the subprocess agent, then reports its exit to the daemon.
func wrapCommand(opts Options, args []string) string {
	bin := opts.WorkerBin
	if bin == "" {
		bin = "team-worker"
	}
	if opts.KeepAlive {
		command := []string{bin, "lifecycle", "supervise", "--team", opts.Team, "--agent", opts.Agent, "--run-id", opts.RunID}
		command = append(append(command, "--"), args...)
		return fmt.Sprintf("cd %s && exec %s", shellQuote(opts.Cwd), shellJoin(command))
	}
	hook := fmt.Sprintf("%s lifecycle on-exit --team %s --agent %s >/dev/null 2>&1",
		shellQuote(bin), shellQuote(opts.Team), shellQuote(opts.Agent))
	if opts.RunID != "" {
		hook += " --run-id " + shellQuote(opts.RunID) + ` --code "$__tw_status"`
	}
	return fmt.Sprintf("cd %s && %s; __tw_status=$?; %s; exit $__tw_status",
		shellQuote(opts.Cwd), shellJoin(args), hook)
}

func (b Built) startSubprocess() (Result, error) {
	if err := os.MkdirAll(filepath.Dir(b.opts.LogPath), 0o700); err != nil {
		return Result{}, err
	}
	logFile, err := os.OpenFile(b.opts.LogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return Result{}, err
	}
	defer logFile.Close()
	shell, err := lookPath("sh", b.Env.Vars["PATH"])
	if err != nil {
		shell = "/bin/sh"
	}
	cmd := exec.Command(shell, "-c", wrapCommand(b.opts, b.Plan.Args))
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if b.Plan.Stdin != "" {
		cmd.Stdin = strings.NewReader(b.Plan.Stdin)
	}
	cmd.Env = b.EnvList()
	// A new session makes the agent its own process group, so stopping it
	// reaches every child and closing the CLI's terminal does not kill it.
	cmd.SysProcAttr = sysproc.Detached()
	if err := cmd.Start(); err != nil {
		return Result{}, err
	}
	pid := cmd.Process.Pid
	if b.Plan.Stdin != "" {
		// The stdin copy needs a running goroutine; wait in the background.
		go cmd.Wait()
	} else {
		cmd.Process.Release()
	}
	return Result{Backend: "subprocess", Target: b.opts.LogPath, PID: pid, Command: b.Plan.Args}, nil
}
