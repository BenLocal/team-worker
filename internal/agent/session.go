package agent

import (
	"path/filepath"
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
