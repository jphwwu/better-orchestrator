package opencode

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// guardRuntimeDirectory removes the directories when the returned cleanup
// runs, or when this process dies before it can.
func guardRuntimeDirectory(directories ...string) (func(), error) {
	reader, lease, err := os.Pipe()
	if err != nil {
		return nil, errors.New("could not create the OpenCode runtime cleanup lease")
	}

	// The Go process alone holds the write end. The guard also receives EOF
	// when the coordinator is killed before it can close the ACP session.
	// Give ACP and its own server lease time to close before crash cleanup.
	arguments := append([]string{"-c", `if ! IFS= read -r done; then /bin/sleep 1; fi
exec /bin/rm -rf -- "$@"`, "opencode-runtime-cleanup"}, directories...)
	guard := exec.Command("/bin/sh", arguments...)
	guard.Stdin = reader
	guard.Env = []string{"PATH=/usr/bin:/bin"}
	guard.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := guard.Start(); err != nil {
		_ = reader.Close()
		_ = lease.Close()
		return nil, errors.New("could not start the OpenCode runtime cleanup guard")
	}

	_ = reader.Close()
	exited := make(chan struct{})
	go func() {
		_ = guard.Wait()
		close(exited)
	}()

	return func() {
		_, _ = lease.WriteString("done\n")
		_ = lease.Close()
		<-exited
		for _, directory := range directories {
			_ = os.RemoveAll(directory)
		}
	}, nil
}

func (s *Session) cleanupRuntime() {
	if s.cleanup != nil {
		s.cleanup()
		return
	}

	_ = os.RemoveAll(s.temporaryDirectory)
}
