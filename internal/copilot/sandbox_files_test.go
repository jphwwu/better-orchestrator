package copilot

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jphwwu/better-orchestrator/internal/copilot/copilottest"
	"github.com/jphwwu/better-orchestrator/internal/worker"
)

// While Copilot runs, nothing can swap the private directories, whose paths
// Copilot resolves again for every command.
func TestPrivateDirectoriesCannotBeReplacedWhileCopilotRuns(t *testing.T) {
	f := newFixture(t)
	session, d := f.openWorker(t)
	defer session.Close()
	commands := filepath.Join(f.home, commandsDirectory)
	if err := os.Rename(filepath.Join(commands, "cache"), filepath.Join(commands, "tmp", "moved")); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("moving the cache = %v", err)
	}
	for _, name := range []string{"cache", "tmp", "gitconfig"} {
		if err := os.Remove(filepath.Join(commands, name)); !errors.Is(err, fs.ErrPermission) {
			t.Errorf("removing %s = %v", name, err)
		}
	}
	if err := os.WriteFile(filepath.Join(commands, "tmp", "file"), nil, 0o600); err != nil {
		t.Errorf("the temporary directory is not writable: %v", err)
	}

	// The home of a closed worker is removed all the same.
	session.Close()
	removeHome(d.RuntimeHome, nil)
	if _, err := os.Lstat(f.home); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the home stayed: %v", err)
	}
}

func TestOpenRefusesALinkInPlaceOfAPrivateFile(t *testing.T) {
	for _, name := range []string{commandsDirectory, "commands/tmp", "commands/cache", "commands/gitconfig", settingsFile} {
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
	recordProcess(f.home, running.Process.Pid)

	if _, _, err := f.open(f.descriptor("gpt-6.2-sol"), ""); err == nil || !strings.Contains(err.Error(), "still runs") {
		t.Fatalf("open = %v, want a refusal", err)
	}
	if entries, _ := os.ReadDir(f.home); len(entries) != 1 {
		t.Errorf("the open wrote into the home: %v", entries)
	}
}

func TestUsersGitConfigurationIsDeniedWhereItsLinksLead(t *testing.T) {
	f := newFixture(t)
	home, readPath := os.Getenv("HOME"), canonical(t, t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	for link, target := range map[string]string{
		home + "/.gitconfig": readPath + "/gitconfig", home + "/.config/git/config": readPath + "/config", home + "/elsewhere": readPath + "/global",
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
	for _, name := range []string{"gitconfig", "config", "global"} {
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
	in, err := gatherPolicyInputs(f.home, f.checkout, worker.ReadOnly, sandboxAccess{readDirectories: []string{missing}})
	if err == nil {
		t.Fatal("the inputs were gathered without a home")
	}
	if err := os.MkdirAll(f.home, 0o700); err != nil {
		t.Fatal(err)
	}
	if in, err = gatherPolicyInputs(f.home, f.checkout, worker.ReadOnly, sandboxAccess{readDirectories: []string{missing}}); err != nil || slices.Contains(in.readable, missing) {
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
