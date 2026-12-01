package agent

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

func SessionClient(command []string) string {
	if len(command) == 0 {
		return ""
	}
	switch strings.ToLower(filepath.Base(command[0])) {
	case "codex", "codex-cli":
		return "codex"
	}
	return ""
}

// StartSessionCommand reports the native session a command starts or
// resumes. Codex cannot be given the id of a new session, so the id is known
// up front only for `codex resume <id>`; otherwise the daemon finds it later.
func StartSessionCommand(command []string) ([]string, string, string, error) {
	client := SessionClient(command)
	id := ""
	if client == "codex" {
		for i, arg := range command {
			if arg == "resume" && i+1 < len(command) && !strings.HasPrefix(command[i+1], "-") {
				id = command[i+1]
			}
		}
	}
	return slices.Clone(command), client, id, nil
}

// ResumeCommand never falls back to a directory's latest conversation.
func ResumeCommand(command []string, id string, interactive bool) ([]string, error) {
	if SessionClient(command) == "" {
		return nil, fmt.Errorf("CLI does not support session resume")
	}
	if id == "" {
		return nil, fmt.Errorf("no native session id is available")
	}
	start := 1
	if start < len(command) && (command[start] == "exec" || command[start] == "e") {
		start++
	}
	if start < len(command) && command[start] == "resume" {
		start++
		if start < len(command) && !strings.HasPrefix(command[start], "-") {
			start++
		}
	}
	var rest []string
	for _, arg := range command[start:] {
		if arg != "--continue" && arg != "--last" {
			rest = append(rest, arg)
		}
	}
	prefix := []string{command[0]}
	if !interactive {
		prefix = append(prefix, "exec")
	}
	return append(append(prefix, "resume", id), rest...), nil
}
