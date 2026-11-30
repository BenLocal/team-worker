package skills

import _ "embed"

//go:embed interrogate/SKILL.md
var interrogateWorkflow string

//go:embed interrogate/references/snapshot.md
var interrogateSnapshot string

// Interrogate returns the workflow and its Git snapshot reference.
func Interrogate() string {
	return interrogateWorkflow + "\n" + interrogateSnapshot
}
