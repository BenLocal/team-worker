package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/benlocal/team-worker/internal/agent"
	"github.com/benlocal/team-worker/internal/model"
	"github.com/benlocal/team-worker/internal/spawn"
	"github.com/benlocal/team-worker/internal/sysproc"
)

// codexSubcommands run Codex without its interactive TUI.
var codexSubcommands = []string{"exec", "e", "review", "resume", "fork", "cloud", "mcp", "mcp-server",
	"app-server", "completion", "sandbox", "debug", "apply", "login", "logout", "features"}

// prepareBatchCommand prepares a one-shot CLI invocation for reflection or
// profile tests. Codex commands are rewritten to `codex exec`; other commands
// (such as shell scripts used in tests) receive the prompt on stdin.
func prepareBatchCommand(command []string, prompt string, skipPermissions, promptStdin bool) (args []string, stdin string) {
	args = slices.Clone(command)
	if len(args) == 0 {
		return nil, ""
	}
	if agent.SessionClient(args) != "codex" {
		return args, prompt
	}
	if skipPermissions && !slices.Contains(args[1:], "--dangerously-bypass-approvals-and-sandbox") {
		args = append(args, "--dangerously-bypass-approvals-and-sandbox")
	}
	// --no-daemon is a root option, including for exec.
	noDaemon := slices.Contains(args[1:], "--no-daemon")
	if noDaemon {
		args = slices.DeleteFunc(args, func(arg string) bool { return arg == "--no-daemon" })
	}
	if !(len(args) > 1 && slices.Contains(codexSubcommands, args[1])) {
		args = slices.Insert(args, 1, "exec")
	}
	if noDaemon {
		args = slices.Insert(args, 1, "--no-daemon")
	}
	if prompt != "" {
		if promptStdin {
			args = append(args, "-")
			stdin = prompt
		} else {
			args = append(args, prompt)
		}
	}
	return args, stdin
}

// limitedOutput bounds process output even when a CLI misbehaves.
type limitedOutput struct {
	data     []byte
	limit    int
	overflow bool
}

func (b *limitedOutput) Write(p []byte) (int, error) {
	n := len(p)
	left := b.limit - len(b.data)
	if len(p) > left {
		b.overflow = true
		p = p[:left]
	}
	b.data = append(b.data, p...)
	return n, nil
}

// Reflect runs a fresh batch session in a disposable directory. Credentials
// and models come from the existing profile/adapter configuration.
func Reflect(ctx context.Context, cfg model.ReflectionConfig, prompt string) (string, error) {
	req := Request{Command: cfg.Command}
	if err := ApplyProfile(&req, cfg.Profile); err != nil {
		return "", err
	}
	// Saved commands must not resume or mutate a previous conversation.
	for _, arg := range req.Command[1:] {
		for _, flag := range []string{"--session-id", "--session", "--resume", "--continue", "--last", "--fork-session"} {
			if arg == flag || strings.HasPrefix(arg, flag+"=") {
				return "", fmt.Errorf("reflection requires a fresh command; configure its command or profile")
			}
		}
		if arg == "resume" || arg == "fork" || arg == "-r" {
			return "", fmt.Errorf("reflection cannot resume a conversation")
		}
	}
	client := agent.SessionClient(req.Command)
	if client == "codex" {
		req.Command = slices.DeleteFunc(req.Command, func(arg string) bool { return arg == "--dangerously-bypass-approvals-and-sandbox" })
		if !slices.Contains(req.Command, "--no-daemon") {
			req.Command = append(req.Command, "--no-daemon")
		}
		req.Command = append(req.Command, "--sandbox", "read-only", "--skip-git-repo-check", "--ephemeral")
	}
	// Pass large evidence through stdin to avoid the OS per-argument limit.
	args, stdin := prepareBatchCommand(req.Command, prompt, false, client == "codex")
	if len(args) == 0 {
		return "", fmt.Errorf("reflection requires a command")
	}
	// Reflection never receives a member's coordination identity.
	caller := []string{}
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "TEAM_WORKER_") {
			caller = append(caller, v)
		}
	}
	env, err := spawn.ComposeEnv(spawn.EnvSpec{Caller: caller, Layers: req.EnvLayers})
	if err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", "team-worker-reflection-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = dir
	cmd.SysProcAttr = sysproc.Detached()
	cmd.Cancel = func() error { return sysproc.TerminateGroup(cmd.Process.Pid) }
	cmd.WaitDelay = 2 * time.Second
	for k, v := range env.Vars {
		if !strings.HasPrefix(k, "TEAM_WORKER_") {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	stdout := &limitedOutput{limit: 1 << 20}
	stderr := &limitedOutput{limit: 16 << 10}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err = cmd.Run(); err != nil {
		return "", fmt.Errorf("reflection command: %w: %s", err, stderr.data)
	}
	if stdout.overflow {
		return "", fmt.Errorf("reflection output exceeds 1 MiB")
	}
	return string(stdout.data), nil
}
