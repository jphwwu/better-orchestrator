//go:build darwin

// Package sandboxtest holds test support shared by the packages that build
// Seatbelt profiles. Only tests import it.
package sandboxtest

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const (
	actionVariable = "BO_SANDBOXTEST_ACTION"
	pidVariable    = "BO_SANDBOXTEST_PID"
	secretVariable = "BO_SANDBOXTEST_SECRET"
)

// RunHelper performs the helper action the environment names and exits;
// without one it returns. Call it first in the package's TestMain.
func RunHelper() {
	switch os.Getenv(actionVariable) {
	case "":
		return
	case "sleep":
		time.Sleep(time.Minute)
	case "procargs":
		pid, _ := strconv.Atoi(os.Getenv(pidVariable))
		args, err := unix.SysctlRaw("kern.procargs2", pid)
		if err == nil {
			fmt.Printf("procargs: read %d bytes: %q\n", len(args), args)
		} else {
			fmt.Printf("procargs: %v\n", err)
		}
	}
	os.Exit(0)
}

// StartSecretHolder starts a process of the test binary with secret in its
// environment and returns its process ID once kern.procargs2 shows the
// secret outside a sandbox. Apple's own programs hide their environment;
// the test binary does not.
func StartSecretHolder(t *testing.T, secret string) int {
	t.Helper()

	holder := exec.Command(os.Args[0])
	holder.Env = []string{actionVariable + "=sleep", secretVariable + "=" + secret}
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = holder.Process.Kill()
		_ = holder.Wait()
	})

	deadline := time.Now().Add(5 * time.Second)
	for {
		args, err := unix.SysctlRaw("kern.procargs2", holder.Process.Pid)
		if err == nil && strings.Contains(string(args), secret) {
			return holder.Process.Pid
		}
		if time.Now().After(deadline) {
			t.Fatalf("outside a sandbox kern.procargs2 does not show the environment: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// ProbeEnvironment returns the variables that make the test binary try to
// read the arguments and environment of process pid and print the result.
func ProbeEnvironment(pid int) []string {
	return []string{actionVariable + "=procargs", pidVariable + "=" + strconv.Itoa(pid)}
}

// AssertArgumentsClosed fails the test unless the test binary, run under
// profile, is denied reading another process's arguments and environment.
// The profile must let the test binary run.
func AssertArgumentsClosed(t *testing.T, profile string) {
	t.Helper()

	secret := "sandboxtest-secret-" + strconv.Itoa(os.Getpid())
	pid := StartSecretHolder(t, secret)

	probe := exec.Command("/usr/bin/sandbox-exec", "-p", profile, os.Args[0])
	probe.Env = append(os.Environ(), ProbeEnvironment(pid)...)
	output, err := probe.CombinedOutput()

	if err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	if strings.Contains(string(output), secret) || !strings.Contains(string(output), "procargs: operation not permitted") {
		t.Errorf("a sandboxed command read another process's arguments:\n%s", output)
	}
}
