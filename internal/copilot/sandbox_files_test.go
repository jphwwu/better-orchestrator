package copilot

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/copilotquota"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// While Copilot runs, nothing can swap the private directories, whose paths
// Copilot resolves again for every command.
func TestPrivateDirectoriesCannotBeReplacedWhileCopilotRuns(t *testing.T) {
	f := newFixture(t)
	session, d := f.openWorker(t)
	defer session.Close()
	commands, temporary := filepath.Join(f.home, commandsDirectory), session.(*Session).conn.temporary
	for _, path := range []string{commands + "/cache", commands + "/gitconfig", temporary + "/tmp"} {
		if err := os.Rename(path, filepath.Join(t.TempDir(), "moved")); !errors.Is(err, fs.ErrPermission) {
			t.Errorf("moving %s = %v", path, err)
		}
		if err := os.Remove(path); !errors.Is(err, fs.ErrPermission) {
			t.Errorf("removing %s = %v", path, err)
		}
	}
	if err := os.WriteFile(temporary+"/tmp/file", nil, 0o600); err != nil {
		t.Errorf("the temporary directory is not writable: %v", err)
	}

	// The temporary directory goes with the process, and the home of a
	// closed worker is removed all the same.
	session.Close()
	if _, err := os.Lstat(temporary); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the temporary directory stayed: %v", err)
	}
	removeHome(t.Context(), d.RuntimeHome, nil)
	if _, err := os.Lstat(f.home); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the home stayed: %v", err)
	}
}

func TestOpenRefusesALinkInPlaceOfAPrivateFile(t *testing.T) {
	for _, name := range []string{commandsDirectory, "commands/cache", "commands/gitconfig", settingsFile} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			session, d := f.openWorker(t)
			session.Close()
			copilottest.Unlock(f.home)

			// The target is of the right kind, so only the link is wrong.
			path, target := filepath.Join(f.home, name), filepath.Join(t.TempDir(), "outside")
			if err := os.Rename(path, target); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(target)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := f.open(d, ""); err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("open = %v, want a refusal that names %s", err, name)
			}
			if after, err := os.Stat(target); err != nil || after.Mode() != info.Mode() || !after.ModTime().Equal(info.ModTime()) {
				t.Errorf("the link's target changed: %v, %v", after, err)
			}
			if starts := len(f.starts()); starts != 1 {
				t.Errorf("%d Copilot processes, want none after the first", starts)
			}
		})
	}
}

func TestSettingsThatAreNoRegularFileAreRefusedWithoutWaiting(t *testing.T) {
	home := t.TempDir()
	// The link can also appear between a look and the read.
	file, link := filepath.Join(home, "file"), filepath.Join(home, "link")
	if err := errors.Join(os.WriteFile(file, []byte("{}"), 0o600), os.Symlink(file, link)); err != nil {
		t.Fatal(err)
	}
	if _, err := readRegularFile(link, 10); err == nil {
		t.Error("the read followed a link")
	}
	if err := syscall.Mkfifo(filepath.Join(home, settingsFile), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeSettings(home, sandboxSettings{}); err == nil {
		t.Error("a pipe was accepted as settings file")
	}
}

// A reader of the settings never sees half of them, and a hard link to the
// earlier file keeps the earlier content.
func TestSettingsAreReplacedInOneStep(t *testing.T) {
	home := t.TempDir()
	path, link := filepath.Join(home, settingsFile), filepath.Join(home, "link")
	if err := os.WriteFile(path, []byte(`{"theme":"dark"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(path, link); err != nil {
		t.Fatal(err)
	}
	if err := writeSettings(home, sandboxSettings{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if old, _ := os.ReadFile(link); string(old) != `{"theme":"dark"}` {
		t.Errorf("the earlier file was changed in place: %s", old)
	}
	if now, _ := os.ReadFile(path); !strings.Contains(string(now), `"enabled": true`) || !strings.Contains(string(now), "dark") {
		t.Errorf("settings = %s", now)
	}
	if entries, _ := os.ReadDir(home); len(entries) != 2 {
		t.Errorf("the home holds more than the two names: %v", entries)
	}
}

// Also an open that loads no session waits: the earlier process reads the
// files the open writes.
func TestOpenWritesNothingWhileAnEarlierCopilotOfTheHomeRuns(t *testing.T) {
	f := newFixture(t)
	previous := previousProcessLimit
	previousProcessLimit = 200 * time.Millisecond
	t.Cleanup(func() { previousProcessLimit = previous })

	running := exec.Command("sleep", "60")
	running.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := running.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = running.Process.Kill(); _ = running.Wait() })
	if err := os.MkdirAll(f.home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := recordProcess(f.home, running.Process.Pid, ""); err != nil {
		t.Fatal(err)
	}

	if _, _, err := f.open(f.descriptor("gpt-6.2-sol"), ""); err == nil || !strings.Contains(err.Error(), "still runs") {
		t.Fatalf("open = %v, want a refusal", err)
	}
	if entries, _ := os.ReadDir(f.home); len(entries) != 1 {
		t.Errorf("the open wrote into the home: %v", entries)
	}
}

func TestOpenRefusesAHomeThatIsALinkOrLiesOutsideTheState(t *testing.T) {
	for name, change := range map[string]func(f *fixture, target string) string{
		"the home":  func(f *fixture, _ string) string { return f.home },
		"the homes": func(f *fixture, _ string) string { return filepath.Dir(f.home) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			// Also a target in the state directory is another worker's.
			target := filepath.Join(f.state(), "other")
			link := change(f, target)
			if err := errors.Join(os.MkdirAll(target, 0o700), os.MkdirAll(filepath.Dir(link), 0o700), os.Symlink(target, link)); err != nil {
				t.Fatal(err)
			}
			if _, _, err := f.open(f.descriptor("gpt-6.2-sol"), ""); err == nil || !strings.Contains(err.Error(), "not a directory") {
				t.Errorf("open = %v, want a refusal", err)
			}
			if entries, _ := os.ReadDir(target); len(entries) != 0 {
				t.Errorf("the open wrote into the link's target: %v", entries)
			}
		})
	}
	f := newFixture(t)
	d := f.descriptor("gpt-6.2-sol")
	d.StateDirectories = []string{t.TempDir()}
	if _, _, err := f.open(d, ""); err == nil || !strings.Contains(err.Error(), "state directory") {
		t.Errorf("open outside the state directory = %v, want a refusal", err)
	}
	if _, err := os.Lstat(f.home); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the home was created: %v", err)
	}
}

func TestProcessRecordThatCannotBeReadIsNotTakenForNoProcess(t *testing.T) {
	for name, write := range map[string]func(path string) error{
		"pipe":      func(path string) error { return syscall.Mkfifo(path, 0o600) },
		"link":      func(path string) error { return os.Symlink("/dev/null", path) },
		"empty":     func(path string) error { return os.WriteFile(path, nil, 0o600) },
		"half":      func(path string) error { return os.WriteFile(path, []byte("123\n"), 0o600) },
		"own group": func(path string) error { return os.WriteFile(path, []byte("0 5 \n"), 0o600) },
		"another directory": func(path string) error {
			return os.WriteFile(path, []byte("99999 5 "+os.TempDir()+"\n"), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			path := filepath.Join(f.home, processFile)
			if err := errors.Join(os.MkdirAll(f.home, 0o700), write(path)); err != nil {
				t.Fatal(err)
			}
			if _, _, err := f.open(f.descriptor("gpt-6.2-sol"), ""); err == nil || !strings.Contains(err.Error(), processFile) {
				t.Errorf("open = %v, want a refusal that names %s", err, processFile)
			}
			if left := (Backend{}).DeleteStoredSessions(t.Context(), f.descriptor(""), "", []string{"id"}); len(left) != 1 {
				t.Errorf("sessions left = %v, want the one for a retry", left)
			}
			if _, err := os.Lstat(path); err != nil {
				t.Errorf("the home was removed: %v", err)
			}
		})
	}
}

func TestProcessThatCannotBeRecordedIsEnded(t *testing.T) {
	f := newFixture(t)
	path, err := binary()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.home, processFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := start(t.Context(), launch{
		binary: path, arguments: Arguments, directory: f.checkout, home: f.home, environment: append(os.Environ(), "COPILOT_HOME="+f.home),
	}); err == nil || !strings.Contains(err.Error(), "record the Copilot CLI process") {
		t.Fatalf("start = %v, want a failure", err)
	}
	if children, _ := exec.Command("/usr/bin/pgrep", "-P", strconv.Itoa(os.Getpid())).Output(); len(children) != 0 {
		t.Errorf("processes still run: %s", children)
	}
}

// A link in place of a directory of the service never leads a removal to
// files outside.
func TestRemovalFollowsNoLinkOutOfTheState(t *testing.T) {
	state, outside := t.TempDir(), t.TempDir()
	sentinel := filepath.Join(outside, "worker-1", "file")
	if err := errors.Join(os.Mkdir(filepath.Dir(sentinel), 0o700), os.WriteFile(sentinel, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	scratch, homes := filepath.Join(state, "copilot-scratch"), Homes(state)
	if err := errors.Join(os.Symlink(outside, scratch), os.Symlink(outside, homes)); err != nil {
		t.Fatal(err)
	}

	if err := RemoveScratch(scratch); err != nil {
		t.Errorf("scratch cleanup = %v", err)
	}
	if _, err := os.Lstat(scratch); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the link in place of the scratch directory stayed: %v", err)
	}
	d := worker.Descriptor{RuntimeHome: filepath.Join(homes, "worker-1")}
	if left := (Backend{}).DeleteStoredSessions(t.Context(), d, "", []string{"id"}); len(left) != 1 {
		t.Errorf("sessions left = %v, want the one whose home was not reached", left)
	}
	if _, err := os.Lstat(sentinel); err != nil {
		t.Errorf("a file outside the state directory was removed: %v", err)
	}
}

// Of several opens at once, only one may take the home for its own and roll
// it back.
func TestOnlyOneOpenCreatesAHome(t *testing.T) {
	state := t.TempDir()
	for round := range 200 {
		home := filepath.Join(Homes(state), strconv.Itoa(round))
		var creators atomic.Int32
		var all sync.WaitGroup
		for range 8 {
			all.Go(func() {
				created, err := prepareHome(home, []string{state})
				if err != nil {
					t.Error(err)
				}
				if created {
					creators.Add(1)
				}
			})
		}
		all.Wait()
		if count := creators.Load(); count != 1 {
			t.Fatalf("%d opens created the home", count)
		}
	}
}

func TestHomeStaysWhileItsCopilotRuns(t *testing.T) {
	f := newFixture(t)
	previous := previousProcessLimit
	previousProcessLimit = 200 * time.Millisecond
	t.Cleanup(func() { previousProcessLimit = previous })
	session, d := f.openWorker(t)
	defer session.Close()

	if left := (Backend{}).DeleteStoredSessions(t.Context(), d, "", []string{"id"}); !slices.Equal(left, []string{"id"}) {
		t.Errorf("sessions left = %v, want them for a retry", left)
	}
	if err := RemoveScratch(filepath.Dir(f.home)); err == nil {
		t.Error("the crash cleanup removed the home of a running Copilot")
	}
	if info, err := os.Stat(filepath.Join(f.home, commandsDirectory)); err != nil || info.Mode().Perm() != 0o500 {
		t.Errorf("the private files were opened: %v, %v", info, err)
	}

	session.Close()
	if err := RemoveScratch(filepath.Dir(f.home)); err != nil {
		t.Errorf("cleanup after the end = %v", err)
	}
	if _, err := os.Lstat(filepath.Dir(f.home)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the scratch directory stayed: %v", err)
	}
}

func TestFailedOpenRemovesOnlyAHomeItCreated(t *testing.T) {
	f := newFixture(t, copilottest.WidenedPolicy)
	d := f.descriptor("gpt-6.2-sol")
	if _, _, err := f.open(d, ""); err == nil {
		t.Fatal("the open succeeded")
	}
	if _, err := os.Lstat(f.home); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the new home stayed: %v", err)
	}

	kept := filepath.Join(f.home, "kept")
	if err := errors.Join(os.MkdirAll(f.home, 0o700), os.WriteFile(kept, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.open(d, ""); err == nil {
		t.Fatal("the open succeeded")
	}
	if _, err := os.Lstat(kept); err != nil {
		t.Errorf("the existing home was removed: %v", err)
	}
}

// The fake's cleanup makes homes removable, but only those of the workers it
// was started for.
func TestFakeUnlocksOnlyTheHomesOfItsWorkers(t *testing.T) {
	root := t.TempDir()
	closed := func(home string) string {
		commands := filepath.Join(home, commandsDirectory)
		if err := errors.Join(os.MkdirAll(commands, 0o700), os.Chmod(commands, 0o500)); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { copilottest.Unlock(home) })
		return commands
	}
	// The home's path up to its space, and the user's own home.
	others := []string{closed(root + "/state/copilot-home/worker"), closed(root + "/user")}
	t.Run("workers", func(t *testing.T) {
		f := newFixture(t)
		f.home = root + "/state/copilot-home/worker 1"
		session, _ := f.openWorker(t)
		session.Close()
		t.Setenv("COPILOT_HOME", root+"/user")
		path, err := binary()
		if err != nil {
			t.Fatal(err)
		}
		if err := copilotquota.SignedIn(t.Context(), path); err != nil {
			t.Fatal(err)
		}
	})
	for _, commands := range others {
		if info, err := os.Stat(commands); err != nil || info.Mode().Perm() != 0o500 {
			t.Errorf("%s was opened: %v, %v", commands, info, err)
		}
	}
	if info, err := os.Stat(root + "/state/copilot-home/worker 1/commands"); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the worker's own home stayed closed: %v, %v", info, err)
	}
}

func TestUsersGitConfigurationIsDeniedWhereItsLinksLead(t *testing.T) {
	f := newFixture(t)
	home, readPath := os.Getenv("HOME"), canonical(t, t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", home+"/xdg")
	for link, target := range map[string]string{
		home + "/.gitconfig": readPath + "/gitconfig", home + "/.config/git/config": readPath + "/config", home + "/elsewhere": readPath + "/global",
		home + "/.config/git/credentials": readPath + "/credentials", home + "/xdg/git/config": readPath + "/xdg-config", home + "/xdg/git/credentials": readPath + "/xdg-credentials",
	} {
		if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GIT_CONFIG_GLOBAL", home+"/elsewhere")

	d := f.descriptor("gpt-6.2-sol")
	d.ReadDirectories = []string{readPath}
	session, _, err := f.open(d, "")
	if err != nil {
		t.Fatal(err)
	}
	session.Close()
	files := startPolicy(t, f.starts()[0])
	for _, name := range []string{"gitconfig", "config", "global", "credentials", "xdg-config", "xdg-credentials"} {
		if files.readable(readPath + "/" + name) {
			t.Errorf("%s is readable", name)
		}
	}
	if !files.readable(readPath + "/spec.md") {
		t.Error("the read path is closed")
	}
}

func TestReadPathThatNoLongerExistsIsLeftOut(t *testing.T) {
	f := newFixture(t)
	missing := filepath.Join(canonical(t, t.TempDir()), "gone")
	gather := func() (policyInputs, error) {
		temporary, err := newTemporaryDirectory()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(temporary.remove)
		return gatherPolicyInputs(f.home, temporary, f.checkout, worker.ReadOnly, sandboxAccess{readDirectories: []string{missing}}, Pin)
	}
	in, err := gather()
	if err == nil {
		t.Fatal("the inputs were gathered without a home")
	}
	if err := os.MkdirAll(f.home, 0o700); err != nil {
		t.Fatal(err)
	}
	if in, err = gather(); err != nil || slices.Contains(in.readable, missing) {
		t.Fatalf("readable = %v, %v", in.readable, err)
	}
}

// The pointer file lies in the checkout, where a worker may have left
// anything.
func TestGitPointerIsReadWithoutFollowingOrWaiting(t *testing.T) {
	root := canonical(t, t.TempDir())
	_, worktree := linkedWorktree(t, root)
	pointer, err := os.ReadFile(filepath.Join(worktree, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	// Without a path in the pointer, nothing may be read relative to the
	// service's own directory.
	trap := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(trap, "commondir"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(trap)

	for name, create := range map[string]func(path string) error{
		"empty":     func(path string) error { return os.WriteFile(path, nil, 0o600) },
		"no prefix": func(path string) error { return os.WriteFile(path, []byte("nothing"), 0o600) },
		"too long": func(path string) error {
			return os.WriteFile(path, append(pointer, []byte(strings.Repeat("\n", 1<<20))...), 0o600)
		},
		"pipe": func(path string) error { return syscall.Mkfifo(path, 0o600) },
		"link": func(path string) error {
			if err := os.WriteFile(path+"-target", pointer, 0o600); err != nil {
				return err
			}
			return os.Symlink(path+"-target", path)
		},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(worktree, ".git")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := create(path); err != nil {
				t.Fatal(err)
			}
			done := make(chan string, 1)
			go func() { common, _ := linkedGitDirectories(worktree); done <- common }()
			select {
			case common := <-done:
				if common != "" {
					t.Errorf("the pointer opens %s", common)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("reading the pointer waits")
			}
		})
	}
}
