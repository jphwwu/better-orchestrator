// Package buildinfo describes a Better Orchestrator binary.
package buildinfo

import (
	"fmt"
	"regexp"
	"runtime/debug"
	"time"
)

const (
	Repository    = "https://github.com/jphwwu/better-orchestrator.git"
	MainRef       = "refs/heads/main"
	InstallMain   = "github.com/jphwwu/better-orchestrator/cmd/better-orchestrator@main"
	ReconnectHint = "reconnect this session (/mcp → Reconnect) to load the new tools"
)

type Build struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
	Date    string `json:"date"`
	Dirty   bool   `json:"dirty"`
}

func Current() Build {
	info, _ := debug.ReadBuildInfo()
	return From(info)
}

var pseudoVersionSuffix = regexp.MustCompile(`[-.]([0-9]{14})-([0-9a-f]{12})(?:\+incompatible)?$`)

func From(info *debug.BuildInfo) Build {
	build := Build{Version: "unknown"}
	if info == nil {
		return build
	}
	if info.Main.Version != "" {
		build.Version = info.Main.Version
	}
	// A Go install from main usually records a pseudo-version without
	// VCS settings. Its suffix contains the commit time and abbreviated ID.
	if suffix := pseudoVersionSuffix.FindStringSubmatch(build.Version); suffix != nil {
		if date, err := time.Parse("20060102150405", suffix[1]); err == nil {
			build.Date, build.Commit = date.Format(time.RFC3339), suffix[2]
		}
	}

	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			build.Commit = setting.Value
		case "vcs.time":
			build.Date = setting.Value
		case "vcs.modified":
			build.Dirty = setting.Value == "true"
		}
	}

	return build
}

func (b Build) String() string {
	known := func(field string) string {
		if field == "" {
			return "unknown"
		}
		return field
	}
	return fmt.Sprintf("%s commit=%s date=%s dirty=%t", known(b.Version), known(b.Commit), known(b.Date), b.Dirty)
}
