package local

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/jphwwu/better-orchestrator/internal/buildinfo"
	"golang.org/x/sys/unix"
)

const mcpBuildDirectory = "mcp-builds"

type MCPBuild struct {
	PID   int             `json:"pid"`
	Build buildinfo.Build `json:"build"`
}

// TrackMCPBuild publishes the running binary until the MCP connection closes.
// The process holds the record's lock so doctor can ignore records left by a
// crash, even after the OS reuses the process ID.
func TrackMCPBuild() (func(), error) {
	root, err := StateDirectory()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(root, mcpBuildDirectory)
	if err := ensurePrivateDirectory(dir); err != nil {
		return nil, err
	}

	file, err := os.CreateTemp(dir, "mcp-*")
	if err != nil {
		return nil, err
	}
	path := file.Name()
	cleanup := func() {
		_ = os.Remove(path)
		_ = file.Close()
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		cleanup()
		return nil, err
	}
	record := MCPBuild{PID: os.Getpid(), Build: buildinfo.Current()}
	if err := json.NewEncoder(file).Encode(record); err != nil {
		cleanup()
		return nil, err
	}
	if err := os.Rename(path, path+".json"); err != nil {
		cleanup()
		return nil, err
	}
	path += ".json"

	return cleanup, nil
}

// RunningMCPBuilds reads live records from both shared and private sessions.
func RunningMCPBuilds(root string) []MCPBuild {
	dir := filepath.Join(root, mcpBuildDirectory)
	if checkPrivate(dir, os.ModeDir, 0700) != nil {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}

	var builds []MCPBuild
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		if build, ok := readLiveMCPBuild(filepath.Join(dir, entry.Name())); ok {
			builds = append(builds, build)
		}
	}

	return builds
}

func readLiveMCPBuild(path string) (MCPBuild, bool) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return MCPBuild{}, false
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()

	if !errors.Is(unix.Flock(fd, unix.LOCK_SH|unix.LOCK_NB), unix.EWOULDBLOCK) {
		return MCPBuild{}, false
	}

	var build MCPBuild
	err = json.NewDecoder(io.LimitReader(file, 4096)).Decode(&build)
	return build, err == nil && build.PID > 0
}
