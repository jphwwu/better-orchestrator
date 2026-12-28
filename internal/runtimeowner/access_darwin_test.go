package runtimeowner

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestLocalTemporaryAccess(t *testing.T) {
	path := canonicalDir(t)
	if err := checkTemporaryAccess(t.Context(), path); err != nil {
		t.Fatal("an empty private directory was reported as busy or uncertain")
	}
	file, err := os.Create(filepath.Join(path, "file"))
	if err != nil {
		t.Fatal("could not create fixture")
	}
	defer file.Close()
	if err := checkTemporaryAccess(t.Context(), path); err != errDirectoryBusy {
		t.Error("an open file did not prevent removal")
	}
	if err := file.Close(); err != nil {
		t.Fatal("could not close fixture")
	}
	t.Run("working directory", func(t *testing.T) {
		t.Chdir(path)
		if err := checkTemporaryAccess(t.Context(), path); err != errDirectoryBusy {
			t.Error("a working directory did not prevent removal")
		}
	})
	if err := checkTemporaryAccess(t.Context(), path); err != nil {
		t.Error("a fresh check after release still blocked removal")
	}
}

const smbWarning = "lsof: WARNING: can't stat() smbfs file system /fixture-share\n" +
	"      Output information may be incomplete.\n" +
	"      assuming \"dev=1234\" from mount table\n"

func testMount(point string, device int32) unix.Statfs_t {
	var m unix.Statfs_t
	m.Fsid.Val[0] = device
	copy(m.Fstypename[:], "smbfs")
	copy(m.Mntonname[:], point)
	return m
}

func TestSMBWarningRequiresIndependentDeviceEvidence(t *testing.T) {
	const path = "/fixture/target"
	local := unix.Fsid{Val: [2]int32{1234, 1}}
	share := testMount("/fixture-share", 0x1234)
	if _, ok := smbWarnings(path, local, []unix.Statfs_t{share})[smbWarning]; !ok {
		t.Fatal("missing exact diagnostic for a separate device")
	}
	otherType := share
	copy(otherType.Fstypename[:], "other")
	localShare := share
	localShare.Flags = unix.MNT_LOCAL
	for name, mounts := range map[string][]unix.Statfs_t{
		"no evidence":      nil,
		"same device":      {testMount("/fixture-share", 1234)},
		"wrong path":       {testMount("/fixture-share-2", 0x1234)},
		"wrong type":       {otherType},
		"local flag":       {localShare},
		"duplicate path":   {share, testMount("/fixture-share", 43)},
		"duplicate device": {share, testMount("/other", 0x1234)},
		"nested mount":     {share, testMount(path+"/child", 43)},
	} {
		if _, ok := smbWarnings(path, local, mounts)[smbWarning]; ok {
			t.Error(name)
		}
	}
	for _, point := range []string{path, "/fixture", path + "/child", "/", "/fixture/../other", "relative", "/other\nline"} {
		if len(smbWarnings(path, local, []unix.Statfs_t{testMount(point, 0x1234)})) != 0 {
			t.Error("unsafe mount point accepted")
		}
	}
}

func knownMount(path string) mountWarnings {
	return smbWarnings(path, unix.Fsid{Val: [2]int32{1234, 1}}, []unix.Statfs_t{testMount("/fixture-share", 0x1234)})
}

func listing(ctx context.Context, stdout, stderr, code string) *exec.Cmd {
	return exec.CommandContext(ctx, "/bin/sh", "-c", `printf %s "$1"; printf %s "$2" >&2; exit "$3"`, "listing", stdout, stderr, code)
}

func TestTemporaryListingDistinguishesTargetErrors(t *testing.T) {
	path := canonicalDir(t)
	denied := "lsof: WARNING: can't opendir(" + path + "): Permission denied\n"
	for _, message := range []string{denied, smbWarning + denied} {
		err := checkListing(t.Context(), path, listing(t.Context(), "", message, "1"), knownMount)
		if err != errTargetAccess || strings.Contains(err.Error(), path) {
			t.Fatal("missing or unsafe target access diagnostic")
		}
	}
}

func TestTemporaryListingDrainsExcessDiagnostics(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", `printf %s "$1" >&2; printf "%1048576s" x >&2; exit 1`, "listing", smbWarning)
	hits, diagnostics, err := readListing(ctx, cmd, len(smbWarning))
	var exit *exec.ExitError
	if hits || !errors.As(err, &exit) || exit.ExitCode() != 1 || len(diagnostics) != len(smbWarning)+1 || !strings.HasPrefix(diagnostics, smbWarning) {
		t.Fatal("failed to drain the command or bound the retained diagnostic")
	}
}

func TestTemporaryListing(t *testing.T) {
	path := canonicalDir(t)
	for _, tc := range []struct {
		name, stdout, stderr, status string
		want                         error
	}{
		{"clean", "", "", "1", nil},
		{"one confirmed warning", "", smbWarning, "1", nil},
		{"unknown diagnostic", "", "lsof: cannot open " + path, "1", errListingUncertain},
		{"other target", "", "lsof: WARNING: can't opendir(" + path + "/child): Permission denied\n", "1", errListingUncertain},
		{"extra diagnostic", "", smbWarning + "warning", "1", errListingUncertain},
		{"truncated", "", strings.TrimSuffix(smbWarning, "\n"), "1", errListingUncertain},
		{"other version", "", strings.Replace(smbWarning, "assuming", "using", 1), "1", errListingUncertain},
		{"wrong device", "", strings.Replace(smbWarning, "1234", "abcd", 1), "1", errListingUncertain},
		{"other exit", "", smbWarning, "2", errListingUncertain},
		{"empty success", "", "", "0", errListingUncertain},
		{"busy", "p42\n", smbWarning, "1", errDirectoryBusy},
		{"unknown stdout", path, "", "1", errDirectoryBusy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cmd := listing(t.Context(), tc.stdout, tc.stderr, tc.status)
			if err := checkListing(t.Context(), path, cmd, knownMount); err != tc.want {
				t.Fatal("unexpected listing decision or unsanitized error")
			}
		})
	}
}

func TestTemporaryListingRequiresStableTarget(t *testing.T) {
	path := canonicalDir(t)
	ctx := t.Context()
	for _, caseName := range []string{"unknown before", "unknown after", "changed file system"} {
		calls := 0
		mounts := func(path string) mountWarnings {
			calls++
			if calls == 1 && caseName == "unknown before" || calls == 2 && caseName == "unknown after" {
				return nil
			}
			if calls == 2 && caseName == "changed file system" {
				return smbWarnings(path, unix.Fsid{Val: [2]int32{1234, 2}}, []unix.Statfs_t{testMount("/fixture-share", 0x1234)})
			}
			return knownMount(path)
		}
		if err := checkListing(ctx, path, listing(ctx, "", smbWarning, "1"), mounts); err != errListingUncertain {
			t.Error(caseName)
		}
	}
	link := path + "-link"
	if err := os.Symlink(path, link); err != nil {
		t.Fatal("could not create fixture")
	}
	defer os.Remove(link)
	for _, wrong := range []string{link, path + "/missing", path + "/."} {
		if err := checkListing(ctx, wrong, listing(ctx, "", "", "1"), knownMount); err != errTargetAccess {
			t.Error("unverified path accepted")
		}
	}
}

func TestTemporaryListingRejectsLateOrInterruptedCommands(t *testing.T) {
	path := canonicalDir(t)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sleep", "30")
	if err := checkListing(ctx, path, cmd, knownMount); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("timeout did not block cleanup")
	}
	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	mounts := func(path string) mountWarnings {
		calls++
		if calls == 2 {
			cancel()
		}
		return knownMount(path)
	}
	if err := checkListing(ctx, path, listing(ctx, "", smbWarning, "1"), mounts); err != context.Canceled {
		t.Fatal("accepted a complete but late reply")
	}
	ctx = t.Context()
	if err := checkListing(ctx, path, exec.CommandContext(ctx, "/bin/sh", "-c", "kill -TERM $$"), knownMount); err == nil {
		t.Fatal("accepted interrupted command")
	}
}

func TestTemporaryCollectionRetriesWithFreshEvidence(t *testing.T) {
	dir, attempt, path := temporaryAttempt(t)
	if err := Settle(t.Context(), dir, []string{attempt.ID()}); err != nil {
		t.Fatal("could not settle fixture")
	}
	diagnostics := smbWarning + "cannot access " + path
	checkTemporaryAccess = func(ctx context.Context, path string) error {
		return checkListing(ctx, path, listing(ctx, "", diagnostics, "1"), knownMount)
	}
	collect := func() error { return Collect(t.Context(), dir, func() bool { return true }) }
	if err := collect(); !errors.Is(err, errListingUncertain) || strings.Contains(err.Error(), path) || strings.Contains(err.Error(), "fixture-share") {
		t.Fatal("unclear listing allowed removal or disclosed a path")
	}
	record := recordPath(dir, attempt.ID())
	for _, file := range []string{path, record} {
		if _, err := os.Lstat(file); err != nil {
			t.Fatal("lost the directory or its record")
		}
	}
	diagnostics = smbWarning
	if err := collect(); err != nil {
		t.Fatal("fresh evidence did not release cleanup")
	}
	for _, file := range []string{path, record} {
		if _, err := os.Lstat(file); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("cleanup did not finish")
		}
	}
}

func TestTemporaryCollectionRejectsChangedTree(t *testing.T) {
	dir, attempt, path := temporaryAttempt(t)
	if err := Settle(t.Context(), dir, []string{attempt.ID()}); err != nil {
		t.Fatal("could not settle fixture")
	}
	checkTemporaryAccess = func(ctx context.Context, path string) error {
		if err := os.Mkdir(filepath.Join(path, "added"), 0o500); err != nil {
			t.Fatal("could not add fixture")
		}
		return nil
	}
	if err := Collect(t.Context(), dir, func() bool { return true }); err == nil {
		t.Fatal("accepted directory added during listing")
	}
	if info, err := os.Lstat(filepath.Join(path, "added")); err != nil || info.Mode().Perm() != 0o500 {
		t.Fatal("changed the directory without a complete listing")
	}
}

func TestTemporaryCollectionRejectsMovedEntries(t *testing.T) {
	for _, change := range []string{"same directory name", "replaced file", "moved file", "link to original"} {
		t.Run(change, func(t *testing.T) {
			dir, attempt, path := temporaryAttempt(t)
			if err := Settle(t.Context(), dir, []string{attempt.ID()}); err != nil {
				t.Fatal("could not settle fixture")
			}
			child := filepath.Join(path, "sandbox")
			target := filepath.Join(child, "data")
			staging := t.TempDir()
			incoming := filepath.Join(staging, "data")
			if change != "moved file" && os.WriteFile(target, []byte("original"), 0o600) != nil {
				t.Fatal("could not create fixture")
			}
			if err := os.WriteFile(incoming, []byte("keep"), 0o600); err != nil {
				t.Fatal("could not stage file")
			}
			want := "keep"
			if change == "same directory name" || change == "link to original" {
				// Preserve the file's inode so only the containing directory
				// or the link itself distinguishes it from the original entry.
				incoming = target
				want = "original"
			}
			file, err := os.Open(incoming)
			if err != nil {
				t.Fatal("could not open fixture")
			}
			defer file.Close()
			record := recordPath(dir, attempt.ID())
			before, err := os.ReadFile(record)
			if err != nil {
				t.Fatal("could not read fixture record")
			}
			checkTemporaryAccess = func(context.Context, string) error {
				switch change {
				case "same directory name":
					old := filepath.Join(staging, "old")
					if os.Rename(child, old) != nil || os.Mkdir(child, 0o700) != nil || os.Rename(filepath.Join(old, "data"), target) != nil {
						t.Fatal("could not replace directory")
					}
				case "link to original":
					old := filepath.Join(staging, "old")
					if os.Rename(target, old) != nil || os.Symlink(old, target) != nil {
						t.Fatal("could not replace file with link")
					}
				default:
					if os.Rename(incoming, target) != nil {
						t.Fatal("could not move file")
					}
				}
				return nil
			}
			if err := Collect(t.Context(), dir, func() bool { return true }); err == nil {
				t.Error("allowed a changed tree")
			}
			if data, err := os.ReadFile(target); err != nil || string(data) != want {
				t.Error("lost the data")
			}
			if data, err := os.ReadFile(record); err != nil || string(data) != string(before) {
				t.Error("lost or changed the record")
			}
		})
	}
}

func TestTemporaryCollectionHidesRecordPaths(t *testing.T) {
	for _, problem := range []string{"old version", "damaged", "foreign name"} {
		t.Run(problem, func(t *testing.T) {
			dir, attempt, path := temporaryAttempt(t)
			if err := Settle(t.Context(), dir, []string{attempt.ID()}); err != nil {
				t.Fatal("could not settle fixture")
			}
			record := recordPath(dir, attempt.ID())
			switch problem {
			case "old version":
				r, err := readRecord(dir, attempt.ID())
				if err != nil {
					t.Fatal("could not read fixture record")
				}
				r.Version = recordVersion
				if err := writeRecord(dir, r); err != nil {
					t.Fatal("could not write old record")
				}
			case "damaged":
				if err := os.WriteFile(record, []byte("{"), 0o600); err != nil {
					t.Fatal("could not damage fixture record")
				}
			case "foreign name":
				if err := os.WriteFile(filepath.Join(dir, "fixture-secret"), nil, 0o600); err != nil {
					t.Fatal("could not add file")
				}
			}
			err := Collect(t.Context(), dir, func() bool { return true })
			if err == nil || strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), path) || strings.Contains(err.Error(), "fixture-secret") {
				t.Error("missing or unsafe record diagnostic")
			}
			for _, name := range []string{record, path} {
				if _, err := os.Lstat(name); err != nil {
					t.Fatal("record or private directory was removed")
				}
			}
		})
	}
}
