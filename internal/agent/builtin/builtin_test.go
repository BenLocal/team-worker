package builtin

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/benlocal/team-worker/internal/agent"
)

func TestBuiltinPrepare(t *testing.T) {
	cases := []struct {
		name        string
		command     []string
		interactive bool
		want        []string
		paste       bool
		stdin       bool
	}{
		{"codex interactive", []string{"codex"}, true, []string{"codex", "--dangerously-bypass-approvals-and-sandbox", "P"}, false, false},
		{"codex subprocess", []string{"codex"}, false, []string{"codex", "exec", "--dangerously-bypass-approvals-and-sandbox", "P"}, false, false},
		{"codex subcommand kept", []string{"codex", "review"}, false, []string{"codex", "review", "--dangerously-bypass-approvals-and-sandbox", "P"}, false, false},
		{"path to binary", []string{"/opt/bin/codex", "--model", "gpt-5"}, true,
			[]string{"/opt/bin/codex", "--model", "gpt-5", "--dangerously-bypass-approvals-and-sandbox", "P"}, false, false},
		{"unknown interactive", []string{"my-agent", "--x"}, true, []string{"my-agent", "--x"}, true, false},
		{"unknown subprocess", []string{"my-agent"}, false, []string{"my-agent"}, false, true},
	}
	r := Registry()
	for _, c := range cases {
		p := r.For(c.command).Prepare(agent.Session{Command: c.command, Prompt: "P", Interactive: c.interactive, SkipPermissions: true})
		if !slices.Equal(p.Args, c.want) || (p.Paste != "") != c.paste || (p.Stdin != "") != c.stdin {
			t.Errorf("%s: args=%q paste=%q stdin=%q", c.name, p.Args, p.Paste, p.Stdin)
		}
	}
	codex := r.For([]string{"codex"}).Prepare(agent.Session{Command: []string{"codex"}, Prompt: "P", Interactive: true})
	if slices.Contains(codex.Args, "--dangerously-bypass-approvals-and-sandbox") {
		t.Errorf("skip-permissions off still added the flag: %q", codex.Args)
	}
	for _, name := range []string{"claude", "dsh", "gemini", "kimi", "qwen", "opencode", "pi", "bash"} {
		if got := r.For([]string{name}).Name(); got != "generic" {
			t.Errorf("%s: adapter %s, want the generic fallback", name, got)
		}
	}
}

func TestBuiltinStartupScreens(t *testing.T) {
	r := Registry()
	keys := func(cmd, screen string) string { return strings.Join(r.For([]string{cmd}).StartupKeys(screen), "+") }
	if k := keys("codex", "do you trust the contents of this directory?\npress enter to continue"); k != "Enter" {
		t.Errorf("codex trust: %q", k)
	}
	if k := keys("codex", "welcome\n> "); k != "" {
		t.Errorf("plain screen: %q", k)
	}
}

func writeAdapter(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDeclarativeAdapter(t *testing.T) {
	dir := t.TempDir()
	writeAdapter(t, dir, "aider.toml", `
match = ["aider"]
skip_permissions = ["--yes-always"]
prompt = "flag:--message"
inherit = false
pass = ["PATH", "HOME"]
[env]
AIDER_MODEL = "${MODEL}"
[[startup]]
all = ["open documentation url"]
keys = ["n", "Enter"]
`)
	r, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := r.For([]string{"aider", "--no-git"})
	if a.Name() != "aider" || !strings.HasSuffix(a.Source(), "aider.toml") {
		t.Fatalf("adapter: %s from %s", a.Name(), a.Source())
	}
	p := a.Prepare(agent.Session{Command: []string{"aider", "--no-git"}, Prompt: "P", Interactive: true, SkipPermissions: true})
	if !slices.Equal(p.Args, []string{"aider", "--no-git", "--yes-always", "--message", "P"}) {
		t.Errorf("args: %q", p.Args)
	}
	if !p.Env.NoInherit || !slices.Equal(p.Env.Pass, []string{"PATH", "HOME"}) || p.Env.Set["AIDER_MODEL"] != "${MODEL}" {
		t.Errorf("env: %+v", p.Env)
	}
	if k := a.StartupKeys("open documentation url for more info? (y/n)"); !slices.Equal(k, []string{"n", "Enter"}) {
		t.Errorf("startup: %q", k)
	}
}

func TestExtendsKeepsBuiltinBehaviour(t *testing.T) {
	dir := t.TempDir()
	writeAdapter(t, dir, "codex-gateway.toml", `
extends = "codex"
unset = ["OPENAI_ORG_ID"]
[env]
OPENAI_BASE_URL = "https://gateway.internal/v1"
`)
	r, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := r.For([]string{"codex"})
	if a.Name() != "codex-gateway" {
		t.Fatalf("user adapter should win over the built-in: %s", a.Name())
	}
	p := a.Prepare(agent.Session{Command: []string{"codex"}, Prompt: "P", SkipPermissions: true})
	if !slices.Equal(p.Args, []string{"codex", "exec", "--dangerously-bypass-approvals-and-sandbox", "P"}) {
		t.Errorf("built-in argument handling lost: %q", p.Args)
	}
	if p.Env.Set["OPENAI_BASE_URL"] == "" || !slices.Contains(p.Env.Unset, "OPENAI_ORG_ID") {
		t.Errorf("env: %+v", p.Env)
	}
	if len(a.StartupKeys("trust the contents of this directory press enter to continue")) == 0 {
		t.Error("inherited startup rules lost")
	}
	// The built-in itself is unchanged.
	if Registry().For([]string{"codex"}).Prepare(agent.Session{Command: []string{"codex"}}).Env.Set["OPENAI_BASE_URL"] != "" {
		t.Error("extending modified the built-in adapter")
	}
}

func TestInvalidAdapters(t *testing.T) {
	cases := map[string]string{
		"no match":      `prompt = "arg"`,
		"bad prompt":    "match = [\"x\"]\nprompt = \"flagged\"",
		"bad env name":  "match = [\"x\"]\n[env]\n\"BAD-NAME\" = \"1\"",
		"unknown key":   "match = [\"x\"]\npromt = \"arg\"",
		"bad extends":   `extends = "nope"`,
		"empty startup": "match = [\"x\"]\n[[startup]]\nkeys = [\"Enter\"]",
	}
	for name, body := range cases {
		dir := t.TempDir()
		writeAdapter(t, dir, "a.toml", body)
		if _, err := Load(dir); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestCodexHooksAreOptIn(t *testing.T) {
	s := agent.Session{Command: []string{"codex"}, Prompt: "P", Interactive: true, Team: "demo", AgentName: "bob",
		WorkerBin: "/opt/tw/team-worker"}
	if args := Registry().For(s.Command).Prepare(s).Args; slices.Contains(args, "--dangerously-bypass-hook-trust") {
		t.Fatalf("codex hooks must be off by default: %q", args)
	}
	dir := t.TempDir()
	writeAdapter(t, dir, "codex.toml", "extends = \"codex\"\nhooks = true\n")
	r, _ := Load(dir)
	args := r.For(s.Command).Prepare(s).Args
	joined := strings.Join(args, " ")
	if !slices.Contains(args, "--dangerously-bypass-hook-trust") ||
		!strings.Contains(joined, `hooks.Stop=[{hooks=[{type="command",command="'/opt/tw/team-worker' hook stop --team 'demo' --agent 'bob' --role worker",timeout=360}]}]`) ||
		args[len(args)-1] != "P" {
		t.Fatalf("codex hook overrides: %q", args)
	}

	writeAdapter(t, dir, "x.toml", "match = [\"x\"]\nhooks = true\n")
	if _, err := Load(dir); err == nil {
		t.Fatal("hooks = true on an adapter without hook support should fail")
	}
}

func TestCodexNoDaemonRemainsARootOption(t *testing.T) {
	adapter := Registry().For([]string{"codex"})
	for _, command := range [][]string{{"codex", "--no-daemon"}, {"codex", "--no-daemon", "exec"}, {"codex", "exec", "resume", "example-session", "--no-daemon"}} {
		plan := adapter.Prepare(agent.Session{Command: command, Prompt: "hello"})
		if len(plan.Args) < 4 || plan.Args[1] != "--no-daemon" || plan.Args[2] != "exec" {
			t.Fatalf("invalid batch command: %q", plan.Args)
		}
		count := 0
		for _, arg := range plan.Args {
			if arg == "exec" {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("duplicated subcommand: %q", plan.Args)
		}
	}
}
