//go:build !darwin

package sandbox

import (
	"errors"
	"os"
	"time"
)

// changeTime returns a file's modification time outside macOS.
func changeTime(info os.FileInfo) time.Time { return info.ModTime() }

var errProcessesUnsupported = errors.New("ending a worker's processes requires macOS")

// ProcessMarker identifies the processes of one worker sandbox (macOS only).
type ProcessMarker struct{}

// NewProcessMarker reports that worker sandboxes need macOS.
func NewProcessMarker(writable, protected string) (ProcessMarker, error) {
	return ProcessMarker{}, errProcessesUnsupported
}

// Processes is unsupported outside macOS.
func (ProcessMarker) Processes() (map[int]bool, error) { return nil, errProcessesUnsupported }

// EndProcesses is unsupported outside macOS.
func (ProcessMarker) EndProcesses(map[int]bool) (int, error) { return 0, errProcessesUnsupported }

// Descendants is unsupported outside macOS.
func Descendants(int) (map[int]bool, error) { return nil, errProcessesUnsupported }

// ProcessExecutable cannot identify the executable outside macOS.
func ProcessExecutable(int) string { return "" }

// EndDescendants is unsupported outside macOS.
func EndDescendants(int, func(int, int) bool) (int, error) { return 0, errProcessesUnsupported }
