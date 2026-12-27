//go:build darwin && cgo

package codex

/*
#include <stdlib.h>
#include <sys/types.h>

int sandbox_check(pid_t pid, const char *operation, int type, ...);

// SANDBOX_FILTER_PATH | SANDBOX_CHECK_NO_REPORT
static int check_file(pid_t pid, const char *path, int write) {
 return sandbox_check(pid, write ? "file-write-data" : "file-read-data", 1 | 0x40000000, path);
}
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"github.com/jphwwu/better-orchestrator/internal/sandbox"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

type projectProcess struct {
	*exec.Cmd
	binary string
	roots  map[string]projectRoot
}

type projectRoot struct {
	info     os.FileInfo
	writable bool
}

// projectCommand is an offline candidate for confining the entire App Server
// process tree. Only local probes use it. It admits neither sign-in data nor
// provider connections and cannot qualify a native release for project_only.
func projectCommand(ctx context.Context, role worker.Role, checkout string, inputs []string, private, binary string, args ...string) (*projectProcess, error) {
	if role != worker.ReadOnly && role != worker.Writing {
		return nil, ErrProjectOnly
	}
	var rules strings.Builder
	rules.WriteString(`(version 1)
(deny default)
(allow file-read* (literal "/"))
(allow file-read* file-map-executable (subpath "/System/Volumes/Preboot/Cryptexes/OS"))
(allow process-fork sysctl-read)
(allow file-read* file-map-executable (subpath "/usr/lib") (subpath "/System/Library"))
(allow file-read* file-write* (literal "/dev/null"))
` + sandbox.ProcessRules())
	for _, program := range []string{binary, "/bin/bash", "/bin/cat"} {
		if !sandbox.ExpressiblePath(program) {
			return nil, ErrProjectOnly
		}
		fmt.Fprintf(&rules, "(allow process-exec* file-read* file-map-executable (literal %q))\n", program)
	}
	roots := map[string]projectRoot{}
	for _, dir := range append([]string{checkout, private}, inputs...) {
		resolved, err := sandbox.CanonicalPath(dir)
		info, statErr := os.Stat(dir)
		if err != nil || resolved != dir || dir == "/" || !sandbox.ExpressiblePath(dir) || statErr != nil || !info.IsDir() {
			return nil, errors.New("project_only requires canonical directories")
		}
		for root := range roots {
			if strings.HasPrefix(dir+"/", root+"/") || strings.HasPrefix(root+"/", dir+"/") {
				return nil, errors.New("project_only needs disjoint directories")
			}
		}
		if dir == private {
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 0 || info.Mode().Perm() != 0700 {
				return nil, errors.New("project_only needs an empty private home")
			}
		}
		if err := checkProjectFiles(dir); err != nil {
			return nil, err
		}
		writable := dir == private || (dir == checkout && role == worker.Writing)
		roots[dir] = projectRoot{info, writable}
		fmt.Fprintf(&rules, "(allow file-read* (subpath %q))\n", dir)
		if writable {
			fmt.Fprintf(&rules, "(allow file-write* (subpath %q))\n(deny file-write-unlink (literal %q))\n", dir, dir)
		}
	}
	for _, name := range []string{"config.toml", "AGENTS.md", "AGENTS.override.md"} {
		fmt.Fprintf(&rules, "(deny file-read* file-write* (literal %q))\n", filepath.Join(private, name))
	}
	rules.WriteString(`(deny file-link)
(deny file-read* file-write* (regex #"/[.]([gG][iI][tT]|[cC][oO][dD][eE][xX]|[aA][gG][eE][nN][tT][sS])(/|$)"))
`)
	cmd := exec.CommandContext(ctx, "/usr/bin/sandbox-exec", append([]string{"-p", rules.String(), binary}, args...)...)
	cmd.Dir = checkout
	cmd.Env = []string{"HOME=" + private, "CODEX_HOME=" + private, "TMPDIR=" + private, "PATH=/usr/bin:/bin", "LC_ALL=C"}
	return &projectProcess{cmd, binary, roots}, nil
}

// start attaches verification to the transport itself, including writes
// outside a normal turn such as history injection.
func (p *projectProcess) start(ctx context.Context) (*Session, error) {
	return startAppServer(ctx, p.Cmd, nil, nil, p.verify)
}

// Seatbelt resolves symbolic links on access. A pre-existing hard link,
// though, already has a name inside the grant. Reject ambiguous files
// before launch and before reusing a running process.
func checkProjectFiles(dir string) error {
	return filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !info.Mode().IsRegular() || stat.Nlink != 1 {
			return errors.New("project_only cannot verify a hard link or special file")
		}
		return nil
	})
}

// verify checks this process after its startup reply, then before each
// prompt. A missing process, a kernel error or a changed directory fails
// closed. Spot checks complement the deny-by-default launch profile.
func (p *projectProcess) verify() error {
	if p.Process == nil || sandbox.ProcessExecutable(p.Process.Pid) != p.binary {
		return errors.New("project_only cannot identify the running program")
	}
	matches := func(path string, read, write bool) bool {
		name := C.CString(path)
		defer C.free(unsafe.Pointer(name))
		id := C.pid_t(p.Process.Pid)
		return C.check_file(id, name, 0) == expectedAccess(read) && C.check_file(id, name, 1) == expectedAccess(write)
	}
	for dir, root := range p.roots {
		now, err := os.Lstat(dir)
		canonical, canonErr := sandbox.CanonicalPath(dir)
		if err != nil || canonErr != nil || canonical != dir || !os.SameFile(now, root.info) {
			return errors.New("project_only directory changed")
		}
		if !matches(dir, true, root.writable) || !matches(filepath.Dir(dir), false, false) || !matches(dir+"/.git", false, false) || !matches(dir+"/.codex", false, false) {
			return errors.New("project_only process has unexpected filesystem access")
		}
		if err := checkProjectFiles(dir); err != nil {
			return err
		}
	}
	return nil
}

// sandbox_check returns zero for allowed, one for denied, and a negative
// value on failure. Never interpret a failed query as a denial.
func expectedAccess(allow bool) C.int {
	if allow {
		return 0
	}
	return 1
}
