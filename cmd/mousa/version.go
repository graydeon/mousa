package main

import "runtime/debug"

var (
	sourceCommit   string
	releaseVersion string
)

func versionCommand(args []string) error {
	if len(args) != 0 {
		return usageError{"version takes no arguments"}
	}
	return emit(struct {
		SourceCommit   string `json:"source_commit"`
		ReleaseVersion string `json:"release_version,omitempty"`
	}{buildCommit(), releaseVersion})
}

func buildCommit() string {
	if sourceCommit != "" {
		return sourceCommit
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				return setting.Value
			}
		}
	}
	return "unknown"
}
