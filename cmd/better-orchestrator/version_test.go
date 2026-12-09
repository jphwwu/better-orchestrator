package main

import (
	"bytes"
	"runtime/debug"
	"testing"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
)

func TestVersionPrintsFixedBuild(t *testing.T) {
	build := buildinfo.From(&debug.BuildInfo{
		Main: debug.Module{Version: "v1.2.3"},
		Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: "0123456789abcdef0123456789abcdef01234567"},
			{Key: "vcs.time", Value: "2026-12-09T10:00:00Z"},
			{Key: "vcs.modified", Value: "true"},
		},
	})
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"text", nil, "v1.2.3 commit=0123456789abcdef0123456789abcdef01234567 date=2026-12-09T10:00:00Z dirty=true\n"},
		{"JSON", []string{"--json"}, "{\"version\":\"v1.2.3\",\"commit\":\"0123456789abcdef0123456789abcdef01234567\",\"date\":\"2026-12-09T10:00:00Z\",\"dirty\":true}\n"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			if err := runVersion(test.args, &output, build); err != nil {
				t.Fatal(err)
			}
			if output.String() != test.want {
				t.Errorf("version output = %q, want %q", output.String(), test.want)
			}
		})
	}
}

func TestVersionReportsCommitAndDateOfMainInstall(t *testing.T) {
	build := buildinfo.From(&debug.BuildInfo{
		Main: debug.Module{Version: "v1.2.4-0.20261209100000-0123456789ab"},
	})
	var output bytes.Buffer
	if err := runVersion(nil, &output, build); err != nil {
		t.Fatal(err)
	}
	if want := "v1.2.4-0.20261209100000-0123456789ab commit=0123456789ab date=2026-12-09T10:00:00Z dirty=false\n"; output.String() != want {
		t.Errorf("version output = %q, want %q", output.String(), want)
	}
}
