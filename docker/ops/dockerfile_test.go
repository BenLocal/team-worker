package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

type ignoreRule struct {
	negate  bool
	pattern string
}

func parseDockerignore(data string) []ignoreRule {
	var rules []ignoreRule
	for _, raw := range strings.Split(data, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		negate := strings.HasPrefix(line, "!")
		if negate {
			line = strings.TrimSpace(line[1:])
		}
		line = strings.Trim(filepath.ToSlash(line), "/")
		if line != "" {
			rules = append(rules, ignoreRule{negate: negate, pattern: line})
		}
	}
	return rules
}

func matchIgnorePattern(pattern, rel string) bool {
	if pattern == "*" {
		return true
	}
	if ok, _ := filepath.Match(pattern, rel); ok {
		return true
	}
	// Directory rules (e.g., skills or docker/magpie-config) match descendants.
	for cur := filepath.Dir(rel); cur != "." && cur != ""; cur = filepath.Dir(cur) {
		if ok, _ := filepath.Match(pattern, cur); ok {
			return true
		}
	}
	return false
}

func isDockerignored(rules []ignoreRule, rel string) bool {
	rel = strings.Trim(filepath.ToSlash(rel), "/")
	ignored := false
	for _, r := range rules {
		if matchIgnorePattern(r.pattern, rel) {
			ignored = !r.negate
		}
	}
	return ignored
}

func joinDockerfileLines(data string) []string {
	var out []string
	var cur strings.Builder
	for _, raw := range strings.Split(data, "\n") {
		trimmed := strings.TrimSpace(raw)
		if cur.Len() == 0 && (trimmed == "" || strings.HasPrefix(trimmed, "#")) {
			continue
		}
		if strings.HasSuffix(trimmed, "\\") {
			cur.WriteString(strings.TrimSuffix(trimmed, "\\"))
			cur.WriteByte(' ')
			continue
		}
		cur.WriteString(trimmed)
		if s := strings.TrimSpace(cur.String()); s != "" {
			out = append(out, s)
		}
		cur.Reset()
	}
	if s := strings.TrimSpace(cur.String()); s != "" {
		out = append(out, s)
	}
	return out
}

func TestDockerfileCopySourcesInBuildContext(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	dfBytes, err := os.ReadFile(filepath.Join("..", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	ignoreBytes, err := os.ReadFile(filepath.Join("..", "Dockerfile.dockerignore"))
	if err != nil {
		t.Fatal(err)
	}

	rules := parseDockerignore(string(ignoreBytes))
	lines := joinDockerfileLines(string(dfBytes))

	var sources []string
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) == 0 || !strings.EqualFold(fields[0], "COPY") {
			continue
		}
		fromOtherStage := false
		var args []string
		for _, f := range fields[1:] {
			if strings.HasPrefix(f, "--from=") {
				fromOtherStage = true
				break
			}
			if strings.HasPrefix(f, "--") {
				continue
			}
			args = append(args, f)
		}
		if fromOtherStage || len(args) < 2 {
			continue
		}
		sources = append(sources, args[:len(args)-1]...)
	}
	if len(sources) == 0 {
		t.Fatal("expected at least one context COPY source in Dockerfile")
	}

	for _, src := range sources {
		clean := strings.Trim(filepath.ToSlash(src), "/")
		full := filepath.Join(repoRoot, clean)
		info, err := os.Stat(full)
		if err != nil {
			t.Fatalf("COPY source %q missing under repo root: %v", src, err)
		}
		if isDockerignored(rules, clean) {
			t.Fatalf("COPY source %q is excluded by Dockerfile.dockerignore", src)
		}
		if info.IsDir() {
			fileCount := 0
			err := filepath.WalkDir(full, func(path string, d fs.DirEntry, walkErr error) error {
				if walkErr != nil {
					return walkErr
				}
				if d.IsDir() {
					return nil
				}
				rel, err := filepath.Rel(repoRoot, path)
				if err != nil {
					return err
				}
				if !isDockerignored(rules, rel) {
					fileCount++
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if fileCount == 0 {
				t.Fatalf("directory COPY source %q has no included files under Dockerfile.dockerignore", src)
			}
		}
	}

	// Ensure nested skill files (the exact pattern that failed in CI) are included.
	if isDockerignored(rules, "skills/how/SKILL.md") {
		t.Fatal("skills/how/SKILL.md is excluded by Dockerfile.dockerignore")
	}

	// Verify deploy-compose.sh's 4 required team-workerd ENV settings remain present.
	re := regexp.MustCompile(`TEAM_WORKER_(HTTP_ADDR|BOARD|WEB_BASE_PATH|BOARD_LINKS)=("[^"]*"|[^ \\\n]+)`)
	matches := re.FindAllString(string(dfBytes), -1)
	if len(matches) != 4 {
		t.Fatalf("expected 4 team-workerd ENV settings in Dockerfile, got %d: %v", len(matches), matches)
	}
}
