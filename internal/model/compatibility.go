package model

import "runtime/debug"

type HealthInfo struct {
	Status   string   `json:"status"`
	Version  string   `json:"version"`
	Protocol int      `json:"protocol"`
	Features []string `json:"features"`
}

func CurrentHealth() HealthInfo {
	version := "dev"
	if info, ok := debug.ReadBuildInfo(); ok {
		dirty := false
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				version = s.Value[:min(12, len(s.Value))]
			case "vcs.modified":
				dirty = s.Value == "true"
			}
		}
		if dirty {
			version += "-dirty"
		}
	}
	return HealthInfo{Status: "ok", Version: version, Protocol: 1, Features: []string{"schedule", "retro", "acceptance", "operator_questions", "delivery_clock"}}
}
