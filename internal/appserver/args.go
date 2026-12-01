package appserver

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// ParsedCommand is a caller's agent command translated into codex app-server
// invocation arguments and thread-level options.
type ParsedCommand struct {
	Bin        string
	ServerArgs []string
	Model      string
}

// ParseCommand validates command and extracts flags supported by codex
// app-server. Flags that only apply to the interactive TUI (such as
// --no-daemon, --no-alt-screen, or sandbox bypass flags handled via thread
// parameters) are ignored.
func ParseCommand(command []string) (ParsedCommand, error) {
	if len(command) == 0 || strings.TrimSpace(command[0]) == "" {
		return ParsedCommand{}, errors.New("no agent command given")
	}
	bin := command[0]
	base := strings.ToLower(filepath.Base(bin))
	base = strings.TrimSuffix(base, ".exe")
	if base != "codex" && base != "codex-cli" && !strings.HasPrefix(base, "mock-codex") {
		return ParsedCommand{}, fmt.Errorf("unsupported agent command %q: only codex app-server is supported", command[0])
	}

	out := ParsedCommand{
		Bin:        bin,
		ServerArgs: []string{"app-server", "--listen", "stdio://"},
	}

	args := command[1:]
	// Drop a leading "app-server" subcommand if the caller already included it.
	if len(args) > 0 && args[0] == "app-server" {
		args = args[1:]
	}

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--model" || arg == "-m":
			if i+1 >= len(args) {
				return ParsedCommand{}, fmt.Errorf("missing value for %s", arg)
			}
			out.Model = args[i+1]
			i++
		case strings.HasPrefix(arg, "--model="):
			out.Model = strings.TrimPrefix(arg, "--model=")
		case arg == "-c" || arg == "--config" || arg == "--enable" || arg == "--disable":
			if i+1 >= len(args) {
				return ParsedCommand{}, fmt.Errorf("missing value for %s", arg)
			}
			out.ServerArgs = append(out.ServerArgs, arg, args[i+1])
			i++
		case strings.HasPrefix(arg, "--config=") || strings.HasPrefix(arg, "--enable=") || strings.HasPrefix(arg, "--disable="):
			out.ServerArgs = append(out.ServerArgs, arg)
		case arg == "--profile" || arg == "-p":
			if i+1 >= len(args) {
				return ParsedCommand{}, fmt.Errorf("missing value for %s", arg)
			}
			out.ServerArgs = append(out.ServerArgs, "-c", fmt.Sprintf("profile=%q", args[i+1]))
			i++
		case strings.HasPrefix(arg, "--profile="):
			val := strings.TrimPrefix(arg, "--profile=")
			out.ServerArgs = append(out.ServerArgs, "-c", fmt.Sprintf("profile=%q", val))
		case arg == "--strict-config" || arg == "--analytics-default-enabled":
			out.ServerArgs = append(out.ServerArgs, arg)
		case arg == "--no-daemon" || arg == "--no-alt-screen" ||
			arg == "--dangerously-bypass-approvals-and-sandbox" ||
			arg == "--dangerously-bypass-hook-trust" ||
			arg == "--yolo" || arg == "--stdio":
			// Handled by app-server transport or thread sandbox/approval settings.
		case arg == "--listen":
			// Always use stdio transport; skip caller's value if present.
			if i+1 < len(args) {
				i++
			}
		case strings.HasPrefix(arg, "--listen="):
			// Always use stdio transport.
		case arg == "-s" || arg == "--sandbox" || arg == "-a" || arg == "--ask-for-approval":
			// Sandbox and approval policy are set on the thread.
			if i+1 < len(args) {
				i++
			}
		case strings.HasPrefix(arg, "--sandbox=") || strings.HasPrefix(arg, "--ask-for-approval="):
			// Sandbox and approval policy are set on the thread.
		default:
			// Ignore unrecognized positional args (e.g. legacy subcommands like exec).
		}
	}
	return out, nil
}
